package celqueryengine

import (
	"fmt"
	"testing"
	"time"

	celqueryengine "github.com/e-component/cel-queryengine"
	objecteval "github.com/e-component/cel-queryengine/evaluators/object"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type AuditMeta struct {
	CreatedAt time.Time `json:"createdAt"`
	TenantID  string    `json:"tenantId" cel:"tenant_id"`
}

type OrderLineItem struct {
	SKU       string  `json:"sku"`
	UnitPrice float64 `json:"unitPrice"`
	Quantity  int     `json:"qty"`
}

type ShippingAddress struct {
	Street  string `json:"street"`
	City    string `json:"city"`
	Country string `json:"country"`
}

type CustomerProfile struct {
	CustomerID string            `json:"customerId"`
	Name       string            `json:"name"`
	Tier       string            `json:"tier"`
	Address    *ShippingAddress  `json:"address"`
	Tags       map[string]string `json:"tags"`
}

type DomainOrder struct {
	AuditMeta
	OrderID     string           `json:"orderId" gorm:"column:order_id"`
	Status      string           `json:"status"`
	TotalAmount float64          `json:"totalAmount"`
	Customer    *CustomerProfile `json:"customer"`
	Items       []OrderLineItem  `json:"items"`
	Notes       *string          `json:"notes"`
}

type UnregisteredDynamicStruct struct {
	Code  string `json:"code"`
	Value int    `json:"value"`
}

func TestEvaluateObject_NativeStructGraphWithoutJSONSerialization(t *testing.T) {
	// Cold-Load registration at startup returning a compile-time GraphTypeToken[DomainOrder]
	orderToken := celqueryengine.RegisterGraphType[DomainOrder]()

	now := time.Now().UTC()
	order := DomainOrder{
		AuditMeta: AuditMeta{
			CreatedAt: now.Add(-2 * time.Hour),
			TenantID:  "tenant-ecomponent-01",
		},
		OrderID:     "ORD-9001",
		Status:      "BOOKED",
		TotalAmount: 1450.75,
		Customer: &CustomerProfile{
			CustomerID: "CUST-77",
			Name:       "Alice Mercer",
			Tier:       "ENTERPRISE",
			Address: &ShippingAddress{
				Street:  "Av. Paulista 1000",
				City:    "Sao Paulo",
				Country: "BR",
			},
			Tags: map[string]string{
				"region":   "LATAM",
				"acquirer": "MERCADO_PAGO",
			},
		},
		Items: []OrderLineItem{
			{SKU: "CEL-SOLO", UnitPrice: 99.0, Quantity: 2},
			{SKU: "CEL-ENT", UnitPrice: 1252.75, Quantity: 1},
		},
		Notes: nil,
	}

	// 1. Evaluate using Cold-Load GraphTypeToken[DomainOrder]
	matched, err := celqueryengine.EvaluateTypedObject(
		orderToken,
		`order.OrderID == "ORD-9001" && order.status == "BOOKED" && total_amount > 1000.0 && customer.Tier == "ENTERPRISE" && customer.address.city == "Sao Paulo" && customer.tags["acquirer"] == "MERCADO_PAGO" && items.exists(i, i.sku == "CEL-ENT" && i.qty == 1) && tenant_id == "tenant-ecomponent-01"`,
		"order",
		order,
	)
	require.NoError(t, err)
	assert.True(t, matched)

	// 2. Evaluate pointer to struct and native time.Time comparison (`CreatedAt < now()`)
	matchedTime, err := celqueryengine.EvaluateObject(
		`order.createdAt < now() && !has(order.notes)`,
		"order",
		&order,
	)
	require.NoError(t, err)
	assert.True(t, matchedTime)

	// 3. Query projection over native struct slice comprehension
	skus, err := celqueryengine.QueryObject(
		`order.items.filter(i, i.unitPrice > 100.0).map(i, i.SKU)`,
		"order",
		order,
	)
	require.NoError(t, err)
	assert.Equal(t, []any{"CEL-ENT"}, skus)

	// 4. Negative test: Must-FAIL on invalid syntax
	_, err = celqueryengine.EvaluateObject(`order.status === "INVALID"`, "order", order)
	require.Error(t, err)
}

func TestEvaluateObject_NullSafeIntermediatePointers(t *testing.T) {
	// Customer is non-nil, but Address is nil; and another order has Customer == nil
	orderWithNilAddress := DomainOrder{
		OrderID: "ORD-NIL-ADDR",
		Status:  "PENDING",
		Customer: &CustomerProfile{
			Name:    "No Address User",
			Address: nil,
		},
	}

	// Chained navigation across nil intermediate pointer (`order.customer.address.city == "SP"`) must NOT panic or error:
	// it safely evaluates to false (`null == "SP"` -> false)
	matched, err := celqueryengine.EvaluateObject(
		`order.customer.address.city == "SP"`,
		"order",
		orderWithNilAddress,
	)
	require.NoError(t, err)
	assert.False(t, matched)

	orderWithNilCustomer := DomainOrder{
		OrderID:  "ORD-NIL-CUST",
		Status:   "PENDING",
		Customer: nil,
	}
	matched2, err := celqueryengine.EvaluateObject(
		`!has(order.customer) && order.customer.address.country != "BR"`,
		"order",
		orderWithNilCustomer,
	)
	require.NoError(t, err)
	assert.True(t, matched2)
}

func TestFilterGraphObject_CopyOnWriteNeverMutatesSource(t *testing.T) {
	original := &DomainOrder{
		OrderID:     "ORD-COW-1",
		Status:      "PAID",
		TotalAmount: 1450.75,
		Customer: &CustomerProfile{
			CustomerID: "CUST-1",
			Name:       "Alice",
			Tier:       "ENTERPRISE",
		},
		Items: []OrderLineItem{
			{SKU: "CEL-FREE", UnitPrice: 0.0, Quantity: 1},
			{SKU: "CEL-SOLO", UnitPrice: 99.0, Quantity: 2},
			{SKU: "CEL-ENT", UnitPrice: 399.0, Quantity: 5},
		},
	}

	// Prune `order.items` in MATCH mode
	prunedMatch, err := celqueryengine.FilterGraphObject(
		original,
		"order.items",
		"item",
		`item.unitPrice > 0.0`,
		celqueryengine.QueryModeMatch,
	)
	require.NoError(t, err)

	// Prune `order.items` in NON_MATCH complement mode
	prunedNonMatch, err := celqueryengine.FilterGraphObject(
		original,
		"items",
		"item",
		`item.unitPrice > 0.0`,
		celqueryengine.QueryModeNonMatch,
	)
	require.NoError(t, err)

	// 1. Original source graph MUST remain 100% untouched (3 items)
	require.Len(t, original.Items, 3)
	assert.NotSame(t, original, prunedMatch)

	// 2. MATCH graph has 2 paid items
	require.Len(t, prunedMatch.Items, 2)
	assert.Equal(t, "CEL-SOLO", prunedMatch.Items[0].SKU)
	assert.Equal(t, "CEL-ENT", prunedMatch.Items[1].SKU)

	// 3. NON_MATCH graph has 1 free item
	require.Len(t, prunedNonMatch.Items, 1)
	assert.Equal(t, "CEL-FREE", prunedNonMatch.Items[0].SKU)
}

func TestApplyObjectFieldMask_CopyOnWriteProjection(t *testing.T) {
	original := &DomainOrder{
		AuditMeta: AuditMeta{
			TenantID: "tenant-secret-99",
		},
		OrderID:     "ORD-MASK-1",
		Status:      "PAID",
		TotalAmount: 999.99,
		Customer: &CustomerProfile{
			CustomerID: "CUST-SECRET",
			Name:       "Alice Mercer",
			Tier:       "ENTERPRISE",
			Address: &ShippingAddress{
				Street:  "Secret Street 123",
				City:    "Sao Paulo",
				Country: "BR",
			},
		},
		Items: []OrderLineItem{
			{SKU: "CEL-ENT", UnitPrice: 399.0, Quantity: 2},
		},
	}

	masked, err := celqueryengine.ApplyObjectFieldMask(original, []string{
		"orderId",
		"customer.name",
		"customer.address.city",
		"items.sku",
	})
	require.NoError(t, err)

	// Original must remain untouched!
	assert.Equal(t, 999.99, original.TotalAmount)
	assert.Equal(t, "CUST-SECRET", original.Customer.CustomerID)
	assert.Equal(t, "Secret Street 123", original.Customer.Address.Street)
	assert.Equal(t, 399.0, original.Items[0].UnitPrice)

	// Masked copy retains ONLY masked paths and zeroes out unmasked fields
	assert.Equal(t, "ORD-MASK-1", masked.OrderID)
	assert.Equal(t, 0.0, masked.TotalAmount)
	assert.Equal(t, "", masked.Status)
	assert.Equal(t, "Alice Mercer", masked.Customer.Name)
	assert.Equal(t, "", masked.Customer.CustomerID)
	assert.Equal(t, "Sao Paulo", masked.Customer.Address.City)
	assert.Equal(t, "", masked.Customer.Address.Street)
	require.Len(t, masked.Items, 1)
	assert.Equal(t, "CEL-ENT", masked.Items[0].SKU)
	assert.Equal(t, 0.0, masked.Items[0].UnitPrice)
}

func TestStrictColdLoadOnly_FailsFastOnUnregisteredType(t *testing.T) {
	objecteval.SetStrictColdLoadOnlyForTesting(true)
	defer objecteval.SetStrictColdLoadOnlyForTesting(false)

	// DomainOrder was cold-registered via RegisterGraphType[DomainOrder](), so it succeeds:
	ok, err := celqueryengine.EvaluateObject(`order.status == "PAID"`, "order", DomainOrder{Status: "PAID"})
	require.NoError(t, err)
	assert.True(t, ok)

	// UnregisteredDynamicStruct was NOT cold-registered, so StrictColdLoadOnly MUST fail fast:
	_, err = celqueryengine.EvaluateObject(`item.code == "X"`, "item", UnregisteredDynamicStruct{Code: "X", Value: 1})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "StrictColdLoadOnly violation")
}

func TestBoundedLRUProgramCache_EvictsCleanlyWithoutLeaking(t *testing.T) {
	cache := objecteval.NewBoundedLRUCache[string, int](4)
	for i := 0; i < 10; i++ {
		cache.Put(fmt.Sprintf("expr-%d", i), i)
	}
	assert.Equal(t, 4, cache.Len())
	_, foundOld := cache.Get("expr-0")
	assert.False(t, foundOld)
	valLatest, foundLatest := cache.Get("expr-9")
	assert.True(t, foundLatest)
	assert.Equal(t, 9, valLatest)
}

func TestFilterSlice_StronglyTypedGenericGoSlices(t *testing.T) {
	orders := []DomainOrder{
		{
			OrderID:     "ORD-1",
			Status:      "PAID",
			TotalAmount: 199.00,
			Customer:    &CustomerProfile{Name: "Alice", Tier: "SOLO"},
		},
		{
			OrderID:     "ORD-2",
			Status:      "PENDING",
			TotalAmount: 49.00,
			Customer:    &CustomerProfile{Name: "Bob", Tier: "FREE"},
		},
		{
			OrderID:     "ORD-3",
			Status:      "PAID",
			TotalAmount: 1990.00,
			Customer:    &CustomerProfile{Name: "Carol", Tier: "ENTERPRISE"},
		},
	}

	paidOrders, err := celqueryengine.FilterSlice(orders, "o", `o.status == "PAID" && o.customer.tier in ["SOLO", "ENTERPRISE"]`)
	require.NoError(t, err)
	require.Len(t, paidOrders, 2)
	assert.Equal(t, "ORD-1", paidOrders[0].OrderID)
	assert.Equal(t, "ORD-3", paidOrders[1].OrderID)

	unpaidOrders, err := celqueryengine.FilterSliceWithMode(orders, "o", `o.status == "PAID"`, celqueryengine.QueryModeNonMatch)
	require.NoError(t, err)
	require.Len(t, unpaidOrders, 1)
	assert.Equal(t, "ORD-2", unpaidOrders[0].OrderID)
}
