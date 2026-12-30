package celqueryengine_test

import (
	"testing"

	celqueryengine "github.com/e-component/cel-queryengine"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
)

type benchCustomer struct {
	Tier    string `json:"tier"`
	Country string `json:"country"`
}

type benchItem struct {
	SKU   string  `json:"sku"`
	Price float64 `json:"price"`
}

type benchOrder struct {
	OrderID     string         `json:"orderId"`
	Status      string         `json:"status"`
	TotalAmount float64        `json:"totalAmount"`
	Customer    *benchCustomer `json:"customer"`
	Items       []benchItem    `json:"items"`
}

func BenchmarkEvaluateObject_WarmCache(b *testing.B) {
	token := celqueryengine.RegisterGraphType[benchOrder]()
	order := benchOrder{
		OrderID:     "ORD-2027-9001",
		Status:      "PAID",
		TotalAmount: 1450.75,
		Customer:    &benchCustomer{Tier: "ENTERPRISE", Country: "BR"},
		Items:       []benchItem{{SKU: "CEL-PRO", Price: 1450.75}},
	}
	expr := `order.status == "PAID" && order.totalAmount > 500.0 && order.customer.tier == "ENTERPRISE"`

	// Warm cache
	_, _ = celqueryengine.EvaluateTypedObject(token, expr, "order", order)

	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			ok, err := celqueryengine.EvaluateTypedObject(token, expr, "order", order)
			if err != nil || !ok {
				b.Fatalf("unexpected result: ok=%v err=%v", ok, err)
			}
		}
	})
}

func BenchmarkFilterSlice_1000Structs(b *testing.B) {
	items := make([]benchOrder, 1000)
	for i := range items {
		status := "PENDING"
		if i%3 == 0 {
			status = "PAID"
		}
		items[i] = benchOrder{
			OrderID:     "ORD-1",
			Status:      status,
			TotalAmount: float64(i * 10),
			Customer:    &benchCustomer{Tier: "SOLO", Country: "US"},
		}
	}
	pred := `item.status == "PAID" && item.totalAmount >= 1000.0`
	_, _ = celqueryengine.FilterSlice(items, "item", pred)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, err := celqueryengine.FilterSlice(items, "item", pred)
		if err != nil || len(res) == 0 {
			b.Fatalf("unexpected filter error: %v", err)
		}
	}
}

func BenchmarkEvaluateJSON_PreParsedMap_Parallel(b *testing.B) {
	doc := map[string]any{
		"status":      "BOOKED",
		"totalAmount": 1280.50,
		"provider":    "ACME",
	}
	expr := `order.status == "BOOKED" && order.totalAmount >= 1000.0`
	_, _ = celqueryengine.EvaluateJSON(expr, "order", doc)

	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			ok, err := celqueryengine.EvaluateJSON(expr, "order", doc)
			if err != nil || !ok {
				b.Fatalf("unexpected: %v", err)
			}
		}
	})
}

func BenchmarkEvaluateProto_WarmCache_Parallel(b *testing.B) {
	msg := &fieldmaskpb.FieldMask{Paths: []string{"order_id", "status", "total_amount"}}
	expr := `mask.paths.size() == 3 && "status" in mask.paths`
	_, _ = celqueryengine.EvaluateProto(expr, "mask", msg)

	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			ok, err := celqueryengine.EvaluateProto(expr, "mask", msg)
			if err != nil || !ok {
				b.Fatalf("unexpected: %v", err)
			}
		}
	})
}

func BenchmarkGormCompileAndTranslate_WarmCache_Parallel(b *testing.B) {
	fieldMap := map[string]string{
		"order.status":      "o.status",
		"order.totalAmount": "o.total_amount",
	}
	expr := `order.status == "PAID" && order.totalAmount >= 250.0`
	_, _, _ = celqueryengine.DefaultCompiler.CompileAndTranslate(expr, fieldMap)

	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			sql, args, err := celqueryengine.DefaultCompiler.CompileAndTranslate(expr, fieldMap)
			if err != nil || sql == "" || len(args) != 2 {
				b.Fatalf("unexpected: %v", err)
			}
		}
	})
}
