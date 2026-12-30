package jsoneval_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	jsoneval "github.com/e-component/cel-queryengine/evaluators/json"
)

func TestJsonEvaluator_Evaluate(t *testing.T) {
	evaluator := jsoneval.NewJsonEvaluator()

	t.Run("Empty filter returns true", func(t *testing.T) {
		res, err := evaluator.Evaluate("", "order", `{"orderId": "ABC123"}`)
		assert.NoError(t, err)
		assert.True(t, res)

		res, err = evaluator.Evaluate("   ", "", map[string]any{"id": "123"})
		assert.NoError(t, err)
		assert.True(t, res)
	})

	t.Run("Evaluate with JSON string and root variable", func(t *testing.T) {
		jsonStr := `{
			"recordLocator": "ABCDEF",
			"totalAmount": 1250.75,
			"currency": "BRL",
			"isTicketed": true,
			"passengers": ["John Doe", "Jane Doe"]
		}`

		matched, err := evaluator.Evaluate(`order.recordLocator == "ABCDEF" && order.totalAmount > 1000.0 && order.isTicketed == true`, "order", jsonStr)
		assert.NoError(t, err)
		assert.True(t, matched)

		matched, err = evaluator.Evaluate(`order.currency == "USD"`, "order", jsonStr)
		assert.NoError(t, err)
		assert.False(t, matched)

		matched, err = evaluator.Evaluate(`order.passengers.size() == 2 && "John Doe" in order.passengers`, "order", jsonStr)
		assert.NoError(t, err)
		assert.True(t, matched)
	})

	t.Run("Evaluate with byte slice input", func(t *testing.T) {
		jsonBytes := []byte(`{"status": "CONFIRMED", "retryCount": 3}`)
		matched, err := evaluator.Evaluate(`trace.status == "CONFIRMED" && trace.retryCount >= 3`, "trace", jsonBytes)
		assert.NoError(t, err)
		assert.True(t, matched)
	})

	t.Run("Evaluate with map[string]any without root variable (top-level properties)", func(t *testing.T) {
		data := map[string]any{
			"pointOfSale": "TST-BTO-01",
			"providerId":  "CORE",
			"active":      true,
			"score":       95.5,
		}

		matched, err := evaluator.Evaluate(`pointOfSale == "TST-BTO-01" && providerId == "CORE" && active == true && score > 90.0`, "", data)
		assert.NoError(t, err)
		assert.True(t, matched)

		matched, err = evaluator.Evaluate(`providerId == "CATALOG"`, "", data)
		assert.NoError(t, err)
		assert.False(t, matched)
	})

	t.Run("Evaluate with Go struct input", func(t *testing.T) {
		type OrderPayload struct {
			Code   string  `json:"code"`
			Amount float64 `json:"amount"`
		}

		payload := OrderPayload{
			Code:   "ORD-99",
			Amount: 450.0,
		}

		matched, err := evaluator.Evaluate(`payload.code == "ORD-99" && payload.amount < 500.0`, "payload", payload)
		assert.NoError(t, err)
		assert.True(t, matched)
	})

	t.Run("Evaluate with array root input without rootVarName defaults to payload", func(t *testing.T) {
		jsonArr := `[{"name": "item1"}, {"name": "item2"}]`
		matched, err := evaluator.Evaluate(`payload.size() == 2 && payload[0].name == "item1"`, "", jsonArr)
		assert.NoError(t, err)
		assert.True(t, matched)
	})

	t.Run("Package level EvaluateJSON helper", func(t *testing.T) {
		matched, err := jsoneval.EvaluateJSON(`doc.name == "sample"`, "doc", map[string]any{"name": "sample"})
		assert.NoError(t, err)
		assert.True(t, matched)
	})

	t.Run("Invalid JSON input returns error", func(t *testing.T) {
		_, err := evaluator.Evaluate(`x == 1`, "x", `{invalid json}`)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to normalize JSON input")
	})

	t.Run("Invalid CEL syntax returns error", func(t *testing.T) {
		_, err := evaluator.Evaluate(`invalid == syntax &&&`, "order", `{"id": 1}`)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "invalid CEL expression")
	})

	t.Run("CEL expression returning non-boolean returns error", func(t *testing.T) {
		_, err := evaluator.Evaluate(`order.id`, "order", `{"id": 1}`)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "did not return boolean")
	})
}

func TestJsonEvaluator_Query(t *testing.T) {
	evaluator := jsoneval.NewJsonEvaluator()

	jsonShipmentData := `{
		"traceId": "TRC-998877",
		"pointOfSale": "SAO",
		"shipments": [
			{"shipmentNumber": 1004, "price": 950.0, "tier": "Standard"},
			{"shipmentNumber": 1057, "price": 1580.5, "tier": "Standard"},
			{"shipmentNumber": 1080, "price": 2100.0, "tier": "Priority"}
		]
	}`

	t.Run("Query shipment numbers where price > 1000.0 via filter and map", func(t *testing.T) {
		res, err := evaluator.Query(
			`doc.shipments.filter(s, s.price > 1000.0).map(s, int(s.shipmentNumber))`,
			"doc",
			jsonShipmentData,
		)
		assert.NoError(t, err)
		assert.Equal(t, []any{int64(1057), int64(1080)}, res)
	})

	t.Run("Query total count of shipments", func(t *testing.T) {
		res, err := evaluator.Query(`doc.shipments.size()`, "doc", jsonShipmentData)
		assert.NoError(t, err)
		assert.Equal(t, int64(3), res)
	})

	t.Run("Package level QueryJSON helper", func(t *testing.T) {
		res, err := jsoneval.QueryJSON(`data.totalAmount * 1.1`, "data", `{"totalAmount": 1000.0}`)
		assert.NoError(t, err)
		assert.Equal(t, float64(1100.0), res)
	})

	t.Run("Query CatalogResponse with root variable matching JSON root property", func(t *testing.T) {
		catalogPayload := `{
			"response": {
				"dataLists": {
					"catalogSegmentList": {
						"catalogSegment": [
							{"providerCode": "ACME", "itemCode": "1252"},
							{"providerCode": "ACME", "itemCode": "1253"}
						]
					}
				}
			}
		}`
		// 1. size of the map catalogSegmentList is 1
		resMapSize, err := evaluator.Query(`size(response.dataLists.catalogSegmentList)`, "response", catalogPayload)
		assert.NoError(t, err)
		assert.Equal(t, int64(1), resMapSize)

		// 2. size of the actual repeated array catalogSegment is 2
		resListSize, err := evaluator.Query(`size(response.dataLists.catalogSegmentList.catalogSegment)`, "response", catalogPayload)
		assert.NoError(t, err)
		assert.Equal(t, int64(2), resListSize)

		// 3. With rootVar "doc", direct access to "response" still works
		resWithDocRoot, err := evaluator.Query(`size(response.dataLists.catalogSegmentList.catalogSegment)`, "doc", catalogPayload)
		assert.NoError(t, err)
		assert.Equal(t, int64(2), resWithDocRoot)

		// 4. With rootVar "doc", qualified access "doc.response" also works
		resQualified, err := evaluator.Query(`size(doc.response.dataLists.catalogSegmentList.catalogSegment)`, "doc", catalogPayload)
		assert.NoError(t, err)
		assert.Equal(t, int64(2), resQualified)
	})
}

func TestJsonEvaluator_FilterJSON(t *testing.T) {
	evaluator := jsoneval.NewJsonEvaluator()

	jsonDoc := `{
		"traceId": "TRC-12345",
		"currency": "BRL",
		"data": {
			"shipments": [
				{"shipmentNumber": 1004, "price": 950.0, "provider": "ACME"},
				{"shipmentNumber": 1057, "price": 1580.5, "provider": "ACME"},
				{"shipmentNumber": 1080, "price": 2100.0, "provider": "ACME"}
			]
		}
	}`

	t.Run("Prune shipments below 1000.0 BRL in nested object", func(t *testing.T) {
		filteredBytes, err := evaluator.FilterJSON(
			jsonDoc,
			"data.shipments",
			"s",
			"s.price > 1000.0",
		)
		assert.NoError(t, err)
		assert.NotEmpty(t, filteredBytes)

		filteredStr := string(filteredBytes)
		assert.Contains(t, filteredStr, `"traceId": "TRC-12345"`)
		assert.Contains(t, filteredStr, `"currency": "BRL"`)
		assert.Contains(t, filteredStr, `1057`)
		assert.Contains(t, filteredStr, `2100`)
		assert.NotContains(t, filteredStr, `1004`)
		assert.NotContains(t, filteredStr, `950`)

		// Verify count with Query
		count, err := evaluator.Query(`doc.data.shipments.size()`, "doc", filteredBytes)
		assert.NoError(t, err)
		assert.Equal(t, int64(2), count)
	})

	t.Run("Prune root array directly", func(t *testing.T) {
		rootArray := `[
			{"orderId": "ORD-1", "status": "CONFIRMED"},
			{"orderId": "ORD-2", "status": "CANCELLED"},
			{"orderId": "ORD-3", "status": "CONFIRMED"}
		]`

		filteredBytes, err := jsoneval.FilterJSON(rootArray, "", "it", `it.status == "CONFIRMED"`)
		assert.NoError(t, err)

		filteredStr := string(filteredBytes)
		assert.Contains(t, filteredStr, "ORD-1")
		assert.Contains(t, filteredStr, "ORD-3")
		assert.NotContains(t, filteredStr, "ORD-2")

		count, err := evaluator.Query(`payload.size()`, "payload", filteredBytes)
		assert.NoError(t, err)
		assert.Equal(t, int64(2), count)
	})

	t.Run("Graph Query: MATCH vs NON_MATCH complement extraction", func(t *testing.T) {
		catalogDoc := `{
			"store": "Main Station",
			"catalog": {
				"items": [
					{"id": "A1", "category": "ELECTRONICS", "inStock": true},
					{"id": "A2", "category": "BOOKS", "inStock": false},
					{"id": "A3", "category": "ELECTRONICS", "inStock": false},
					{"id": "A4", "category": "FURNITURE", "inStock": true}
				]
			}
		}`

		// MATCH mode: inStock == true
		matchBytes, err := jsoneval.FilterGraphJSON(catalogDoc, "catalog.items", "i", "i.inStock == true", jsoneval.QueryModeMatch)
		assert.NoError(t, err)
		matchStr := string(matchBytes)
		assert.Contains(t, matchStr, `"store": "Main Station"`)
		assert.Contains(t, matchStr, "A1")
		assert.Contains(t, matchStr, "A4")
		assert.NotContains(t, matchStr, "A2")
		assert.NotContains(t, matchStr, "A3")

		// NON_MATCH mode: extract items that did NOT match inStock == true (the out-of-stock complement)
		nonMatchBytes, err := jsoneval.FilterGraphJSON(catalogDoc, "catalog.items", "i", "i.inStock == true", jsoneval.QueryModeNonMatch)
		assert.NoError(t, err)
		nonMatchStr := string(nonMatchBytes)
		assert.Contains(t, nonMatchStr, `"store": "Main Station"`)
		assert.Contains(t, nonMatchStr, "A2")
		assert.Contains(t, nonMatchStr, "A3")
		assert.NotContains(t, nonMatchStr, "A1")
		assert.NotContains(t, nonMatchStr, "A4")
	})
}

