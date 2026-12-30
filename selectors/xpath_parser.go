package selectors

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

var (
	xpathDeclareNSRe = regexp.MustCompile(`(?is)^\s*(?:declare\s+namespace\s+[a-zA-Z_*][a-zA-Z0-9_.-]*\s*=\s*(?:'[^']*'|"[^"]*")(?:\s*;\s*|\s*\r?\n\s*))+`)
	xpathNSDeclOneRe = regexp.MustCompile(`(?is)declare\s+namespace\s+([a-zA-Z_*][a-zA-Z0-9_.-]*)\s*=\s*(?:'([^']*)'|"([^"]*)")`)
	xpathPosOnlyRe   = regexp.MustCompile(`(?is)^position\(\)\s*>=\s*\d+(?:\s+and\s+position\(\)\s*<=\s*\d+)?$`)
)

func compileXPath(input string, opts Options) (*CompileResult, error) {
	trimmed := strings.TrimSpace(input)
	nsBindings := make(map[string]string)
	if declBlock := xpathDeclareNSRe.FindString(trimmed); declBlock != "" {
		for _, m := range xpathNSDeclOneRe.FindAllStringSubmatch(declBlock, -1) {
			if len(m) >= 4 {
				prefix := strings.TrimSpace(m[1])
				uri := m[2]
				if uri == "" {
					uri = m[3]
				}
				if prefix != "" && uri != "" {
					nsBindings[prefix] = strings.TrimSpace(uri)
				}
			}
		}
		trimmed = strings.TrimSpace(trimmed[len(declBlock):])
	}
	cleaned := trimmed
	if cleaned == "" {
		return nil, fmt.Errorf("XPath expression is empty after namespace declarations")
	}

	rootAlias := opts.RootAlias
	if rootAlias == "" {
		rootAlias = "response"
	}

	xp := &xpathParser{
		src:             cleaned,
		rootAlias:       rootAlias,
		xsdIndex:        opts.XSDIndex,
		sourceOperation: strings.TrimSpace(opts.SourceOperation),
		nsBindings:      nsBindings,
	}
	expr, err := xp.parseOr()
	if err != nil {
		return nil, err
	}
	xp.skipWS()
	if xp.pos < len(xp.src) {
		return nil, fmt.Errorf("unexpected trailing XPath token at position %d: %q", xp.pos, xp.src[xp.pos:])
	}

	return &CompileResult{
		Expression: expr,
		Warnings:   xp.warnings,
	}, nil
}

type xpathParser struct {
	src             string
	pos             int
	rootAlias       string
	varDepth        int
	xsdIndex        *XSDPathIndex
	sourceOperation string
	nsBindings      map[string]string
	insideCount     bool
	warnings        []string
}

func (p *xpathParser) allocLoopVar() string {
	if p.varDepth == 0 {
		p.varDepth++
		return "x"
	}
	v := fmt.Sprintf("x%d", p.varDepth)
	p.varDepth++
	return v
}

func (p *xpathParser) releaseLoopVar() {
	if p.varDepth > 0 {
		p.varDepth--
	}
}

func (p *xpathParser) skipWS() {
	for p.pos < len(p.src) && unicode.IsSpace(rune(p.src[p.pos])) {
		p.pos++
	}
}

func (p *xpathParser) peek() byte {
	if p.pos >= len(p.src) {
		return 0
	}
	return p.src[p.pos]
}

func (p *xpathParser) matchWord(word string) bool {
	p.skipWS()
	if p.pos+len(word) > len(p.src) {
		return false
	}
	if !strings.EqualFold(p.src[p.pos:p.pos+len(word)], word) {
		return false
	}
	after := p.pos + len(word)
	if after < len(p.src) && (isIdentASCII(p.src[after]) || p.src[after] == '-') {
		return false
	}
	p.pos = after
	return true
}

func (p *xpathParser) matchOp(op string) bool {
	p.skipWS()
	if strings.HasPrefix(p.src[p.pos:], op) {
		p.pos += len(op)
		return true
	}
	return false
}

func (p *xpathParser) parseOr() (string, error) {
	return p.parseOrWithItem("")
}

func (p *xpathParser) parseOrWithItem(itemVar string) (string, error) {
	left, err := p.parseAndWithItem(itemVar)
	if err != nil {
		return "", err
	}
	for {
		if p.matchWord("or") || p.matchOp("||") {
			right, rErr := p.parseAndWithItem(itemVar)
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

func (p *xpathParser) parseAndWithItem(itemVar string) (string, error) {
	left, err := p.parseCompWithItem(itemVar)
	if err != nil {
		return "", err
	}
	for {
		if p.matchWord("and") || p.matchOp("&&") {
			right, rErr := p.parseCompWithItem(itemVar)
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

func (p *xpathParser) parseCompWithItem(itemVar string) (string, error) {
	left, err := p.parseAddWithItem(itemVar)
	if err != nil {
		return "", err
	}
	for _, op := range []string{"!=", "==", "<=", ">=", "=", "<", ">"} {
		if p.matchOp(op) {
			right, rErr := p.parseAddWithItem(itemVar)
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

func (p *xpathParser) parseAddWithItem(itemVar string) (string, error) {
	left, err := p.parseMulWithItem(itemVar)
	if err != nil {
		return "", err
	}
	for {
		p.skipWS()
		if p.matchOp("+") {
			right, rErr := p.parseMulWithItem(itemVar)
			if rErr != nil {
				return "", rErr
			}
			left = left + " + " + right
			continue
		}
		// Match subtraction `-` only when preceded/followed as binary operator (never inside hyphenated XML tags).
		if p.pos < len(p.src) && p.src[p.pos] == '-' && p.pos+1 < len(p.src) && unicode.IsSpace(rune(p.src[p.pos+1])) {
			p.pos++
			right, rErr := p.parseMulWithItem(itemVar)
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

func (p *xpathParser) parseMulWithItem(itemVar string) (string, error) {
	left, err := p.parseUnaryWithItem(itemVar)
	if err != nil {
		return "", err
	}
	for {
		if p.matchOp("*") {
			right, rErr := p.parseUnaryWithItem(itemVar)
			if rErr != nil {
				return "", rErr
			}
			left = left + " * " + right
			continue
		}
		if p.matchWord("div") {
			right, rErr := p.parseUnaryWithItem(itemVar)
			if rErr != nil {
				return "", rErr
			}
			left = left + " / " + right
			continue
		}
		if p.matchWord("mod") {
			right, rErr := p.parseUnaryWithItem(itemVar)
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

func (p *xpathParser) parseUnaryWithItem(itemVar string) (string, error) {
	p.skipWS()
	if p.pos < len(p.src) && p.src[p.pos] == '!' && !strings.HasPrefix(p.src[p.pos:], "!=") {
		p.pos++
		inner, err := p.parseUnaryWithItem(itemVar)
		if err != nil {
			return "", err
		}
		return "!" + inner, nil
	}
	return p.parseFilterOrPath(itemVar)
}

func (p *xpathParser) parseFilterOrPath(itemVar string) (string, error) {
	p.skipWS()
	if p.pos >= len(p.src) {
		return "", fmt.Errorf("unexpected end of XPath expression")
	}

	ch := p.peek()
	if ch == '\'' || ch == '"' {
		s, err := p.readQuotedString()
		if err != nil {
			return "", err
		}
		return formatCELStringLiteral(s), nil
	}

	if ch == '-' || (ch >= '0' && ch <= '9') {
		start := p.pos
		if ch == '-' {
			p.pos++
		}
		hasDigit := false
		for p.pos < len(p.src) && p.src[p.pos] >= '0' && p.src[p.pos] <= '9' {
			hasDigit = true
			p.pos++
		}
		if p.pos < len(p.src) && p.src[p.pos] == '.' && p.pos+1 < len(p.src) && p.src[p.pos+1] >= '0' && p.src[p.pos+1] <= '9' {
			fPos := p.pos + 1
			for fPos < len(p.src) && p.src[fPos] >= '0' && p.src[fPos] <= '9' {
				fPos++
			}
			p.pos = fPos
		}
		if hasDigit {
			return p.src[start:p.pos], nil
		}
		p.pos = start
	}

	if ch == '(' {
		return p.parseParenthesizedOrWrappedPath(itemVar)
	}

	if ch != '/' && ch != '@' && ch != '.' {
		// Check for function call `func(...)` (with optional prefix like `fn:concat(...)`)
		if fnExpr, matched, err := p.tryParseFunctionCall(itemVar); matched || err != nil {
			return fnExpr, err
		}
	}

	return p.parseLocationPath(itemVar)
}

func (p *xpathParser) parseParenthesizedOrWrappedPath(itemVar string) (string, error) {
	p.pos++ // '('
	inner, err := p.parseOrWithItem(itemVar)
	if err != nil {
		return "", err
	}
	p.skipWS()
	if p.peek() != ')' {
		return "", fmt.Errorf("unclosed '(' in XPath expression")
	}
	p.pos++ // ')'

	// Check for trailing predicates `[1]` or path `/ns:Field` after parenthesized expression,
	// e.g. `(//ns:Item[@code='A'])[1]/@id` or SoapUI legacy `(//QuoteOption[1]/.../OrderLine)[1]`
	var trailing []xpStep
	for p.pos < len(p.src) {
		p.skipWS()
		if p.peek() == '[' {
			pred, err := p.readBracketPredicate()
			if err != nil {
				return "", err
			}
			trailing = append(trailing, xpStep{preds: []string{pred}})
			continue
		}
		if p.peek() == '/' {
			steps, err := p.readPathStepsAfterSlash()
			if err != nil {
				return "", err
			}
			trailing = append(trailing, steps...)
			continue
		}
		break
	}

	if len(trailing) == 0 {
		if strings.ContainsAny(inner, " &|+-*/<>!") && !strings.HasPrefix(inner, "(") {
			return "(" + inner + ")", nil
		}
		return inner, nil
	}

	expr := inner
	for i := 0; i < len(trailing); i++ {
		st := trailing[i]
		if st.name == "" && st.kind == xpStepPredicateOnly {
			// Wait: apply predicate directly
		}
		for _, rawPred := range st.preds {
			var err error
			expr, err = p.applySinglePredicate(expr, rawPred)
			if err != nil {
				return "", err
			}
		}
		if st.name != "" || st.isAttr || st.isText {
			rem := trailing[i:]
			res, err := p.emitXPathSteps(expr, rem)
			if err != nil {
				return "", err
			}
			return res, nil
		}
	}
	return expr, nil
}

func (p *xpathParser) tryParseFunctionCall(itemVar string) (string, bool, error) {
	saved := p.pos
	name := p.readQName()
	p.skipWS()
	if name == "" || p.peek() != '(' {
		p.pos = saved
		return "", false, nil
	}
	localName := stripPrefix(name)
	p.pos++ // '('

	var args []string
	prevInsideCount := p.insideCount
	if strings.EqualFold(localName, "count") {
		p.insideCount = true
	}
	p.skipWS()
	if p.peek() != ')' {
		for {
			arg, err := p.parseOrWithItem(itemVar)
			if err != nil {
				p.insideCount = prevInsideCount
				return "", true, err
			}
			args = append(args, arg)
			p.skipWS()
			if p.peek() == ',' {
				p.pos++
				continue
			}
			break
		}
	}
	p.insideCount = prevInsideCount
	p.skipWS()
	if p.peek() != ')' {
		return "", true, fmt.Errorf("unclosed '(' in XPath call %s()", localName)
	}
	p.pos++ // ')'

	switch strings.ToLower(localName) {
	case "concat":
		if len(args) == 0 {
			return `""`, true, nil
		}
		return strings.Join(args, " + "), true, nil
	case "count", "string-length":
		if len(args) != 1 {
			return "", true, fmt.Errorf("%s() expects 1 argument", localName)
		}
		return fmt.Sprintf("size(%s)", args[0]), true, nil
	case "contains":
		if len(args) != 2 {
			return "", true, fmt.Errorf("contains() expects 2 arguments")
		}
		return fmt.Sprintf("%s.contains(%s)", args[0], args[1]), true, nil
	case "starts-with":
		if len(args) != 2 {
			return "", true, fmt.Errorf("starts-with() expects 2 arguments")
		}
		return fmt.Sprintf("%s.startsWith(%s)", args[0], args[1]), true, nil
	case "ends-with":
		if len(args) != 2 {
			return "", true, fmt.Errorf("ends-with() expects 2 arguments")
		}
		return fmt.Sprintf("%s.endsWith(%s)", args[0], args[1]), true, nil
	case "normalize-space":
		if len(args) != 1 {
			return "", true, fmt.Errorf("normalize-space() expects 1 argument")
		}
		return fmt.Sprintf("%s.trim()", args[0]), true, nil
	case "upper-case":
		if len(args) != 1 {
			return "", true, fmt.Errorf("upper-case() expects 1 argument")
		}
		return fmt.Sprintf("%s.upperAscii()", args[0]), true, nil
	case "lower-case":
		if len(args) != 1 {
			return "", true, fmt.Errorf("lower-case() expects 1 argument")
		}
		return fmt.Sprintf("%s.lowerAscii()", args[0]), true, nil
	case "matches":
		if len(args) < 2 {
			return "", true, fmt.Errorf("matches() expects at least 2 arguments")
		}
		return fmt.Sprintf("%s.matches(%s)", args[0], args[1]), true, nil
	case "not":
		if len(args) != 1 {
			return "", true, fmt.Errorf("not() expects 1 argument")
		}
		return fmt.Sprintf("!(%s)", args[0]), true, nil
	case "true":
		return "true", true, nil
	case "false":
		return "false", true, nil
	case "number":
		if len(args) != 1 {
			return "", true, fmt.Errorf("number() expects 1 argument")
		}
		return fmt.Sprintf("double(%s)", args[0]), true, nil
	case "string":
		if len(args) != 1 {
			return "", true, fmt.Errorf("string() expects 1 argument")
		}
		return fmt.Sprintf("string(%s)", args[0]), true, nil
	case "boolean":
		if len(args) != 1 {
			return "", true, fmt.Errorf("boolean() expects 1 argument")
		}
		return fmt.Sprintf("bool(%s)", args[0]), true, nil
	case "text":
		if itemVar != "" {
			return itemVar, true, nil
		}
		return p.rootAlias, true, nil
	default:
		return fmt.Sprintf("%s(%s)", localName, strings.Join(args, ", ")), true, nil
	}
}

type xpStepKind int

const (
	xpStepElement xpStepKind = iota
	xpStepPredicateOnly
)

type xpStep struct {
	kind         xpStepKind
	name         string
	nsPrefix     string
	isAttr       bool
	isText       bool
	isWildcard   bool
	isSelf       bool
	isDescendant bool
	preds        []string
}

func (p *xpathParser) parseLocationPath(itemVar string) (string, error) {
	p.skipWS()
	var steps []xpStep
	absolute := false
	leadingDescendant := false

	if strings.HasPrefix(p.src[p.pos:], "//") {
		p.pos += 2
		absolute = true
		leadingDescendant = true
	} else if p.peek() == '/' {
		p.pos++
		absolute = true
	} else if strings.HasPrefix(p.src[p.pos:], "./") {
		p.pos += 2
	}

	first, err := p.readOneStep()
	if err != nil {
		return "", err
	}
	if leadingDescendant {
		first.isDescendant = true
	}
	if !first.isSelf {
		steps = append(steps, first)
	}

	for p.pos < len(p.src) {
		p.skipWS()
		if p.peek() != '/' {
			break
		}
		more, err := p.readPathStepsAfterSlash()
		if err != nil {
			return "", err
		}
		steps = append(steps, more...)
	}

	if len(steps) == 0 {
		if itemVar != "" {
			return itemVar, nil
		}
		return p.rootAlias, nil
	}

	// Preserve SOAP BinarySecurityToken full path shortcut when caller referenced //ns1:BinarySecurityToken
	if len(steps) == 1 && steps[0].name == "BinarySecurityToken" && len(steps[0].preds) == 0 && itemVar == "" {
		return p.rootAlias + ".Envelope.Header.Security.BinarySecurityToken", nil
	}

	base := itemVar
	if base == "" || absolute {
		base = p.rootAlias
	}
	return p.emitXPathSteps(base, steps)
}

func (p *xpathParser) readPathStepsAfterSlash() ([]xpStep, error) {
	var steps []xpStep
	for p.pos < len(p.src) && p.peek() == '/' {
		isDesc := false
		if strings.HasPrefix(p.src[p.pos:], "//") {
			p.pos += 2
			isDesc = true
		} else {
			p.pos++
		}
		st, err := p.readOneStep()
		if err != nil {
			return nil, err
		}
		if isDesc {
			st.isDescendant = true
		}
		if !st.isSelf {
			steps = append(steps, st)
		}
	}
	return steps, nil
}

func (p *xpathParser) readOneStep() (xpStep, error) {
	p.skipWS()
	if p.pos >= len(p.src) {
		return xpStep{}, fmt.Errorf("unexpected trailing '/' in XPath")
	}

	var st xpStep
	// Handle axes: attribute::, child::, descendant::, descendant-or-self::, self::
	for _, ax := range []struct {
		prefix string
		isAttr bool
		isSelf bool
		isDesc bool
	}{
		{"attribute::", true, false, false},
		{"child::", false, false, false},
		{"descendant-or-self::", false, true, true},
		{"descendant::", false, false, true},
		{"self::", false, true, false},
	} {
		if len(p.src)-p.pos >= len(ax.prefix) && strings.EqualFold(p.src[p.pos:p.pos+len(ax.prefix)], ax.prefix) {
			p.pos += len(ax.prefix)
			if ax.isAttr {
				st.isAttr = true
			}
			if ax.isDesc {
				st.isDescendant = true
			}
			if ax.isSelf && strings.HasPrefix(p.src[p.pos:], "node()") {
				p.pos += len("node()")
				st.isSelf = true
				return st, nil
			}
			break
		}
	}

	if p.peek() == '.' {
		p.pos++
		st.isSelf = true
		return st, nil
	}

	if p.peek() == '@' {
		st.isAttr = true
		p.pos++
	}

	// Check node tests: text() or node()
	if strings.HasPrefix(p.src[p.pos:], "text()") {
		p.pos += len("text()")
		st.isText = true
		return st, nil
	}
	if strings.HasPrefix(p.src[p.pos:], "node()") {
		p.pos += len("node()")
		st.isSelf = true
		return st, nil
	}

	if p.peek() == '*' {
		p.pos++
		if p.peek() == ':' {
			p.pos++
			local := p.readLocalName()
			if local == "" {
				return xpStep{}, fmt.Errorf("expected tag name after '*:' at position %d", p.pos)
			}
			st.name = local
		} else {
			st.isWildcard = true
		}
	} else {
		qname := p.readQName()
		if qname == "" {
			return xpStep{}, fmt.Errorf("expected XPath node name at position %d: %q", p.pos, p.src[p.pos:])
		}
		if idx := strings.LastIndexByte(qname, ':'); idx >= 0 {
			st.nsPrefix = qname[:idx]
		}
		st.name = stripPrefix(qname)
	}

	for p.pos < len(p.src) {
		p.skipWS()
		if p.peek() != '[' {
			break
		}
		pred, err := p.readBracketPredicate()
		if err != nil {
			return xpStep{}, err
		}
		st.preds = append(st.preds, pred)
	}

	return st, nil
}

func (p *xpathParser) emitXPathSteps(base string, steps []xpStep) (string, error) {
	expr := base
	var curHandle *xsdElementHandle
	canResolveXSD := p.xsdIndex != nil && base == p.rootAlias

	nextDirectMember := func(idx int) string {
		if idx+1 >= len(steps) {
			return ""
		}
		nxt := steps[idx+1]
		if nxt.isDescendant || nxt.isText || nxt.isSelf || nxt.isWildcard {
			return ""
		}
		return nxt.name
	}
	hasFollowingMember := func(idx int) bool {
		if idx+1 >= len(steps) {
			return false
		}
		nxt := steps[idx+1]
		return !nxt.isText && !nxt.isSelf
	}
	appendExpandedSegments := func(segs []XSDPathSegment, hasPreds bool, idx int) {
		for sIdx, seg := range segs {
			expr = formatMemberAccess(expr, seg.Name)
			if sIdx < len(segs)-1 {
				if seg.Repeated {
					expr += "[0]"
				}
			} else if !hasPreds && seg.Repeated && hasFollowingMember(idx) && !p.insideCount {
				expr += "[0]"
			}
		}
	}

	for i := 0; i < len(steps); i++ {
		st := steps[i]
		if st.isSelf {
			continue
		}
		if st.isText {
			if len(steps) > 0 && i == len(steps)-1 && !strings.HasPrefix(expr, "x") {
				// Terminal /text() unwraps directly on normalized XML leaf scalars
				continue
			}
			expr = formatMemberAccess(expr, "value")
			curHandle = nil
			continue
		}
		if st.isAttr {
			expr = formatMemberAccess(expr, st.name)
			curHandle = nil
			continue
		}
		if st.isWildcard {
			curHandle = nil
			continue
		}

		// Expand XPath descendant (`//`) axes against the type-scoped WSDL/XSD graph when available.
		if st.isDescendant {
			if canResolveXSD {
				targetNS := p.nsBindings[st.nsPrefix]
				nextMember := nextDirectMember(i)
				if i == 0 {
					if segs, nextH, ok, _ := p.xsdIndex.ResolveLeadingDescendantWithWildcard(p.sourceOperation, st.name, targetNS, nextMember); ok && len(segs) > 0 {
						appendExpandedSegments(segs, len(st.preds) > 0, i)
						curHandle = nextH
					} else {
						_, _, _, hitWildcard := p.xsdIndex.ResolveLeadingDescendantWithWildcard(p.sourceOperation, st.name, targetNS, nextMember)
						expr = formatMemberAccess(expr, st.name)
						if hitWildcard {
							p.warnings = append(p.warnings, fmt.Sprintf("Unexpanded XPath descendant '//%s': open-content <xs:any> wildcard container (kept direct member '.%s')", st.name, st.name))
						} else {
							p.warnings = append(p.warnings, fmt.Sprintf("Unexpanded XPath descendant '//%s': could not resolve full path from WSDL/XSD schema (kept direct member '.%s')", st.name, st.name))
						}
						curHandle = nil
					}
				} else if curHandle != nil {
					if segs, nextH, ok, hitWildcard := p.xsdIndex.ResolveMidDescendantWithWildcard(curHandle, st.name, targetNS, nextMember); ok && len(segs) > 0 {
						appendExpandedSegments(segs, len(st.preds) > 0, i)
						curHandle = nextH
					} else {
						expr = formatMemberAccess(expr, st.name)
						if hitWildcard {
							p.warnings = append(p.warnings, fmt.Sprintf("Unexpanded XPath descendant '//%s': open-content <xs:any> wildcard container (kept direct member '.%s')", st.name, st.name))
						} else {
							p.warnings = append(p.warnings, fmt.Sprintf("Unexpanded XPath descendant '//%s': could not resolve intermediate XML wrapper path from WSDL/XSD schema (kept direct member '.%s')", st.name, st.name))
						}
						curHandle = nil
					}
				} else {
					expr = formatMemberAccess(expr, st.name)
					p.warnings = append(p.warnings, fmt.Sprintf("Unexpanded XPath descendant '//%s': parent XML type could not be anchored in WSDL/XSD schema (kept direct member '.%s')", st.name, st.name))
					curHandle = nil
				}
			} else {
				expr = formatMemberAccess(expr, st.name)
				if i > 0 {
					p.warnings = append(p.warnings, fmt.Sprintf("Unexpanded mid-path XPath descendant '//%s': no WSDL/XSD schema available to expand intermediate wrapper tags", st.name))
				}
			}
		} else {
			// Direct `/` child step: avoid doubling `response.response` when root step matches rootAlias.
			if i == 0 && expr == p.rootAlias && st.name == p.rootAlias {
				if canResolveXSD {
					curHandle = p.xsdIndex.ResolveOutputRoot(st.name, p.nsBindings[st.nsPrefix])
				}
			} else if st.name != "" {
				if canResolveXSD && curHandle != nil {
					if seg, nextH, ok := p.xsdIndex.ResolveDirectChild(curHandle, st.name); ok {
						expr = formatMemberAccess(expr, seg.Name)
						if len(st.preds) == 0 && seg.Repeated && hasFollowingMember(i) && !p.insideCount {
							expr += "[0]"
						}
						curHandle = nextH
					} else {
						expr = formatMemberAccess(expr, st.name)
						curHandle = nil
					}
				} else {
					expr = formatMemberAccess(expr, st.name)
					if canResolveXSD && i == 0 {
						// Anchored directly via `/RootTag/...` (without `//`)
						curHandle = p.xsdIndex.ResolveOutputRoot(st.name, p.nsBindings[st.nsPrefix])
					} else {
						curHandle = nil
					}
				}
			}
		}

		// Apply predicates attached to this step
		returnsList := false
		for pIdx := 0; pIdx < len(st.preds); pIdx++ {
			rawPred := strings.TrimSpace(st.preds[pIdx])
			if xpathPosOnlyRe.MatchString(rawPred) {
				continue
			}
			isFilterPred := !isNumericOrLastPredicate(rawPred)
			var err error
			expr, err = p.applySinglePredicate(expr, rawPred)
			if err != nil {
				return "", err
			}
			returnsList = isFilterPred
		}

		// When a value filter predicate returns a filtered slice AND more element/attribute steps follow
		// without an immediate numeric index choosing one item, project with `.map(x, ...)`.
		if returnsList && i+1 < len(steps) {
			next := steps[i+1]
			if !next.isText || i+2 < len(steps) {
				projVar := p.allocLoopVar()
				tailExpr, err := p.emitXPathSteps(projVar, steps[i+1:])
				p.releaseLoopVar()
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("%s.map(%s, %s)", expr, projVar, tailExpr), nil
			}
		}
	}
	return expr, nil
}

func isNumericOrLastPredicate(rawPred string) bool {
	trimmed := strings.TrimSpace(rawPred)
	if _, err := strconv.Atoi(trimmed); err == nil {
		return true
	}
	lower := strings.ToLower(strings.ReplaceAll(trimmed, " ", ""))
	return strings.HasPrefix(lower, "last()")
}

func (p *xpathParser) applySinglePredicate(targetExpr, rawPred string) (string, error) {
	trimmed := strings.TrimSpace(rawPred)
	if trimmed == "" {
		return "", fmt.Errorf("empty '[]' predicate in XPath")
	}

	if idx, err := strconv.Atoi(trimmed); err == nil {
		if idx <= 0 {
			return "", fmt.Errorf("XPath index [%d] must be 1-based positive", idx)
		}
		return fmt.Sprintf("%s[%d]", targetExpr, idx-1), nil
	}

	compact := strings.ToLower(strings.ReplaceAll(trimmed, " ", ""))
	if compact == "last()" {
		return fmt.Sprintf("%s[size(%s) - 1]", targetExpr, targetExpr), nil
	}
	if strings.HasPrefix(compact, "last()-") {
		offsetStr := strings.TrimPrefix(compact, "last()-")
		offset, err := strconv.Atoi(offsetStr)
		if err != nil || offset < 0 {
			return "", fmt.Errorf("invalid last() offset %q in XPath", rawPred)
		}
		return fmt.Sprintf("%s[size(%s) - %d]", targetExpr, targetExpr, offset+1), nil
	}

	if xpathPosOnlyRe.MatchString(trimmed) {
		return targetExpr, nil
	}

	loopVar := p.allocLoopVar()
	sub := &xpathParser{
		src:        trimmed,
		rootAlias:  p.rootAlias,
		varDepth:   p.varDepth,
		nsBindings: p.nsBindings,
	}
	condCEL, err := sub.parseOrWithItem(loopVar)
	p.releaseLoopVar()
	if err != nil {
		return "", err
	}
	sub.skipWS()
	if sub.pos < len(sub.src) {
		return "", fmt.Errorf("unexpected token %q inside XPath predicate", sub.src[sub.pos:])
	}
	return fmt.Sprintf("%s.filter(%s, %s)", targetExpr, loopVar, condCEL), nil
}

func (p *xpathParser) readBracketPredicate() (string, error) {
	p.pos++ // '['
	start := p.pos
	depthBracket := 0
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
			if depthBracket == 0 {
				content := p.src[start:p.pos]
				p.pos++
				return content, nil
			}
			depthBracket--
		}
		p.pos++
	}
	return "", fmt.Errorf("unclosed '[' predicate in XPath")
}

func (p *xpathParser) readQuotedString() (string, error) {
	quote := p.src[p.pos]
	p.pos++
	var b strings.Builder
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		if c == '\\' && p.pos+1 < len(p.src) {
			p.pos++
			b.WriteByte(p.src[p.pos])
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
	return "", fmt.Errorf("unterminated string literal in XPath")
}

func (p *xpathParser) readLocalName() string {
	start := p.pos
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == '.' {
			p.pos++
		} else {
			break
		}
	}
	return p.src[start:p.pos]
}

func (p *xpathParser) readQName() string {
	start := p.pos
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == ':' {
			p.pos++
		} else {
			break
		}
	}
	return p.src[start:p.pos]
}

func stripPrefix(qname string) string {
	if idx := strings.LastIndexByte(qname, ':'); idx >= 0 {
		return qname[idx+1:]
	}
	return qname
}
