package selectors

import (
	"fmt"
	"strings"
)

// Dialect selects which query language parser compiles a selector expression into Google CEL.
type Dialect string

const (
	DialectAuto     Dialect = "AUTO"
	DialectXPath    Dialect = "XPATH"
	DialectJSONPath Dialect = "JSONPATH"
)

// Options configures selector compilation into Google CEL.
type Options struct {
	Dialect         Dialect         `json:"dialect,omitempty"`         // AUTO | XPATH | JSONPATH
	RootAlias       string          `json:"rootAlias,omitempty"`       // Default "response"
	TargetVar       string          `json:"targetVar,omitempty"`       // Optional target variable hint
	RepeatedPaths   map[string]bool `json:"repeatedPaths,omitempty"`   // Optional XSD/schema repeated element hints
	XSDIndex        *XSDPathIndex   `json:"-"`                         // Optional pre-built WSDL/XSD path resolver
	ContractContent string          `json:"contractContent,omitempty"` // Optional raw WSDL/XSD or bundle JSON for XPath // expansion
	SourceOperation string          `json:"sourceOperation,omitempty"` // Optional WSDL operation name anchoring leading // paths
}

// CompileResult holds the lowered Google CEL expression, detected dialect, and non-fatal warnings.
type CompileResult struct {
	Expression      string   `json:"expression"`
	DetectedDialect Dialect  `json:"detectedDialect"`
	Warnings        []string `json:"warnings,omitempty"`
}

var celReservedKeywords = map[string]bool{
	"true":      true,
	"false":     true,
	"null":      true,
	"in":        true,
	"as":        true,
	"break":     true,
	"const":     true,
	"continue":  true,
	"else":      true,
	"for":       true,
	"function":  true,
	"if":        true,
	"import":    true,
	"let":       true,
	"loop":      true,
	"package":   true,
	"namespace": true,
	"return":    true,
	"var":       true,
	"void":      true,
	"while":     true,
}

func isCELIdent(s string) bool {
	if s == "" || celReservedKeywords[s] {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if i == 0 {
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_') {
				return false
			}
		} else {
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
				return false
			}
		}
	}
	return true
}

func formatMemberAccess(base, key string) string {
	if isCELIdent(key) {
		if base == "" {
			return key
		}
		return base + "." + key
	}
	quoted := formatCELStringLiteral(key)
	if base == "" {
		return quoted
	}
	return base + "[" + quoted + "]"
}

func formatCELStringLiteral(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch ch {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			b.WriteByte(ch)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// DetectDialect classifies a raw selector expression as XPATH or JSONPATH.
func DetectDialect(raw string) Dialect {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return DialectXPath
	}

	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "declare namespace ") || strings.HasPrefix(lower, "declare\tnamespace") {
		return DialectXPath
	}
	if trimmed == "$" || strings.HasPrefix(trimmed, "$.") || strings.HasPrefix(trimmed, "$[") || strings.HasPrefix(trimmed, "$..") {
		return DialectJSONPath
	}
	if strings.HasPrefix(trimmed, "@.") || strings.HasPrefix(trimmed, "@[") || strings.Contains(trimmed, "[?(") || strings.Contains(trimmed, "[?@") {
		return DialectJSONPath
	}
	if strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "./") ||
		strings.HasPrefix(trimmed, "(//") || strings.HasPrefix(trimmed, "(/") || strings.HasPrefix(trimmed, "@") {
		return DialectXPath
	}
	for _, fn := range []string{
		"concat(", "count(", "string-length(", "contains(", "starts-with(", "ends-with(",
		"normalize-space(", "upper-case(", "lower-case(", "matches(", "not(", "boolean(",
		"string(", "number(", "local-name(", "true(", "false(",
	} {
		if strings.HasPrefix(lower, fn) {
			return DialectXPath
		}
	}
	if strings.Contains(trimmed, "/@") || strings.Contains(trimmed, "::") || strings.Contains(trimmed, "//") {
		return DialectXPath
	}
	if strings.Contains(trimmed, "$") {
		return DialectJSONPath
	}
	if strings.Contains(trimmed, "/") || strings.Contains(trimmed, ":") {
		return DialectXPath
	}
	return DialectJSONPath
}

// CompileSelectorToCEL compiles an XPath 1.0/2.0 or JSONPath (RFC 9535 / Jayway) selector into idiomatic Google CEL.
func CompileSelectorToCEL(selector string, opts Options) (*CompileResult, error) {
	trimmed := strings.TrimSpace(selector)
	if trimmed == "" {
		return nil, fmt.Errorf("selector cannot be empty")
	}

	dialect := opts.Dialect
	if dialect == "" || strings.EqualFold(string(dialect), string(DialectAuto)) {
		dialect = DetectDialect(trimmed)
	} else {
		dialect = Dialect(strings.ToUpper(string(dialect)))
	}

	if opts.RootAlias == "" {
		opts.RootAlias = "response"
	}
	if opts.XSDIndex == nil && strings.TrimSpace(opts.ContractContent) != "" {
		opts.XSDIndex = BuildXSDPathIndex(opts.ContractContent)
	}

	switch dialect {
	case DialectJSONPath:
		res, err := compileJSONPath(trimmed, opts)
		if err != nil {
			return nil, err
		}
		res.DetectedDialect = DialectJSONPath
		return res, nil
	case DialectXPath:
		res, err := compileXPath(trimmed, opts)
		if err != nil {
			return nil, err
		}
		res.DetectedDialect = DialectXPath
		return res, nil
	default:
		return nil, fmt.Errorf("unsupported selector dialect %q (expected AUTO, XPATH, or JSONPATH)", opts.Dialect)
	}
}

// ConvertXPathToCELCompat preserves backward-compatible SoapUI/XPath translation semantics while
// utilizing the unified AST compiler underneath.
func ConvertXPathToCELCompat(xpath string, args ...string) string {
	trimmed := strings.TrimSpace(xpath)
	alias := ""
	targetVar := ""
	if len(args) > 0 && args[0] != "" {
		alias = args[0]
	}
	if len(args) > 1 && args[1] != "" {
		targetVar = args[1]
	}
	if trimmed == "" {
		if alias != "" {
			return alias
		}
		return "response"
	}

	effectiveRoot := alias
	if effectiveRoot == "" {
		effectiveRoot = "response"
	}

	res, err := CompileSelectorToCEL(trimmed, Options{
		Dialect:   DialectXPath,
		RootAlias: effectiveRoot,
		TargetVar: targetVar,
	})
	if err == nil && res != nil && res.Expression != "" {
		// Preserve historical BinarySecurityToken shortcut without root prefix when caller passed empty alias.
		if alias == "" && res.Expression == "response.Envelope.Header.Security.BinarySecurityToken" {
			return "Envelope.Header.Security.BinarySecurityToken"
		}
		return res.Expression
	}

	if alias != "" {
		return alias
	}
	return "response"
}
