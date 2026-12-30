package celqueryengine

import (
	"testing"
	"time"

	celqueryengine "github.com/e-component/cel-queryengine"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gen/field"
)

type OrderLifecycleStatus string

const (
	OrderLifecycleBooked    OrderLifecycleStatus = "BOOKED"
	OrderLifecyclePaid      OrderLifecycleStatus = "PAID"
	OrderLifecycleCancelled OrderLifecycleStatus = "CANCELLED"
)

func (s OrderLifecycleStatus) String() string {
	return string(s)
}

// =============================================================================
// Sample Generated CEL Descriptor Structs (mimicking protoc-gen-cel-descriptors)
// =============================================================================

type OrderLineItemCelFields struct {
	prefix    string
	SKU       celqueryengine.StringField[*OrderLineItem]
	UnitPrice celqueryengine.NumberField[*OrderLineItem, float64]
	Quantity  celqueryengine.NumberField[*OrderLineItem, int]
}

func NewOrderLineItemCelFields(prefix string) OrderLineItemCelFields {
	return OrderLineItemCelFields{
		prefix:    prefix,
		SKU:       celqueryengine.NewPrefixedStringField[*OrderLineItem](prefix, "sku", "sku", "SKU"),
		UnitPrice: celqueryengine.NewPrefixedNumberField[*OrderLineItem, float64](prefix, "unitPrice", "unit_price", "UnitPrice"),
		Quantity:  celqueryengine.NewPrefixedNumberField[*OrderLineItem, int](prefix, "qty", "qty", "Quantity"),
	}
}

type ShippingAddressCelFields struct {
	prefix  string
	Street  celqueryengine.StringField[*ShippingAddress]
	City    celqueryengine.StringField[*ShippingAddress]
	Country celqueryengine.StringField[*ShippingAddress]
}

func NewShippingAddressCelFields(prefix string) ShippingAddressCelFields {
	return ShippingAddressCelFields{
		prefix:  prefix,
		Street:  celqueryengine.NewPrefixedStringField[*ShippingAddress](prefix, "street", "street", "Street"),
		City:    celqueryengine.NewPrefixedStringField[*ShippingAddress](prefix, "city", "city", "City"),
		Country: celqueryengine.NewPrefixedStringField[*ShippingAddress](prefix, "country", "country", "Country"),
	}
}

type CustomerProfileCelFields struct {
	prefix     string
	CustomerID celqueryengine.StringField[*CustomerProfile]
	Name       celqueryengine.StringField[*CustomerProfile]
	Tier       celqueryengine.StringField[*CustomerProfile]
	Address    ShippingAddressCelFields
	Tags       celqueryengine.MapField[*CustomerProfile, string, string]
}

func NewCustomerProfileCelFields(prefix string) CustomerProfileCelFields {
	return CustomerProfileCelFields{
		prefix:     prefix,
		CustomerID: celqueryengine.NewPrefixedStringField[*CustomerProfile](prefix, "customerId", "customer_id", "CustomerID"),
		Name:       celqueryengine.NewPrefixedStringField[*CustomerProfile](prefix, "name", "name", "Name"),
		Tier:       celqueryengine.NewPrefixedStringField[*CustomerProfile](prefix, "tier", "tier", "Tier"),
		Address:    NewShippingAddressCelFields(celqueryengine.JoinFieldPrefix(prefix, "address")),
		Tags:       celqueryengine.NewPrefixedMapField[*CustomerProfile, string, string](prefix, "tags", "tags", "Tags"),
	}
}

type DomainOrderCelFields struct {
	prefix      string
	OrderID     celqueryengine.StringField[*DomainOrder]
	Status      celqueryengine.EnumField[*DomainOrder, OrderLifecycleStatus]
	TotalAmount celqueryengine.NumberField[*DomainOrder, float64]
	CreatedAt   celqueryengine.TimeField[*DomainOrder]
	Customer    CustomerProfileCelFields
	Items       celqueryengine.SliceField[*DomainOrder, OrderLineItem]
}

var DomainOrderCEL = NewDomainOrderCelFields("")

func NewDomainOrderCelFields(prefix string) DomainOrderCelFields {
	return DomainOrderCelFields{
		prefix:      prefix,
		OrderID:     celqueryengine.NewPrefixedStringField[*DomainOrder](prefix, "orderId", "order_id", "OrderID"),
		Status:      celqueryengine.NewPrefixedEnumField[*DomainOrder, OrderLifecycleStatus](prefix, "status", "status", "Status"),
		TotalAmount: celqueryengine.NewPrefixedNumberField[*DomainOrder, float64](prefix, "totalAmount", "total_amount", "TotalAmount"),
		CreatedAt:   celqueryengine.NewPrefixedTimeField[*DomainOrder](prefix, "createdAt", "created_at", "CreatedAt"),
		Customer:    NewCustomerProfileCelFields(celqueryengine.JoinFieldPrefix(prefix, "customer")),
		Items:       celqueryengine.NewPrefixedSliceField[*DomainOrder, OrderLineItem](prefix, "items", "items", "Items"),
	}
}

func (d DomainOrderCelFields) WithRoot(rootVar string) DomainOrderCelFields {
	return NewDomainOrderCelFields(rootVar)
}

func (d DomainOrderCelFields) FieldMap() map[string]string {
	return map[string]string{
		"orderId":      "OrderID",
		"order_id":     "OrderID",
		"status":       "Status",
		"totalAmount":  "TotalAmount",
		"total_amount": "TotalAmount",
		"createdAt":    "CreatedAt",
		"created_at":   "CreatedAt",
	}
}

func (d DomainOrderCelFields) Query() *celqueryengine.QueryBuilder[*DomainOrder] {
	return celqueryengine.NewQuery[*DomainOrder](d.FieldMap())
}

// =============================================================================
// Unit Tests
// =============================================================================

func TestTypedQueryBuilder_ComposesCanonicalCelAndCompilesToSql(t *testing.T) {
	cutoff := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)

	q := DomainOrderCEL.Query().
		Where(
			DomainOrderCEL.Status.In(OrderLifecycleBooked, OrderLifecyclePaid),
			DomainOrderCEL.TotalAmount.Gte(250.50),
			DomainOrderCEL.OrderID.StartsWith("ORD-2026-"),
			DomainOrderCEL.CreatedAt.AfterOrEqual(cutoff),
		).
		SelectMask(
			DomainOrderCEL.OrderID,
			DomainOrderCEL.Status,
			DomainOrderCEL.TotalAmount,
		)

	expectedCel := `status in ["BOOKED", "PAID"] && totalAmount >= 250.5 && orderId.startsWith("ORD-2026-") && createdAt >= "2026-11-05T12:00:00Z"`
	assert.Equal(t, expectedCel, q.ToCel())
	assert.Equal(t, []string{"orderId", "status", "totalAmount"}, q.FieldMaskPaths())
	assert.Equal(t, []string{"orderId", "status", "totalAmount"}, q.FieldMask().GetPaths())

	sql, args, err := q.CompileSQL()
	require.NoError(t, err)
	assert.Contains(t, sql, "`Status` IN (?)")
	assert.Contains(t, sql, "`TotalAmount` >= ?")
	assert.Contains(t, sql, "`OrderID` LIKE ?")
	assert.Contains(t, sql, "`CreatedAt` >= ?")
	require.Len(t, args, 4)
	assert.Equal(t, []any{"BOOKED", "PAID"}, args[0])
	assert.Equal(t, 250.5, args[1])
	assert.Equal(t, "ORD-2026-%", args[2])
	assert.Equal(t, "2026-11-05T12:00:00Z", args[3])
}

func TestTypedDescriptors_NestedComprehensionsAndNativeGraphEvaluation(t *testing.T) {
	orderDesc := DomainOrderCEL.WithRoot("order")

	// Build a rich expression with nested descriptors, MapField.KeyEq, and ExistsWith comprehension:
	expr := celqueryengine.And(
		orderDesc.Status.Eq(OrderLifecycleBooked),
		orderDesc.TotalAmount.Gt(1000.0),
		orderDesc.Customer.Tier.Eq("ENTERPRISE"),
		orderDesc.Customer.Address.City.Eq("Sao Paulo"),
		orderDesc.Customer.Tags.KeyEq("acquirer", "MERCADO_PAGO"),
		celqueryengine.ExistsWith(
			orderDesc.Items,
			"item",
			NewOrderLineItemCelFields,
			func(item OrderLineItemCelFields) celqueryengine.Expr {
				return item.SKU.Eq("CEL-ENT").And(item.UnitPrice.Gt(500.0))
			},
		),
	)

	assert.Equal(
		t,
		`order.status == "BOOKED" && order.totalAmount > 1000 && order.customer.tier == "ENTERPRISE" && order.customer.address.city == "Sao Paulo" && order.customer.tags["acquirer"] == "MERCADO_PAGO" && order.items.exists(item, item.sku == "CEL-ENT" && item.unitPrice > 500)`,
		expr.ToCel(),
	)

	order := DomainOrder{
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
				"acquirer": "MERCADO_PAGO",
			},
		},
		Items: []OrderLineItem{
			{SKU: "CEL-SOLO", UnitPrice: 99.0, Quantity: 2},
			{SKU: "CEL-ENT", UnitPrice: 1252.75, Quantity: 1},
		},
	}

	matched, err := celqueryengine.EvaluateObjectExpr(expr, "order", order)
	require.NoError(t, err)
	assert.True(t, matched)
}

func TestTypedDescriptors_FilterGraphAndApplyTypedFieldMask(t *testing.T) {
	original := &DomainOrder{
		OrderID:     "ORD-TYPED-1",
		Status:      "PAID",
		TotalAmount: 1450.75,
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
			{SKU: "CEL-FREE", UnitPrice: 0.0, Quantity: 1},
			{SKU: "CEL-SOLO", UnitPrice: 99.0, Quantity: 2},
			{SKU: "CEL-ENT", UnitPrice: 399.0, Quantity: 5},
		},
	}

	itemDesc := NewOrderLineItemCelFields("item")

	// 1. Prune `Items` collection using typed descriptor (`FilterGraphObjectExpr`)
	pruned, err := celqueryengine.FilterGraphObjectExpr(
		original,
		DomainOrderCEL.Items,
		"item",
		itemDesc.UnitPrice.Gt(0.0).And(itemDesc.Quantity.Gte(2)),
	)
	require.NoError(t, err)
	require.Len(t, original.Items, 3) // Copy-on-Write: original untouched
	require.Len(t, pruned.Items, 2)
	assert.Equal(t, "CEL-SOLO", pruned.Items[0].SKU)
	assert.Equal(t, "CEL-ENT", pruned.Items[1].SKU)

	// 2. Apply strongly-typed FieldMask (`ApplyObjectTypedFieldMask`) without magic strings
	masked, err := celqueryengine.ApplyObjectTypedFieldMask(
		pruned,
		DomainOrderCEL.OrderID,
		DomainOrderCEL.Customer.Name,
		DomainOrderCEL.Customer.Address.City,
	)
	require.NoError(t, err)
	assert.Equal(t, "ORD-TYPED-1", masked.OrderID)
	assert.Equal(t, 0.0, masked.TotalAmount)
	assert.Equal(t, "Alice Mercer", masked.Customer.Name)
	assert.Equal(t, "", masked.Customer.CustomerID)
	assert.Equal(t, "Sao Paulo", masked.Customer.Address.City)
	assert.Equal(t, "", masked.Customer.Address.Street)
}

func TestFromGormGenBridge_ZeroCodegenTypedFields(t *testing.T) {
	// Bridge existing gorm.io/gen `field.Expr` columns directly into CEL typed descriptors
	gormTicketNumber := field.NewString("SupportTicket", "TicketNumber")
	gormRoundCount := field.NewInt32("SupportTicket", "RoundCount")
	gormIsEscalated := field.NewBool("SupportTicket", "IsEscalated")

	ticketNumberField := celqueryengine.FromGormString[any](gormTicketNumber)
	roundCountField := celqueryengine.FromGormNumber[any, int32](gormRoundCount)
	isEscalatedField := celqueryengine.FromGormBool[any](gormIsEscalated)

	expr := celqueryengine.And(
		ticketNumberField.StartsWith("CNT-2026-"),
		roundCountField.Between(1, 3),
		isEscalatedField.IsFalse(),
	)

	assert.Equal(t, `TicketNumber.startsWith("CNT-2026-") && RoundCount >= 1 && RoundCount <= 3 && IsEscalated == false`, expr.ToCel())

	sql, args, err := celqueryengine.CompileAndTranslateTyped(expr, nil)
	require.NoError(t, err)
	assert.Equal(t, "((`TicketNumber` LIKE ? AND `RoundCount` >= ?) AND (`RoundCount` <= ? AND `IsEscalated` = ?))", sql)
	assert.Equal(t, []any{"CNT-2026-%", int64(1), int64(3), false}, args)
}
