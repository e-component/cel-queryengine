package jsoneval

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/types/ref"
	"github.com/e-component/cel-queryengine/celext"
	"github.com/e-component/cel-queryengine/celunwrap"
)

const (
	maxCachedEnvs     = 256
	maxCachedPrograms = celext.DefaultMaxASTCacheEntries
)

// JsonEvaluator evaluates Google CEL expressions against JSON documents, maps, and byte payloads.
type JsonEvaluator struct {
	baseEnvOptions []cel.EnvOption
	baseEnv        *cel.Env
	envCache       *celext.ShardedLRUCache[string, *cel.Env]
	prgCache       *celext.ShardedLRUCache[string, cel.Program]
	filterPrgCache *celext.ShardedLRUCache[string, cel.Program]
}

// NewJsonEvaluator creates a new JSON CEL evaluator with standard extensions and optional custom declarations.
func NewJsonEvaluator(declarations ...cel.EnvOption) *JsonEvaluator {
	opts := append([]cel.EnvOption{}, celext.GetCustomCELOptions()...)
	opts = append(opts, declarations...)
	baseEnv, _ := cel.NewEnv(opts...)
	return &JsonEvaluator{
		baseEnvOptions: opts,
		baseEnv:        baseEnv,
		envCache:       celext.NewStringLRUCache[*cel.Env](maxCachedEnvs),
		prgCache:       celext.NewStringLRUCache[cel.Program](maxCachedPrograms),
		filterPrgCache: celext.NewStringLRUCache[cel.Program](maxCachedPrograms),
	}
}

// DefaultJsonEvaluator is a pre-initialized standard JSON evaluator.
var DefaultJsonEvaluator = NewJsonEvaluator()

// Evaluate evaluates a CEL filter expression against JSON input.
// `input` can be []byte, string, map[string]any, or []any.
// If `rootVarName` is provided (e.g. "order", "response"), the input is bound under that root variable.
// If `rootVarName` is empty and input is a map[string]any, the top-level keys of the map are bound directly as variables.
func (e *JsonEvaluator) Evaluate(filter string, rootVarName string, input any) (bool, error) {
	startTime := time.Now()
	origFilter := strings.TrimSpace(filter)
	if len(origFilter) > celext.MaxExpressionBytes {
		return false, fmt.Errorf("CEL expression length (%d bytes) exceeds maximum allowed (%d bytes)", len(origFilter), celext.MaxExpressionBytes)
	}
	cleanFilter, hadAtAttr, hadHyphen := celext.DesugarSelectorsWithFlags(origFilter)
	if cleanFilter == "" {
		return true, nil
	}

	normalizedData, err := normalizeJsonInput(input)
	if err != nil {
		return false, fmt.Errorf("failed to normalize JSON input: %w", err)
	}

	compileStart := time.Now()
	prg, variables, envHit, prgHit, err := e.compileOrGetCachedProgram(cleanFilter, normalizedData, rootVarName, "invalid CEL expression")
	compileUs := time.Since(compileStart).Microseconds()
	if err != nil {
		totalUs := time.Since(startTime).Microseconds()
		code, hint := celext.ClassifyCELMistake(origFilter, err, hadAtAttr, hadHyphen)
		celext.DefaultTelemetry.Record(celext.EvalDiagnosticEvent{
			Evaluator:            "JSON",
			Operation:            "EVALUATE",
			RootVarName:          rootVarName,
			Expression:           origFilter,
			NormalizedExpression: cleanFilter,
			CompileUs:            compileUs,
			DurationUs:           totalUs,
			DurationMs:           totalUs / 1000,
			EnvCacheHit:          envHit,
			ProgramCacheHit:      prgHit,
			DesugaredAtAttr:      hadAtAttr,
			DesugaredHyphen:      hadHyphen,
			Status:               "ERROR",
			MistakeCode:          code,
			ErrorMessage:         err.Error(),
			Hint:                 hint,
		})
		return false, err
	}

	evalStart := time.Now()
	out, _, err := prg.Eval(celext.WrapVariables(variables))
	evalUs := time.Since(evalStart).Microseconds()
	totalUs := time.Since(startTime).Microseconds()
	if err != nil {
		evalErr := fmt.Errorf("evaluation error: %w", err)
		code, hint := celext.ClassifyCELMistake(origFilter, evalErr, hadAtAttr, hadHyphen)
		celext.DefaultTelemetry.Record(celext.EvalDiagnosticEvent{
			Evaluator:            "JSON",
			Operation:            "EVALUATE",
			RootVarName:          rootVarName,
			Expression:           origFilter,
			NormalizedExpression: cleanFilter,
			CompileUs:            compileUs,
			EvalUs:               evalUs,
			DurationUs:           totalUs,
			DurationMs:           totalUs / 1000,
			EnvCacheHit:          envHit,
			ProgramCacheHit:      prgHit,
			DesugaredAtAttr:      hadAtAttr,
			DesugaredHyphen:      hadHyphen,
			Status:               "ERROR",
			MistakeCode:          code,
			ErrorMessage:         evalErr.Error(),
			Hint:                 hint,
		})
		return false, evalErr
	}

	code, hint := celext.ClassifyCELMistake(origFilter, nil, hadAtAttr, hadHyphen)
	celext.DefaultTelemetry.Record(celext.EvalDiagnosticEvent{
		Evaluator:            "JSON",
		Operation:            "EVALUATE",
		RootVarName:          rootVarName,
		Expression:           origFilter,
		NormalizedExpression: cleanFilter,
		CompileUs:            compileUs,
		EvalUs:               evalUs,
		DurationUs:           totalUs,
		DurationMs:           totalUs / 1000,
		EnvCacheHit:          envHit,
		ProgramCacheHit:      prgHit,
		DesugaredAtAttr:      hadAtAttr,
		DesugaredHyphen:      hadHyphen,
		Status:               "OK",
		MistakeCode:          code,
		Hint:                 hint,
	})

	if b, ok := out.Value().(bool); ok {
		return b, nil
	}

	if refVal, ok := out.(ref.Val); ok {
		if b, ok := refVal.Value().(bool); ok {
			return b, nil
		}
	}

	return false, fmt.Errorf("CEL expression did not return boolean: %v", out)
}

// EvaluateJSON is a package-level helper evaluating JSON input using the DefaultJsonEvaluator.
func EvaluateJSON(filter string, rootVarName string, input any) (bool, error) {
	return DefaultJsonEvaluator.Evaluate(filter, rootVarName, input)
}

// Query executes an arbitrary CEL expression (projections, comprehensions, calculations)
// against JSON input and returns the unwrapped native Go result (e.g. primitives, []any, map[string]any).
func (e *JsonEvaluator) Query(expression string, rootVarName string, input any) (any, error) {
	res, _, err := e.QueryWithDiagnostics(expression, rootVarName, input)
	return res, err
}

// QueryWithDiagnostics executes a CEL query and returns the unwrapped result alongside its EvalDiagnosticEvent telemetry.
func (e *JsonEvaluator) QueryWithDiagnostics(expression string, rootVarName string, input any) (any, celext.EvalDiagnosticEvent, error) {
	startTime := time.Now()
	origExpr := strings.TrimSpace(expression)
	if len(origExpr) > celext.MaxExpressionBytes {
		err := fmt.Errorf("CEL expression length (%d bytes) exceeds maximum allowed (%d bytes)", len(origExpr), celext.MaxExpressionBytes)
		return nil, celext.EvalDiagnosticEvent{
			Evaluator:    "JSON",
			Operation:    "QUERY",
			RootVarName:  rootVarName,
			Expression:   origExpr,
			Status:       "ERROR",
			MistakeCode:  "CEL_SYNTAX_ERROR",
			ErrorMessage: err.Error(),
		}, err
	}
	cleanExpr, hadAtAttr, hadHyphen := celext.DesugarSelectorsWithFlags(origExpr)
	if cleanExpr == "" {
		err := fmt.Errorf("empty CEL query expression")
		return nil, celext.EvalDiagnosticEvent{
			Evaluator:    "JSON",
			Operation:    "QUERY",
			RootVarName:  rootVarName,
			Expression:   origExpr,
			Status:       "ERROR",
			MistakeCode:  "CEL_SYNTAX_ERROR",
			ErrorMessage: err.Error(),
		}, err
	}

	normalizedData, err := normalizeJsonInput(input)
	if err != nil {
		normErr := fmt.Errorf("failed to normalize JSON input: %w", err)
		return nil, celext.EvalDiagnosticEvent{
			Evaluator:    "JSON",
			Operation:    "QUERY",
			RootVarName:  rootVarName,
			Expression:   origExpr,
			Status:       "ERROR",
			MistakeCode:  "INVALID_INPUT",
			ErrorMessage: normErr.Error(),
		}, normErr
	}

	compileStart := time.Now()
	prg, variables, envHit, prgHit, err := e.compileOrGetCachedProgram(cleanExpr, normalizedData, rootVarName, "invalid CEL query expression")
	compileUs := time.Since(compileStart).Microseconds()
	if err != nil {
		totalUs := time.Since(startTime).Microseconds()
		code, hint := celext.ClassifyCELMistake(origExpr, err, hadAtAttr, hadHyphen)
		diag := celext.EvalDiagnosticEvent{
			Evaluator:            "JSON",
			Operation:            "QUERY",
			RootVarName:          rootVarName,
			Expression:           origExpr,
			NormalizedExpression: cleanExpr,
			CompileUs:            compileUs,
			DurationUs:           totalUs,
			DurationMs:           totalUs / 1000,
			EnvCacheHit:          envHit,
			ProgramCacheHit:      prgHit,
			DesugaredAtAttr:      hadAtAttr,
			DesugaredHyphen:      hadHyphen,
			Status:               "ERROR",
			MistakeCode:          code,
			ErrorMessage:         err.Error(),
			Hint:                 hint,
		}
		celext.DefaultTelemetry.Record(diag)
		return nil, diag, err
	}

	evalStart := time.Now()
	out, _, err := prg.Eval(celext.WrapVariables(variables))
	evalUs := time.Since(evalStart).Microseconds()
	totalUs := time.Since(startTime).Microseconds()
	if err != nil {
		evalErr := fmt.Errorf("evaluation error: %w", err)
		code, hint := celext.ClassifyCELMistake(origExpr, evalErr, hadAtAttr, hadHyphen)
		diag := celext.EvalDiagnosticEvent{
			Evaluator:            "JSON",
			Operation:            "QUERY",
			RootVarName:          rootVarName,
			Expression:           origExpr,
			NormalizedExpression: cleanExpr,
			CompileUs:            compileUs,
			EvalUs:               evalUs,
			DurationUs:           totalUs,
			DurationMs:           totalUs / 1000,
			EnvCacheHit:          envHit,
			ProgramCacheHit:      prgHit,
			DesugaredAtAttr:      hadAtAttr,
			DesugaredHyphen:      hadHyphen,
			Status:               "ERROR",
			MistakeCode:          code,
			ErrorMessage:         evalErr.Error(),
			Hint:                 hint,
		}
		celext.DefaultTelemetry.Record(diag)
		return nil, diag, evalErr
	}

	unwrapped := celunwrap.Unwrap(out)
	status := "OK"
	if unwrapped == nil {
		status = "NULL_RESULT"
	}
	code, hint := celext.ClassifyCELMistake(origExpr, nil, hadAtAttr, hadHyphen)
	diag := celext.EvalDiagnosticEvent{
		Evaluator:            "JSON",
		Operation:            "QUERY",
		RootVarName:          rootVarName,
		Expression:           origExpr,
		NormalizedExpression: cleanExpr,
		CompileUs:            compileUs,
		EvalUs:               evalUs,
		DurationUs:           totalUs,
		DurationMs:           totalUs / 1000,
		EnvCacheHit:          envHit,
		ProgramCacheHit:      prgHit,
		DesugaredAtAttr:      hadAtAttr,
		DesugaredHyphen:      hadHyphen,
		Status:               status,
		MistakeCode:          code,
		Hint:                 hint,
	}
	celext.DefaultTelemetry.Record(diag)
	return unwrapped, diag, nil
}

// QueryJSON is a package-level helper executing a CEL query against JSON using DefaultJsonEvaluator.
func QueryJSON(expression string, rootVarName string, input any) (any, error) {
	return DefaultJsonEvaluator.Query(expression, rootVarName, input)
}

// QueryJSONWithDiagnostics is a package-level helper executing a CEL query and returning its diagnostic event.
func QueryJSONWithDiagnostics(expression string, rootVarName string, input any) (any, celext.EvalDiagnosticEvent, error) {
	return DefaultJsonEvaluator.QueryWithDiagnostics(expression, rootVarName, input)
}

// QueryMode defines the extraction behavior when pruning a data graph.
type QueryMode string

const (
	// QueryModeMatch extracts nodes that satisfy the CEL predicate (positive match).
	QueryModeMatch QueryMode = "MATCH"
	// QueryModeNonMatch extracts the complement nodes that do NOT satisfy the CEL predicate,
	// preserving the exact structural path and parent envelope.
	QueryModeNonMatch QueryMode = "NON_MATCH"
)

// FilterJSON prunes a repeated collection inside a JSON document (preserving root metadata,
// nested fields, and unpruned items) using a CEL boolean predicate on each item.
// It returns the pruned document as indented JSON bytes without mutating caller maps.
func (e *JsonEvaluator) FilterJSON(jsonInput any, collectionPath string, itemVarName string, celPredicate string) ([]byte, error) {
	return e.FilterGraphJSON(jsonInput, collectionPath, itemVarName, celPredicate, QueryModeMatch)
}

func (e *JsonEvaluator) getOrCompileFilterProgram(itemVarName string, celPredicate string) (cel.Program, error) {
	key := itemVarName + "::" + celPredicate
	if cached, ok := e.filterPrgCache.Get(key); ok && cached != nil {
		return cached, nil
	}

	var env *cel.Env
	var err error
	if e.baseEnv != nil {
		env, err = e.baseEnv.Extend(cel.Variable(itemVarName, cel.DynType))
	} else {
		envOpts := append([]cel.EnvOption{}, e.baseEnvOptions...)
		envOpts = append(envOpts, cel.Variable(itemVarName, cel.DynType))
		env, err = cel.NewEnv(envOpts...)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to create CEL environment for JSON filter: %w", err)
	}

	ast, issues := env.Compile(celPredicate)
	if issues != nil && issues.Err() != nil {
		return nil, fmt.Errorf("invalid CEL predicate %q: %w", celPredicate, issues.Err())
	}

	prg, err := env.Program(ast)
	if err != nil {
		return nil, fmt.Errorf("failed to instantiate CEL program: %w", err)
	}
	e.filterPrgCache.Put(key, prg)
	return prg, nil
}

// FilterGraphJSON prunes a repeated collection inside a JSON document (preserving root metadata,
// nested fields, and path structure) according to QueryMode (MATCH or NON_MATCH complement).
// Copy-on-Write spine cloning ensures caller-supplied map[string]any inputs are never mutated in-place.
func (e *JsonEvaluator) FilterGraphJSON(jsonInput any, collectionPath string, itemVarName string, celPredicate string, mode QueryMode) ([]byte, error) {
	origPred := strings.TrimSpace(celPredicate)
	if len(origPred) > celext.MaxExpressionBytes {
		return nil, fmt.Errorf("CEL predicate length (%d bytes) exceeds maximum allowed (%d bytes)", len(origPred), celext.MaxExpressionBytes)
	}
	celPredicate = celext.DesugarHyphenatedSelectors(origPred)
	collectionPath = strings.TrimSpace(collectionPath)

	normalizedData, err := normalizeJsonInput(jsonInput)
	if err != nil {
		return nil, fmt.Errorf("failed to normalize JSON input: %w", err)
	}

	if celPredicate == "" {
		return json.MarshalIndent(normalizedData, "", "  ")
	}

	if itemVarName == "" {
		itemVarName = "item"
	}

	prg, err := e.getOrCompileFilterProgram(itemVarName, celPredicate)
	if err != nil {
		return nil, err
	}

	reusableVars := make(map[string]any, 1)
	predicateFn := func(item any) (bool, error) {
		reusableVars[itemVarName] = item
		out, _, err := prg.Eval(celext.WrapVariables(reusableVars))
		if err != nil {
			return false, fmt.Errorf("predicate evaluation error: %w", err)
		}
		if b, ok := out.Value().(bool); ok {
			return b, nil
		}
		if refVal, ok := out.(ref.Val); ok {
			if b, ok := refVal.Value().(bool); ok {
				return b, nil
			}
		}
		return false, fmt.Errorf("CEL predicate did not return boolean: %v", out)
	}

	// 1. Root slice filtering if collectionPath is empty or "."
	if collectionPath == "" || collectionPath == "." {
		slice, ok := normalizedData.([]any)
		if !ok {
			return nil, fmt.Errorf("root is not a JSON array, cannot filter with empty collectionPath")
		}
		filtered := make([]any, 0, len(slice))
		for _, item := range slice {
			keep, err := predicateFn(item)
			if err != nil {
				return nil, err
			}
			shouldKeep := keep
			if mode == QueryModeNonMatch {
				shouldKeep = !keep
			}
			if shouldKeep {
				filtered = append(filtered, item)
			}
		}
		return json.MarshalIndent(filtered, "", "  ")
	}

	// 2. Copy-on-Write object navigation down collectionPath
	parts := strings.Split(collectionPath, ".")
	rootMap, ok := normalizedData.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("path %q: expected JSON object at root, got %T", collectionPath, normalizedData)
	}

	// Handle case where root map is wrapped in a single key (e.g. "response" or "doc")
	// and collectionPath omits that single root wrapper key
	if len(parts) > 0 {
		if _, exists := rootMap[parts[0]]; !exists && len(rootMap) == 1 {
			for wrapperKey, singleChild := range rootMap {
				if childMap, isChildMap := singleChild.(map[string]any); isChildMap {
					if _, childHas := childMap[parts[0]]; childHas {
						parts = append([]string{wrapperKey}, parts...)
					}
				}
			}
		}
	}

	clonedRoot, err := cowFilterJSONMap(rootMap, parts, collectionPath, mode, predicateFn)
	if err != nil {
		return nil, err
	}
	return json.MarshalIndent(clonedRoot, "", "  ")
}

func cowFilterJSONMap(currMap map[string]any, parts []string, fullPath string, mode QueryMode, predicateFn func(any) (bool, error)) (map[string]any, error) {
	cloned := make(map[string]any, len(currMap))
	for k, v := range currMap {
		cloned[k] = v
	}

	seg := parts[0]
	if len(parts) == 1 {
		targetSlice, ok := currMap[seg].([]any)
		if !ok {
			return nil, fmt.Errorf("path %q: key %q is not a JSON array, got %T", fullPath, seg, currMap[seg])
		}
		filtered := make([]any, 0, len(targetSlice))
		for _, item := range targetSlice {
			keep, err := predicateFn(item)
			if err != nil {
				return nil, err
			}
			shouldKeep := keep
			if mode == QueryModeNonMatch {
				shouldKeep = !keep
			}
			if shouldKeep {
				filtered = append(filtered, item)
			}
		}
		cloned[seg] = filtered
		return cloned, nil
	}

	next, exists := currMap[seg]
	if !exists {
		return nil, fmt.Errorf("path %q: key %q not found", fullPath, seg)
	}
	nextMap, ok := next.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("path %q: expected JSON object at %q, got %T", fullPath, seg, next)
	}
	updatedChild, err := cowFilterJSONMap(nextMap, parts[1:], fullPath, mode, predicateFn)
	if err != nil {
		return nil, err
	}
	cloned[seg] = updatedChild
	return cloned, nil
}

// FilterJSON is a package-level helper pruning JSON collections using DefaultJsonEvaluator.
func FilterJSON(jsonInput any, collectionPath string, itemVarName string, celPredicate string) ([]byte, error) {
	return DefaultJsonEvaluator.FilterJSON(jsonInput, collectionPath, itemVarName, celPredicate)
}

// FilterGraphJSON is a package-level helper for graph pruning with MATCH / NON_MATCH complement extraction.
func FilterGraphJSON(jsonInput any, collectionPath string, itemVarName string, celPredicate string, mode QueryMode) ([]byte, error) {
	return DefaultJsonEvaluator.FilterGraphJSON(jsonInput, collectionPath, itemVarName, celPredicate, mode)
}

// compileOrGetCachedProgram resolves the variable map, retrieves or extends the cached CEL environment,
// and retrieves or compiles the cached CEL program.
func (e *JsonEvaluator) compileOrGetCachedProgram(expression string, normalizedData any, rootVarName string, errPrefix string) (cel.Program, map[string]any, bool, bool, error) {
	variables, envSig := buildJSONVariablesAndSignature(normalizedData, rootVarName)

	prgKey := envSig + "::" + expression
	if cachedPrg, prgHit := e.prgCache.Get(prgKey); prgHit && cachedPrg != nil {
		return cachedPrg, variables, true, true, nil
	}

	env, envHit, err := e.getOrCreateEnvironment(envSig, variables)
	if err != nil {
		return nil, nil, false, false, err
	}

	ast, issues := env.Compile(expression)
	if issues != nil && issues.Err() != nil {
		return nil, nil, envHit, false, fmt.Errorf("%s %q: %w", errPrefix, expression, issues.Err())
	}

	prg, err := env.Program(ast)
	if err != nil {
		return nil, nil, envHit, false, fmt.Errorf("failed to instantiate CEL program: %w", err)
	}

	e.prgCache.Put(prgKey, prg)
	return prg, variables, envHit, false, nil
}

func (e *JsonEvaluator) getOrCreateEnvironment(envSig string, variables map[string]any) (*cel.Env, bool, error) {
	if cachedEnv, envHit := e.envCache.Get(envSig); envHit && cachedEnv != nil {
		return cachedEnv, true, nil
	}

	varKeys := make([]string, 0, len(variables))
	for k := range variables {
		varKeys = append(varKeys, k)
	}
	sort.Strings(varKeys)

	varOpts := make([]cel.EnvOption, 0, len(varKeys))
	for _, k := range varKeys {
		varOpts = append(varOpts, cel.Variable(k, cel.DynType))
	}

	var env *cel.Env
	var err error
	if e.baseEnv != nil {
		env, err = e.baseEnv.Extend(varOpts...)
	} else {
		allOpts := append([]cel.EnvOption{}, e.baseEnvOptions...)
		allOpts = append(allOpts, varOpts...)
		env, err = cel.NewEnv(allOpts...)
	}
	if err != nil {
		return nil, false, fmt.Errorf("failed to create CEL environment: %w", err)
	}

	e.envCache.Put(envSig, env)
	return env, false, nil
}

func buildJSONVariablesAndSignature(normalizedData any, rootVarName string) (map[string]any, string) {
	mapData, isMap := normalizedData.(map[string]any)
	capHint := 4
	if isMap {
		capHint = len(mapData)*2 + 2
	}
	variables := make(map[string]any, capHint)

	bindWithCaseAliases := func(k string, v any) {
		if k == "" {
			return
		}
		if _, alreadyBound := variables[k]; !alreadyBound {
			variables[k] = v
		}
		c0 := k[0]
		if c0 >= 'A' && c0 <= 'Z' {
			lowerFirst := string(c0+('a'-'A')) + k[1:]
			if _, exists := mapData[lowerFirst]; !exists {
				if _, alreadyBound := variables[lowerFirst]; !alreadyBound {
					variables[lowerFirst] = v
				}
			}
		} else if c0 >= 'a' && c0 <= 'z' {
			upperFirst := string(c0-('a'-'A')) + k[1:]
			if _, exists := mapData[upperFirst]; !exists {
				if _, alreadyBound := variables[upperFirst]; !alreadyBound {
					variables[upperFirst] = v
				}
			}
		}
	}

	if rootVarName != "" {
		if isMap {
			// Preserve Commercial CEL Studio's `response` child-aliasing when rootVarName != "input".
			// When rootVarName == "input", bind strictly to the root document when sibling keys exist
			// (or unwrap only if "input" is the sole wrapper key? No: strict root when rootVarName == "input"
			// guarantees `input` always evaluates the full root payload even if a child key is named "input").
			if child, exists := mapData[rootVarName]; exists && rootVarName != "input" {
				variables[rootVarName] = child
			} else {
				variables[rootVarName] = normalizedData
			}

			for k, v := range mapData {
				bindWithCaseAliases(k, v)
			}
		} else {
			variables[rootVarName] = normalizedData
		}
	} else if isMap {
		for k, v := range mapData {
			bindWithCaseAliases(k, v)
		}
		variables["payload"] = normalizedData
		variables["doc"] = normalizedData
	} else {
		variables["payload"] = normalizedData
		variables["doc"] = normalizedData
	}

	varKeys := make([]string, 0, len(variables))
	for k := range variables {
		varKeys = append(varKeys, k)
	}
	sort.Strings(varKeys)
	envSig := rootVarName + "|" + strings.Join(varKeys, ",")
	return variables, envSig
}

func decodeJSONBytes(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var result any
	if err := dec.Decode(&result); err != nil {
		return nil, err
	}
	// Ensure no trailing non-whitespace garbage follows the root JSON value
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("unexpected trailing JSON data")
	}
	return result, nil
}

func normalizeJsonInput(input any) (any, error) {
	if input == nil {
		return nil, nil
	}

	switch v := input.(type) {
	case []byte:
		res, err := decodeJSONBytes(v)
		if err != nil {
			return nil, fmt.Errorf("invalid JSON bytes: %w", err)
		}
		return res, nil
	case string:
		res, err := decodeJSONBytes([]byte(v))
		if err != nil {
			return nil, fmt.Errorf("invalid JSON string: %w", err)
		}
		return res, nil
	case map[string]any, []any:
		return v, nil
	default:
		bytesOut, err := json.Marshal(v)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal input to JSON: %w", err)
		}
		res, err := decodeJSONBytes(bytesOut)
		if err != nil {
			return nil, fmt.Errorf("failed to unmarshal intermediate JSON: %w", err)
		}
		return res, nil
	}
}
