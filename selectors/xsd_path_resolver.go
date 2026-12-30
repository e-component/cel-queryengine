package selectors

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"maps"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/e-component/cel-queryengine/celext"
)

// XSDPathSegment describes a resolved element step along a WSDL/XSD element path.
type XSDPathSegment struct {
	Name     string
	Repeated bool
}

var xsdPathIndexCache = celext.NewStringLRUCache[*XSDPathIndex](32)

type xsdRawNode struct {
	XMLName xml.Name
	Attrs   []xml.Attr   `xml:",any,attr"`
	Nodes   []xsdRawNode `xml:",any"`
}

type xsdASTNode struct {
	local      string
	attrs      map[string]string
	nsMap      map[string]string
	children   []*xsdASTNode
	bucket     *xsdSchemaBucket
	typeOrPtrK string
}

type xsdElementRef struct {
	local string
	ns    string
}

type xsdSchemaBucket struct {
	tns          string
	elements     map[string]*xsdASTNode // lower(name) -> <xs:element>
	complexTypes map[string]*xsdASTNode // lower(name) -> <xs:complexType>
	groups       map[string]*xsdASTNode // lower(name) -> <xs:group>
	attrGroups   map[string]*xsdASTNode // lower(name) -> <xs:attributeGroup>
	importedNS   map[string]bool
}

type xsdElementHandle struct {
	Name      string
	Namespace string
	Node      *xsdASTNode
	Bucket    *xsdSchemaBucket
}

type xsdChildEdge struct {
	Name      string
	Namespace string
	Repeated  bool
	Handle    *xsdElementHandle
}

type xsdChildrenAttrs struct {
	children    []xsdChildEdge
	attrs       map[string]bool
	hasWildcard bool
}

type wsdlMsgPart struct {
	partName string
	elem     xsdElementRef
}

// XSDPathIndex is an immutable, thread-safe WSDL/XSD element-graph index used to expand
// XPath descendant (`//`) axes into canonical Google CEL paths without cross-service collisions.
type XSDPathIndex struct {
	schemasByNS     map[string]*xsdSchemaBucket
	orderedNS       []string
	opToOutputRoot  map[string]xsdElementRef   // legacy first output root per lower(operationName)
	opToOutputRoots map[string][]xsdElementRef // ordered candidate output roots per lower(operationName) (Body first, Header second)
	outputRootsList []xsdElementRef            // deterministically sorted unique output roots

	mu            sync.RWMutex
	childrenCache map[*xsdASTNode]*xsdChildrenAttrs
}

// BuildXSDPathIndex parses raw WSDL/XSD XML or CEL Studio contract bundle JSON (`{"isBundle":true,"files":{...}}`)
// into a cached WSDL/XSD path index. Returns nil if no XML/XSD definitions are present.
func BuildXSDPathIndex(contractContent string) *XSDPathIndex {
	trimmed := strings.TrimSpace(contractContent)
	if trimmed == "" {
		return nil
	}
	if !strings.HasPrefix(trimmed, "<") && !strings.Contains(trimmed, `"isBundle"`) {
		return nil
	}

	sum := sha256.Sum256([]byte(trimmed))
	cacheKey := hex.EncodeToString(sum[:])
	if cached, ok := xsdPathIndexCache.Get(cacheKey); ok {
		return cached
	}

	docs := extractNamedXMLDocumentsFromBundleOrRaw(trimmed)
	if len(docs) == 0 {
		return nil
	}

	idx := &XSDPathIndex{
		schemasByNS:     make(map[string]*xsdSchemaBucket, 16),
		opToOutputRoot:  make(map[string]xsdElementRef, 32),
		opToOutputRoots: make(map[string][]xsdElementRef, 32),
		childrenCache:   make(map[*xsdASTNode]*xsdChildrenAttrs, 256),
	}

	getBucket := func(tns string) *xsdSchemaBucket {
		key := strings.TrimSpace(tns)
		if b, ok := idx.schemasByNS[key]; ok {
			return b
		}
		b := &xsdSchemaBucket{
			tns:          key,
			elements:     make(map[string]*xsdASTNode, 32),
			complexTypes: make(map[string]*xsdASTNode, 64),
			groups:       make(map[string]*xsdASTNode, 16),
			attrGroups:   make(map[string]*xsdASTNode, 16),
			importedNS:   make(map[string]bool, 8),
		}
		idx.schemasByNS[key] = b
		return b
	}

	type parsedSchemaDoc struct {
		fileName string
		tns      string
		raw      *xsdRawNode
		includes []string
		bucket   *xsdSchemaBucket
	}

	indexSchemaChildren := func(sc *xsdASTNode, bucket *xsdSchemaBucket) {
		for _, uri := range sc.nsMap {
			if uri != "" {
				bucket.importedNS[uri] = true
			}
		}
		for _, ch := range sc.children {
			ch.bucket = bucket
			assignBucketRecursive(ch, bucket)
			switch ch.local {
			case "import":
				if impNS := strings.TrimSpace(ch.attrs["namespace"]); impNS != "" {
					bucket.importedNS[impNS] = true
				}
			case "complextype":
				if name := strings.TrimSpace(ch.attrs["name"]); name != "" {
					lName := strings.ToLower(name)
					if _, exists := bucket.complexTypes[lName]; !exists {
						bucket.complexTypes[lName] = ch
					}
				}
			case "group":
				if name := strings.TrimSpace(ch.attrs["name"]); name != "" {
					lName := strings.ToLower(name)
					if _, exists := bucket.groups[lName]; !exists {
						bucket.groups[lName] = ch
					}
				}
			case "attributegroup":
				if name := strings.TrimSpace(ch.attrs["name"]); name != "" {
					lName := strings.ToLower(name)
					if _, exists := bucket.attrGroups[lName]; !exists {
						bucket.attrGroups[lName] = ch
					}
				}
			case "element":
				if name := strings.TrimSpace(ch.attrs["name"]); name != "" {
					lName := strings.ToLower(name)
					existing := bucket.elements[lName]
					if existing == nil || (len(ch.children) > 0 || ch.attrs["type"] != "") && (len(existing.children) == 0 && existing.attrs["type"] == "") {
						bucket.elements[lName] = ch
					}
				}
			}
		}
	}

	var wsdlDocs []*xsdASTNode
	var schemaDocs []*parsedSchemaDoc
	schemasByFileKey := make(map[string][]*parsedSchemaDoc, 64)

	registerSchemaFileKey := func(fileName string, ps *parsedSchemaDoc) {
		clean := strings.ToLower(strings.TrimSpace(strings.ReplaceAll(fileName, "\\", "/")))
		if clean == "" {
			return
		}
		schemasByFileKey[clean] = append(schemasByFileKey[clean], ps)
		if idxSlash := strings.LastIndexByte(clean, '/'); idxSlash >= 0 && idxSlash+1 < len(clean) {
			base := clean[idxSlash+1:]
			schemasByFileKey[base] = append(schemasByFileKey[base], ps)
		}
	}

	for _, doc := range docs {
		var raw xsdRawNode
		dec := xml.NewDecoder(bytes.NewReader(doc.data))
		if err := dec.Decode(&raw); err != nil {
			continue
		}
		ast := buildXSDAST(&raw, nil)
		if ast == nil {
			continue
		}
		if ast.local == "definitions" {
			wsdlDocs = append(wsdlDocs, ast)
		}

		// Collect all <xs:schema> nodes (either root <xs:schema> or embedded inside <wsdl:types>)
		type schemaPair struct {
			raw *xsdRawNode
			ast *xsdASTNode
		}
		var schemas []schemaPair
		var findSchemas func(r *xsdRawNode, n *xsdASTNode)
		findSchemas = func(r *xsdRawNode, n *xsdASTNode) {
			if n == nil {
				return
			}
			if n.local == "schema" {
				schemas = append(schemas, schemaPair{raw: r, ast: n})
				return
			}
			for i, ch := range n.children {
				var rCh *xsdRawNode
				if r != nil && i < len(r.Nodes) {
					rCh = &r.Nodes[i]
				}
				findSchemas(rCh, ch)
			}
		}
		findSchemas(&raw, ast)

		for _, sp := range schemas {
			sc := sp.ast
			tns := strings.TrimSpace(sc.attrs["targetnamespace"])
			bucket := getBucket(tns)
			indexSchemaChildren(sc, bucket)

			var incs []string
			for _, ch := range sc.children {
				if ch.local == "include" {
					if loc := strings.TrimSpace(ch.attrs["schemalocation"]); loc != "" {
						incs = append(incs, loc)
					}
				}
			}
			ps := &parsedSchemaDoc{
				fileName: doc.name,
				tns:      tns,
				raw:      sp.raw,
				includes: incs,
				bucket:   bucket,
			}
			schemaDocs = append(schemaDocs, ps)
			registerSchemaFileKey(doc.name, ps)
		}
	}

	// Merge chameleon <xs:include> schemas (targetNamespace == "") into every including bucket so
	// definitions from e.g. built-ins/PriceQuoteInfo.xsd are visible under the parent namespace.
	lookupIncludedSchema := func(loc string) []*parsedSchemaDoc {
		clean := strings.ToLower(strings.TrimSpace(strings.ReplaceAll(loc, "\\", "/")))
		if clean == "" {
			return nil
		}
		clean = strings.TrimPrefix(clean, "./")
		if hits := schemasByFileKey[clean]; len(hits) > 0 {
			return hits
		}
		if idxSlash := strings.LastIndexByte(clean, '/'); idxSlash >= 0 && idxSlash+1 < len(clean) {
			base := clean[idxSlash+1:]
			return schemasByFileKey[base]
		}
		return nil
	}
	for _, parent := range schemaDocs {
		if parent.tns == "" || len(parent.includes) == 0 {
			continue
		}
		visitedLocs := make(map[string]bool, len(parent.includes))
		queue := append([]string(nil), parent.includes...)
		for len(queue) > 0 {
			loc := queue[0]
			queue = queue[1:]
			lowLoc := strings.ToLower(strings.TrimSpace(loc))
			if visitedLocs[lowLoc] {
				continue
			}
			visitedLocs[lowLoc] = true
			for _, incDoc := range lookupIncludedSchema(loc) {
				if incDoc.tns == "" && incDoc.raw != nil {
					clonedAST := buildXSDAST(incDoc.raw, nil)
					if clonedAST != nil {
						indexSchemaChildren(clonedAST, parent.bucket)
					}
					queue = append(queue, incDoc.includes...)
				}
			}
		}
	}

	// Build sorted namespace list for deterministic lookups.
	idx.orderedNS = make([]string, 0, len(idx.schemasByNS))
	for ns := range idx.schemasByNS {
		idx.orderedNS = append(idx.orderedNS, ns)
	}
	sort.Strings(idx.orderedNS)

	// Index WSDL messages (ALL parts preserved — never break on the first header part!),
	// WSDL bindings (<soap:body parts="..."> / <soap:header>), and portType operations.
	msgToParts := make(map[string][]wsdlMsgPart, 64)
	for _, w := range wsdlDocs {
		wTNS := strings.TrimSpace(w.attrs["targetnamespace"])
		for _, ch := range w.children {
			if ch.local != "message" {
				continue
			}
			msgName := strings.TrimSpace(ch.attrs["name"])
			if msgName == "" {
				continue
			}
			var parts []wsdlMsgPart
			for _, part := range ch.children {
				if part.local != "part" {
					continue
				}
				elemQ := strings.TrimSpace(part.attrs["element"])
				if elemQ == "" {
					continue
				}
				ref := resolveQNameWithDefault(part.nsMap, elemQ, wTNS)
				if ref.local != "" {
					parts = append(parts, wsdlMsgPart{
						partName: strings.ToLower(strings.TrimSpace(part.attrs["name"])),
						elem:     ref,
					})
				}
			}
			if len(parts) > 0 {
				if wTNS != "" {
					msgToParts[wTNS+"|"+strings.ToLower(msgName)] = parts
				}
				msgToParts[strings.ToLower(msgName)] = parts
			}
		}
	}

	// Map binding operation -> explicit <soap:body parts="..."> names on <output>
	bindingBodyParts := make(map[string]map[string]bool, 32)
	for _, w := range wsdlDocs {
		for _, ch := range w.children {
			if ch.local != "binding" {
				continue
			}
			for _, op := range ch.children {
				if op.local != "operation" {
					continue
				}
				opName := strings.ToLower(strings.TrimSpace(op.attrs["name"]))
				if opName == "" {
					continue
				}
				for _, ioNode := range op.children {
					if ioNode.local != "output" {
						continue
					}
					for _, bCh := range ioNode.children {
						if bCh.local == "body" {
							if partsAttr := strings.TrimSpace(bCh.attrs["parts"]); partsAttr != "" {
								set := bindingBodyParts[opName]
								if set == nil {
									set = make(map[string]bool, 4)
									bindingBodyParts[opName] = set
								}
								for _, pName := range strings.Fields(partsAttr) {
									set[strings.ToLower(pName)] = true
								}
							}
						}
					}
				}
			}
		}
	}

	orderMessageParts := func(opName string, parts []wsdlMsgPart) []xsdElementRef {
		if len(parts) == 0 {
			return nil
		}
		explicitBody := bindingBodyParts[strings.ToLower(strings.TrimSpace(opName))]
		var bodyRefs []xsdElementRef
		var headerRefs []xsdElementRef
		for _, p := range parts {
			isBody := false
			if len(explicitBody) > 0 {
				isBody = explicitBody[p.partName]
			} else if len(parts) == 1 || p.partName == "body" || p.partName == "parameters" || p.partName == "payload" || (p.partName != "" && !strings.HasPrefix(p.partName, "header")) {
				isBody = true
			}
			if isBody {
				bodyRefs = append(bodyRefs, p.elem)
			} else {
				headerRefs = append(headerRefs, p.elem)
			}
		}
		if len(bodyRefs) == 0 {
			for _, p := range parts {
				bodyRefs = append(bodyRefs, p.elem)
			}
			return bodyRefs
		}
		out := make([]xsdElementRef, 0, len(bodyRefs)+len(headerRefs))
		out = append(out, bodyRefs...)
		out = append(out, headerRefs...)
		return out
	}

	seenRoots := make(map[xsdElementRef]bool)
	for _, w := range wsdlDocs {
		wTNS := strings.TrimSpace(w.attrs["targetnamespace"])
		for _, ch := range w.children {
			if ch.local != "porttype" {
				continue
			}
			for _, op := range ch.children {
				if op.local != "operation" {
					continue
				}
				opName := strings.TrimSpace(op.attrs["name"])
				if opName == "" {
					continue
				}
				for _, ioNode := range op.children {
					if ioNode.local != "output" {
						continue
					}
					msgQ := strings.TrimSpace(ioNode.attrs["message"])
					if msgQ == "" {
						continue
					}
					mRef := resolveQNameWithDefault(ioNode.nsMap, msgQ, wTNS)
					var parts []wsdlMsgPart
					var ok bool
					if mRef.ns != "" {
						parts, ok = msgToParts[mRef.ns+"|"+strings.ToLower(mRef.local)]
					}
					if !ok {
						parts, ok = msgToParts[strings.ToLower(mRef.local)]
					}
					orderedRefs := orderMessageParts(opName, parts)
					if ok && len(orderedRefs) > 0 {
						lowOp := strings.ToLower(opName)
						idx.opToOutputRoot[lowOp] = orderedRefs[0]
						idx.opToOutputRoots[lowOp] = orderedRefs
						trimmedOp := strings.TrimSuffix(lowOp, "operation")
						if trimmedOp != "" && trimmedOp != lowOp {
							if _, exists := idx.opToOutputRoot[trimmedOp]; !exists {
								idx.opToOutputRoot[trimmedOp] = orderedRefs[0]
								idx.opToOutputRoots[trimmedOp] = orderedRefs
							}
						}
						for _, target := range orderedRefs {
							if !seenRoots[target] {
								seenRoots[target] = true
								idx.outputRootsList = append(idx.outputRootsList, target)
							}
						}
					}
					break
				}
			}
		}
	}

	sort.Slice(idx.outputRootsList, func(i, j int) bool {
		if idx.outputRootsList[i].ns != idx.outputRootsList[j].ns {
			return idx.outputRootsList[i].ns < idx.outputRootsList[j].ns
		}
		return idx.outputRootsList[i].local < idx.outputRootsList[j].local
	})

	if len(idx.schemasByNS) == 0 && len(idx.opToOutputRoot) == 0 {
		xsdPathIndexCache.Put(cacheKey, nil)
		return nil
	}

	xsdPathIndexCache.Put(cacheKey, idx)
	return idx
}

type xmlNamedDoc struct {
	name string
	data []byte
}

func extractNamedXMLDocumentsFromBundleOrRaw(trimmed string) []xmlNamedDoc {
	if strings.HasPrefix(trimmed, "<") {
		return []xmlNamedDoc{{name: "raw.xml", data: []byte(trimmed)}}
	}
	if strings.HasPrefix(trimmed, "{") {
		var bundle struct {
			IsBundle bool              `json:"isBundle"`
			Files    map[string]string `json:"files"`
		}
		if err := json.Unmarshal([]byte(trimmed), &bundle); err == nil && len(bundle.Files) > 0 {
			names := make([]string, 0, len(bundle.Files))
			for name := range bundle.Files {
				names = append(names, name)
			}
			sort.Strings(names)
			docs := make([]xmlNamedDoc, 0, len(names))
			for _, name := range names {
				content := strings.TrimSpace(bundle.Files[name])
				if strings.HasPrefix(content, "<") {
					docs = append(docs, xmlNamedDoc{name: name, data: []byte(content)})
				}
			}
			return docs
		}
	}
	return nil
}

func buildXSDAST(raw *xsdRawNode, parentNS map[string]string) *xsdASTNode {
	if raw == nil {
		return nil
	}
	var nsCopy map[string]string
	for _, a := range raw.Attrs {
		var prefix string
		hasNS := false
		if a.Name.Space == "xmlns" {
			prefix = a.Name.Local
			hasNS = true
		} else if a.Name.Space == "" && a.Name.Local == "xmlns" {
			prefix = ""
			hasNS = true
		} else if a.Name.Space == "" && strings.HasPrefix(a.Name.Local, "xmlns:") {
			prefix = strings.TrimPrefix(a.Name.Local, "xmlns:")
			hasNS = true
		}
		if hasNS {
			if nsCopy == nil {
				nsCopy = make(map[string]string, len(parentNS)+4)
				maps.Copy(nsCopy, parentNS)
			}
			nsCopy[prefix] = strings.TrimSpace(a.Value)
		}
	}
	effNS := parentNS
	if nsCopy != nil {
		effNS = nsCopy
	}

	attrs := make(map[string]string, len(raw.Attrs))
	for _, a := range raw.Attrs {
		if a.Name.Space == "xmlns" || (a.Name.Space == "" && (a.Name.Local == "xmlns" || strings.HasPrefix(a.Name.Local, "xmlns:"))) {
			continue
		}
		attrs[strings.ToLower(a.Name.Local)] = a.Value
	}

	node := &xsdASTNode{
		local: strings.ToLower(cleanXMLPrefix(raw.XMLName.Local)),
		attrs: attrs,
		nsMap: effNS,
	}
	if len(raw.Nodes) > 0 {
		node.children = make([]*xsdASTNode, 0, len(raw.Nodes))
		for i := range raw.Nodes {
			if childAST := buildXSDAST(&raw.Nodes[i], effNS); childAST != nil {
				node.children = append(node.children, childAST)
			}
		}
	}
	return node
}

func assignBucketRecursive(n *xsdASTNode, b *xsdSchemaBucket) {
	n.bucket = b
	for _, ch := range n.children {
		assignBucketRecursive(ch, b)
	}
}

func cleanXMLPrefix(name string) string {
	if i := strings.IndexByte(name, ':'); i >= 0 {
		return name[i+1:]
	}
	return name
}

func resolveQNameWithDefault(nsMap map[string]string, qname, fallbackNS string) xsdElementRef {
	q := strings.TrimSpace(qname)
	if q == "" {
		return xsdElementRef{}
	}
	if i := strings.IndexByte(q, ':'); i >= 0 {
		prefix := q[:i]
		local := q[i+1:]
		ns := nsMap[prefix]
		if ns == "" {
			ns = fallbackNS
		}
		return xsdElementRef{local: local, ns: ns}
	}
	ns := nsMap[""]
	if ns == "" {
		ns = fallbackNS
	}
	return xsdElementRef{local: q, ns: ns}
}

func (idx *XSDPathIndex) lookupDefinition(kind, qname string, ctxNode *xsdASTNode, curBucket *xsdSchemaBucket) (*xsdASTNode, *xsdSchemaBucket) {
	if idx == nil || strings.TrimSpace(qname) == "" {
		return nil, nil
	}
	var nsMap map[string]string
	if ctxNode != nil {
		nsMap = ctxNode.nsMap
	}
	fallbackNS := ""
	if curBucket != nil {
		fallbackNS = curBucket.tns
	}
	ref := resolveQNameWithDefault(nsMap, qname, fallbackNS)
	lName := strings.ToLower(ref.local)

	lookupInBucket := func(b *xsdSchemaBucket) *xsdASTNode {
		if b == nil {
			return nil
		}
		switch kind {
		case "element":
			return b.elements[lName]
		case "complextype":
			return b.complexTypes[lName]
		case "group":
			return b.groups[lName]
		case "attrgroup":
			return b.attrGroups[lName]
		}
		return nil
	}

	// 1. Exact target namespace match
	if ref.ns != "" {
		if b := idx.schemasByNS[ref.ns]; b != nil {
			if n := lookupInBucket(b); n != nil {
				return n, b
			}
		}
	}
	// 2. Current schema bucket
	if curBucket != nil {
		if n := lookupInBucket(curBucket); n != nil {
			return n, curBucket
		}
		// 3. Imported namespaces sorted deterministically
		if len(curBucket.importedNS) > 0 {
			imps := make([]string, 0, len(curBucket.importedNS))
			for ns := range curBucket.importedNS {
				imps = append(imps, ns)
			}
			sort.Strings(imps)
			for _, ns := range imps {
				if b := idx.schemasByNS[ns]; b != nil {
					if n := lookupInBucket(b); n != nil {
						return n, b
					}
				}
			}
		}
	}
	// 4. Deterministic fallback across all loaded schemas
	for _, ns := range idx.orderedNS {
		b := idx.schemasByNS[ns]
		if n := lookupInBucket(b); n != nil {
			return n, b
		}
	}
	return nil, nil
}

func (idx *XSDPathIndex) dereferenceElement(node *xsdASTNode, fallbackBucket *xsdSchemaBucket) (string, *xsdASTNode, *xsdSchemaBucket) {
	if node == nil {
		return "", nil, fallbackBucket
	}
	b := node.bucket
	if b == nil {
		b = fallbackBucket
	}
	if refQ := strings.TrimSpace(node.attrs["ref"]); refQ != "" {
		target, targetBucket := idx.lookupDefinition("element", refQ, node, b)
		_, local := splitXSDRefQName(refQ)
		if target != nil {
			if targetBucket == nil {
				targetBucket = b
			}
			if tName := strings.TrimSpace(target.attrs["name"]); tName != "" {
				local = tName
			}
			return local, target, targetBucket
		}
		return local, node, b
	}
	return strings.TrimSpace(node.attrs["name"]), node, b
}

func splitXSDRefQName(raw string) (prefix, local string) {
	if i := strings.IndexByte(raw, ':'); i >= 0 {
		return raw[:i], raw[i+1:]
	}
	return "", raw
}

func isXSDMaxOccursRepeated(val string) bool {
	trimmed := strings.TrimSpace(strings.ToLower(val))
	if trimmed == "" || trimmed == "0" || trimmed == "1" {
		return false
	}
	if trimmed == "unbounded" {
		return true
	}
	n, err := strconv.Atoi(trimmed)
	return err == nil && n > 1
}

func (idx *XSDPathIndex) resolveHandle(ref xsdElementRef) *xsdElementHandle {
	if idx == nil || ref.local == "" {
		return nil
	}
	lName := strings.ToLower(ref.local)
	if ref.ns != "" {
		if b := idx.schemasByNS[ref.ns]; b != nil {
			if el := b.elements[lName]; el != nil {
				return &xsdElementHandle{
					Name:      strings.TrimSpace(el.attrs["name"]),
					Namespace: b.tns,
					Node:      el,
					Bucket:    b,
				}
			}
		}
	}
	for _, ns := range idx.orderedNS {
		b := idx.schemasByNS[ns]
		if el := b.elements[lName]; el != nil {
			return &xsdElementHandle{
				Name:      strings.TrimSpace(el.attrs["name"]),
				Namespace: b.tns,
				Node:      el,
				Bucket:    b,
			}
		}
	}
	return nil
}

func (idx *XSDPathIndex) childrenAndAttrs(h *xsdElementHandle) *xsdChildrenAttrs {
	if idx == nil || h == nil || h.Node == nil {
		return nil
	}
	idx.mu.RLock()
	if cached, ok := idx.childrenCache[h.Node]; ok {
		idx.mu.RUnlock()
		return cached
	}
	idx.mu.RUnlock()

	_, elDef, bucket := idx.dereferenceElement(h.Node, h.Bucket)
	if elDef == nil {
		elDef = h.Node
	}
	if bucket == nil {
		bucket = h.Bucket
	}

	res := &xsdChildrenAttrs{
		attrs: make(map[string]bool, 8),
	}
	active := make(map[*xsdASTNode]bool, 8)
	seenChildIdx := make(map[string]int, 16)

	var collect func(node *xsdASTNode, curBucket *xsdSchemaBucket, contRep bool)
	collect = func(node *xsdASTNode, curBucket *xsdSchemaBucket, contRep bool) {
		if node == nil || active[node] {
			return
		}
		active[node] = true
		defer delete(active, node)

		for _, ch := range node.children {
			switch ch.local {
			case "element":
				cName, cDef, cBucket := idx.dereferenceElement(ch, curBucket)
				if cName == "" {
					continue
				}
				rep := contRep || isXSDMaxOccursRepeated(ch.attrs["maxoccurs"])
				cNS := ""
				if cBucket != nil {
					cNS = cBucket.tns
				}
				childHandle := &xsdElementHandle{
					Name:      cName,
					Namespace: cNS,
					Node:      cDef,
					Bucket:    cBucket,
				}
				lowName := strings.ToLower(cName)
				if existingIdx, exists := seenChildIdx[lowName]; exists {
					if rep {
						res.children[existingIdx].Repeated = true
					}
					continue
				}
				seenChildIdx[lowName] = len(res.children)
				res.children = append(res.children, xsdChildEdge{
					Name:      cName,
					Namespace: cNS,
					Repeated:  rep,
					Handle:    childHandle,
				})

			case "attribute":
				aName := strings.TrimSpace(ch.attrs["name"])
				if aName == "" {
					if refQ := strings.TrimSpace(ch.attrs["ref"]); refQ != "" {
						_, aName = splitXSDRefQName(refQ)
					}
				}
				if aName != "" {
					res.attrs[strings.ToLower(aName)] = true
				}

			case "attributegroup":
				if refQ := strings.TrimSpace(ch.attrs["ref"]); refQ != "" {
					if ag, agB := idx.lookupDefinition("attrgroup", refQ, ch, curBucket); ag != nil {
						collect(ag, agB, contRep)
					}
				}

			case "sequence", "choice", "all":
				nextRep := contRep || isXSDMaxOccursRepeated(ch.attrs["maxoccurs"])
				collect(ch, curBucket, nextRep)

			case "complextype", "complexcontent", "simplecontent":
				collect(ch, curBucket, contRep)

			case "group":
				if refQ := strings.TrimSpace(ch.attrs["ref"]); refQ != "" {
					if grp, gB := idx.lookupDefinition("group", refQ, ch, curBucket); grp != nil {
						nextRep := contRep || isXSDMaxOccursRepeated(ch.attrs["maxoccurs"])
						collect(grp, gB, nextRep)
					}
				} else {
					nextRep := contRep || isXSDMaxOccursRepeated(ch.attrs["maxoccurs"])
					collect(ch, curBucket, nextRep)
				}

			case "any":
				res.hasWildcard = true

			case "extension", "restriction":
				if baseQ := strings.TrimSpace(ch.attrs["base"]); baseQ != "" {
					if baseCT, bB := idx.lookupDefinition("complextype", baseQ, ch, curBucket); baseCT != nil {
						collect(baseCT, bB, contRep)
					}
				}
				collect(ch, curBucket, contRep)
			}
		}
	}

	for _, ch := range elDef.children {
		if ch.local == "complextype" {
			collect(ch, bucket, false)
		}
	}
	if typeQ := strings.TrimSpace(elDef.attrs["type"]); typeQ != "" {
		if ct, ctB := idx.lookupDefinition("complextype", typeQ, elDef, bucket); ct != nil {
			collect(ct, ctB, false)
		}
	}

	idx.mu.Lock()
	idx.childrenCache[h.Node] = res
	idx.mu.Unlock()
	return res
}

func (idx *XSDPathIndex) handleHasChildOrAttr(h *xsdElementHandle, member string) bool {
	if h == nil || strings.TrimSpace(member) == "" {
		return true
	}
	ca := idx.childrenAndAttrs(h)
	if ca == nil {
		return false
	}
	low := strings.ToLower(strings.TrimSpace(member))
	if ca.attrs[low] {
		return true
	}
	for _, ch := range ca.children {
		if strings.EqualFold(ch.Name, low) {
			return true
		}
	}
	return false
}

// ResolveOutputRoot locates the WSDL output root element handle for an operation (or unique namespace match).
func (idx *XSDPathIndex) ResolveOutputRoot(operation, preferredNS string) *xsdElementHandle {
	roots := idx.ResolveOutputRoots(operation, preferredNS)
	if len(roots) > 0 {
		return roots[0]
	}
	return nil
}

// ResolveOutputRoots returns ordered candidate WSDL output root handles for an operation.
// Candidates matching preferredNS come first (when supplied), preserving SOAP Body-before-Header order.
func (idx *XSDPathIndex) ResolveOutputRoots(operation, preferredNS string) []*xsdElementHandle {
	if idx == nil {
		return nil
	}
	var out []*xsdElementHandle
	seen := make(map[*xsdASTNode]bool, 4)
	appendRef := func(ref xsdElementRef) {
		if h := idx.resolveHandle(ref); h != nil && h.Node != nil && !seen[h.Node] {
			seen[h.Node] = true
			out = append(out, h)
		}
	}

	opClean := strings.ToLower(strings.TrimSpace(operation))
	if opClean != "" {
		refs := idx.opToOutputRoots[opClean]
		if len(refs) == 0 {
			if single, ok := idx.opToOutputRoot[opClean]; ok {
				refs = []xsdElementRef{single}
			}
		}
		if len(refs) == 0 {
			trimmed := strings.TrimSuffix(opClean, "operation")
			refs = idx.opToOutputRoots[trimmed]
			if len(refs) == 0 {
				if single, ok := idx.opToOutputRoot[trimmed]; ok {
					refs = []xsdElementRef{single}
				}
			}
		}
		if len(refs) > 0 {
			if preferredNS != "" {
				for _, ref := range refs {
					if strings.EqualFold(ref.ns, preferredNS) {
						appendRef(ref)
					}
				}
			}
			for _, ref := range refs {
				appendRef(ref)
			}
			if len(out) > 0 {
				return out
			}
		}
		// Direct match against a top-level global element name (e.g. caller passed CatalogQuoteRS)
		appendRef(xsdElementRef{local: strings.TrimSpace(operation), ns: preferredNS})
		return out
	}
	if preferredNS != "" {
		var matched []*xsdElementHandle
		for _, ref := range idx.outputRootsList {
			if strings.EqualFold(ref.ns, preferredNS) {
				if h := idx.resolveHandle(ref); h != nil && h.Node != nil {
					matched = append(matched, h)
				}
			}
		}
		if len(matched) == 1 {
			return matched
		}
	}
	if len(idx.outputRootsList) == 1 {
		appendRef(idx.outputRootsList[0])
		return out
	}
	return nil
}

// ResolveDirectChild resolves a single `/` child step against curHandle, returning exact XSD casing & list cardinality.
func (idx *XSDPathIndex) ResolveDirectChild(cur *xsdElementHandle, childName string) (XSDPathSegment, *xsdElementHandle, bool) {
	if idx == nil || cur == nil || strings.TrimSpace(childName) == "" {
		return XSDPathSegment{}, nil, false
	}
	ca := idx.childrenAndAttrs(cur)
	if ca == nil {
		return XSDPathSegment{}, nil, false
	}
	for _, ch := range ca.children {
		if strings.EqualFold(ch.Name, childName) {
			return XSDPathSegment{Name: ch.Name, Repeated: ch.Repeated}, ch.Handle, true
		}
	}
	return XSDPathSegment{}, nil, false
}

// ResolveMidDescendant expands a mid-path `//targetName` starting from cur using XSD document-order DFS.
func (idx *XSDPathIndex) ResolveMidDescendant(cur *xsdElementHandle, targetName, targetNS, nextMember string) ([]XSDPathSegment, *xsdElementHandle, bool) {
	segs, h, ok, _ := idx.ResolveMidDescendantWithWildcard(cur, targetName, targetNS, nextMember)
	return segs, h, ok
}

// ResolveMidDescendantWithWildcard expands a mid-path `//targetName` and reports whether traversal crossed an <xs:any> wildcard.
func (idx *XSDPathIndex) ResolveMidDescendantWithWildcard(cur *xsdElementHandle, targetName, targetNS, nextMember string) ([]XSDPathSegment, *xsdElementHandle, bool, bool) {
	if idx == nil || cur == nil || strings.TrimSpace(targetName) == "" {
		return nil, nil, false, false
	}
	return idx.findDocOrder(cur, targetName, targetNS, nextMember, 16)
}

// ResolveLeadingDescendant anchors and expands a leading `//targetName` from the WSDL output root element.
func (idx *XSDPathIndex) ResolveLeadingDescendant(operation, targetName, targetNS, nextMember string) ([]XSDPathSegment, *xsdElementHandle, bool) {
	segs, h, ok, _ := idx.ResolveLeadingDescendantWithWildcard(operation, targetName, targetNS, nextMember)
	return segs, h, ok
}

// ResolveLeadingDescendantWithWildcard anchors and expands a leading `//targetName` and reports if <xs:any> open-content was encountered.
func (idx *XSDPathIndex) ResolveLeadingDescendantWithWildcard(operation, targetName, targetNS, nextMember string) ([]XSDPathSegment, *xsdElementHandle, bool, bool) {
	if idx == nil || strings.TrimSpace(targetName) == "" {
		return nil, nil, false, false
	}

	var candidates []*xsdElementHandle
	seenRoot := make(map[*xsdASTNode]bool, 8)
	addCandidate := func(h *xsdElementHandle) {
		if h != nil && h.Node != nil && !seenRoot[h.Node] {
			seenRoot[h.Node] = true
			candidates = append(candidates, h)
		}
	}

	if strings.TrimSpace(operation) != "" {
		for _, h := range idx.ResolveOutputRoots(operation, targetNS) {
			addCandidate(h)
		}
	} else {
		if targetNS != "" {
			for _, ref := range idx.outputRootsList {
				if strings.EqualFold(ref.ns, targetNS) {
					addCandidate(idx.resolveHandle(ref))
				}
			}
			if b := idx.schemasByNS[targetNS]; b != nil {
				if el := b.elements[strings.ToLower(targetName)]; el != nil {
					addCandidate(&xsdElementHandle{
						Name:      strings.TrimSpace(el.attrs["name"]),
						Namespace: b.tns,
						Node:      el,
						Bucket:    b,
					})
				}
			}
		} else {
			for _, ref := range idx.outputRootsList {
				addCandidate(idx.resolveHandle(ref))
			}
		}
	}

	sawWildcard := false
	for _, root := range candidates {
		if strings.EqualFold(root.Name, targetName) {
			if nextMember == "" || idx.handleHasChildOrAttr(root, nextMember) {
				return []XSDPathSegment{{Name: root.Name, Repeated: false}}, root, true, false
			}
		}
		if subSegs, subHandle, ok, wild := idx.findDocOrder(root, targetName, targetNS, nextMember, 16); ok {
			full := make([]XSDPathSegment, 0, 1+len(subSegs))
			full = append(full, XSDPathSegment{Name: root.Name, Repeated: false})
			full = append(full, subSegs...)
			return full, subHandle, true, wild
		} else if wild {
			sawWildcard = true
		}
	}

	// Strict Honest Option A for <xs:any>: only resolve across open-content wildcard if caller supplied an explicit targetNS
	// and that exact targetNS defines an unambiguous top-level global element with matching name (and child/attr if given).
	if sawWildcard && targetNS != "" {
		if b := idx.schemasByNS[targetNS]; b != nil {
			if el := b.elements[strings.ToLower(targetName)]; el != nil {
				h := &xsdElementHandle{
					Name:      strings.TrimSpace(el.attrs["name"]),
					Namespace: b.tns,
					Node:      el,
					Bucket:    b,
				}
				if nextMember == "" || idx.handleHasChildOrAttr(h, nextMember) {
					return []XSDPathSegment{{Name: h.Name, Repeated: false}}, h, true, true
				}
			}
		}
	}

	return nil, nil, false, sawWildcard
}

func (idx *XSDPathIndex) findDocOrder(start *xsdElementHandle, targetName, targetNS, nextMember string, maxDepth int) ([]XSDPathSegment, *xsdElementHandle, bool, bool) {
	if idx == nil || start == nil || maxDepth <= 0 {
		return nil, nil, false, false
	}
	activeTypes := make(map[string]bool, maxDepth)
	sawWildcard := false
	var dfs func(cur *xsdElementHandle, depth int, prefix []XSDPathSegment) ([]XSDPathSegment, *xsdElementHandle, bool)
	dfs = func(cur *xsdElementHandle, depth int, prefix []XSDPathSegment) ([]XSDPathSegment, *xsdElementHandle, bool) {
		if depth >= maxDepth || cur == nil {
			return nil, nil, false
		}
		ca := idx.childrenAndAttrs(cur)
		if ca == nil {
			return nil, nil, false
		}
		if ca.hasWildcard {
			sawWildcard = true
		}
		for _, ch := range ca.children {
			nextPath := append(prefix, XSDPathSegment{Name: ch.Name, Repeated: ch.Repeated})
			if strings.EqualFold(ch.Name, targetName) {
				if nextMember == "" || idx.handleHasChildOrAttr(ch.Handle, nextMember) {
					out := make([]XSDPathSegment, len(nextPath))
					copy(out, nextPath)
					return out, ch.Handle, true
				}
			}
			_, cDef, cBucket := idx.dereferenceElement(ch.Handle.Node, ch.Handle.Bucket)
			typeKey := ""
			if cBucket != nil {
				typeKey = cBucket.tns + "|"
			}
			if cDef != nil {
				if t := strings.TrimSpace(cDef.attrs["type"]); t != "" {
					typeKey += strings.ToLower(t)
				} else {
					typeKey += strings.ToLower(ch.Name)
				}
			} else {
				typeKey += strings.ToLower(ch.Name)
			}
			if activeTypes[typeKey] {
				continue
			}
			activeTypes[typeKey] = true
			if resPath, resHandle, ok := dfs(ch.Handle, depth+1, nextPath); ok {
				delete(activeTypes, typeKey)
				return resPath, resHandle, true
			}
			delete(activeTypes, typeKey)
		}
		return nil, nil, false
	}
	segs, h, ok := dfs(start, 0, nil)
	return segs, h, ok, sawWildcard
}
