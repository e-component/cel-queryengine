package celqueryengine_test

import (
	"testing"

	jsoneval "github.com/e-component/cel-queryengine/evaluators/json"
	xmleval "github.com/e-component/cel-queryengine/evaluators/xml"
	"github.com/e-component/cel-queryengine/selectors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSelectorCompiler_XPathAndJSONPath_AndLiveEvaluation(t *testing.T) {
	t.Run("JSONPath RFC 9535 filters, wildcards, negative indexing, regex & live JSON evaluation", func(t *testing.T) {
		jsonPayload := `{
			"items": [
				{"id": "A-10", "active": true, "amount": 150, "tag": "vip-gold"},
				{"id": "B-20", "active": false, "amount": 300, "tag": "std"},
				{"id": "C-30", "active": true, "amount": 80, "tag": "promo"}
			],
			"kebab-meta": {"region": "us-east-1"}
		}`

		res, err := selectors.CompileSelectorToCEL(`$.items[?(@.active == true && @.amount >= 100)].id`, selectors.Options{
			Dialect:   selectors.DialectAuto,
			RootAlias: "response",
		})
		require.NoError(t, err)
		assert.Equal(t, selectors.DialectJSONPath, res.DetectedDialect)
		assert.Equal(t, `response.items.filter(x, x.active == true && x.amount >= 100).map(x, x.id)`, res.Expression)

		out, err := jsoneval.QueryJSON(res.Expression, "response", jsonPayload)
		require.NoError(t, err)
		assert.Equal(t, []any{"A-10"}, out)

		lastRes, err := selectors.CompileSelectorToCEL(`$.items[-1].id`, selectors.Options{RootAlias: "response"})
		require.NoError(t, err)
		assert.Equal(t, `response.items[size(response.items) - 1].id`, lastRes.Expression)
		lastOut, err := jsoneval.QueryJSON(lastRes.Expression, "response", jsonPayload)
		require.NoError(t, err)
		assert.Equal(t, "C-30", lastOut)

		wildRes, err := selectors.CompileSelectorToCEL(`$.items[*].id`, selectors.Options{RootAlias: "response"})
		require.NoError(t, err)
		assert.Equal(t, `response.items.map(x, x.id)`, wildRes.Expression)
		wildOut, err := jsoneval.QueryJSON(wildRes.Expression, "response", jsonPayload)
		require.NoError(t, err)
		assert.Equal(t, []any{"A-10", "B-20", "C-30"}, wildOut)

		regexRes, err := selectors.CompileSelectorToCEL(`$.items[?(@.tag =~ /^vip-/)].id`, selectors.Options{RootAlias: "response"})
		require.NoError(t, err)
		assert.Equal(t, `response.items.filter(x, x.tag.matches("^vip-")).map(x, x.id)`, regexRes.Expression)
		regexOut, err := jsoneval.QueryJSON(regexRes.Expression, "response", jsonPayload)
		require.NoError(t, err)
		assert.Equal(t, []any{"A-10"}, regexOut)

		kebabRes, err := selectors.CompileSelectorToCEL(`$['kebab-meta'].region`, selectors.Options{RootAlias: "response"})
		require.NoError(t, err)
		kebabOut, err := jsoneval.QueryJSON(kebabRes.Expression, "response", jsonPayload)
		require.NoError(t, err)
		assert.Equal(t, "us-east-1", kebabOut)

		descRes, err := selectors.CompileSelectorToCEL(`$..items`, selectors.Options{RootAlias: "response"})
		require.NoError(t, err)
		assert.NotEmpty(t, descRes.Warnings)
	})

	t.Run("XPath 1.0/2.0 predicates, functions, last(), 1-based indexing & live XML evaluation", func(t *testing.T) {
		xmlDoc := `<Orders>
			<Item code="OK1" status="ACTIVE"><Amount>120</Amount></Item>
			<Item code="NO2" status="CANCELLED"><Amount>500</Amount></Item>
			<Item code="OK3" status="ACTIVE"><Amount>40</Amount></Item>
		</Orders>`

		res, err := selectors.CompileSelectorToCEL(`//ns:Item[@status='ACTIVE' and ns:Amount >= 100]/@code`, selectors.Options{RootAlias: "Orders"})
		require.NoError(t, err)
		assert.Equal(t, selectors.DialectXPath, res.DetectedDialect)
		assert.Equal(t, `Orders.Item.filter(x, x.status == "ACTIVE" && x.Amount >= 100).map(x, x.code)`, res.Expression)

		out, err := xmleval.DefaultXmlEvaluator.Query(res.Expression, "", xmlDoc)
		require.NoError(t, err)
		assert.Equal(t, []any{"OK1"}, out)

		countRes, err := selectors.CompileSelectorToCEL(`count(//ns:Item[@status='ACTIVE'])`, selectors.Options{RootAlias: "Orders"})
		require.NoError(t, err)
		assert.Equal(t, `size(Orders.Item.filter(x, x.status == "ACTIVE"))`, countRes.Expression)
		cntOut, err := xmleval.DefaultXmlEvaluator.Query(countRes.Expression, "", xmlDoc)
		require.NoError(t, err)
		assert.Equal(t, int64(2), cntOut)

		fnRes, err := selectors.CompileSelectorToCEL(`starts-with(//ns:Item[1]/@code, 'OK')`, selectors.Options{RootAlias: "Orders"})
		require.NoError(t, err)
		matched, err := xmleval.EvaluateXML(fnRes.Expression, "", xmlDoc)
		require.NoError(t, err)
		assert.True(t, matched)
	})

	t.Run("Invalid syntax returns explicit errors cleanly", func(t *testing.T) {
		_, err := selectors.CompileSelectorToCEL("", selectors.Options{})
		require.Error(t, err)

		_, err = selectors.CompileSelectorToCEL(`$.items[?()]`, selectors.Options{})
		require.Error(t, err)

		_, err = selectors.CompileSelectorToCEL(`//ns:Item[unclosed`, selectors.Options{})
		require.Error(t, err)
	})
}

func TestXMLCardinality_WSDLAndXSDListNormalization(t *testing.T) {
	contractBundle := `{
		"isBundle": true,
		"entrypoint": "service.wsdl",
		"files": {
			"service.wsdl": "<wsdl:definitions xmlns:wsdl=\"http://schemas.xmlsoap.org/wsdl/\" xmlns:xs=\"http://www.w3.org/2001/XMLSchema\"><wsdl:types><xs:schema><xs:element name=\"SearchRS\"><xs:complexType><xs:sequence><xs:element name=\"Itineraries\"><xs:complexType><xs:sequence><xs:element name=\"Itinerary\" type=\"ItineraryType\" minOccurs=\"0\" maxOccurs=\"unbounded\"/></xs:sequence></xs:complexType></xs:element></xs:sequence></xs:complexType></xs:element><xs:complexType name=\"ItineraryType\"><xs:attribute name=\"id\" type=\"xs:string\"/><xs:sequence maxOccurs=\"unbounded\"><xs:element name=\"Segment\" type=\"xs:string\"/></xs:sequence></xs:complexType></xs:schema></wsdl:types></wsdl:definitions>"
		}
	}`

	schema := xmleval.ExtractXMLCardinality(contractBundle)
	require.NotNil(t, schema)
	assert.True(t, schema.RepeatedPaths["Itineraries.Itinerary"])
	assert.True(t, schema.RepeatedPaths["Itinerary.Segment"])

	eval := xmleval.NewXmlEvaluator()

	// Case 1: Single occurrence (1 item) MUST normalize as list so size() == 1 and .filter() work!
	xmlOne := `<SearchRS><Itineraries><Itinerary id="ITN-1"><Segment>GRU-JFK</Segment></Itinerary></Itineraries></SearchRS>`
	normOne, err := xmleval.NormalizeXMLWithContract([]byte(xmlOne), contractBundle)
	require.NoError(t, err)
	ok, err := eval.Evaluate(`SearchRS.Itineraries.Itinerary.size() == 1 && SearchRS.Itineraries.Itinerary[0].Segment.size() == 1 && SearchRS.Itineraries.Itinerary.filter(x, x.id == "ITN-1").size() == 1`, "", normOne)
	require.NoError(t, err)
	assert.True(t, ok)

	// Case 2: Zero occurrences (<Itineraries/> present empty parent) MUST materialize empty slice []!
	xmlZero := `<SearchRS><Itineraries/></SearchRS>`
	normZero, err := xmleval.NormalizeXMLWithContract([]byte(xmlZero), contractBundle)
	require.NoError(t, err)
	ok, err = eval.Evaluate(`SearchRS.Itineraries.Itinerary.size() == 0`, "", normZero)
	require.NoError(t, err)
	assert.True(t, ok)

	// Case 3: Schema-less NormalizeXML leaves existing behavior intact.
	normLegacy, err := xmleval.NormalizeXML([]byte(xmlOne))
	require.NoError(t, err)
	m := normLegacy.(map[string]any)["SearchRS"].(map[string]any)["Itineraries"].(map[string]any)
	_, isSingleMap := m["Itinerary"].(map[string]any)
	assert.True(t, isSingleMap)
}

func TestXPathDescendantExpansion_WSDLXSD_TypeScopedAndLiveEval(t *testing.T) {
	// Reproduces real-world multi-service enterprise WSDL/XSD bundle pitfalls:
	// 1. CatalogSearchRQ -> CatalogQuoteRS (ns1 = catalog/v1) with deep Shipment wrappers
	//    AND secondary later-in-XSD-order OrderLine/OriginWarehouse under PricingInfo.
	// 2. Colliding OtherServiceRQ (ns2 = example.com/other) defining a shorter QuoteOption -> WrongShortcut -> OrderLine.
	// 3. GetOrderOperation -> GetOrderRS containing <xs:any/> so //Summary cannot be expanded.
	contractBundle := `{
		"isBundle": true,
		"entrypoint": "service.wsdl",
		"files": {
			"service.wsdl": "<wsdl:definitions xmlns:wsdl=\"http://schemas.xmlsoap.org/wsdl/\" xmlns:tns=\"https://example.com/schemas/catalog/v1\" xmlns:oth=\"http://example.com/other\" xmlns:xs=\"http://www.w3.org/2001/XMLSchema\" targetNamespace=\"https://example.com/schemas/catalog/v1\"><wsdl:message name=\"CatalogSearchOutput\"><wsdl:part name=\"body\" element=\"tns:CatalogQuoteRS\"/></wsdl:message><wsdl:message name=\"OtherOutput\"><wsdl:part name=\"body\" element=\"oth:OtherRS\"/></wsdl:message><wsdl:message name=\"GetOrderOutput\"><wsdl:part name=\"body\" element=\"tns:GetOrderRS\"/></wsdl:message><wsdl:portType name=\"CatalogPortType\"><wsdl:operation name=\"CatalogSearchRQ\"><wsdl:output message=\"tns:CatalogSearchOutput\"/></wsdl:operation><wsdl:operation name=\"OtherServiceRQ\"><wsdl:output message=\"tns:OtherOutput\"/></wsdl:operation><wsdl:operation name=\"GetOrderOperation\"><wsdl:output message=\"tns:GetOrderOutput\"/></wsdl:operation></wsdl:portType></wsdl:definitions>",
			"CatalogSearchRS.xsd": "<xs:schema xmlns:xs=\"http://www.w3.org/2001/XMLSchema\" xmlns:tns=\"https://example.com/schemas/catalog/v1\" targetNamespace=\"https://example.com/schemas/catalog/v1\" elementFormDefault=\"qualified\"><xs:element name=\"CatalogQuoteRS\"><xs:complexType><xs:sequence><xs:element name=\"QuoteOptions\"><xs:complexType><xs:sequence><xs:element name=\"QuoteOption\" type=\"tns:QuoteOptionType\" minOccurs=\"0\" maxOccurs=\"unbounded\"/></xs:sequence></xs:complexType></xs:element></xs:sequence></xs:complexType></xs:element><xs:complexType name=\"QuoteOptionType\"><xs:sequence><xs:element name=\"ShipmentDetails\" type=\"tns:ShipmentDetailsType\" minOccurs=\"0\"/><xs:element name=\"PricingInfo\" type=\"tns:PricingInfoType\" minOccurs=\"0\" maxOccurs=\"unbounded\"/><xs:element name=\"Extensions\" minOccurs=\"0\"><xs:complexType><xs:sequence><xs:element name=\"AdditionalQuotes\" minOccurs=\"0\" maxOccurs=\"unbounded\"><xs:complexType><xs:sequence><xs:element name=\"PricingInfo\" type=\"tns:PricingInfoType\" minOccurs=\"0\"/></xs:sequence></xs:complexType></xs:element></xs:sequence></xs:complexType></xs:element></xs:sequence></xs:complexType><xs:complexType name=\"ShipmentDetailsType\"><xs:sequence><xs:element name=\"DeliveryOptions\"><xs:complexType><xs:sequence><xs:element name=\"DeliveryOption\" maxOccurs=\"unbounded\"><xs:complexType><xs:sequence><xs:element name=\"OrderLine\" type=\"tns:OrderLineType\" maxOccurs=\"unbounded\"/></xs:sequence></xs:complexType></xs:element></xs:sequence></xs:complexType></xs:element></xs:sequence></xs:complexType><xs:complexType name=\"OrderLineType\"><xs:attribute name=\"ArrivalDateTime\" type=\"xs:string\"/><xs:attribute name=\"DispatchDateTime\" type=\"xs:string\"/><xs:attribute name=\"ItemCode\" type=\"xs:string\"/><xs:sequence><xs:element name=\"OriginWarehouse\" type=\"tns:WarehouseType\"/><xs:element name=\"DestinationWarehouse\" type=\"tns:WarehouseType\"/><xs:element name=\"Provider\" minOccurs=\"0\"><xs:complexType><xs:attribute name=\"Code\" type=\"xs:string\"/></xs:complexType></xs:element></xs:sequence></xs:complexType><xs:complexType name=\"WarehouseType\"><xs:attribute name=\"LocationCode\" type=\"xs:string\"/></xs:complexType><xs:complexType name=\"PricingInfoType\"><xs:sequence><xs:element name=\"RateBreakdowns\" minOccurs=\"0\"><xs:complexType><xs:sequence><xs:element name=\"RateBreakdown\" maxOccurs=\"unbounded\"><xs:complexType><xs:sequence><xs:element name=\"RateCodes\" minOccurs=\"0\"><xs:complexType><xs:sequence><xs:element name=\"RateCode\" maxOccurs=\"unbounded\"><xs:complexType><xs:attribute name=\"TierCode\" type=\"xs:string\"/></xs:complexType></xs:element></xs:sequence></xs:complexType></xs:element></xs:sequence></xs:complexType></xs:element></xs:sequence></xs:complexType></xs:element><xs:element name=\"RateInfos\" minOccurs=\"0\"><xs:complexType><xs:sequence><xs:element name=\"RateInfo\" maxOccurs=\"unbounded\"><xs:complexType><xs:sequence><xs:element name=\"OriginWarehouse\" type=\"tns:WarehouseType\"/></xs:sequence></xs:complexType></xs:element></xs:sequence></xs:complexType></xs:element></xs:sequence></xs:complexType><xs:element name=\"GetOrderRS\"><xs:complexType><xs:sequence><xs:element name=\"PriceQuote\" minOccurs=\"0\"><xs:complexType><xs:sequence><xs:any minOccurs=\"0\" maxOccurs=\"unbounded\"/></xs:sequence></xs:complexType></xs:element></xs:sequence></xs:complexType></xs:element></xs:schema>",
			"OtherService.xsd": "<xs:schema xmlns:xs=\"http://www.w3.org/2001/XMLSchema\" targetNamespace=\"http://example.com/other\"><xs:element name=\"OtherRS\"><xs:complexType><xs:sequence><xs:element name=\"QuoteOption\" maxOccurs=\"unbounded\"><xs:complexType><xs:sequence><xs:element name=\"WrongShortcut\"><xs:complexType><xs:sequence><xs:element name=\"OrderLine\"><xs:complexType><xs:attribute name=\"ArrivalDateTime\" type=\"xs:string\"/></xs:complexType></xs:element></xs:sequence></xs:complexType></xs:element></xs:sequence></xs:complexType></xs:element></xs:sequence></xs:complexType></xs:element></xs:schema>"
		}
	}`

	idx := selectors.BuildXSDPathIndex(contractBundle)
	require.NotNil(t, idx)

	// 1. Mid-path //OrderLine/@ArrivalDateTime AND leading //QuoteOptions
	r1, err := selectors.CompileSelectorToCEL(
		"declare namespace ns1='https://example.com/schemas/catalog/v1';\n//ns1:QuoteOptions/ns1:QuoteOption[1]//ns1:OrderLine/@ArrivalDateTime",
		selectors.Options{
			Dialect:         selectors.DialectXPath,
			RootAlias:       "catalogsearchrq",
			XSDIndex:        idx,
			SourceOperation: "CatalogSearchRQ",
		},
	)
	require.NoError(t, err)
	assert.Empty(t, r1.Warnings)
	assert.Equal(t,
		"catalogsearchrq.CatalogQuoteRS.QuoteOptions.QuoteOption[0].ShipmentDetails.DeliveryOptions.DeliveryOption[0].OrderLine[0].ArrivalDateTime",
		r1.Expression,
	)

	// 2. Document-order check: OriginWarehouse resolves under ShipmentDetails -> OrderLine first (before RateInfos)
	r2, err := selectors.CompileSelectorToCEL(
		"declare namespace ns1='https://example.com/schemas/catalog/v1';\n//ns1:QuoteOptions/ns1:QuoteOption[1]//ns1:OriginWarehouse/@LocationCode",
		selectors.Options{
			Dialect:         selectors.DialectXPath,
			RootAlias:       "catalogsearchrq",
			XSDIndex:        idx,
			SourceOperation: "CatalogSearchRQ",
		},
	)
	require.NoError(t, err)
	assert.Empty(t, r2.Warnings)
	assert.Equal(t,
		"catalogsearchrq.CatalogQuoteRS.QuoteOptions.QuoteOption[0].ShipmentDetails.DeliveryOptions.DeliveryOption[0].OrderLine[0].OriginWarehouse.LocationCode",
		r2.Expression,
	)

	// 3. Nested double mid-path //AdditionalQuotes[2]//RateCode/@TierCode
	r3, err := selectors.CompileSelectorToCEL(
		"declare namespace ns1='https://example.com/schemas/catalog/v1';\n//ns1:QuoteOptions/ns1:QuoteOption[1]//ns1:AdditionalQuotes[2]//ns1:RateCode/@TierCode",
		selectors.Options{
			Dialect:         selectors.DialectXPath,
			RootAlias:       "catalogsearchrq",
			XSDIndex:        idx,
			SourceOperation: "CatalogSearchRQ",
		},
	)
	require.NoError(t, err)
	assert.Empty(t, r3.Warnings)
	assert.Equal(t,
		"catalogsearchrq.CatalogQuoteRS.QuoteOptions.QuoteOption[0].Extensions.AdditionalQuotes[1].PricingInfo.RateBreakdowns.RateBreakdown[0].RateCodes.RateCode[0].TierCode",
		r3.Expression,
	)

	// 4. BinarySecurityToken SOAP Header shortcut preserved untouched
	rBST, err := selectors.CompileSelectorToCEL(
		"declare namespace ns1='http://schemas.xmlsoap.org/ws/2002/12/secext';\n//ns1:BinarySecurityToken",
		selectors.Options{
			Dialect:         selectors.DialectXPath,
			RootAlias:       "sessioncreaterq",
			XSDIndex:        idx,
			SourceOperation: "SessionCreateRQ",
		},
	)
	require.NoError(t, err)
	assert.Equal(t, "sessioncreaterq.Envelope.Header.Security.BinarySecurityToken", rBST.Expression)

	// 5. Unresolvable // across <xs:any> boundary preserves direct fallback AND emits warning
	rAny, err := selectors.CompileSelectorToCEL(
		"//Summary/NameAssociation/@firstName",
		selectors.Options{
			Dialect:         selectors.DialectXPath,
			RootAlias:       "getorder",
			XSDIndex:        idx,
			SourceOperation: "GetOrderOperation",
		},
	)
	require.NoError(t, err)
	assert.Equal(t, "getorder.Summary.NameAssociation.firstName", rAny.Expression)
	require.NotEmpty(t, rAny.Warnings)
	assert.Contains(t, rAny.Warnings[0], "Summary")

	// 6. Live CEL evaluation on BOTH 1-line AND 2-line order XML (pure CEL, no SmartTraverse)
	eval := xmleval.NewXmlEvaluator()
	oneLineXML := `<soap-env:Envelope xmlns:soap-env="http://schemas.xmlsoap.org/soap/envelope/">
		<soap-env:Body>
			<CatalogQuoteRS xmlns="https://example.com/schemas/catalog/v1">
				<QuoteOptions>
					<QuoteOption>
						<ShipmentDetails>
							<DeliveryOptions>
								<DeliveryOption>
									<OrderLine ArrivalDateTime="2026-12-20T14:30:00" DispatchDateTime="2026-12-20T10:15:00" ItemCode="1001">
										<OriginWarehouse LocationCode="SP1"/>
										<DestinationWarehouse LocationCode="NY2"/>
										<Provider Code="ACME"/>
									</OrderLine>
								</DeliveryOption>
							</DeliveryOptions>
						</ShipmentDetails>
						<Extensions>
							<AdditionalQuotes>
								<PricingInfo>
									<RateBreakdowns><RateBreakdown><RateCodes><RateCode TierCode="Y"/></RateCodes></RateBreakdown></RateBreakdowns>
								</PricingInfo>
							</AdditionalQuotes>
							<AdditionalQuotes>
								<PricingInfo>
									<RateBreakdowns><RateBreakdown><RateCodes><RateCode TierCode="J"/></RateCodes></RateBreakdown></RateBreakdowns>
								</PricingInfo>
							</AdditionalQuotes>
						</Extensions>
					</QuoteOption>
				</QuoteOptions>
			</CatalogQuoteRS>
		</soap-env:Body>
	</soap-env:Envelope>`

	normOne, err := xmleval.NormalizeXMLWithContract([]byte(oneLineXML), contractBundle)
	require.NoError(t, err)
	val1, err := eval.Query(r1.Expression, "catalogsearchrq", normOne)
	require.NoError(t, err)
	assert.Equal(t, "2026-12-20T14:30:00", val1)

	val2, err := eval.Query(r2.Expression, "catalogsearchrq", normOne)
	require.NoError(t, err)
	assert.Equal(t, "SP1", val2)

	val3, err := eval.Query(r3.Expression, "catalogsearchrq", normOne)
	require.NoError(t, err)
	assert.Equal(t, "J", val3)

	// 2-line order XML
	twoLineXML := `<soap-env:Envelope xmlns:soap-env="http://schemas.xmlsoap.org/soap/envelope/">
		<soap-env:Body>
			<CatalogQuoteRS xmlns="https://example.com/schemas/catalog/v1">
				<QuoteOptions>
					<QuoteOption>
						<ShipmentDetails>
							<DeliveryOptions>
								<DeliveryOption>
									<OrderLine ArrivalDateTime="2026-12-21T09:00:00" ItemCode="2001">
										<OriginWarehouse LocationCode="DF1"/>
										<DestinationWarehouse LocationCode="SP1"/>
									</OrderLine>
									<OrderLine ArrivalDateTime="2026-12-21T19:45:00" ItemCode="8080">
										<OriginWarehouse LocationCode="SP1"/>
										<DestinationWarehouse LocationCode="MI3"/>
									</OrderLine>
								</DeliveryOption>
							</DeliveryOptions>
						</ShipmentDetails>
					</QuoteOption>
				</QuoteOptions>
			</CatalogQuoteRS>
		</soap-env:Body>
	</soap-env:Envelope>`

	normTwo, err := xmleval.NormalizeXMLWithContract([]byte(twoLineXML), contractBundle)
	require.NoError(t, err)
	valTwo, err := eval.Query(r1.Expression, "catalogsearchrq", normTwo)
	require.NoError(t, err)
	assert.Equal(t, "2026-12-21T09:00:00", valTwo)

	valDepTwo, err := eval.Query(r2.Expression, "catalogsearchrq", normTwo)
	require.NoError(t, err)
	assert.Equal(t, "DF1", valDepTwo)
}
