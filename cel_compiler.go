package celqueryengine

import (
	"fmt"
	"strings"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/types/ref"
	"github.com/e-component/cel-queryengine/celext"
	"github.com/e-component/cel-queryengine/celunwrap"
	gormeval "github.com/e-component/cel-queryengine/evaluators/gorm"
	jsoneval "github.com/e-component/cel-queryengine/evaluators/json"
	objecteval "github.com/e-component/cel-queryengine/evaluators/object"
	protoeval "github.com/e-component/cel-queryengine/evaluators/proto"
	xmleval "github.com/e-component/cel-queryengine/evaluators/xml"
	"google.golang.org/protobuf/proto"
	"gorm.io/gorm"
)

// ToSnakeCase converts camelCase or PascalCase identifier to snake_case.
func ToSnakeCase(str string) string {
	return gormeval.ToSnakeCase(str)
}

// SQLDialect re-exports SQL identifier quoting dialects (`mysql`, `postgres`, `sqlite`, `sqlserver`).
type SQLDialect = gormeval.SQLDialect

const (
	DialectMySQL     SQLDialect = gormeval.DialectMySQL
	DialectPostgres  SQLDialect = gormeval.DialectPostgres
	DialectSQLite    SQLDialect = gormeval.DialectSQLite
	DialectSQLServer SQLDialect = gormeval.DialectSQLServer
)

// CelCompiler is a unified, agnostic CEL compiler providing AST translation for GORM as well as in-memory evaluation for Object, JSON, XML, and Protobuf.
type CelCompiler struct {
	env             *cel.Env
	inMemPrgCache   *celext.ShardedLRUCache[string, cel.Program]
	gormEvaluator   *gormeval.GormEvaluator
	jsonEvaluator   *jsoneval.JsonEvaluator
	xmlEvaluator    *xmleval.XmlEvaluator
	protoEvaluator  *protoeval.ProtoEvaluator
	objectEvaluator *objecteval.ObjectEvaluator
}

// NewCelCompiler creates a new CEL compiler instance with optional custom declarations or environment options.
// Custom declarations (such as variables, functions, or types) are propagated across GORM, In-Memory, Object, JSON, XML, and Protobuf evaluators.
func NewCelCompiler(declarations ...cel.EnvOption) (*CelCompiler, error) {
	opts := append([]cel.EnvOption{}, celext.GetCustomCELOptions()...)
	opts = append(opts, declarations...)
	env, err := cel.NewEnv(opts...)
	if err != nil {
		return nil, fmt.Errorf("failed to create CEL environment: %w", err)
	}

	gormEval, err := gormeval.NewGormEvaluator(declarations...)
	if err != nil {
		return nil, fmt.Errorf("failed to create GORM evaluator: %w", err)
	}

	if len(declarations) == 0 {
		return &CelCompiler{
			env:             env,
			inMemPrgCache:   celext.NewStringLRUCache[cel.Program](celext.DefaultMaxASTCacheEntries),
			gormEvaluator:   gormEval,
			jsonEvaluator:   jsoneval.DefaultJsonEvaluator,
			xmlEvaluator:    xmleval.DefaultXmlEvaluator,
			protoEvaluator:  protoeval.DefaultProtoEvaluator,
			objectEvaluator: objecteval.DefaultObjectEvaluator,
		}, nil
	}

	return &CelCompiler{
		env:             env,
		inMemPrgCache:   celext.NewStringLRUCache[cel.Program](celext.DefaultMaxASTCacheEntries),
		gormEvaluator:   gormEval,
		jsonEvaluator:   jsoneval.NewJsonEvaluator(declarations...),
		xmlEvaluator:    xmleval.NewXmlEvaluator(declarations...),
		protoEvaluator:  protoeval.NewProtoEvaluator(declarations...),
		objectEvaluator: objecteval.NewObjectEvaluator(declarations...),
	}, nil
}

// WithDialect returns a shallow clone of CelCompiler whose GORM/SQL translator quotes identifiers for the target SQLDialect.
func (c *CelCompiler) WithDialect(dialect SQLDialect) *CelCompiler {
	base := c
	if base == nil {
		base = DefaultCompiler
	}
	clone := *base
	clone.gormEvaluator = base.gormEvaluator.WithDialect(dialect)
	return &clone
}

// DefaultCompiler is a pre-initialized agnostic CEL compiler with standard environment.
var DefaultCompiler, _ = NewCelCompiler()

// ApplyFilter parses a Google CEL filter expression (AIP-160) using this compiler's environment and applies it to a GORM query.
func (c *CelCompiler) ApplyFilter(db *gorm.DB, filter string, fieldMap map[string]string) (*gorm.DB, error) {
	if c == nil || c.gormEvaluator == nil {
		return DefaultCompiler.gormEvaluator.ApplyFilter(db, filter, fieldMap)
	}
	return c.gormEvaluator.ApplyFilter(db, filter, fieldMap)
}

// CompileAndTranslate parses a CEL filter expression and returns the SQL WHERE clause string and parameter values.
func (c *CelCompiler) CompileAndTranslate(filter string, fieldMap map[string]string) (string, []any, error) {
	if c == nil || c.gormEvaluator == nil {
		return DefaultCompiler.gormEvaluator.CompileAndTranslate(filter, fieldMap)
	}
	return c.gormEvaluator.CompileAndTranslate(filter, fieldMap)
}

// ApplyCelFilter parses a Google CEL filter expression (with optional extra declarations) and applies it to a GORM query.
func ApplyCelFilter(db *gorm.DB, filter string, fieldMap map[string]string, opts ...cel.EnvOption) (*gorm.DB, error) {
	if len(opts) > 0 {
		custom, err := NewCelCompiler(opts...)
		if err != nil {
			return db, err
		}
		return custom.ApplyFilter(db, filter, fieldMap)
	}
	return DefaultCompiler.ApplyFilter(db, filter, fieldMap)
}

// EvaluateInMemory evaluates a CEL program against an in-memory activation context using a sharded LRU program cache.
func (c *CelCompiler) EvaluateInMemory(filter string, variables map[string]any) (bool, error) {
	compiler := c
	if compiler == nil || compiler.env == nil {
		compiler = DefaultCompiler
	}

	filter = strings.TrimSpace(filter)
	if len(filter) > celext.MaxExpressionBytes {
		return false, fmt.Errorf("CEL expression length (%d bytes) exceeds maximum allowed (%d bytes)", len(filter), celext.MaxExpressionBytes)
	}
	if filter == "" {
		return true, nil
	}

	var prg cel.Program
	if compiler.inMemPrgCache != nil {
		if cached, ok := compiler.inMemPrgCache.Get(filter); ok && cached != nil {
			prg = cached
		}
	}
	if prg == nil {
		ast, issues := compiler.env.Compile(filter)
		if issues != nil && issues.Err() != nil {
			return false, issues.Err()
		}
		var err error
		prg, err = compiler.env.Program(ast)
		if err != nil {
			return false, err
		}
		if compiler.inMemPrgCache != nil {
			compiler.inMemPrgCache.Put(filter, prg)
		}
	}

	var evalInput any = variables
	if variables == nil {
		evalInput = cel.NoVars()
	}

	out, _, err := prg.Eval(evalInput)
	if err != nil {
		return false, err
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

// EvaluateJSON evaluates a CEL expression against JSON payloads ([]byte, string, map, or struct).
func (c *CelCompiler) EvaluateJSON(filter string, rootVarName string, input any) (bool, error) {
	if c != nil && c.jsonEvaluator != nil {
		return c.jsonEvaluator.Evaluate(filter, rootVarName, input)
	}
	return jsoneval.EvaluateJSON(filter, rootVarName, input)
}

// EvaluateXML evaluates a CEL expression against XML payloads ([]byte, string, io.Reader, or map).
func (c *CelCompiler) EvaluateXML(filter string, rootVarName string, input any) (bool, error) {
	if c != nil && c.xmlEvaluator != nil {
		return c.xmlEvaluator.Evaluate(filter, rootVarName, input)
	}
	return xmleval.EvaluateXML(filter, rootVarName, input)
}

// EvaluateProto evaluates a CEL expression against a Protobuf message with native reflection.
func (c *CelCompiler) EvaluateProto(filter string, rootVarName string, msg proto.Message) (bool, error) {
	if c != nil && c.protoEvaluator != nil {
		return c.protoEvaluator.Evaluate(filter, rootVarName, msg)
	}
	return protoeval.EvaluateProto(filter, rootVarName, msg)
}

type QueryMode = jsoneval.QueryMode

const (
	QueryModeMatch    QueryMode = jsoneval.QueryModeMatch
	QueryModeNonMatch QueryMode = jsoneval.QueryModeNonMatch
)

// QueryJSON executes a CEL expression against JSON and returns native Go data.
func (c *CelCompiler) QueryJSON(expression string, rootVarName string, input any) (any, error) {
	if c != nil && c.jsonEvaluator != nil {
		return c.jsonEvaluator.Query(expression, rootVarName, input)
	}
	return jsoneval.QueryJSON(expression, rootVarName, input)
}

// FilterJSON prunes a repeated collection inside a JSON document using a CEL predicate.
func (c *CelCompiler) FilterJSON(jsonInput any, collectionPath string, itemVarName string, celPredicate string) ([]byte, error) {
	if c != nil && c.jsonEvaluator != nil {
		return c.jsonEvaluator.FilterJSON(jsonInput, collectionPath, itemVarName, celPredicate)
	}
	return jsoneval.FilterJSON(jsonInput, collectionPath, itemVarName, celPredicate)
}

// FilterGraphJSON prunes a repeated collection inside a JSON document according to QueryMode (MATCH or NON_MATCH complement).
func (c *CelCompiler) FilterGraphJSON(jsonInput any, collectionPath string, itemVarName string, celPredicate string, mode QueryMode) ([]byte, error) {
	if c != nil && c.jsonEvaluator != nil {
		return c.jsonEvaluator.FilterGraphJSON(jsonInput, collectionPath, itemVarName, celPredicate, mode)
	}
	return jsoneval.FilterGraphJSON(jsonInput, collectionPath, itemVarName, celPredicate, mode)
}

// QueryXML executes a CEL expression against XML and returns native Go data.
func (c *CelCompiler) QueryXML(expression string, rootVarName string, input any) (any, error) {
	if c != nil && c.xmlEvaluator != nil {
		return c.xmlEvaluator.Query(expression, rootVarName, input)
	}
	return xmleval.QueryXML(expression, rootVarName, input)
}

// FilterXML prunes a repeated collection inside an XML document using a CEL predicate.
func (c *CelCompiler) FilterXML(xmlInput any, collectionPath string, itemVarName string, celPredicate string) ([]byte, error) {
	if c != nil && c.xmlEvaluator != nil {
		return c.xmlEvaluator.FilterXML(xmlInput, collectionPath, itemVarName, celPredicate)
	}
	return xmleval.FilterXML(xmlInput, collectionPath, itemVarName, celPredicate)
}

// QueryProto executes a CEL expression against a Protobuf message and returns native Go data.
func (c *CelCompiler) QueryProto(expression string, rootVarName string, msg proto.Message) (any, error) {
	if c != nil && c.protoEvaluator != nil {
		return c.protoEvaluator.Query(expression, rootVarName, msg)
	}
	return protoeval.QueryProto(expression, rootVarName, msg)
}

// FilterProto prunes repeated fields inside a Protobuf message using a CEL predicate.
func (c *CelCompiler) FilterProto(msg proto.Message, fieldPath string, itemVarName string, celPredicate string) (proto.Message, error) {
	if c != nil && c.protoEvaluator != nil {
		return c.protoEvaluator.FilterProto(msg, fieldPath, itemVarName, celPredicate)
	}
	return protoeval.FilterProto(msg, fieldPath, itemVarName, celPredicate)
}

// EvaluateJSON evaluates a CEL expression against JSON payloads using the DefaultJsonEvaluator.
func EvaluateJSON(filter string, rootVarName string, input any) (bool, error) {
	return jsoneval.EvaluateJSON(filter, rootVarName, input)
}

// EvaluateXML evaluates a CEL expression against XML payloads using the DefaultXmlEvaluator.
func EvaluateXML(filter string, rootVarName string, input any) (bool, error) {
	return xmleval.EvaluateXML(filter, rootVarName, input)
}

// EvaluateProto evaluates a CEL expression against a Protobuf message using the DefaultProtoEvaluator.
func EvaluateProto(filter string, rootVarName string, msg proto.Message) (bool, error) {
	return protoeval.EvaluateProto(filter, rootVarName, msg)
}

// QueryJSON executes a CEL expression against JSON payloads using DefaultJsonEvaluator.
func QueryJSON(expression string, rootVarName string, input any) (any, error) {
	return jsoneval.QueryJSON(expression, rootVarName, input)
}

// FilterJSON prunes a repeated collection inside a JSON document using DefaultJsonEvaluator.
func FilterJSON(jsonInput any, collectionPath string, itemVarName string, celPredicate string) ([]byte, error) {
	return jsoneval.FilterJSON(jsonInput, collectionPath, itemVarName, celPredicate)
}

// FilterGraphJSON prunes a repeated collection inside a JSON document according to QueryMode (MATCH or NON_MATCH complement).
func FilterGraphJSON(jsonInput any, collectionPath string, itemVarName string, celPredicate string, mode QueryMode) ([]byte, error) {
	return jsoneval.FilterGraphJSON(jsonInput, collectionPath, itemVarName, celPredicate, mode)
}

// QueryXML executes a CEL expression against XML payloads using DefaultXmlEvaluator.
func QueryXML(expression string, rootVarName string, input any) (any, error) {
	return xmleval.QueryXML(expression, rootVarName, input)
}

// FilterXML prunes a repeated collection inside an XML document using DefaultXmlEvaluator.
func FilterXML(xmlInput any, collectionPath string, itemVarName string, celPredicate string) ([]byte, error) {
	return xmleval.FilterXML(xmlInput, collectionPath, itemVarName, celPredicate)
}

// QueryProto executes a CEL expression against a Protobuf message using DefaultProtoEvaluator.
func QueryProto(expression string, rootVarName string, msg proto.Message) (any, error) {
	return protoeval.QueryProto(expression, rootVarName, msg)
}

// FilterProto prunes repeated fields inside a Protobuf message using DefaultProtoEvaluator.
func FilterProto(msg proto.Message, fieldPath string, itemVarName string, celPredicate string) (proto.Message, error) {
	return protoeval.FilterProto(msg, fieldPath, itemVarName, celPredicate)
}

// EvaluateObject evaluates a CEL boolean filter against a native Go struct or object graph without JSON serialization.
func (c *CelCompiler) EvaluateObject(filter string, rootVarName string, input any) (bool, error) {
	if c != nil && c.objectEvaluator != nil {
		return c.objectEvaluator.Evaluate(filter, rootVarName, input)
	}
	return objecteval.EvaluateObject(filter, rootVarName, input)
}

// QueryObject executes a CEL query expression against a native Go struct or object graph without JSON serialization.
func (c *CelCompiler) QueryObject(expression string, rootVarName string, input any) (any, error) {
	if c != nil && c.objectEvaluator != nil {
		return c.objectEvaluator.Query(expression, rootVarName, input)
	}
	return objecteval.QueryObject(expression, rootVarName, input)
}

// EvaluateObject evaluates a CEL boolean filter against a native Go struct or object graph using DefaultObjectEvaluator.
func EvaluateObject(filter string, rootVarName string, input any) (bool, error) {
	return objecteval.EvaluateObject(filter, rootVarName, input)
}

// QueryObject executes a CEL query expression against a native Go struct or object graph using DefaultObjectEvaluator.
func QueryObject(expression string, rootVarName string, input any) (any, error) {
	return objecteval.QueryObject(expression, rootVarName, input)
}

// FilterSlice filters a strongly-typed Go slice `[]T` using a Google CEL predicate without JSON serialization.
func FilterSlice[T any](items []T, itemVarName string, celPredicate string) ([]T, error) {
	return objecteval.FilterSlice(items, itemVarName, celPredicate)
}

// FilterSliceWithMode filters a strongly-typed Go slice `[]T` according to QueryMode ("MATCH" or "NON_MATCH").
func FilterSliceWithMode[T any](items []T, itemVarName string, celPredicate string, mode QueryMode) ([]T, error) {
	return objecteval.FilterSliceWithMode(items, itemVarName, celPredicate, string(mode))
}

// StrictColdLoadOnly reports whether the `cel_strict_cold_load` compile-time build tag is enabled.
const StrictColdLoadOnly = objecteval.StrictColdLoadOnly

// GraphTypeToken is a compile-time proof token returned by RegisterGraphType[T]()
// proving that the root type T and its reachable DAG were cold-registered at startup.
type GraphTypeToken[T any] = objecteval.GraphTypeToken[T]

// RegisterGraphType performs a Cold-Load recursive traversal of `T` and all reachable struct types in its DAG
// at startup, caching all field access paths and returning a compile-time GraphTypeToken[T].
func RegisterGraphType[T any]() GraphTypeToken[T] {
	return objecteval.RegisterGraphType[T]()
}

// RegisterGraphTypes performs a Cold-Load recursive DAG registration for one or more sample struct instances or pointers.
func RegisterGraphTypes(samples ...any) {
	objecteval.RegisterGraphTypes(samples...)
}

// EvaluateTypedObject evaluates a CEL boolean filter against a strongly-typed Go struct `T` using its Cold-Load GraphTypeToken[T].
func EvaluateTypedObject[T any](token GraphTypeToken[T], filter string, rootVarName string, input T) (bool, error) {
	return objecteval.EvaluateTypedObject(token, filter, rootVarName, input)
}

// FilterGraphObject prunes a nested slice deep inside a native Go struct/pointer graph along `collectionPath`
// using Copy-on-Write spine cloning and returns a new `T` without mutating `root`.
func FilterGraphObject[T any](root T, collectionPath string, itemVarName string, celPredicate string, mode ...QueryMode) (T, error) {
	m := string(QueryModeMatch)
	if len(mode) > 0 && mode[0] != "" {
		m = string(mode[0])
	}
	return objecteval.FilterGraphObject(root, collectionPath, itemVarName, celPredicate, m)
}

// ApplyObjectFieldMask applies an AIP-157 FieldMask (`maskPaths`) to a native Go struct/pointer graph
// using Copy-on-Write semantics, returning a new `T` with only masked fields retained and leaving `source` untouched.
func ApplyObjectFieldMask[T any](source T, maskPaths []string) (T, error) {
	return objecteval.ApplyObjectFieldMask(source, maskPaths)
}

// GetCustomCELOptions returns standard CEL environment options including
// strings, math, encoders, now, datetime.now, uuid, randomInt, randomLetters, format, addDays, addHours, addMinutes.
func GetCustomCELOptions() []cel.EnvOption {
	return celext.GetCustomCELOptions()
}

// UnwrapValue converts a CEL ref.Val into native Go types (primitives, []any, map[string]any).
func UnwrapValue(val ref.Val) any {
	return celunwrap.Unwrap(val)
}
