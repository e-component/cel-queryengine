package protoeval

import (
	"fmt"
	"strings"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/types/ref"
	"github.com/e-component/cel-queryengine/celext"
	"github.com/e-component/cel-queryengine/celunwrap"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// ProtoEvaluator evaluates Google CEL expressions directly against Protobuf (proto.Message) structures with native reflection.
type ProtoEvaluator struct {
	baseEnvOptions []cel.EnvOption
	baseEnv        *cel.Env
	envCache       *celext.ShardedLRUCache[string, *cel.Env]
	prgCache       *celext.ShardedLRUCache[string, cel.Program]
}

// NewProtoEvaluator creates a new Protobuf CEL evaluator with standard extensions and optional custom declarations.
func NewProtoEvaluator(declarations ...cel.EnvOption) *ProtoEvaluator {
	opts := append([]cel.EnvOption{}, celext.GetCustomCELFunctionOptions()...)
	opts = append(opts, declarations...)
	baseEnv, _ := cel.NewEnv(opts...)
	return &ProtoEvaluator{
		baseEnvOptions: opts,
		baseEnv:        baseEnv,
		envCache:       celext.NewStringLRUCache[*cel.Env](256),
		prgCache:       celext.NewStringLRUCache[cel.Program](celext.DefaultMaxASTCacheEntries),
	}
}

// DefaultProtoEvaluator is a pre-initialized standard Protobuf evaluator.
var DefaultProtoEvaluator = NewProtoEvaluator()

func (e *ProtoEvaluator) compileOrGetCachedProtoProgram(expression string, rootVarName string, msg proto.Message, errPrefix string) (cel.Program, error) {
	fullName := string(msg.ProtoReflect().Descriptor().FullName())
	envKey := fullName + "|" + rootVarName
	prgKey := envKey + "::" + expression

	if cachedPrg, ok := e.prgCache.Get(prgKey); ok && cachedPrg != nil {
		return cachedPrg, nil
	}

	env, ok := e.envCache.Get(envKey)
	if !ok || env == nil {
		msgOpts := []cel.EnvOption{
			cel.Types(msg),
			cel.Variable(rootVarName, cel.ObjectType(fullName)),
		}
		var err error
		if e.baseEnv != nil {
			env, err = e.baseEnv.Extend(msgOpts...)
		} else {
			allOpts := append([]cel.EnvOption{}, e.baseEnvOptions...)
			allOpts = append(allOpts, msgOpts...)
			env, err = cel.NewEnv(allOpts...)
		}
		if err != nil {
			return nil, fmt.Errorf("failed to create CEL environment for Protobuf evaluation: %w", err)
		}
		e.envCache.Put(envKey, env)
	}

	ast, issues := env.Compile(expression)
	if issues != nil && issues.Err() != nil {
		return nil, fmt.Errorf("%s %q: %w", errPrefix, expression, issues.Err())
	}

	prg, err := env.Program(ast)
	if err != nil {
		return nil, fmt.Errorf("failed to instantiate CEL program: %w", err)
	}
	e.prgCache.Put(prgKey, prg)
	return prg, nil
}

// Evaluate evaluates a CEL filter expression against a Protobuf message.
// `msg` must implement proto.Message.
// If `rootVarName` is provided (e.g. "trace", "order", "req"), the message is bound under that root variable name.
// If `rootVarName` is empty, "payload" is used as the default root variable.
func (e *ProtoEvaluator) Evaluate(filter string, rootVarName string, msg proto.Message) (bool, error) {
	filter = strings.TrimSpace(filter)
	if len(filter) > celext.MaxExpressionBytes {
		return false, fmt.Errorf("CEL expression length (%d bytes) exceeds maximum allowed (%d bytes)", len(filter), celext.MaxExpressionBytes)
	}
	filter = celext.DesugarHyphenatedSelectors(filter)
	if filter == "" {
		return true, nil
	}

	if msg == nil {
		return false, fmt.Errorf("cannot evaluate CEL filter on nil proto.Message")
	}

	if rootVarName == "" {
		rootVarName = "payload"
	}

	prg, err := e.compileOrGetCachedProtoProgram(filter, rootVarName, msg, "invalid CEL expression")
	if err != nil {
		return false, err
	}

	out, _, err := prg.Eval(map[string]any{
		rootVarName: msg,
	})
	if err != nil {
		return false, fmt.Errorf("protobuf evaluation error: %w", err)
	}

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

// EvaluateProto is a package-level helper evaluating a Protobuf message using DefaultProtoEvaluator.
func EvaluateProto(filter string, rootVarName string, msg proto.Message) (bool, error) {
	return DefaultProtoEvaluator.Evaluate(filter, rootVarName, msg)
}

// Query executes an arbitrary CEL expression (projections, comprehensions, calculations)
// against a Protobuf message and returns the unwrapped native Go result (e.g. primitives, []any, map[string]any).
func (e *ProtoEvaluator) Query(expression string, rootVarName string, msg proto.Message) (any, error) {
	expression = strings.TrimSpace(expression)
	if len(expression) > celext.MaxExpressionBytes {
		return nil, fmt.Errorf("CEL expression length (%d bytes) exceeds maximum allowed (%d bytes)", len(expression), celext.MaxExpressionBytes)
	}
	expression = celext.DesugarHyphenatedSelectors(expression)
	if expression == "" {
		return nil, fmt.Errorf("empty CEL query expression")
	}

	if msg == nil {
		return nil, fmt.Errorf("cannot query nil proto.Message")
	}

	if rootVarName == "" {
		rootVarName = "payload"
	}

	prg, err := e.compileOrGetCachedProtoProgram(expression, rootVarName, msg, "invalid CEL query expression")
	if err != nil {
		return nil, err
	}

	out, _, err := prg.Eval(map[string]any{
		rootVarName: msg,
	})
	if err != nil {
		return nil, fmt.Errorf("protobuf evaluation error: %w", err)
	}

	return celunwrap.Unwrap(out), nil
}

// QueryProto is a package-level helper executing a CEL query against a Protobuf message using DefaultProtoEvaluator.
func QueryProto(expression string, rootVarName string, msg proto.Message) (any, error) {
	return DefaultProtoEvaluator.Query(expression, rootVarName, msg)
}

// FilterProto prunes repeated fields inside a Protobuf message (preserving parent message fields,
// metadata, and unpruned list items) using a CEL boolean predicate on each item.
// It returns a deep clone of the message with the pruned repeated field.
func (e *ProtoEvaluator) FilterProto(msg proto.Message, fieldPath string, itemVarName string, celPredicate string) (proto.Message, error) {
	if msg == nil {
		return nil, fmt.Errorf("cannot filter nil proto.Message")
	}

	celPredicate = strings.TrimSpace(celPredicate)
	if len(celPredicate) > celext.MaxExpressionBytes {
		return nil, fmt.Errorf("CEL predicate length (%d bytes) exceeds maximum allowed (%d bytes)", len(celPredicate), celext.MaxExpressionBytes)
	}
	celPredicate = celext.DesugarHyphenatedSelectors(celPredicate)
	fieldPath = strings.TrimSpace(fieldPath)

	cloned := proto.Clone(msg)
	if celPredicate == "" || fieldPath == "" {
		return cloned, nil
	}

	if itemVarName == "" {
		itemVarName = "item"
	}

	list, fd, err := resolveRepeatedField(cloned.ProtoReflect(), fieldPath)
	if err != nil {
		return nil, err
	}

	if list.Len() == 0 {
		return cloned, nil
	}

	elemTypeKey := "SCALAR"
	if fd.Message() != nil {
		elemTypeKey = string(fd.Message().FullName())
	}
	prgKey := "FILTER|" + elemTypeKey + "|" + itemVarName + "::" + celPredicate

	prg, ok := e.prgCache.Get(prgKey)
	if !ok || prg == nil {
		var itemOpts []cel.EnvOption
		if fd.Message() != nil {
			firstElem := list.Get(0).Message().Interface()
			itemOpts = []cel.EnvOption{
				cel.Types(firstElem),
				cel.Variable(itemVarName, cel.ObjectType(elemTypeKey)),
			}
		} else {
			itemOpts = []cel.EnvOption{cel.Variable(itemVarName, cel.DynType)}
		}

		var env *cel.Env
		if e.baseEnv != nil {
			env, err = e.baseEnv.Extend(itemOpts...)
		} else {
			allOpts := append([]cel.EnvOption{}, e.baseEnvOptions...)
			allOpts = append(allOpts, itemOpts...)
			env, err = cel.NewEnv(allOpts...)
		}
		if err != nil {
			return nil, fmt.Errorf("failed to create CEL environment for Proto filter: %w", err)
		}

		ast, issues := env.Compile(celPredicate)
		if issues != nil && issues.Err() != nil {
			return nil, fmt.Errorf("invalid CEL predicate %q: %w", celPredicate, issues.Err())
		}

		prg, err = env.Program(ast)
		if err != nil {
			return nil, fmt.Errorf("failed to instantiate CEL program: %w", err)
		}
		e.prgCache.Put(prgKey, prg)
	}

	reusableVars := make(map[string]any, 1)
	writeIdx := 0
	for readIdx := 0; readIdx < list.Len(); readIdx++ {
		val := list.Get(readIdx)
		if fd.Message() != nil {
			reusableVars[itemVarName] = val.Message().Interface()
		} else {
			reusableVars[itemVarName] = val.Interface()
		}

		out, _, err := prg.Eval(reusableVars)
		if err != nil {
			return nil, fmt.Errorf("predicate evaluation error on item: %w", err)
		}

		keep := false
		if b, ok := out.Value().(bool); ok {
			keep = b
		} else if refVal, ok := out.(ref.Val); ok {
			if b, ok := refVal.Value().(bool); ok {
				keep = b
			}
		}

		if keep {
			if writeIdx != readIdx {
				list.Set(writeIdx, val)
			}
			writeIdx++
		}
	}
	list.Truncate(writeIdx)

	return cloned, nil
}

// FilterProto is a package-level helper pruning Protobuf repeated collections using DefaultProtoEvaluator.
func FilterProto(msg proto.Message, fieldPath string, itemVarName string, celPredicate string) (proto.Message, error) {
	return DefaultProtoEvaluator.FilterProto(msg, fieldPath, itemVarName, celPredicate)
}

func resolveRepeatedField(rMsg protoreflect.Message, fieldPath string) (protoreflect.List, protoreflect.FieldDescriptor, error) {
	parts := strings.Split(fieldPath, ".")
	curr := rMsg

	for i := 0; i < len(parts)-1; i++ {
		fd := findFieldDescriptor(curr.Descriptor(), parts[i])
		if fd == nil {
			return nil, nil, fmt.Errorf("field %q not found in message %s", parts[i], curr.Descriptor().FullName())
		}
		if fd.Message() == nil {
			return nil, nil, fmt.Errorf("field %q is not a nested message", parts[i])
		}
		curr = curr.Mutable(fd).Message()
	}

	targetName := parts[len(parts)-1]
	fd := findFieldDescriptor(curr.Descriptor(), targetName)
	if fd == nil {
		return nil, nil, fmt.Errorf("repeated field %q not found in message %s", targetName, curr.Descriptor().FullName())
	}
	if !fd.IsList() {
		return nil, nil, fmt.Errorf("field %q is not a repeated list in message %s", targetName, curr.Descriptor().FullName())
	}

	return curr.Mutable(fd).List(), fd, nil
}

func findFieldDescriptor(md protoreflect.MessageDescriptor, name string) protoreflect.FieldDescriptor {
	fields := md.Fields()
	if fd := fields.ByName(protoreflect.Name(name)); fd != nil {
		return fd
	}
	if fd := fields.ByJSONName(name); fd != nil {
		return fd
	}
	nameLower := strings.ToLower(name)
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		if strings.ToLower(string(fd.Name())) == nameLower || strings.ToLower(fd.JSONName()) == nameLower {
			return fd
		}
	}
	return nil
}
