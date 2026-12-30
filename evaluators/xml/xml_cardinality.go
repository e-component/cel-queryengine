package xmleval

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"sort"
	"strconv"
	"strings"

	"github.com/e-component/cel-queryengine/celext"
)

// XMLCardinalitySchema describes WSDL/XSD elements whose maxOccurs > 1 (or "unbounded")
// so single-occurrence and zero-occurrence XML payloads normalize consistently as lists.
type XMLCardinalitySchema struct {
	// RepeatedChildrenByParent maps parent local element name -> set of repeated child local element names (exact XSD casing).
	RepeatedChildrenByParent map[string]map[string]bool
	// RepeatedPaths maps "Parent.Child" pairs for consumer inspection and diagnostics.
	RepeatedPaths map[string]bool

	// byParentLower maps lower(parentName) -> childName (exact XSD casing) -> true
	byParentLower map[string]map[string]bool
}

var xmlCardinalityCache = celext.NewStringLRUCache[*XMLCardinalitySchema](64)

type xsdNode struct {
	XMLName xml.Name
	Attrs   []xml.Attr `xml:",any,attr"`
	Nodes   []xsdNode  `xml:",any"`
}

func xsdAttr(attrs []xml.Attr, name string) string {
	for _, a := range attrs {
		if strings.EqualFold(a.Name.Local, name) {
			return a.Value
		}
	}
	return ""
}

func splitXSDQName(raw string) (prefix, local string) {
	if idx := strings.IndexByte(raw, ':'); idx >= 0 {
		return raw[:idx], raw[idx+1:]
	}
	return "", raw
}

func isMaxOccursRepeated(maxOccurs string) bool {
	trimmed := strings.TrimSpace(strings.ToLower(maxOccurs))
	if trimmed == "" || trimmed == "0" || trimmed == "1" {
		return false
	}
	if trimmed == "unbounded" {
		return true
	}
	if n, err := strconv.Atoi(trimmed); err == nil {
		return n > 1
	}
	return false
}

// ExtractXMLCardinality parses raw WSDL/XSD XML or CEL Studio bundle JSON (`{"isBundle":true,"files":{...}}`)
// and returns an immutable cached XMLCardinalitySchema describing all repeated elements (`maxOccurs > 1`).
// Returns nil if contractContent does not contain XML/XSD definitions.
func ExtractXMLCardinality(contractContent string) *XMLCardinalitySchema {
	trimmed := strings.TrimSpace(contractContent)
	if trimmed == "" {
		return nil
	}
	if !strings.HasPrefix(trimmed, "<") && !strings.Contains(trimmed, `"isBundle"`) {
		return nil
	}

	sum := sha256.Sum256([]byte(trimmed))
	cacheKey := hex.EncodeToString(sum[:])
	if cached, ok := xmlCardinalityCache.Get(cacheKey); ok {
		return cached
	}

	docs := extractXMLDocumentsFromContract(trimmed)
	if len(docs) == 0 {
		return nil
	}

	complexTypes := make(map[string]*xsdNode, 64)
	globalElements := make(map[string]*xsdNode, 64)
	var allElements []*xsdNode

	var indexNode func(n *xsdNode, insideSchemaRoot bool)
	indexNode = func(n *xsdNode, insideSchemaRoot bool) {
		local := strings.ToLower(n.XMLName.Local)
		switch local {
		case "schema":
			insideSchemaRoot = true
		case "complextype":
			if name := strings.TrimSpace(xsdAttr(n.Attrs, "name")); name != "" {
				key := strings.ToLower(name)
				if _, exists := complexTypes[key]; !exists {
					complexTypes[key] = n
				}
			}
		case "element":
			allElements = append(allElements, n)
			if insideSchemaRoot {
				if name := strings.TrimSpace(xsdAttr(n.Attrs, "name")); name != "" {
					key := strings.ToLower(name)
					if _, exists := globalElements[key]; !exists || len(n.Nodes) > 0 || xsdAttr(n.Attrs, "type") != "" {
						globalElements[key] = n
					}
				}
			}
		}
		for i := range n.Nodes {
			childLocal := strings.ToLower(n.Nodes[i].XMLName.Local)
			// Track direct top-level elements under <schema> as globalElements; nested elements keep parent context.
			childGlobal := insideSchemaRoot && local == "schema"
			if childGlobal && childLocal == "element" {
				if name := strings.TrimSpace(xsdAttr(n.Nodes[i].Attrs, "name")); name != "" {
					key := strings.ToLower(name)
					if _, exists := globalElements[key]; !exists || len(n.Nodes[i].Nodes) > 0 || xsdAttr(n.Nodes[i].Attrs, "type") != "" {
						globalElements[key] = &n.Nodes[i]
					}
				}
			}
			indexNode(&n.Nodes[i], childGlobal)
		}
	}

	for _, docBytes := range docs {
		dec := xml.NewDecoder(bytes.NewReader(docBytes))
		var root xsdNode
		if err := dec.Decode(&root); err != nil {
			continue
		}
		indexNode(&root, strings.EqualFold(root.XMLName.Local, "schema"))
	}

	if len(allElements) == 0 && len(complexTypes) == 0 {
		return nil
	}

	schema := &XMLCardinalitySchema{
		RepeatedChildrenByParent: make(map[string]map[string]bool),
		RepeatedPaths:            make(map[string]bool),
		byParentLower:            make(map[string]map[string]bool),
	}

	recordRepeated := func(parentName, childName string) {
		if parentName == "" || childName == "" {
			return
		}
		if schema.RepeatedChildrenByParent[parentName] == nil {
			schema.RepeatedChildrenByParent[parentName] = make(map[string]bool)
		}
		schema.RepeatedChildrenByParent[parentName][childName] = true
		pLower := strings.ToLower(parentName)
		if schema.byParentLower[pLower] == nil {
			schema.byParentLower[pLower] = make(map[string]bool)
		}
		schema.byParentLower[pLower][childName] = true
		schema.RepeatedPaths[parentName+"."+childName] = true
	}

	var collectComplexChildren func(parentElemName string, node *xsdNode, containerRepeated bool, active map[*xsdNode]bool)
	collectComplexChildren = func(parentElemName string, node *xsdNode, containerRepeated bool, active map[*xsdNode]bool) {
		if node == nil || active[node] {
			return
		}
		active[node] = true
		defer delete(active, node)

		for i := range node.Nodes {
			child := &node.Nodes[i]
			local := strings.ToLower(child.XMLName.Local)
			switch local {
			case "element":
				childName := strings.TrimSpace(xsdAttr(child.Attrs, "name"))
				if ref := strings.TrimSpace(xsdAttr(child.Attrs, "ref")); ref != "" && childName == "" {
					_, childName = splitXSDQName(ref)
				}
				elemRep := containerRepeated || isMaxOccursRepeated(xsdAttr(child.Attrs, "maxOccurs"))
				if elemRep && childName != "" {
					recordRepeated(parentElemName, childName)
				}
			case "sequence", "choice", "all":
				nextRep := containerRepeated || isMaxOccursRepeated(xsdAttr(child.Attrs, "maxOccurs"))
				collectComplexChildren(parentElemName, child, nextRep, active)
			case "complextype", "complexcontent":
				collectComplexChildren(parentElemName, child, containerRepeated, active)
			case "extension":
				if baseType := strings.TrimSpace(xsdAttr(child.Attrs, "base")); baseType != "" {
					_, baseLocal := splitXSDQName(baseType)
					if baseCT := complexTypes[strings.ToLower(baseLocal)]; baseCT != nil {
						collectComplexChildren(parentElemName, baseCT, containerRepeated, active)
					}
				}
				collectComplexChildren(parentElemName, child, containerRepeated, active)
			}
		}
	}

	for _, el := range allElements {
		elName := strings.TrimSpace(xsdAttr(el.Attrs, "name"))
		if elName == "" {
			if ref := strings.TrimSpace(xsdAttr(el.Attrs, "ref")); ref != "" {
				_, elName = splitXSDQName(ref)
				if target := globalElements[strings.ToLower(elName)]; target != nil {
					el = target
				}
			}
		}
		if elName == "" {
			continue
		}

		active := make(map[*xsdNode]bool, 8)
		for i := range el.Nodes {
			if strings.EqualFold(el.Nodes[i].XMLName.Local, "complexType") {
				collectComplexChildren(elName, &el.Nodes[i], false, active)
			}
		}
		if typeAttr := strings.TrimSpace(xsdAttr(el.Attrs, "type")); typeAttr != "" {
			_, typeLocal := splitXSDQName(typeAttr)
			if ct := complexTypes[strings.ToLower(typeLocal)]; ct != nil {
				collectComplexChildren(elName, ct, false, active)
			}
		}
	}

	if len(schema.RepeatedPaths) == 0 {
		xmlCardinalityCache.Put(cacheKey, nil)
		return nil
	}
	xmlCardinalityCache.Put(cacheKey, schema)
	return schema
}

func (s *XMLCardinalitySchema) repeatedChildrenFor(parentName string) map[string]bool {
	if s == nil || parentName == "" {
		return nil
	}
	if m := s.RepeatedChildrenByParent[parentName]; len(m) > 0 {
		return m
	}
	return s.byParentLower[strings.ToLower(parentName)]
}

func (s *XMLCardinalitySchema) isChildRepeated(parentName, childName string) bool {
	children := s.repeatedChildrenFor(parentName)
	if len(children) == 0 {
		return false
	}
	if children[childName] {
		return true
	}
	for repChild := range children {
		if strings.EqualFold(repChild, childName) {
			return true
		}
	}
	return false
}

func extractXMLDocumentsFromContract(contractContent string) [][]byte {
	trimmed := strings.TrimSpace(contractContent)
	if strings.HasPrefix(trimmed, "<") {
		return [][]byte{[]byte(trimmed)}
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
			docs := make([][]byte, 0, len(names))
			for _, name := range names {
				content := strings.TrimSpace(bundle.Files[name])
				if strings.HasPrefix(content, "<") {
					docs = append(docs, []byte(content))
				}
			}
			return docs
		}
	}
	return nil
}
