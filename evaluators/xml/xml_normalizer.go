package xmleval

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// NormalizeXML parses an XML byte payload into a normalized Go map/slice structure suitable for CEL evaluation.
// It strips XML namespace prefixes, normalizes attributes, and automatically converts repeated tags into slices.
func NormalizeXML(data []byte) (any, error) {
	return NormalizeXMLWithSchema(data, nil)
}

// NormalizeXMLWithContract parses XML while applying WSDL/XSD `maxOccurs > 1` list cardinality extracted
// from contractContent (raw WSDL/XSD or CEL Studio contract bundle JSON).
func NormalizeXMLWithContract(data []byte, contractContent string) (any, error) {
	schema := ExtractXMLCardinality(contractContent)
	return NormalizeXMLWithSchema(data, schema)
}

// NormalizeXMLWithSchema parses XML and enforces list cardinality for every element declared repeated in schema:
// 1 occurrence becomes a 1-element slice `[]any{elem}`, and 0 occurrences on a present parent element
// materialize as an empty slice `[]any{}`.
func NormalizeXMLWithSchema(data []byte, schema *XMLCardinalitySchema) (any, error) {
	decoder := xml.NewDecoder(bytes.NewReader(data))
	return parseXMLNodeWithSchema(decoder, nil, schema)
}

type xmlElement struct {
	name       string
	attributes map[string]string
	children   map[string][]any
	text       strings.Builder
}

func parseXMLNodeWithSchema(decoder *xml.Decoder, startToken *xml.StartElement, schema *XMLCardinalitySchema) (any, error) {
	for {
		token, err := decoder.Token()
		if err != nil {
			if err == io.EOF {
				return nil, nil
			}
			return nil, fmt.Errorf("XML decode error: %w", err)
		}

		switch tok := token.(type) {
		case xml.StartElement:
			val, err := parseElementWithSchema(decoder, tok, schema)
			if err != nil {
				return nil, err
			}
			rootName := cleanLocalName(tok.Name.Local)
			wrapped := make(map[string]any)
			wrapped[rootName] = val
			if valMap, ok := val.(map[string]any); ok {
				for k, v := range valMap {
					if k != rootName {
						wrapped[k] = v
					}
				}
				// Also hoist SOAP Body child operation elements (e.g. SessionCreateRS, CatalogQuoteRS)
				// onto the root map so `response.SessionCreateRS`, `response.Body.SessionCreateRS`, and
				// `response.Envelope.Body.SessionCreateRS` all resolve seamlessly.
				if bodyVal, hasBody := valMap["Body"]; hasBody {
					if bodyMap, ok := bodyVal.(map[string]any); ok {
						for bk, bv := range bodyMap {
							if _, exists := wrapped[bk]; !exists {
								wrapped[bk] = bv
							}
						}
					}
				}
			}
			return wrapped, nil
		}

	}
}

func parseElementWithSchema(decoder *xml.Decoder, start xml.StartElement, schema *XMLCardinalitySchema) (any, error) {
	elemName := cleanLocalName(start.Name.Local)
	elem := &xmlElement{
		name:       elemName,
		attributes: make(map[string]string),
		children:   make(map[string][]any),
	}

	for _, attr := range start.Attr {
		if strings.EqualFold(attr.Name.Space, "xmlns") {
			continue
		}
		attrName := cleanLocalName(attr.Name.Local)
		if strings.EqualFold(attrName, "xmlns") || strings.HasPrefix(strings.ToLower(attrName), "xmlns:") {
			continue
		}
		elem.attributes[attrName] = attr.Value
	}

	for {
		token, err := decoder.Token()
		if err != nil {
			if err == io.EOF {
				break
			}
			return nil, fmt.Errorf("error reading XML token in <%s>: %w", elemName, err)
		}

		switch tok := token.(type) {
		case xml.StartElement:
			childVal, err := parseElementWithSchema(decoder, tok, schema)
			if err != nil {
				return nil, err
			}
			childName := cleanLocalName(tok.Name.Local)
			elem.children[childName] = append(elem.children[childName], childVal)

		case xml.CharData:
			trimmed := strings.TrimSpace(string(tok))
			if trimmed != "" {
				if elem.text.Len() > 0 {
					elem.text.WriteString(" ")
				}
				elem.text.WriteString(trimmed)
			}

		case xml.EndElement:
			if cleanLocalName(tok.Name.Local) == elemName {
				return finalizeElementWithSchema(elem, schema), nil
			}
		}
	}

	return finalizeElementWithSchema(elem, schema), nil
}

func finalizeElementWithSchema(elem *xmlElement, schema *XMLCardinalitySchema) any {
	hasChildren := len(elem.children) > 0
	hasAttributes := len(elem.attributes) > 0
	textVal := strings.TrimSpace(elem.text.String())
	repeatedChildren := schema.repeatedChildrenFor(elem.name)

	// Leaf element with only text and no attributes (unless schema declares this element as a container with repeated children and text is empty).
	if !hasChildren && !hasAttributes && (len(repeatedChildren) == 0 || textVal != "") {
		return parseScalarValue(textVal)
	}

	result := make(map[string]any)

	// Add attributes (flexibleStringMap in celext resolves casing & hyphen/underscore aliases without duplicating entries)
	for k, v := range elem.attributes {
		val := parseScalarValue(v)
		result["@"+k] = val
		result[k] = val
	}

	// Add text content if present alongside attributes or children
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

	// Add children (promoting single occurrences of XSD maxOccurs > 1 elements to []any slices)
	for k, vList := range elem.children {
		if len(vList) == 1 && !schema.isChildRepeated(elem.name, k) {
			result[k] = vList[0]
		} else {
			result[k] = vList
		}
	}

	// Materialize empty slice `[]any{}` for zero-occurrence repeated children on present parent containers
	for repChild := range repeatedChildren {
		found := false
		for existingKey := range result {
			if strings.EqualFold(existingKey, repChild) {
				found = true
				break
			}
		}
		if !found {
			result[repChild] = []any{}
		}
	}

	return result
}

func cleanLocalName(name string) string {
	if idx := strings.Index(name, ":"); idx != -1 {
		return name[idx+1:]
	}
	return name
}

func parseScalarValue(str string) any {
	if str == "" {
		return ""
	}
	if str == "true" || str == "TRUE" {
		return true
	}
	if str == "false" || str == "FALSE" {
		return false
	}
	if intVal, err := strconv.ParseInt(str, 10, 64); err == nil {
		return intVal
	}
	if floatVal, err := strconv.ParseFloat(str, 64); err == nil {
		return floatVal
	}
	return str
}
