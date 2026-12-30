package celqueryengine_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/e-component/cel-queryengine/selectors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestXSDPathResolver_MultiPartWSDL_ChameleonInclude_Depth12_And_StrictAny(t *testing.T) {
	var deepOpen, deepClose strings.Builder
	for i := 1; i <= 11; i++ {
		fmt.Fprintf(&deepOpen, `<xs:element name="Wrap%d"><xs:complexType><xs:sequence>`, i)
	}
	deepOpen.WriteString(`<xs:element name="DeepLeaf"><xs:complexType><xs:attribute name="code" type="xs:string"/></xs:complexType></xs:element>`)
	for i := 1; i <= 11; i++ {
		deepClose.WriteString(`</xs:sequence></xs:complexType></xs:element>`)
	}

	bundleMap := map[string]any{
		"isBundle":   true,
		"entrypoint": "catalog.wsdl",
		"files": map[string]string{
			"catalog.wsdl":                 `<wsdl:definitions xmlns:wsdl="http://schemas.xmlsoap.org/wsdl/" xmlns:soap="http://schemas.xmlsoap.org/wsdl/soap/" xmlns:eb="http://www.ebxml.org/namespaces/messageHeader" xmlns:wsse="http://schemas.xmlsoap.org/ws/2002/12/secext" xmlns:cat="https://example.com/schemas/catalog/v1" xmlns:cust="https://example.com/schemas/customer/v1" xmlns:tns="https://example.com/websvc" targetNamespace="https://example.com/websvc"><wsdl:message name="CatalogOutput"><wsdl:part name="header" element="eb:MessageHeader"/><wsdl:part name="header2" element="wsse:Security"/><wsdl:part name="body" element="cat:CatalogQuoteRS"/></wsdl:message><wsdl:message name="CustomerOutput"><wsdl:part name="header" element="eb:MessageHeader"/><wsdl:part name="body" element="cust:CustomerDetailsRS"/></wsdl:message><wsdl:portType name="CatalogPort"><wsdl:operation name="CatalogSearchRQ"><wsdl:output message="tns:CatalogOutput"/></wsdl:operation><wsdl:operation name="CustomerDetailsRQ"><wsdl:output message="tns:CustomerOutput"/></wsdl:operation></wsdl:portType><wsdl:binding name="CatalogBinding" type="tns:CatalogPort"><wsdl:operation name="CatalogSearchRQ"><wsdl:output><soap:header message="tns:CatalogOutput" part="header" use="literal"/><soap:header message="tns:CatalogOutput" part="header2" use="literal"/><soap:body parts="body" use="literal"/></wsdl:output></wsdl:operation><wsdl:operation name="CustomerDetailsRQ"><wsdl:output><soap:body parts="body" use="literal"/></wsdl:output></wsdl:operation></wsdl:binding></wsdl:definitions>`,
			"msg-header.xsd":               `<xs:schema xmlns:xs="http://www.w3.org/2001/XMLSchema" targetNamespace="http://www.ebxml.org/namespaces/messageHeader" elementFormDefault="qualified"><xs:element name="MessageHeader"><xs:complexType><xs:sequence><xs:element name="ConversationId" type="xs:string"/></xs:sequence></xs:complexType></xs:element></xs:schema>`,
			"wsse.xsd":                     `<xs:schema xmlns:xs="http://www.w3.org/2001/XMLSchema" targetNamespace="http://schemas.xmlsoap.org/ws/2002/12/secext" elementFormDefault="qualified"><xs:element name="Security"><xs:complexType><xs:sequence><xs:element name="BinarySecurityToken" type="xs:string"/><xs:element name="SessionToken" type="xs:string"/></xs:sequence></xs:complexType></xs:element></xs:schema>`,
			"catalog.xsd":                  fmt.Sprintf(`<xs:schema xmlns:xs="http://www.w3.org/2001/XMLSchema" targetNamespace="https://example.com/schemas/catalog/v1" elementFormDefault="qualified"><xs:element name="CatalogQuoteRS"><xs:complexType><xs:sequence><xs:element name="QuoteOptions"><xs:complexType><xs:sequence><xs:element name="QuoteOption" maxOccurs="unbounded"><xs:complexType><xs:sequence><xs:element name="OrderLine" maxOccurs="unbounded"><xs:complexType><xs:attribute name="ArrivalDateTime" type="xs:string"/></xs:complexType></xs:element></xs:sequence></xs:complexType></xs:element></xs:sequence></xs:complexType></xs:element>%s%s</xs:sequence></xs:complexType></xs:element></xs:schema>`, deepOpen.String(), deepClose.String()),
			"customer.xsd":                 `<xs:schema xmlns:xs="http://www.w3.org/2001/XMLSchema" targetNamespace="https://example.com/schemas/customer/v1" elementFormDefault="qualified"><xs:include schemaLocation="built-ins/PriceQuoteInfo.xsd"/><xs:element name="CustomerDetailsRS"><xs:complexType><xs:sequence><xs:element name="OrderRef"><xs:complexType><xs:attribute name="ID" type="xs:string"/></xs:complexType></xs:element><xs:element name="PriceQuoteInfo" type="PriceQuoteType" minOccurs="0"/><xs:element name="Ext" minOccurs="0"><xs:complexType><xs:sequence><xs:any minOccurs="0"/></xs:sequence></xs:complexType></xs:element></xs:sequence></xs:complexType></xs:element></xs:schema>`,
			"built-ins/PriceQuoteInfo.xsd": `<xs:schema xmlns:xs="http://www.w3.org/2001/XMLSchema" elementFormDefault="qualified"><xs:complexType name="PriceQuoteType"><xs:sequence><xs:element name="Summary"><xs:complexType><xs:sequence><xs:element name="NameAssociation"><xs:complexType><xs:attribute name="firstName" type="xs:string"/></xs:complexType></xs:element></xs:sequence></xs:complexType></xs:element></xs:sequence></xs:complexType></xs:schema>`,
		},
	}
	bundleBytes, err := json.Marshal(bundleMap)
	require.NoError(t, err)
	contractBundle := string(bundleBytes)

	idx := selectors.BuildXSDPathIndex(contractBundle)
	require.NotNil(t, idx)

	// 1. Must-PASS: SOAP Body selected over preceding eb:MessageHeader & wsse:Security parts
	rBody, err := selectors.CompileSelectorToCEL(
		"declare namespace cat='https://example.com/schemas/catalog/v1';\n//cat:QuoteOptions/cat:QuoteOption[1]//cat:OrderLine/@ArrivalDateTime",
		selectors.Options{
			Dialect:         selectors.DialectXPath,
			RootAlias:       "step_cat",
			XSDIndex:        idx,
			SourceOperation: "CatalogSearchRQ",
		},
	)
	require.NoError(t, err)
	assert.Empty(t, rBody.Warnings)
	assert.Equal(t,
		"step_cat.CatalogQuoteRS.QuoteOptions.QuoteOption[0].OrderLine[0].ArrivalDateTime",
		rBody.Expression,
	)

	// 2. Must-PASS: SOAP Header part STILL resolves when queried with its header namespace
	rHdr, err := selectors.CompileSelectorToCEL(
		"declare namespace wsse='http://schemas.xmlsoap.org/ws/2002/12/secext';\n//wsse:SessionToken",
		selectors.Options{
			Dialect:         selectors.DialectXPath,
			RootAlias:       "step_cat",
			XSDIndex:        idx,
			SourceOperation: "CatalogSearchRQ",
		},
	)
	require.NoError(t, err)
	assert.Empty(t, rHdr.Warnings)
	assert.Equal(t, "step_cat.Security.SessionToken", rHdr.Expression)

	// 3. Must-PASS: Depth-12 nested path expands cleanly (previously stopped at maxDepth=8)
	rDeep, err := selectors.CompileSelectorToCEL(
		"declare namespace cat='https://example.com/schemas/catalog/v1';\n//cat:DeepLeaf/@code",
		selectors.Options{
			Dialect:         selectors.DialectXPath,
			RootAlias:       "step_cat",
			XSDIndex:        idx,
			SourceOperation: "CatalogSearchRQ",
		},
	)
	require.NoError(t, err)
	assert.Empty(t, rDeep.Warnings)
	assert.Contains(t, rDeep.Expression, "Wrap11.DeepLeaf.code")

	// 4. Must-PASS: Chameleon <xs:include> without targetNamespace inherits parent namespace
	rChameleon, err := selectors.CompileSelectorToCEL(
		"declare namespace cust='https://example.com/schemas/customer/v1';\n//cust:Summary/cust:NameAssociation/@firstName",
		selectors.Options{
			Dialect:         selectors.DialectXPath,
			RootAlias:       "step_cust",
			XSDIndex:        idx,
			SourceOperation: "CustomerDetailsRQ",
		},
	)
	require.NoError(t, err)
	assert.Empty(t, rChameleon.Warnings)
	assert.Equal(t, "step_cust.CustomerDetailsRS.PriceQuoteInfo.Summary.NameAssociation.firstName", rChameleon.Expression)

	// 5. Must-FAIL / Option A Honest Warning: Unresolvable descendant across <xs:any> reports open-content wildcard cleanly
	rAny, err := selectors.CompileSelectorToCEL(
		"//UnknownInjectedElement/@val",
		selectors.Options{
			Dialect:         selectors.DialectXPath,
			RootAlias:       "step_cust",
			XSDIndex:        idx,
			SourceOperation: "CustomerDetailsRQ",
		},
	)
	require.NoError(t, err)
	assert.Equal(t, "step_cust.UnknownInjectedElement.val", rAny.Expression)
	require.NotEmpty(t, rAny.Warnings)
	assert.Contains(t, rAny.Warnings[0], "open-content <xs:any>")
}
