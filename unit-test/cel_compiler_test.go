package celqueryengine_test

import (
	"testing"

	"cel.dev/cel-go/cel"
	celqueryengine "github.com/e-component/cel-queryengine"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
)

func TestCelCompiler_AgnosticConstruction(t *testing.T) {
	t.Run("DefaultCompiler initializes without error", func(t *testing.T) {
		assert.NotNil(t, celqueryengine.DefaultCompiler)
	})

	t.Run("NewCelCompiler without declarations compiles basic expressions", func(t *testing.T) {
		compiler, err := celqueryengine.NewCelCompiler()
		require.NoError(t, err)
		require.NotNil(t, compiler)

		res, err := compiler.EvaluateInMemory("1 + 1 == 2", nil)
		assert.NoError(t, err)
		assert.True(t, res)
	})

	t.Run("NewCelCompiler with consumer dynamic declarations", func(t *testing.T) {
		compiler, err := celqueryengine.NewCelCompiler(
			cel.Variable("order", cel.DynType),
			cel.Variable("trace", cel.DynType),
		)
		require.NoError(t, err)
		require.NotNil(t, compiler)

		sql, args, err := compiler.CompileAndTranslate("trace.hasErrors == true && trace.durationMs > 1500", map[string]string{
			"hasErrors":  "hasErrors",
			"durationMs": "totalDurationMs",
		})
		assert.NoError(t, err)
		assert.Equal(t, "(`hasErrors` = ? AND `totalDurationMs` > ?)", sql)
		assert.Equal(t, []any{true, int64(1500)}, args)
	})
}

func TestCelCompiler_EvaluateInMemory(t *testing.T) {
	compiler, err := celqueryengine.NewCelCompiler(
		cel.Variable("order", cel.DynType),
		cel.Variable("amount", cel.DoubleType),
		cel.Variable("status", cel.StringType),
	)
	require.NoError(t, err)

	t.Run("String equality check", func(t *testing.T) {
		matched, err := compiler.EvaluateInMemory(`status == "BOOKED"`, map[string]any{
			"status": "BOOKED",
		})
		assert.NoError(t, err)
		assert.True(t, matched)

		matched, err = compiler.EvaluateInMemory(`status == "BOOKED"`, map[string]any{
			"status": "TICKETED",
		})
		assert.NoError(t, err)
		assert.False(t, matched)
	})

	t.Run("Numeric comparison", func(t *testing.T) {
		matched, err := compiler.EvaluateInMemory(`amount > 500.0`, map[string]any{
			"amount": 750.50,
		})
		assert.NoError(t, err)
		assert.True(t, matched)

		matched, err = compiler.EvaluateInMemory(`amount <= 500.0`, map[string]any{
			"amount": 750.50,
		})
		assert.NoError(t, err)
		assert.False(t, matched)
	})

	t.Run("Boolean logic AND & OR", func(t *testing.T) {
		matched, err := compiler.EvaluateInMemory(`status == "BOOKED" && amount > 500.0`, map[string]any{
			"status": "BOOKED",
			"amount": 750.50,
		})
		assert.NoError(t, err)
		assert.True(t, matched)

		matched, err = compiler.EvaluateInMemory(`status == "CANCELLED" || amount > 1000.0`, map[string]any{
			"status": "BOOKED",
			"amount": 750.50,
		})
		assert.NoError(t, err)
		assert.False(t, matched)
	})
}

func TestCelCompiler_CompileAndTranslate(t *testing.T) {
	compiler, err := celqueryengine.NewCelCompiler(
		cel.Variable("event", cel.DynType),
	)
	require.NoError(t, err)

	fieldMap := map[string]string{
		"pointOfSale": "pointOfSale",
		"carrierCode": "carrierCode",
		"status":      "currentStatus",
		"isDivided":   "isDivided",
		"totalAmount": "totalAmount",
	}

	t.Run("Equal comparison", func(t *testing.T) {
		sql, args, err := compiler.CompileAndTranslate(`event.pointOfSale == "TST"`, fieldMap)
		assert.NoError(t, err)
		assert.Equal(t, "`pointOfSale` = ?", sql)
		assert.Equal(t, []any{"TST"}, args)
	})

	t.Run("Not equal comparison", func(t *testing.T) {
		sql, args, err := compiler.CompileAndTranslate(`event.carrierCode != "ACME"`, fieldMap)
		assert.NoError(t, err)
		assert.Equal(t, "`carrierCode` != ?", sql)
		assert.Equal(t, []any{"ACME"}, args)
	})

	t.Run("In list comparison", func(t *testing.T) {
		sql, args, err := compiler.CompileAndTranslate(`event.status in ["BOOKED", "TICKETED"]`, fieldMap)
		assert.NoError(t, err)
		assert.Equal(t, "`currentStatus` IN (?)", sql)
		assert.Equal(t, []any{[]any{"BOOKED", "TICKETED"}}, args)
	})

	t.Run("Compound AND/OR expressions", func(t *testing.T) {
		sql, args, err := compiler.CompileAndTranslate(`event.pointOfSale == "TST" && (event.status == "BOOKED" || event.totalAmount > 1000)`, fieldMap)
		assert.NoError(t, err)
		assert.Equal(t, "(`pointOfSale` = ? AND (`currentStatus` = ? OR `totalAmount` > ?))", sql)
		assert.Equal(t, []any{"TST", "BOOKED", int64(1000)}, args)
	})

	t.Run("Null and not null checks", func(t *testing.T) {
		sql, args, err := compiler.CompileAndTranslate(`event.status == null`, fieldMap)
		assert.NoError(t, err)
		assert.Equal(t, "`currentStatus` IS NULL", sql)
		assert.Nil(t, args)

		sql, args, err = compiler.CompileAndTranslate(`event.status != null`, fieldMap)
		assert.NoError(t, err)
		assert.Equal(t, "`currentStatus` IS NOT NULL", sql)
		assert.Nil(t, args)
	})

	t.Run("Invalid CEL syntax returns error", func(t *testing.T) {
		_, _, err := compiler.CompileAndTranslate(`invalid === syntax`, fieldMap)
		assert.Error(t, err)
	})
}

func TestToSnakeCase(t *testing.T) {
	assert.Equal(t, "point_of_sale", celqueryengine.ToSnakeCase("pointOfSale"))
	assert.Equal(t, "point_of_sale", celqueryengine.ToSnakeCase("PointOfSale"))
	assert.Equal(t, "trace_id", celqueryengine.ToSnakeCase("traceId"))
	assert.Equal(t, "total_duration_ms", celqueryengine.ToSnakeCase("totalDurationMs"))
}

func TestApplyFieldMask(t *testing.T) {
	t.Run("Nil mask returns unmodified query", func(t *testing.T) {
		assert.Nil(t, celqueryengine.ApplyFieldMask(nil, nil, nil))
	})

	t.Run("Empty mask returns unmodified query", func(t *testing.T) {
		mask := &fieldmaskpb.FieldMask{Paths: []string{}}
		assert.Nil(t, celqueryengine.ApplyFieldMask(nil, mask, nil))
	})
}

func TestCelCompiler_MultiFormatEvaluators(t *testing.T) {
	compiler, err := celqueryengine.NewCelCompiler()
	require.NoError(t, err)

	t.Run("EvaluateJSON via compiler and package helper", func(t *testing.T) {
		jsonData := `{"carrierCode": "ACME", "shipmentNumber": 1234, "isExpress": true}`

		matched, err := compiler.EvaluateJSON(`shipment.carrierCode == "ACME" && shipment.shipmentNumber == 1234`, "shipment", jsonData)
		assert.NoError(t, err)
		assert.True(t, matched)

		matched, err = celqueryengine.EvaluateJSON(`shipment.isExpress == true`, "shipment", jsonData)
		assert.NoError(t, err)
		assert.True(t, matched)
	})

	t.Run("EvaluateXML via compiler and package helper", func(t *testing.T) {
		xmlData := `<Envelope><Body><Booking PNR="ABCDEF"><Passenger Name="SILVA"/></Booking></Body></Envelope>`

		matched, err := compiler.EvaluateXML(`Envelope.Body.Booking.PNN == "ABCDEF" || Envelope.Body.Booking.PNR == "ABCDEF"`, "Envelope", xmlData)
		assert.NoError(t, err)
		assert.True(t, matched)

		matched, err = celqueryengine.EvaluateXML(`Envelope.Body.Booking.Passenger.Name == "SILVA"`, "Envelope", xmlData)
		assert.NoError(t, err)
		assert.True(t, matched)
	})

	t.Run("EvaluateProto via compiler and package helper", func(t *testing.T) {
		mask := &fieldmaskpb.FieldMask{Paths: []string{"trace_id", "status"}}

		matched, err := compiler.EvaluateProto(`mask.paths.size() == 2 && "trace_id" in mask.paths`, "mask", mask)
		assert.NoError(t, err)
		assert.True(t, matched)

		matched, err = celqueryengine.EvaluateProto(`mask.paths.size() == 2`, "mask", mask)
		assert.NoError(t, err)
		assert.True(t, matched)
	})
}

func TestCelCompiler_MultiFormatQueryAndFilter(t *testing.T) {
	compiler, err := celqueryengine.NewCelCompiler()
	require.NoError(t, err)

	t.Run("QueryJSON and FilterJSON via compiler and package helpers", func(t *testing.T) {
		jsonData := `{"items": [{"name": "A", "val": 10}, {"name": "B", "val": 20}, {"name": "C", "val": 30}]}`

		// Query
		res, err := compiler.QueryJSON(`doc.items.filter(i, i.val >= 20).map(i, i.name)`, "doc", jsonData)
		assert.NoError(t, err)
		assert.Equal(t, []any{"B", "C"}, res)

		resPkg, err := celqueryengine.QueryJSON(`doc.items.size()`, "doc", jsonData)
		assert.NoError(t, err)
		assert.Equal(t, int64(3), resPkg)

		// Filter
		pruned, err := compiler.FilterJSON(jsonData, "items", "i", "i.val >= 20")
		assert.NoError(t, err)
		assert.Contains(t, string(pruned), `"name": "B"`)
		assert.Contains(t, string(pruned), `"name": "C"`)
		assert.NotContains(t, string(pruned), `"name": "A"`)

		prunedPkg, err := celqueryengine.FilterJSON(jsonData, "items", "i", "i.val == 10")
		assert.NoError(t, err)
		assert.Contains(t, string(prunedPkg), `"name": "A"`)
		assert.NotContains(t, string(prunedPkg), `"name": "B"`)
	})

	t.Run("QueryXML and FilterXML via compiler and package helpers", func(t *testing.T) {
		xmlData := `<Catalog><Book id="1" price="15.00"/><Book id="2" price="45.00"/><Book id="3" price="80.00"/></Catalog>`

		// Query
		res, err := compiler.QueryXML(`doc.Catalog.Book.filter(b, double(b.price) > 30.0).map(b, b.id)`, "doc", xmlData)
		assert.NoError(t, err)
		assert.Equal(t, []any{int64(2), int64(3)}, res)

		resPkg, err := celqueryengine.QueryXML(`doc.Catalog.Book.size()`, "doc", xmlData)
		assert.NoError(t, err)
		assert.Equal(t, int64(3), resPkg)

		// Filter
		pruned, err := compiler.FilterXML(xmlData, "Catalog.Book", "b", "double(b.price) > 30.0")
		assert.NoError(t, err)
		assert.Contains(t, string(pruned), `id="2"`)
		assert.Contains(t, string(pruned), `id="3"`)
		assert.NotContains(t, string(pruned), `id="1"`)

		prunedPkg, err := celqueryengine.FilterXML(xmlData, "Catalog.Book", "b", "double(b.price) <= 15.0")
		assert.NoError(t, err)
		assert.Contains(t, string(prunedPkg), `id="1"`)
		assert.NotContains(t, string(prunedPkg), `id="2"`)
	})

	t.Run("QueryProto and FilterProto via compiler and package helpers", func(t *testing.T) {
		mask := &fieldmaskpb.FieldMask{Paths: []string{"trace_id", "order_id", "status"}}

		// Query
		res, err := compiler.QueryProto(`mask.paths.filter(p, p.endsWith("_id"))`, "mask", mask)
		assert.NoError(t, err)
		assert.Equal(t, []any{"trace_id", "order_id"}, res)

		resPkg, err := celqueryengine.QueryProto(`mask.paths.size()`, "mask", mask)
		assert.NoError(t, err)
		assert.Equal(t, int64(3), resPkg)

		// Filter
		pruned, err := compiler.FilterProto(mask, "paths", "p", `p.endsWith("_id")`)
		assert.NoError(t, err)
		assert.Equal(t, []string{"trace_id", "order_id"}, pruned.(*fieldmaskpb.FieldMask).Paths)

		prunedPkg, err := celqueryengine.FilterProto(mask, "paths", "p", `p == "status"`)
		assert.NoError(t, err)
		assert.Equal(t, []string{"status"}, prunedPkg.(*fieldmaskpb.FieldMask).Paths)
	})
}

