package selectors

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

func compileJSONPath(input string, opts Options) (*CompileResult, error) {
	p := &jsonPathParser{
		src:       strings.TrimSpace(input),
		rootAlias: opts.RootAlias,
		varDepth:  0,
	}
	if p.rootAlias == "" {
		p.rootAlias = "response"
	}
	expr, err := p.parseTop()
	if err != nil {
		return nil, err
	}
	if p.pos < len(p.src) {
		return nil, fmt.Errorf("unexpected trailing JSONPath token at position %d: %q", p.pos, p.src[p.pos:])
	}
	return &CompileResult{
		Expression: expr,
		Warnings:   p.warnings,
	}, nil
}

type jsonPathParser struct {
	src       string
	pos       int
	rootAlias string
	varDepth  int
	warnings  []string
}

func (p *jsonPathParser) addWarning(w string) {
	for _, existing := range p.warnings {
		if existing == w {
			return
		}
	}
	p.warnings = append(p.warnings, w)
}

func (p *jsonPathParser) allocLoopVar() string {
	if p.varDepth == 0 {
		p.varDepth++
		return "x"
	}
	v := fmt.Sprintf("x%d", p.varDepth)
	p.varDepth++
	return v
}

func (p *jsonPathParser) releaseLoopVar() {
	if p.varDepth > 0 {
		p.varDepth--
	}
}

func (p *jsonPathParser) skipWS() {
	for p.pos < len(p.src) && unicode.IsSpace(rune(p.src[p.pos])) {
		p.pos++
	}
}

func (p *jsonPathParser) peek() byte {
	if p.pos >= len(p.src) {
		return 0
	}
	return p.src[p.pos]
}

func (p *jsonPathParser) parseTop() (string, error) {
	p.skipWS()
	if p.pos >= len(p.src) {
		return "", fmt.Errorf("empty JSONPath expression")
	}
	return p.parsePathExpr("", false)
}

// pathSegment represents one post-root JSONPath step so filter + projection chains compose cleanly
// (e.g. $.items[?(@.active)].id -> response.items.filter(x, x.active).map(x, x.id)).
type jpSegKind int

const (
	jpMember jpSegKind = iota
	jpIndex
	jpNegIndex
	jpSlice
	jpWildcard
	jpFilter
	jpRecursiveMember
	jpLengthProp
)

type jpSegment struct {
	kind      jpSegKind
	name      string
	index     int
	sliceLow  *int
	sliceHigh *int
	filterSrc string
}

func (p *jsonPathParser) parsePathExpr(currentItemVar string, allowBareField bool) (string, error) {
	p.skipWS()
	var base string
	hasRoot := false

	switch p.peek() {
	case '$':
		p.pos++
		base = p.rootAlias
		hasRoot = true
	case '@':
		if currentItemVar == "" {
			return "", fmt.Errorf("current node '@' is only valid inside a filter predicate")
		}
		p.pos++
		base = currentItemVar
		hasRoot = true
	default:
		if !allowBareField {
			return "", fmt.Errorf("JSONPath must start with '$' (got %q)", p.src[p.pos:])
		}
	}

	var segs []jpSegment
	if !hasRoot {
		name := p.readIdent()
		if name == "" {
			return "", fmt.Errorf("expected identifier at position %d", p.pos)
		}
		base = p.rootAlias
		segs = append(segs, jpSegment{kind: jpMember, name: name})
	}

	for p.pos < len(p.src) {
		if strings.HasPrefix(p.src[p.pos:], "..") {
			p.pos += 2
			p.addWarning("Recursive descent '..' lowered to direct field access; verify intermediate container path if nested.")
			if p.peek() == '[' {
				seg, err := p.parseBracketSegment()
				if err != nil {
					return "", err
				}
				segs = append(segs, seg)
				continue
			}
			if p.peek() == '*' {
				p.pos++
				segs = append(segs, jpSegment{kind: jpWildcard})
				continue
			}
			name := p.readMemberName()
			if name == "" {
				return "", fmt.Errorf("expected property name after '..' at position %d", p.pos)
			}
			segs = append(segs, jpSegment{kind: jpRecursiveMember, name: name})
			continue
		}

		if p.peek() == '.' {
			p.pos++
			if p.peek() == '*' {
				p.pos++
				segs = append(segs, jpSegment{kind: jpWildcard})
				continue
			}
			name := p.readMemberName()
			if name == "" {
				return "", fmt.Errorf("expected property name after '.' at position %d", p.pos)
			}
			if name == "length" && (p.pos >= len(p.src) || !isMemberChar(p.src[p.pos])) {
				// Treat `.length` at end or before delimiter when used in JSONPath filter as size(...) unless object has length key;
				// in Jayway JSONPath, `.length()` or `.length` computes array/string size.
				if strings.HasPrefix(p.src[p.pos:], "()") {
					p.pos += 2
					segs = append(segs, jpSegment{kind: jpLengthProp})
					continue
				}
			}
			segs = append(segs, jpSegment{kind: jpMember, name: name})
			continue
		}

		if p.peek() == '[' {
			seg, err := p.parseBracketSegment()
			if err != nil {
				return "", err
			}
			segs = append(segs, seg)
			continue
		}

		break
	}

	return p.emitPathSegments(base, segs)
}

func (p *jsonPathParser) parseBracketSegment() (jpSegment, error) {
	if p.peek() != '[' {
		return jpSegment{}, fmt.Errorf("expected '[' at position %d", p.pos)
	}
	p.pos++ // '['
	p.skipWS()
	if p.pos >= len(p.src) {
		return jpSegment{}, fmt.Errorf("unclosed '[' in JSONPath")
	}

	ch := p.peek()
	if ch == '*' {
		p.pos++
		p.skipWS()
		if p.peek() != ']' {
			return jpSegment{}, fmt.Errorf("expected ']' after wildcard '*' at position %d", p.pos)
		}
		p.pos++
		return jpSegment{kind: jpWildcard}, nil
	}

	if ch == '?' {
		p.pos++
		p.skipWS()
		filterBody, err := p.readBalancedUntil(']')
		if err != nil {
			return jpSegment{}, fmt.Errorf("invalid filter predicate: %w", err)
		}
		p.pos++ // consume ']'
		if strings.TrimSpace(filterBody) == "" {
			return jpSegment{}, fmt.Errorf("empty JSONPath filter predicate '[?()]'")
		}
		return jpSegment{kind: jpFilter, filterSrc: filterBody}, nil
	}

	if ch == '\'' || ch == '"' {
		str, err := p.readQuotedString()
		if err != nil {
			return jpSegment{}, err
		}
		p.skipWS()
		if p.peek() != ']' {
			return jpSegment{}, fmt.Errorf("expected ']' after string key %q at position %d", str, p.pos)
		}
		p.pos++
		return jpSegment{kind: jpMember, name: str}, nil
	}

	// Numeric index or slice `[start:end]` or negative index `[-1]`
	inner, err := p.readBalancedUntil(']')
	if err != nil {
		return jpSegment{}, err
	}
	p.pos++ // consume ']'
	innerTrim := strings.TrimSpace(inner)
	if innerTrim == "" {
		return jpSegment{}, fmt.Errorf("empty '[]' bracket selector in JSONPath")
	}

	if strings.Contains(innerTrim, ":") {
		parts := strings.Split(innerTrim, ":")
		if len(parts) > 3 {
			return jpSegment{}, fmt.Errorf("invalid JSONPath slice %q", innerTrim)
		}
		var lowPtr, highPtr *int
		if s := strings.TrimSpace(parts[0]); s != "" {
			v, cErr := strconv.Atoi(s)
			if cErr != nil {
				return jpSegment{}, fmt.Errorf("invalid slice start %q", s)
			}
			lowPtr = &v
		}
		if len(parts) > 1 {
			if e := strings.TrimSpace(parts[1]); e != "" {
				v, cErr := strconv.Atoi(e)
				if cErr != nil {
					return jpSegment{}, fmt.Errorf("invalid slice end %q", e)
				}
				highPtr = &v
			}
		}
		if len(parts) == 3 {
			if st := strings.TrimSpace(parts[2]); st != "" && st != "1" {
				p.addWarning(fmt.Sprintf("Slice step %s in [%s] cannot be represented directly in CEL; step ignored.", st, innerTrim))
			}
		}
		return jpSegment{kind: jpSlice, sliceLow: lowPtr, sliceHigh: highPtr}, nil
	}

	idx, cErr := strconv.Atoi(innerTrim)
	if cErr != nil {
		return jpSegment{}, fmt.Errorf("unsupported bracket selector [%s] in JSONPath", innerTrim)
	}
	if idx < 0 {
		return jpSegment{kind: jpNegIndex, index: -idx}, nil
	}
	return jpSegment{kind: jpIndex, index: idx}, nil
}

func (p *jsonPathParser) emitPathSegments(base string, segs []jpSegment) (string, error) {
	expr := base
	i := 0
	for i < len(segs) {
		seg := segs[i]
		switch seg.kind {
		case jpMember, jpRecursiveMember:
			expr = formatMemberAccess(expr, seg.name)
			i++

		case jpLengthProp:
			expr = fmt.Sprintf("size(%s)", expr)
			i++

		case jpIndex:
			expr = fmt.Sprintf("%s[%d]", expr, seg.index)
			i++

		case jpNegIndex:
			expr = fmt.Sprintf("%s[size(%s) - %d]", expr, expr, seg.index)
			i++

		case jpSlice:
			if seg.sliceLow != nil && seg.sliceHigh != nil && *seg.sliceLow >= 0 && *seg.sliceHigh == *seg.sliceLow+1 {
				expr = fmt.Sprintf("[%s[%d]]", expr, *seg.sliceLow)
			} else {
				p.addWarning("Array slice [start:end] lowered with bounds warning; consider size() or index slicing in CEL.")
				if seg.sliceLow != nil && *seg.sliceLow >= 0 {
					expr = fmt.Sprintf("%s[%d]", expr, *seg.sliceLow)
				}
			}
			i++

		case jpFilter:
			loopVar := p.allocLoopVar()
			condCEL, fErr := p.compileFilterExpr(seg.filterSrc, loopVar)
			p.releaseLoopVar()
			if fErr != nil {
				return "", fErr
			}
			expr = fmt.Sprintf("%s.filter(%s, %s)", expr, loopVar, condCEL)
			i++
			// Check if immediately followed by member/wildcard projections without an explicit index/filter separating them.
			if i < len(segs) && isMemberProjectionChain(segs[i:]) {
				projVar := p.allocLoopVar()
				tailSegs, consumed := collectProjectionTail(segs[i:])
				tailExpr, tErr := p.emitPathSegments(projVar, tailSegs)
				p.releaseLoopVar()
				if tErr != nil {
					return "", tErr
				}
				expr = fmt.Sprintf("%s.map(%s, %s)", expr, projVar, tailExpr)
				i += consumed
			}

		case jpWildcard:
			i++
			if i < len(segs) && isMemberProjectionChain(segs[i:]) {
				projVar := p.allocLoopVar()
				tailSegs, consumed := collectProjectionTail(segs[i:])
				tailExpr, tErr := p.emitPathSegments(projVar, tailSegs)
				p.releaseLoopVar()
				if tErr != nil {
					return "", tErr
				}
				expr = fmt.Sprintf("%s.map(%s, %s)", expr, projVar, tailExpr)
				i += consumed
			}
		}
	}
	return expr, nil
}

func isMemberProjectionChain(segs []jpSegment) bool {
	if len(segs) == 0 {
		return false
	}
	return segs[0].kind == jpMember || segs[0].kind == jpRecursiveMember
}

func collectProjectionTail(segs []jpSegment) ([]jpSegment, int) {
	// Include trailing member accesses, indices, wildcards, filters into the map body when preceded by [*] / [?(...)] + .field
	return segs, len(segs)
}

func (p *jsonPathParser) compileFilterExpr(raw string, itemVar string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) >= 2 && trimmed[0] == '(' && trimmed[len(trimmed)-1] == ')' {
		// Unwrap redundant outer parentheses only if they enclose the full expression.
		if isSingleWrappedParen(trimmed) {
			trimmed = strings.TrimSpace(trimmed[1 : len(trimmed)-1])
		}
	}
	if trimmed == "" {
		return "", fmt.Errorf("empty filter condition")
	}

	fp := &filterExprParser{
		src:       trimmed,
		rootAlias: p.rootAlias,
		itemVar:   itemVar,
		parent:    p,
	}
	out, err := fp.parseOr()
	if err != nil {
		return "", err
	}
	fp.skipWS()
	if fp.pos < len(fp.src) {
		return "", fmt.Errorf("unexpected token %q in filter expression", fp.src[fp.pos:])
	}
	return out, nil
}

func isSingleWrappedParen(s string) bool {
	if len(s) < 2 || s[0] != '(' || s[len(s)-1] != ')' {
		return false
	}
	depth := 0
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '\'' || c == '"' {
			quote = c
			continue
		}
		if c == '(' {
			depth++
		} else if c == ')' {
			depth--
			if depth == 0 && i < len(s)-1 {
				return false
			}
		}
	}
	return depth == 0
}

type filterExprParser struct {
	src       string
	pos       int
	rootAlias string
	itemVar   string
	parent    *jsonPathParser
}

func (f *filterExprParser) skipWS() {
	for f.pos < len(f.src) && unicode.IsSpace(rune(f.src[f.pos])) {
		f.pos++
	}
}

func (f *filterExprParser) matchWord(word string) bool {
	f.skipWS()
	if f.pos+len(word) > len(f.src) {
		return false
	}
	if !strings.EqualFold(f.src[f.pos:f.pos+len(word)], word) {
		return false
	}
	after := f.pos + len(word)
	if after < len(f.src) && (isIdentASCII(f.src[after])) {
		return false
	}
	f.pos = after
	return true
}

func (f *filterExprParser) matchOp(op string) bool {
	f.skipWS()
	if strings.HasPrefix(f.src[f.pos:], op) {
		f.pos += len(op)
		return true
	}
	return false
}

func (f *filterExprParser) parseOr() (string, error) {
	left, err := f.parseAnd()
	if err != nil {
		return "", err
	}
	for {
		if f.matchOp("||") || f.matchWord("or") {
			right, rErr := f.parseAnd()
			if rErr != nil {
				return "", rErr
			}
			left = left + " || " + right
			continue
		}
		break
	}
	return left, nil
}

func (f *filterExprParser) parseAnd() (string, error) {
	left, err := f.parseComparison()
	if err != nil {
		return "", err
	}
	for {
		if f.matchOp("&&") || f.matchWord("and") {
			right, rErr := f.parseComparison()
			if rErr != nil {
				return "", rErr
			}
			left = left + " && " + right
			continue
		}
		break
	}
	return left, nil
}

func (f *filterExprParser) parseComparison() (string, error) {
	left, err := f.parseAdditive()
	if err != nil {
		return "", err
	}
	f.skipWS()

	if f.matchOp("=~") {
		f.skipWS()
		if f.pos < len(f.src) && f.src[f.pos] == '/' {
			pat, rErr := f.readRegexLiteral()
			if rErr != nil {
				return "", rErr
			}
			return fmt.Sprintf("%s.matches(%s)", left, formatCELStringLiteral(pat)), nil
		}
		right, rErr := f.parseAdditive()
		if rErr != nil {
			return "", rErr
		}
		return fmt.Sprintf("%s.matches(%s)", left, right), nil
	}

	if f.matchWord("in") {
		right, rErr := f.parseAdditive()
		if rErr != nil {
			return "", rErr
		}
		return fmt.Sprintf("%s in %s", left, right), nil
	}

	for _, op := range []string{"==", "!=", "<=", ">=", "<", ">", "="} {
		if f.matchOp(op) {
			right, rErr := f.parseAdditive()
			if rErr != nil {
				return "", rErr
			}
			celOp := op
			if celOp == "=" {
				celOp = "=="
			}
			return fmt.Sprintf("%s %s %s", left, celOp, right), nil
		}
	}

	return left, nil
}

func (f *filterExprParser) parseAdditive() (string, error) {
	left, err := f.parseMultiplicative()
	if err != nil {
		return "", err
	}
	for {
		if f.matchOp("+") {
			right, rErr := f.parseMultiplicative()
			if rErr != nil {
				return "", rErr
			}
			left = left + " + " + right
			continue
		}
		if f.matchOp("-") {
			right, rErr := f.parseMultiplicative()
			if rErr != nil {
				return "", rErr
			}
			left = left + " - " + right
			continue
		}
		break
	}
	return left, nil
}

func (f *filterExprParser) parseMultiplicative() (string, error) {
	left, err := f.parseUnary()
	if err != nil {
		return "", err
	}
	for {
		if f.matchOp("*") {
			right, rErr := f.parseUnary()
			if rErr != nil {
				return "", rErr
			}
			left = left + " * " + right
			continue
		}
		if f.matchOp("/") {
			right, rErr := f.parseUnary()
			if rErr != nil {
				return "", rErr
			}
			left = left + " / " + right
			continue
		}
		if f.matchOp("%") {
			right, rErr := f.parseUnary()
			if rErr != nil {
				return "", rErr
			}
			left = left + " % " + right
			continue
		}
		break
	}
	return left, nil
}

func (f *filterExprParser) parseUnary() (string, error) {
	f.skipWS()
	if f.pos < len(f.src) && f.src[f.pos] == '!' && !strings.HasPrefix(f.src[f.pos:], "!=") {
		f.pos++
		inner, err := f.parseUnary()
		if err != nil {
			return "", err
		}
		return "!" + inner, nil
	}
	if f.matchWord("not") {
		f.skipWS()
		inner, err := f.parseUnary()
		if err != nil {
			return "", err
		}
		if strings.HasPrefix(inner, "(") && strings.HasSuffix(inner, ")") {
			return "!" + inner, nil
		}
		return "!(" + inner + ")", nil
	}
	return f.parsePrimary()
}

func (f *filterExprParser) parsePrimary() (string, error) {
	f.skipWS()
	if f.pos >= len(f.src) {
		return "", fmt.Errorf("unexpected end of filter expression")
	}

	ch := f.src[f.pos]
	if ch == '(' {
		f.pos++
		inner, err := f.parseOr()
		if err != nil {
			return "", err
		}
		f.skipWS()
		if f.pos >= len(f.src) || f.src[f.pos] != ')' {
			return "", fmt.Errorf("unclosed '(' in filter expression")
		}
		f.pos++
		return "(" + inner + ")", nil
	}

	if ch == '[' {
		// CEL list literal e.g. ['A', 'B']
		f.pos++
		var elems []string
		f.skipWS()
		if f.pos < len(f.src) && f.src[f.pos] == ']' {
			f.pos++
			return "[]", nil
		}
		for {
			el, err := f.parseOr()
			if err != nil {
				return "", err
			}
			elems = append(elems, el)
			f.skipWS()
			if f.pos < len(f.src) && f.src[f.pos] == ',' {
				f.pos++
				continue
			}
			break
		}
		f.skipWS()
		if f.pos >= len(f.src) || f.src[f.pos] != ']' {
			return "", fmt.Errorf("unclosed list literal in filter expression")
		}
		f.pos++
		return "[" + strings.Join(elems, ", ") + "]", nil
	}

	if ch == '\'' || ch == '"' {
		sub := &jsonPathParser{src: f.src, pos: f.pos}
		s, err := sub.readQuotedString()
		if err != nil {
			return "", err
		}
		f.pos = sub.pos
		return formatCELStringLiteral(s), nil
	}

	if ch == '@' || ch == '$' {
		sub := &jsonPathParser{
			src:       f.src,
			pos:       f.pos,
			rootAlias: f.rootAlias,
			varDepth:  f.parent.varDepth,
		}
		val, err := sub.parsePathExpr(f.itemVar, false)
		if err != nil {
			return "", err
		}
		f.pos = sub.pos
		f.parent.warnings = append(f.parent.warnings, sub.warnings...)
		return val, nil
	}

	if ch == '-' || (ch >= '0' && ch <= '9') {
		start := f.pos
		if ch == '-' {
			f.pos++
		}
		hasDigit := false
		for f.pos < len(f.src) && f.src[f.pos] >= '0' && f.src[f.pos] <= '9' {
			hasDigit = true
			f.pos++
		}
		if f.pos < len(f.src) && f.src[f.pos] == '.' && f.pos+1 < len(f.src) && f.src[f.pos+1] >= '0' && f.src[f.pos+1] <= '9' {
			f.pos++
			for f.pos < len(f.src) && f.src[f.pos] >= '0' && f.src[f.pos] <= '9' {
				hasDigit = true
				f.pos++
			}
		}
		if hasDigit {
			return f.src[start:f.pos], nil
		}
		f.pos = start
	}

	// Identifier or function call (true, false, null, length(@.items), count(@.items), match(@.name, "^a"))
	identStart := f.pos
	for f.pos < len(f.src) && isIdentASCII(f.src[f.pos]) {
		f.pos++
	}
	if f.pos == identStart {
		return "", fmt.Errorf("unexpected character %q in filter expression", f.src[f.pos])
	}
	word := f.src[identStart:f.pos]
	f.skipWS()
	if f.pos < len(f.src) && f.src[f.pos] == '(' {
		f.pos++ // '('
		var args []string
		f.skipWS()
		if f.pos < len(f.src) && f.src[f.pos] != ')' {
			for {
				arg, err := f.parseOr()
				if err != nil {
					return "", err
				}
				args = append(args, arg)
				f.skipWS()
				if f.pos < len(f.src) && f.src[f.pos] == ',' {
					f.pos++
					continue
				}
				break
			}
		}
		f.skipWS()
		if f.pos >= len(f.src) || f.src[f.pos] != ')' {
			return "", fmt.Errorf("unclosed '(' in call to %s()", word)
		}
		f.pos++

		switch strings.ToLower(word) {
		case "length", "count":
			if len(args) != 1 {
				return "", fmt.Errorf("%s() expects 1 argument", word)
			}
			return fmt.Sprintf("size(%s)", args[0]), nil
		case "match", "search":
			if len(args) != 2 {
				return "", fmt.Errorf("%s() expects 2 arguments", word)
			}
			return fmt.Sprintf("%s.matches(%s)", args[0], args[1]), nil
		default:
			return fmt.Sprintf("%s(%s)", word, strings.Join(args, ", ")), nil
		}
	}

	switch strings.ToLower(word) {
	case "true":
		return "true", nil
	case "false":
		return "false", nil
	case "null":
		return "null", nil
	default:
		// Bare member identifier inside filter binds to itemVar
		return formatMemberAccess(f.itemVar, word), nil
	}
}

func (f *filterExprParser) readRegexLiteral() (string, error) {
	if f.src[f.pos] != '/' {
		return "", fmt.Errorf("expected regex '/' delimiter")
	}
	f.pos++
	var b strings.Builder
	for f.pos < len(f.src) {
		c := f.src[f.pos]
		if c == '\\' && f.pos+1 < len(f.src) {
			f.pos++
			b.WriteByte(f.src[f.pos])
			f.pos++
			continue
		}
		if c == '/' {
			f.pos++
			// Skip optional regex flags like i, m, s
			for f.pos < len(f.src) && ((f.src[f.pos] >= 'a' && f.src[f.pos] <= 'z') || (f.src[f.pos] >= 'A' && f.src[f.pos] <= 'Z')) {
				if f.src[f.pos] == 'i' {
					return "(?i)" + b.String(), nil
				}
				f.pos++
			}
			return b.String(), nil
		}
		b.WriteByte(c)
		f.pos++
	}
	return "", fmt.Errorf("unterminated regex literal in filter expression")
}

func (p *jsonPathParser) readIdent() string {
	start := p.pos
	for p.pos < len(p.src) && isIdentASCII(p.src[p.pos]) {
		p.pos++
	}
	return p.src[start:p.pos]
}

func (p *jsonPathParser) readMemberName() string {
	start := p.pos
	for p.pos < len(p.src) && isMemberChar(p.src[p.pos]) {
		p.pos++
	}
	return p.src[start:p.pos]
}

func (p *jsonPathParser) readQuotedString() (string, error) {
	quote := p.src[p.pos]
	p.pos++
	var b strings.Builder
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		if c == '\\' && p.pos+1 < len(p.src) {
			p.pos++
			esc := p.src[p.pos]
			switch esc {
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 't':
				b.WriteByte('\t')
			default:
				b.WriteByte(esc)
			}
			p.pos++
			continue
		}
		if c == quote {
			p.pos++
			return b.String(), nil
		}
		b.WriteByte(c)
		p.pos++
	}
	return "", fmt.Errorf("unterminated string literal in JSONPath")
}

func (p *jsonPathParser) readBalancedUntil(closing byte) (string, error) {
	start := p.pos
	depthBracket := 0
	depthParen := 0
	var quote byte
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		if quote != 0 {
			if c == '\\' && p.pos+1 < len(p.src) {
				p.pos += 2
				continue
			}
			if c == quote {
				quote = 0
			}
			p.pos++
			continue
		}
		if c == '\'' || c == '"' {
			quote = c
			p.pos++
			continue
		}
		if c == '[' {
			depthBracket++
		} else if c == ']' {
			if closing == ']' && depthBracket == 0 && depthParen == 0 {
				return p.src[start:p.pos], nil
			}
			depthBracket--
		} else if c == '(' {
			depthParen++
		} else if c == ')' {
			if closing == ')' && depthParen == 0 && depthBracket == 0 {
				return p.src[start:p.pos], nil
			}
			depthParen--
		}
		p.pos++
	}
	return "", fmt.Errorf("unclosed delimiter %q in JSONPath", closing)
}

func isIdentASCII(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_'
}

func isMemberChar(c byte) bool {
	return isIdentASCII(c) || c == '-'
}
