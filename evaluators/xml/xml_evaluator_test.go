package xmleval_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	xmleval "github.com/e-component/cel-queryengine/evaluators/xml"
)

func TestXmlEvaluator_Evaluate(t *testing.T) {
	evaluator := xmleval.NewXmlEvaluator()

	t.Run("Evaluate CatalogQuoteRS inline fixture", func(t *testing.T) {
		data := []byte(`<soapenv:Envelope xmlns:soapenv="http://schemas.xmlsoap.org/soap/envelope/" xmlns:cat="https://example.com/schemas/catalog/v1">
			<soapenv:Body>
				<cat:CatalogQuoteRS Version="4.3.0">
					<cat:QuoteOptions>
						<cat:QuoteOption SequenceNumber="1" Currency="BRL" TotalAmount="1420.50"/>
						<cat:QuoteOption SequenceNumber="2" Currency="BRL" TotalAmount="1890.00"/>
					</cat:QuoteOptions>
				</cat:CatalogQuoteRS>
			</soapenv:Body>
		</soapenv:Envelope>`)
		norm, err := xmleval.NormalizeXML(data)
		assert.NoError(t, err)
		assert.NotNil(t, norm)

		matched, err := evaluator.Evaluate(`Envelope.Body.CatalogQuoteRS.QuoteOptions.QuoteOption.size() == 2`, "Envelope", norm)
		assert.NoError(t, err)
		assert.True(t, matched)
	})

	t.Run("Empty filter returns true", func(t *testing.T) {
		res, err := evaluator.Evaluate("", "doc", `<root><name>test</name></root>`)
		assert.NoError(t, err)
		assert.True(t, res)

		res, err = evaluator.Evaluate("   ", "", `<root><name>test</name></root>`)
		assert.NoError(t, err)
		assert.True(t, res)
	})

	t.Run("Evaluate SOAP Envelope with namespaces stripped", func(t *testing.T) {
		soapXML := `
		<soapenv:Envelope xmlns:soapenv="http://schemas.xmlsoap.org/soap/envelope/" xmlns:sec="http://schemas.xmlsoap.org/ws/2002/12/secext">
			<soapenv:Header>
				<sec:Security>
					<sec:BinarySecurityToken>AUTH-TOKEN-12345</sec:BinarySecurityToken>
				</sec:Security>
			</soapenv:Header>
			<soapenv:Body>
				<OrderPriceRS Version="2.4.0">
					<QuoteOption TotalAmount="1580.50" Currency="BRL">
						<ShipmentSummary ItemCount="2"/>
					</QuoteOption>
				</OrderPriceRS>
			</soapenv:Body>
		</soapenv:Envelope>`

		matched, err := evaluator.Evaluate(`Envelope.Header.Security.BinarySecurityToken == "AUTH-TOKEN-12345"`, "Envelope", soapXML)
		assert.NoError(t, err)
		assert.True(t, matched)

		matched, err = evaluator.Evaluate(`Envelope.Body.OrderPriceRS.QuoteOption.TotalAmount > 1000.0 && Envelope.Body.OrderPriceRS.QuoteOption.Currency == "BRL"`, "Envelope", soapXML)
		assert.NoError(t, err)
		assert.True(t, matched)
	})

	t.Run("Evaluate GetOrderRS with repeated items", func(t *testing.T) {
		orderXML := `
		<ord1:GetOrderRS xmlns:ord1="https://example.com/schemas/orders/v1">
			<ord1:Order>
				<ord1:OrderDetails>
					<ord1:OrderLocator>ORDPEK</ord1:OrderLocator>
					<ord1:CreationTimestamp>2026-09-21T18:00:00</ord1:CreationTimestamp>
				</ord1:OrderDetails>
				<ord1:Contact ContactId="1">
					<ord1:GivenName>JOAO</ord1:GivenName>
					<ord1:Surname>SILVA</ord1:Surname>
				</ord1:Contact>
				<ord1:Contact ContactId="2">
					<ord1:GivenName>MARIA</ord1:GivenName>
					<ord1:Surname>SILVA</ord1:Surname>
				</ord1:Contact>
				<ord1:LineItem Sequence="1" Status="OK">
					<ord1:ItemCode>1234</ord1:ItemCode>
					<ord1:VendorCode>ACME</ord1:VendorCode>
				</ord1:LineItem>
				<ord1:LineItem Sequence="2" Status="OK">
					<ord1:ItemCode>5678</ord1:ItemCode>
					<ord1:VendorCode>ACME</ord1:VendorCode>
				</ord1:LineItem>
			</ord1:Order>
		</ord1:GetOrderRS>`

		// Query order locator and contacts
		matched, err := evaluator.Evaluate(`res.Order.OrderDetails.OrderLocator == "ORDPEK" && res.Order.Contact.size() == 2`, "res", orderXML)
		assert.NoError(t, err)
		assert.True(t, matched)

		// Query repeated line items list
		matched, err = evaluator.Evaluate(`res.Order.LineItem.size() == 2 && res.Order.LineItem[0].ItemCode == 1234 && res.Order.LineItem[0].Status == "OK"`, "res", orderXML)
		assert.NoError(t, err)
		assert.True(t, matched)
	})

	t.Run("Evaluate with byte slice and io.Reader", func(t *testing.T) {
		xmlData := []byte(`<StatusResponse status="SUCCESS" code="200"><Message>OK</Message></StatusResponse>`)

		matched, err := evaluator.Evaluate(`StatusResponse.status == "SUCCESS" && StatusResponse.code == 200`, "StatusResponse", xmlData)
		assert.NoError(t, err)
		assert.True(t, matched)

		reader := strings.NewReader(string(xmlData))
		matched, err = evaluator.Evaluate(`StatusResponse.Message == "OK"`, "StatusResponse", reader)
		assert.NoError(t, err)
		assert.True(t, matched)
	})

	t.Run("Package level EvaluateXML helper", func(t *testing.T) {
		matched, err := xmleval.EvaluateXML(`doc.code == "ABC"`, "doc", `<doc code="ABC"/>`)
		assert.NoError(t, err)
		assert.True(t, matched)
	})

	t.Run("Invalid XML input returns error", func(t *testing.T) {
		_, err := evaluator.Evaluate(`doc.id == 1`, "doc", `<unclosed tag>`)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to normalize XML input")
	})

	t.Run("Invalid CEL syntax returns error", func(t *testing.T) {
		_, err := evaluator.Evaluate(`invalid == syntax &&&`, "doc", `<doc id="1"/>`)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "invalid CEL expression")
	})
}

func TestXmlDOM_Roundtrip(t *testing.T) {
	xmlData := `<root id="123"><child attr="val">Hello World</child></root>`
	dom, err := xmleval.ParseXMLDOM([]byte(xmlData))
	assert.NoError(t, err)
	assert.NotNil(t, dom)

	out, err := dom.ToXML()
	assert.NoError(t, err)
	assert.Contains(t, string(out), `<root id="123">`)
	assert.Contains(t, string(out), `<child attr="val">Hello World</child>`)

	orderXML := `<ord1:GetOrderRS xmlns:ord1="https://example.com/schemas/orders/v1"><ord1:Order><ord1:Contact ContactId="1"><ord1:GivenName>JOAO</ord1:GivenName></ord1:Contact></ord1:Order></ord1:GetOrderRS>`
	orderDOM, err := xmleval.ParseXMLDOM([]byte(orderXML))
	assert.NoError(t, err)
	orderOut, err := orderDOM.ToXML()
	assert.NoError(t, err)
	assert.Contains(t, string(orderOut), `GetOrderRS`)
	assert.Contains(t, string(orderOut), `JOAO`)
}

const catalogQuoteRS = `
<CatalogQuoteRS xmlns="https://example.com/schemas/catalog/v1" Version="3.4.0">
  <Success/>
  <QuoteOptions>
    <QuoteOption SequenceNumber="1">
      <ShipmentDetails DirectionInd="Standard">
        <DeliveryOptions>
          <DeliveryOption>
            <OrderLine DispatchDateTime="2026-11-13T07:10:00" ArrivalDateTime="2026-11-13T08:15:00" ItemCode="1004">
              <OriginWarehouse LocationCode="SP1"/>
              <DestinationWarehouse LocationCode="RJ2"/>
              <Provider Code="ACME"/>
            </OrderLine>
          </DeliveryOption>
        </DeliveryOptions>
      </ShipmentDetails>
      <PricingInfo PricingSubSource="ACME">
        <TotalQuote>
          <BaseAmount Amount="780.00" CurrencyCode="BRL"/>
          <Taxes>
            <Tax TaxCode="BR" Amount="54.20"/>
          </Taxes>
          <TotalAmount Amount="950.00" CurrencyCode="BRL"/>
        </TotalQuote>
        <Extensions>
          <ServiceTier Type="Standard"/>
        </Extensions>
      </PricingInfo>
    </QuoteOption>
    <QuoteOption SequenceNumber="2">
      <ShipmentDetails DirectionInd="Standard">
        <DeliveryOptions>
          <DeliveryOption>
            <OrderLine DispatchDateTime="2026-11-13T10:00:00" ArrivalDateTime="2026-11-13T11:05:00" ItemCode="1057">
              <OriginWarehouse LocationCode="SP1"/>
              <DestinationWarehouse LocationCode="RJ2"/>
              <Provider Code="ACME"/>
            </OrderLine>
          </DeliveryOption>
        </DeliveryOptions>
      </ShipmentDetails>
      <PricingInfo PricingSubSource="ACME">
        <TotalQuote>
          <BaseAmount Amount="1350.00" CurrencyCode="BRL"/>
          <Taxes>
            <Tax TaxCode="BR" Amount="60.00"/>
          </Taxes>
          <TotalAmount Amount="1580.50" CurrencyCode="BRL"/>
        </TotalQuote>
        <Extensions>
          <ServiceTier Type="Standard"/>
        </Extensions>
      </PricingInfo>
    </QuoteOption>
    <QuoteOption SequenceNumber="3">
      <ShipmentDetails DirectionInd="Standard">
        <DeliveryOptions>
          <DeliveryOption>
            <OrderLine DispatchDateTime="2026-11-13T18:00:00" ArrivalDateTime="2026-11-13T19:10:00" ItemCode="1080">
              <OriginWarehouse LocationCode="SP1"/>
              <DestinationWarehouse LocationCode="RJ2"/>
              <Provider Code="ACME"/>
            </OrderLine>
          </DeliveryOption>
        </DeliveryOptions>
      </ShipmentDetails>
      <PricingInfo PricingSubSource="ACME">
        <TotalQuote>
          <BaseAmount Amount="1850.00" CurrencyCode="BRL"/>
          <Taxes>
            <Tax TaxCode="BR" Amount="60.00"/>
          </Taxes>
          <TotalAmount Amount="2100.00" CurrencyCode="BRL"/>
        </TotalQuote>
        <Extensions>
          <ServiceTier Type="Priority"/>
        </Extensions>
      </PricingInfo>
    </QuoteOption>
  </QuoteOptions>
</CatalogQuoteRS>
`

func TestXmlEvaluator_Query(t *testing.T) {
	evaluator := xmleval.NewXmlEvaluator()

	t.Run("Query CatalogQuoteRS options count and sequence projection", func(t *testing.T) {
		// 1. Query count of quote options
		res, err := evaluator.Query(`doc.CatalogQuoteRS.QuoteOptions.QuoteOption.size()`, "doc", catalogQuoteRS)
		assert.NoError(t, err)
		assert.Equal(t, int64(3), res)

		// 2. Query filter & map comprehension: extract SequenceNumbers where TotalAmount > 1000.00
		res, err = evaluator.Query(
			`doc.CatalogQuoteRS.QuoteOptions.QuoteOption.filter(it, double(it.PricingInfo.TotalQuote.TotalAmount.Amount) > 1000.0).map(it, it.SequenceNumber)`,
			"doc",
			catalogQuoteRS,
		)
		assert.NoError(t, err)
		assert.Equal(t, []any{int64(2), int64(3)}, res)
	})

	t.Run("Package level QueryXML helper", func(t *testing.T) {
		res, err := xmleval.QueryXML(`doc.QuoteOptions.QuoteOption.size()`, "doc", `<QuoteOptions><QuoteOption id="1"/><QuoteOption id="2"/></QuoteOptions>`)
		assert.NoError(t, err)
		assert.Equal(t, int64(2), res)
	})
}

func TestXmlEvaluator_FilterXML(t *testing.T) {
	evaluator := xmleval.NewXmlEvaluator()

	t.Run("Prune CatalogQuoteRS QuoteOptions below 1000.00 BRL", func(t *testing.T) {
		// We want only quote options where TotalAmount > 1000.00
		filteredBytes, err := evaluator.FilterXML(
			catalogQuoteRS,
			"QuoteOptions.QuoteOption",
			"it",
			"double(it.PricingInfo.TotalQuote.TotalAmount.Amount) > 1000.0",
		)
		assert.NoError(t, err)
		assert.NotEmpty(t, filteredBytes)

		filteredXML := string(filteredBytes)

		// Must retain SequenceNumber="2" (1580.50) and SequenceNumber="3" (2100.00)
		assert.Contains(t, filteredXML, `SequenceNumber="2"`)
		assert.Contains(t, filteredXML, `Amount="1580.50"`)
		assert.Contains(t, filteredXML, `SequenceNumber="3"`)
		assert.Contains(t, filteredXML, `Amount="2100.00"`)

		// Must PRUNE SequenceNumber="1" (950.00)
		assert.NotContains(t, filteredXML, `SequenceNumber="1"`)
		assert.NotContains(t, filteredXML, `Amount="950.00"`)

		// Must preserve root elements and attributes
		assert.Contains(t, filteredXML, `<CatalogQuoteRS`)
		assert.Contains(t, filteredXML, `Version="3.4.0"`)
		assert.Contains(t, filteredXML, `<Success`)

		// Re-query pruned XML to confirm exactly 2 options remain
		count, err := evaluator.Query(`doc.CatalogQuoteRS.QuoteOptions.QuoteOption.size()`, "doc", filteredBytes)
		assert.NoError(t, err)
		assert.Equal(t, int64(2), count)
	})

	t.Run("Prune SOAP Envelope wrapped CatalogQuoteRS response", func(t *testing.T) {
		soapWrapped := `
		<soapenv:Envelope xmlns:soapenv="http://schemas.xmlsoap.org/soap/envelope/">
			<soapenv:Header/>
			<soapenv:Body>` + catalogQuoteRS + `</soapenv:Body>
		</soapenv:Envelope>`

		// Filter using descendant navigation
		filteredBytes, err := xmleval.FilterXML(
			soapWrapped,
			"QuoteOptions.QuoteOption",
			"it",
			"double(it.PricingInfo.TotalQuote.TotalAmount.Amount) > 2000.0",
		)
		assert.NoError(t, err)
		filteredXML := string(filteredBytes)

		// Must preserve SOAP Envelope & Body
		assert.Contains(t, filteredXML, `<Envelope`)
		assert.Contains(t, filteredXML, `<Body>`)

		// Only SequenceNumber 3 (2100.00) must remain
		assert.Contains(t, filteredXML, `SequenceNumber="3"`)
		assert.NotContains(t, filteredXML, `SequenceNumber="1"`)
		assert.NotContains(t, filteredXML, `SequenceNumber="2"`)
	})

	t.Run("Access XML element text via .Value and .value as well as element attributes", func(t *testing.T) {
		tokenXML := `<wsse:BinarySecurityToken xmlns:wsse="http://schemas.xmlsoap.org/ws/2002/12/secext" valueType="String" EncodingType="wsse:Base64Binary">TOKEN-DATA-XYZ-789</wsse:BinarySecurityToken>`

		// 1. Access text via .Value (capitalized)
		val, err := evaluator.Query(`token.Value`, "token", tokenXML)
		assert.NoError(t, err)
		assert.Equal(t, "TOKEN-DATA-XYZ-789", val)

		// 2. Access text via .value (lowercase)
		val, err = evaluator.Query(`token.value`, "token", tokenXML)
		assert.NoError(t, err)
		assert.Equal(t, "TOKEN-DATA-XYZ-789", val)

		// 3. Access attribute EncodingType
		val, err = evaluator.Query(`token.EncodingType`, "token", tokenXML)
		assert.NoError(t, err)
		assert.Equal(t, "wsse:Base64Binary", val)

		// 4. Access attribute valueType
		val, err = evaluator.Query(`token.valueType`, "token", tokenXML)
		assert.NoError(t, err)
		assert.Equal(t, "String", val)

		// 5. Evaluate boolean predicate on both attribute and .Value
		matched, err := evaluator.Evaluate(`token.EncodingType == "wsse:Base64Binary" && token.Value == "TOKEN-DATA-XYZ-789"`, "token", tokenXML)
		assert.NoError(t, err)
		assert.True(t, matched)
	})

	t.Run("Access hyphenated XML attributes and tags (e.g. Soapui-version, soapui-project) without CEL subtraction error", func(t *testing.T) {
		soapuiXML := `<?xml version="1.0" encoding="UTF-8"?>
<con:soapui-project id="b846fc95" activeEnvironment="Default" name="sample project" soapui-version="5.9.0" xmlns:con="http://eviware.com/soapui/config">
  <con:interface name="CustomerDetailsSoapBinding" soapVersion="1_1"/>
</con:soapui-project>`

		// 1. Access hyphenated attribute via capitalized dot-selector `response.Soapui-version`
		val, err := evaluator.Query(`response.Soapui-version`, "response", soapuiXML)
		assert.NoError(t, err)
		assert.Equal(t, "5.9.0", val)

		// 2. Access hyphenated attribute via lowercase dot-selector `response.soapui-version`
		val, err = evaluator.Query(`response.soapui-version`, "response", soapuiXML)
		assert.NoError(t, err)
		assert.Equal(t, "5.9.0", val)

		// 3. Access hyphenated root element `response.soapui-project.interface.name`
		val, err = evaluator.Query(`response.soapui-project.interface.name`, "response", soapuiXML)
		assert.NoError(t, err)
		assert.Equal(t, "CustomerDetailsSoapBinding", val)

		// 4. Evaluate `has(response.Soapui-version)` macro on hyphenated selector
		matched, err := evaluator.Evaluate(`has(response.Soapui-version) && response.Soapui-version == "5.9.0"`, "response", soapuiXML)
		assert.NoError(t, err)
		assert.True(t, matched)
	})
}



