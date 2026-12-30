package xmleval

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"strings"
)

// XMLNode represents a node in an XML DOM tree preserving tags, attributes, and hierarchy.
type XMLNode struct {
	XMLName  xml.Name
	Attrs    []xml.Attr
	Content  string
	Children []*XMLNode
}

// MarshalXML encodes the XMLNode tree recursively into valid XML.
func (n *XMLNode) MarshalXML(e *xml.Encoder, start xml.StartElement) error {
	start.Name = n.XMLName
	start.Attr = n.Attrs

	if err := e.EncodeToken(start); err != nil {
		return err
	}

	if n.Content != "" && len(n.Children) == 0 {
		if err := e.EncodeToken(xml.CharData(n.Content)); err != nil {
			return err
		}
	}

	for _, child := range n.Children {
		childStart := xml.StartElement{Name: child.XMLName, Attr: child.Attrs}
		if err := child.MarshalXML(e, childStart); err != nil {
			return err
		}
	}

	return e.EncodeToken(start.End())
}

// ToXML serializes the XMLNode back into indented XML bytes with standard XML header.
func (n *XMLNode) ToXML() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString(xml.Header)
	enc := xml.NewEncoder(&buf)
	enc.Indent("", "  ")

	start := xml.StartElement{Name: n.XMLName, Attr: n.Attrs}
	if err := n.MarshalXML(enc, start); err != nil {
		return nil, fmt.Errorf("failed to encode XML node: %w", err)
	}
	if err := enc.Flush(); err != nil {
		return nil, fmt.Errorf("failed to flush XML encoder: %w", err)
	}
	return buf.Bytes(), nil
}

// ToFragmentXML serializes the XMLNode into indented XML bytes without the XML header.
func (n *XMLNode) ToFragmentXML() ([]byte, error) {
	var buf bytes.Buffer
	enc := xml.NewEncoder(&buf)
	enc.Indent("", "  ")

	start := xml.StartElement{Name: n.XMLName, Attr: n.Attrs}
	if err := n.MarshalXML(enc, start); err != nil {
		return nil, fmt.Errorf("failed to encode XML fragment: %w", err)
	}
	if err := enc.Flush(); err != nil {
		return nil, fmt.Errorf("failed to flush XML encoder: %w", err)
	}
	return buf.Bytes(), nil
}

// ToNormalizedValue converts an already-parsed XMLNode subtree directly into the normalized
// Go map/scalar representation used by CEL evaluation without re-encoding or re-parsing XML bytes.
func (n *XMLNode) ToNormalizedValue() any {
	if n == nil {
		return nil
	}

	var validAttrs []xml.Attr
	for _, a := range n.Attrs {
		if strings.EqualFold(a.Name.Space, "xmlns") {
			continue
		}
		local := cleanLocalName(a.Name.Local)
		if strings.EqualFold(local, "xmlns") || strings.HasPrefix(strings.ToLower(local), "xmlns:") {
			continue
		}
		validAttrs = append(validAttrs, xml.Attr{Name: xml.Name{Local: local}, Value: a.Value})
	}

	hasChildren := len(n.Children) > 0
	hasAttrs := len(validAttrs) > 0
	textVal := strings.TrimSpace(n.Content)

	if !hasChildren && !hasAttrs {
		return parseScalarValue(textVal)
	}

	result := make(map[string]any, len(validAttrs)*2+len(n.Children)+3)
	for _, a := range validAttrs {
		val := parseScalarValue(a.Value)
		result["@"+a.Name.Local] = val
		result[a.Name.Local] = val
	}

	if textVal != "" {
		parsedText := parseScalarValue(textVal)
		if _, exists := result["value"]; !exists {
			result["value"] = parsedText
		}
		if _, exists := result["Value"]; !exists {
			result["Value"] = parsedText
		}
		result["#text"] = parsedText
	}

	if hasChildren {
		grouped := make(map[string][]any, len(n.Children))
		for _, child := range n.Children {
			cName := cleanLocalName(child.XMLName.Local)
			grouped[cName] = append(grouped[cName], child.ToNormalizedValue())
		}
		for k, vList := range grouped {
			if len(vList) == 1 {
				result[k] = vList[0]
			} else {
				result[k] = vList
			}
		}
	}

	return result
}

// ParseXMLDOM parses raw XML bytes into a navigable XMLNode DOM tree.
func ParseXMLDOM(data []byte) (*XMLNode, error) {
	decoder := xml.NewDecoder(bytes.NewReader(data))
	var root *XMLNode
	var stack []*XMLNode

	for {
		token, err := decoder.Token()
		if err != nil {
			if err == io.EOF {
				break
			}
			return nil, fmt.Errorf("XML parse error: %w", err)
		}

		switch tok := token.(type) {
		case xml.StartElement:
			var attrs []xml.Attr
			for _, a := range tok.Attr {
				cleanAttr := a
				if a.Name.Space == "xmlns" {
					cleanAttr.Name = xml.Name{Local: "xmlns:" + a.Name.Local}
				} else if a.Name.Space != "" && a.Name.Local != "" {
					cleanAttr.Name = xml.Name{Local: a.Name.Local}
				}
				attrs = append(attrs, cleanAttr)
			}
			node := &XMLNode{
				XMLName: xml.Name{Local: tok.Name.Local},
				Attrs:   attrs,
			}
			if len(stack) > 0 {
				parent := stack[len(stack)-1]
				parent.Children = append(parent.Children, node)
			} else if root == nil {
				root = node
			}
			stack = append(stack, node)

		case xml.CharData:
			trimmed := strings.TrimSpace(string(tok))
			if trimmed != "" && len(stack) > 0 {
				current := stack[len(stack)-1]
				if current.Content != "" {
					current.Content += " " + trimmed
				} else {
					current.Content = trimmed
				}
			}

		case xml.EndElement:
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		}
	}

	if root == nil {
		return nil, fmt.Errorf("empty XML document")
	}

	return root, nil
}

// FilterCollectionInDOM traverses to the collection designated by collectionPath (e.g. "PricedItineraries.PricedItinerary")
// and prunes elements for which predicate(childNode) returns false.
func FilterCollectionInDOM(root *XMLNode, collectionPath string, predicate func(childNode *XMLNode) (bool, error)) error {
	pathParts := strings.Split(collectionPath, ".")
	var cleanParts []string
	for _, p := range pathParts {
		p = strings.TrimSpace(p)
		if p != "" {
			cleanParts = append(cleanParts, cleanLocalName(p))
		}
	}

	if len(cleanParts) == 0 {
		return fmt.Errorf("collection path cannot be empty")
	}

	// If the first part matches the root node, skip it to allow both qualified and unqualified paths
	if cleanLocalName(root.XMLName.Local) == cleanParts[0] && len(cleanParts) > 1 {
		cleanParts = cleanParts[1:]
	}

	return pruneDOMRecursive(root, cleanParts, predicate)
}

func pruneDOMRecursive(current *XMLNode, path []string, predicate func(childNode *XMLNode) (bool, error)) error {
	if len(path) == 0 {
		return nil
	}

	targetName := path[0]

	// Target element to prune
	if len(path) == 1 {
		hasTarget := false
		for _, child := range current.Children {
			if cleanLocalName(child.XMLName.Local) == targetName {
				hasTarget = true
				break
			}
		}

		if hasTarget {
			var filtered []*XMLNode
			for _, child := range current.Children {
				if cleanLocalName(child.XMLName.Local) == targetName {
					keep, err := predicate(child)
					if err != nil {
						return err
					}
					if keep {
						filtered = append(filtered, child)
					}
				} else {
					filtered = append(filtered, child)
				}
			}
			current.Children = filtered
			return nil
		}

		// If no direct child matched, search descendants
		for _, child := range current.Children {
			if err := pruneDOMRecursive(child, path, predicate); err != nil {
				return err
			}
		}
		return nil
	}

	// Intermediate path navigation
	matched := false
	for _, child := range current.Children {
		if cleanLocalName(child.XMLName.Local) == targetName {
			matched = true
			if err := pruneDOMRecursive(child, path[1:], predicate); err != nil {
				return err
			}
		}
	}

	// If no child matched intermediate path segment, search descendants
	if !matched {
		for _, child := range current.Children {
			if err := pruneDOMRecursive(child, path, predicate); err != nil {
				return err
			}
		}
	}

	return nil
}
