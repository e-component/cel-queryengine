package xmleval

import (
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
	maxXmlCachedEnvs     = 256
	maxXmlCachedPrograms = celext.DefaultMaxASTCacheEntries
)

// XmlEvaluator evaluates Google CEL expressions against XML payloads (SOAP, enterprise XML, REST XML).
type XmlEvaluator struct {
	baseEnvOptions []cel.EnvOption
	baseEnv        *cel.Env
	envCache       *celext.ShardedLRUCache[string, *cel.Env]
	prgCache       *celext.ShardedLRUCache[string, cel.Program]
	filterPrgCache *celext.ShardedLRUCache[string, cel.Program]
}

// NewXmlEvaluator creates a new XML CEL evaluator with optional custom declarations.
func NewXmlEvaluator(declarations ...cel.EnvOption) *XmlEvaluator {
	opts := append([]cel.EnvOption{}, celext.GetCustomCELOptions()...)
	opts = append(opts, declarations...)
	baseEnv, _ := cel.NewEnv(opts...)
	return &XmlEvaluator{
		baseEnvOptions: opts,
		baseEnv:        baseEnv,
		envCache:       celext.NewStringLRUCache[*cel.Env](maxXmlCachedEnvs),
		prgCache:       celext.NewStringLRUCache[cel.Program](maxXmlCachedPrograms),
		filterPrgCache: celext.NewStringLRUCache[cel.Program](maxXmlCachedPrograms),
	}
}

// DefaultXmlEvaluator is a pre-initialized standard XML evaluator.
var DefaultXmlEvaluator = NewXmlEvaluator()

func (e *XmlEvaluator) compileOrGetCachedProgram(expression string, normalizedData any, rootVarName string) (cel.Program, map[string]any, bool, bool, error) {
	var variables map[string]any
	if rootVarName != "" {
		variables = map[string]any{rootVarName: normalizedData}
	} else if mapData, ok := normalizedData.(map[string]any); ok {
		variables = make(map[string]any, len(mapData))
		for k, v := range mapData {
			variables[k] = v
		}
	} else {
		variables = map[string]any{"payload": normalizedData}
	}

	var envSig string
	if len(variables) == 1 && rootVarName != "" {
		envSig = rootVarName + "|" + rootVarName
	} else {
		varKeys := make([]string, 0, len(variables))
		for k := range variables {
			varKeys = append(varKeys, k)
		}
		sort.Strings(varKeys)
		envSig = rootVarName + "|" + strings.Join(varKeys, ",")
	}

	prgKey := envSig + "::" + expression
	if prg, prgHit := e.prgCache.Get(prgKey); prgHit && prg != nil {
		return prg, variables, true, true, nil
	}

	env, envHit := e.envCache.Get(envSig)
	if !envHit || env == nil {
		varKeys := make([]string, 0, len(variables))
		for k := range variables {
			varKeys = append(varKeys, k)
		}
		sort.Strings(varKeys)
		varOpts := make([]cel.EnvOption, 0, len(varKeys))
		for _, k := range varKeys {
			varOpts = append(varOpts, cel.Variable(k, cel.DynType))
		}
		var err error
		if e.baseEnv != nil {
			env, err = e.baseEnv.Extend(varOpts...)
		} else {
			allOpts := append([]cel.EnvOption{}, e.baseEnvOptions...)
			allOpts = append(allOpts, varOpts...)
			env, err = cel.NewEnv(allOpts...)
		}
		if err != nil {
			return nil, nil, false, false, fmt.Errorf("failed to create CEL environment for XML evaluation: %w", err)
		}
		e.envCache.Put(envSig, env)
	}

	ast, issues := env.Compile(expression)
	if issues != nil && issues.Err() != nil {
		return nil, nil, envHit, false, fmt.Errorf("invalid CEL expression %q: %w", expression, issues.Err())
	}
	prg, err := env.Program(ast)
	if err != nil {
		return nil, nil, envHit, false, fmt.Errorf("failed to instantiate CEL program: %w", err)
	}

	e.prgCache.Put(prgKey, prg)
	return prg, variables, envHit, false, nil
}

// Evaluate evaluates a CEL filter expression against XML input.
// `input` can be []byte, string, io.Reader, or map[string]any.
// If `rootVarName` is provided (e.g. "Envelope", "OTA_AirPriceRS"), the document is bound under that root variable.
// If `rootVarName` is empty and the parsed document is a map[string]any, top-level tags/properties are bound directly.
func (e *XmlEvaluator) Evaluate(filter string, rootVarName string, input any) (bool, error) {
	startTime := time.Now()
	origFilter := strings.TrimSpace(filter)
	if len(origFilter) > celext.MaxExpressionBytes {
		return false, fmt.Errorf("CEL expression length (%d bytes) exceeds maximum allowed (%d bytes)", len(origFilter), celext.MaxExpressionBytes)
	}
	cleanFilter, hadAtAttr, hadHyphen := celext.DesugarSelectorsWithFlags(origFilter)
	if cleanFilter == "" {
		return true, nil
	}

	normalizedData, err := normalizeXMLInput(input)
	if err != nil {
		return false, fmt.Errorf("failed to normalize XML input: %w", err)
	}

	compileStart := time.Now()
	prg, variables, envHit, prgHit, err := e.compileOrGetCachedProgram(cleanFilter, normalizedData, rootVarName)
	compileUs := time.Since(compileStart).Microseconds()
	if err != nil {
		totalUs := time.Since(startTime).Microseconds()
		code, hint := celext.ClassifyCELMistake(origFilter, err, hadAtAttr, hadHyphen)
		celext.DefaultTelemetry.Record(celext.EvalDiagnosticEvent{
			Evaluator:            "XML",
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
			Evaluator:            "XML",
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
		Evaluator:            "XML",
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

// EvaluateXML is a package-level helper evaluating XML input using DefaultXmlEvaluator.
func EvaluateXML(filter string, rootVarName string, input any) (bool, error) {
	return DefaultXmlEvaluator.Evaluate(filter, rootVarName, input)
}

// Query executes an arbitrary CEL expression (projections, comprehensions, calculations)
// against XML input and returns the unwrapped native Go result (e.g. primitives, []any, map[string]any).
func (e *XmlEvaluator) Query(expression string, rootVarName string, input any) (any, error) {
	startTime := time.Now()
	origExpr := strings.TrimSpace(expression)
	if len(origExpr) > celext.MaxExpressionBytes {
		return nil, fmt.Errorf("CEL expression length (%d bytes) exceeds maximum allowed (%d bytes)", len(origExpr), celext.MaxExpressionBytes)
	}
	cleanExpr, hadAtAttr, hadHyphen := celext.DesugarSelectorsWithFlags(origExpr)
	if cleanExpr == "" {
		return nil, fmt.Errorf("empty CEL query expression")
	}

	normalizedData, err := normalizeXMLInput(input)
	if err != nil {
		return nil, fmt.Errorf("failed to normalize XML input: %w", err)
	}

	compileStart := time.Now()
	prg, variables, envHit, prgHit, err := e.compileOrGetCachedProgram(cleanExpr, normalizedData, rootVarName)
	compileUs := time.Since(compileStart).Microseconds()
	if err != nil {
		totalUs := time.Since(startTime).Microseconds()
		errWrap := fmt.Errorf("invalid CEL query expression %q: %w", cleanExpr, err)
		code, hint := celext.ClassifyCELMistake(origExpr, errWrap, hadAtAttr, hadHyphen)
		celext.DefaultTelemetry.Record(celext.EvalDiagnosticEvent{
			Evaluator:            "XML",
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
			ErrorMessage:         errWrap.Error(),
			Hint:                 hint,
		})
		return nil, errWrap
	}

	evalStart := time.Now()
	out, _, err := prg.Eval(celext.WrapVariables(variables))
	evalUs := time.Since(evalStart).Microseconds()
	totalUs := time.Since(startTime).Microseconds()
	if err != nil {
		evalErr := fmt.Errorf("evaluation error: %w", err)
		code, hint := celext.ClassifyCELMistake(origExpr, evalErr, hadAtAttr, hadHyphen)
		celext.DefaultTelemetry.Record(celext.EvalDiagnosticEvent{
			Evaluator:            "XML",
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
		})
		return nil, evalErr
	}

	unwrapped := celunwrap.Unwrap(out)
	status := "OK"
	if unwrapped == nil {
		status = "NULL_RESULT"
	}
	code, hint := celext.ClassifyCELMistake(origExpr, nil, hadAtAttr, hadHyphen)
	celext.DefaultTelemetry.Record(celext.EvalDiagnosticEvent{
		Evaluator:            "XML",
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
		Status:               "OK",
		MistakeCode:          code,
		Hint:                 hint,
	})
	_ = status

	return unwrapped, nil
}

// QueryXML is a package-level helper executing a CEL query against XML using DefaultXmlEvaluator.
func QueryXML(expression string, rootVarName string, input any) (any, error) {
	return DefaultXmlEvaluator.Query(expression, rootVarName, input)
}

func (e *XmlEvaluator) getOrCompileFilterProgram(itemVarName string, celPredicate string) (cel.Program, error) {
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
		return nil, fmt.Errorf("failed to create CEL environment for XML filter: %w", err)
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

// FilterXML prunes a repeated collection inside an XML document (preserving root elements,
// namespaces, attributes, and unpruned siblings) using a CEL boolean predicate on each item.
// It returns the pruned document as indented XML bytes.
func (e *XmlEvaluator) FilterXML(xmlInput any, collectionPath string, itemVarName string, celPredicate string) ([]byte, error) {
	origPred := strings.TrimSpace(celPredicate)
	if len(origPred) > celext.MaxExpressionBytes {
		return nil, fmt.Errorf("CEL predicate length (%d bytes) exceeds maximum allowed (%d bytes)", len(origPred), celext.MaxExpressionBytes)
	}
	celPredicate = celext.DesugarHyphenatedSelectors(origPred)
	collectionPath = strings.TrimSpace(collectionPath)

	rawBytes, err := xmlInputToBytes(xmlInput)
	if err != nil {
		return nil, err
	}

	dom, err := ParseXMLDOM(rawBytes)
	if err != nil {
		return nil, fmt.Errorf("failed to parse XML DOM: %w", err)
	}

	if celPredicate == "" || collectionPath == "" {
		return dom.ToXML()
	}

	if itemVarName == "" {
		itemVarName = "item"
	}

	prg, err := e.getOrCompileFilterProgram(itemVarName, celPredicate)
	if err != nil {
		return nil, err
	}

	reusableVars := make(map[string]any, 1)
	err = FilterCollectionInDOM(dom, collectionPath, func(childNode *XMLNode) (bool, error) {
		val := childNode.ToNormalizedValue()
		itemData := val
		if innerMap, isMap := val.(map[string]any); isMap {
			localName := cleanLocalName(childNode.XMLName.Local)
			if _, exists := innerMap[localName]; !exists {
				// Non-cyclic shallow snapshot so both `item.Attr` and `item.<TagName>.Attr` resolve safely
				// without creating a self-referential map cycle!
				shallow := make(map[string]any, len(innerMap))
				for k, v := range innerMap {
					shallow[k] = v
				}
				wrapped := make(map[string]any, len(innerMap)+1)
				for k, v := range innerMap {
					wrapped[k] = v
				}
				wrapped[localName] = shallow
				itemData = wrapped
			}
		}

		reusableVars[itemVarName] = itemData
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
	})
	if err != nil {
		return nil, err
	}

	return dom.ToXML()
}

// FilterXML is a package-level helper pruning XML collections using DefaultXmlEvaluator.
func FilterXML(xmlInput any, collectionPath string, itemVarName string, celPredicate string) ([]byte, error) {
	return DefaultXmlEvaluator.FilterXML(xmlInput, collectionPath, itemVarName, celPredicate)
}

func xmlInputToBytes(input any) ([]byte, error) {
	if input == nil {
		return nil, fmt.Errorf("XML input cannot be nil")
	}
	switch v := input.(type) {
	case []byte:
		return v, nil
	case string:
		return []byte(v), nil
	case io.Reader:
		return io.ReadAll(v)
	default:
		return nil, fmt.Errorf("unsupported XML input type for FilterXML: %T (expected []byte, string, or io.Reader)", input)
	}
}

func normalizeXMLInput(input any) (any, error) {
	if input == nil {
		return nil, nil
	}

	switch v := input.(type) {
	case []byte:
		return NormalizeXML(v)
	case string:
		return NormalizeXML([]byte(v))
	case io.Reader:
		bytes, err := io.ReadAll(v)
		if err != nil {
			return nil, fmt.Errorf("failed to read XML stream: %w", err)
		}
		return NormalizeXML(bytes)
	case map[string]any, []any:
		return v, nil
	default:
		return nil, fmt.Errorf("unsupported XML input type: %T", input)
	}
}
