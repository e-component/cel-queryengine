# CEL QueryEngine for Go (`cel-queryengine`) — User & Architecture Guide

[![License](https://img.shields.io/badge/License-Apache_2.0-blue.svg)](https://opensource.org/licenses/Apache-2.0)
[![Go Version](https://img.shields.io/badge/Go-1.26%2B-00ADD8?logo=go)](https://go.dev/)
[![Google AIP-160](https://img.shields.io/badge/Google_AIP-160_%7C_157_%7C_158-F97316)](https://google.aip.dev/160)

High-performance, agnostic **Google Common Expression Language (CEL — AIP-160)** compiler, **Zero-Serialization Native Go Object Graph Evaluator**, **SQL/GORM AST translator**, **AIP-157 FieldMask projector** (both SQL & Copy-on-Write Object Graph), **AIP-158 cursor paginator**, and **multi-format wire evaluator (JSON, SOAP/XML, Protobuf)** for Go.

> 💡 **Authoring, debugging, or testing CEL expressions across Go structs, REST, gRPC, SOAP, MCP, and SQL?**  
> Download **[CEL Studio](https://www.cel-studio.io)** (Free Forever Desktop App for macOS, Windows & Linux) or install the **[CEL Studio VS Code Extension](https://marketplace.visualstudio.com/items?itemName=e-component.vscode-cel-studio)** — featuring live CEL Monaco autocomplete, 1-click Go & .NET code generation, a 2D Organic Workflow Debugger, and a built-in MCP Server for AI coding agents.

## Installation

```bash
go get github.com/e-component/cel-queryengine
```

---

## Table of Contents

1. [Architecture & Two-Tiered Reflection Cache](#1-architecture--two-tiered-reflection-cache)
2. [Complete API & Type Reference](#2-complete-api--type-reference)
3. [Hello Graph: Native Go Object Graph User Guide (`evaluators/object`)](#3-hello-graph-native-go-object-graph-user-guide-evaluatorsobject)
   - [3.1 Mode 1 — Zero-Ceremony Hot-Load ("Hello Graph")](#31-mode-1--zero-ceremony-hot-load-hello-graph)
   - [3.2 Copy-on-Write Deep Graph Pruning (`FilterGraphObject`) & FieldMask (`ApplyObjectFieldMask`)](#32-copy-on-write-deep-graph-pruning-filtergraphobject--fieldmask-applyobjectfieldmask)
   - [3.3 Mode 2 — Startup Cold-Load (`RegisterGraphType` & `GraphTypeToken`)](#33-mode-2--startup-cold-load-registergraphtype--graphtypetoken)
   - [3.4 Mode 3 — Maximum Performance Chasers: Compile-Time `cel_strict_cold_load`](#34-mode-3--maximum-performance-chasers-compile-time-cel_strict_cold_load)
4. [Relational Database Guide: AIP-160 SQL/GORM, AIP-157 FieldMask & AIP-158 Pagination](#4-relational-database-guide-aip-160-sqlgorm-aip-157-fieldmask--aip-158-pagination)
5. [IDE-First Strongly-Typed Syntax Sugar: `QueryBuilder[T]`, `protoc-gen-cel-descriptors` & `gorm/gen` Bridge](#5-ide-first-strongly-typed-syntax-sugar-querybuildert-protoc-gen-cel-descriptors--gormgen-bridge)
   - [5.1 Zero-Magic-String Descriptors (`StringField[T]`, `NumberField[T, N]`, `EnumField[T, E]`, `SliceField[T, E]`)](#51-zero-magic-string-descriptors-stringfieldt-numberfieldt-n-enumfieldt-e-slicefieldt-e)
   - [5.2 Automated Protobuf Codegen (`protoc-gen-cel-descriptors`)](#52-automated-protobuf-codegen-protoc-gen-cel-descriptors)
   - [5.3 Fluent `QueryBuilder[T]` (CEL + FieldMask + GORM + Native Graph)](#53-fluent-querybuildert-cel--fieldmask--gorm--native-graph)
   - [5.4 Zero-Codegen `gorm.io/gen` Bridge (`FromGormString`, `FromGormNumber`, `FromGormBool`, `FromGormTime`)](#54-zero-codegen-gormiogen-bridge-fromgormstring-fromgormnumber-fromgormbool-fromgormtime)
6. [Wire Payloads Guide: JSON, SOAP/XML & Protobuf](#6-wire-payloads-guide-json-soapxml--protobuf)
7. [Built-In CEL Extension Macros (`celext`)](#7-built-in-cel-extension-macros-celext)
8. [License & Companion Projects](#8-license--companion-projects)

---

## 1. Architecture & Two-Tiered Reflection Cache

When evaluating dynamic Google CEL expressions over complex, third-party or domain Directed Acyclic Graph (DAG) Go structs, structural types (`reflect.Type`) are static while object instances and user expressions vary dynamically.

`cel-queryengine` separates execution responsibilities into a **Two-Tiered Caching Architecture** that eliminates `json.Marshal` / `json.Unmarshal` overhead, prevents reflection allocations on the hot path, and guarantees bounded memory consumption under untrusted multi-tenant workloads:

```text
                  ┌──────────────────────────────────────────┐
                  │        Incoming Dynamic Request          │
                  └────────────────────┬─────────────────────┘
                                       │
                ┌──────────────────────┴──────────────────────┐
                ▼                                             ▼
  ┌───────────────────────────┐                 ┌───────────────────────────┐
  │     CEL Expression        │                 │  Native Go Struct / DAG   │
  │  (Max 8 KB Guardrail)     │                 │   (Zero Serialization)    │
  └─────────────┬─────────────┘                 └─────────────┬─────────────┘
                │                                             │
                ▼                                             ▼
  ┌───────────────────────────┐                 ┌───────────────────────────┐
  │   Tier 1: Bounded LRU     │                 │  Tier 2: Structural DAG   │
  │     AST/Program Cache     │                 │       Metadata Cache      │
  │  (1,024 compiled ASTs,    │                 │  • Cold-Load: sync.Map    │
  │   sharded RWMutex + list) │                 │  • Hot-Load: 2,048 LRU    │
  └─────────────┬─────────────┘                 └─────────────┬─────────────┘
                │                                             │
                └──────────────────────┬──────────────────────┘
                                       │
                                       ▼
                        ┌──────────────────────────────┐
                        │   High-Speed Safe Execution  │
                        │ • O(1) IndexSequence Lookup  │
                        │ • Null-Safe Pointer Chaining │
                        │ • Copy-on-Write Graph Spine  │
                        └──────────────────────────────┘
```

### Core Architectural Guarantees

1. **Zero JSON Serialization (`O(1)` Multi-Hop `IndexSequence`)**:
   - Struct fields (including promoted fields from embedded anonymous structs) are indexed once per `reflect.Type` across all naming conventions (`cel:"..."` tag, `json:"..."` tag, exact `PascalCase`, `camelCase`, and `snake_case`) and accessed via `reflect.Value.FieldByIndex`.
2. **Copy-on-Write (`COW`) Immutability**:
   - Graph transformation operations (`FilterGraphObject` and `ApplyObjectFieldMask`) **never mutate your source struct or pointers**. Only the structural spine along the modified path is shallow-cloned, sharing unmodified subtrees safely across goroutines.
3. **Null-Safe Intermediate Pointer Navigation**:
   - Chained navigation across `nil` intermediate struct pointers (e.g., `order.customer.address.city == "SP"` when `order.Customer == nil`) safely propagates `NullSafeValue` (`false` on equality, `!has(order.customer) == true`) without panicking or failing with `no such key`.
4. **Hot-Load by Default + Cold-Load Pre-Warming + Strict Compile-Time Gate**:
   - Works out-of-the-box with zero registration ceremony (**Hot-Load**), supports recursive startup DAG pre-warming via `RegisterGraphType[T]()` (**Cold-Load**), and offers `-tags cel_strict_cold_load` for ultra-low-latency / zero-trust environments.

---

## 2. Complete API & Type Reference

### 2.1 Root Package (`github.com/e-component/cel-queryengine`)

| Function / Type | Signature | Purpose |
| :--- | :--- | :--- |
| `CelCompiler` | `struct` | Unified facade for SQL/GORM translation and in-memory Object, JSON, XML, and Protobuf evaluation. |
| `NewCelCompiler` | `func NewCelCompiler(declarations ...cel.EnvOption) (*CelCompiler, error)` | Creates a `CelCompiler` pre-configured with standard CEL macros (`now()`, `uuid()`, `format()`, etc.). |
| `DefaultCompiler` | `var DefaultCompiler *CelCompiler` | Ready-to-use package-level `CelCompiler` instance. |
| `QueryMode` | `type QueryMode string` (`QueryModeMatch`, `QueryModeNonMatch`) | Selects whether collection filtering keeps matching items (`MATCH`) or the complement (`NON_MATCH`). |
| **Object Graph Reflection** | | |
| `RegisterGraphType[T]` | `func RegisterGraphType[T any]() GraphTypeToken[T]` | **Cold-Load**: Recursively traverses `T` and all reachable struct types in its DAG at startup, caching all field access paths and returning a `GraphTypeToken[T]`. |
| `RegisterGraphTypes` | `func RegisterGraphTypes(samples ...any)` | **Cold-Load**: Pre-warms the structural DAG cache for one or more sample struct values or pointers. |
| `GraphTypeToken[T]` | `type GraphTypeToken[T any] struct` | Compile-time proof token returned by `RegisterGraphType[T]()` for use with `EvaluateTypedObject[T]`. |
| `StrictColdLoadOnly` | `const StrictColdLoadOnly bool` | `true` when compiled with `-tags cel_strict_cold_load`; `false` by default. |
| `EvaluateObject` | `func EvaluateObject(filter, rootVarName string, input any) (bool, error)` | Evaluates a boolean CEL filter directly against a native Go struct, pointer, slice, or map. |
| `EvaluateTypedObject[T]` | `func EvaluateTypedObject[T any](token GraphTypeToken[T], filter, rootVarName string, input T) (bool, error)` | Evaluates a boolean CEL filter against a strongly-typed cold-loaded graph root `T`. |
| `QueryObject` | `func QueryObject(expression, rootVarName string, input any) (any, error)` | Evaluates any CEL expression (projection, arithmetic, comprehension, map/list) over a native Go struct graph. |
| `FilterSlice[T]` | `func FilterSlice[T any](items []T, itemVarName, celPredicate string) ([]T, error)` | Filters a strongly-typed Go slice `[]T` using a CEL predicate without JSON serialization. |
| `FilterSliceWithMode[T]` | `func FilterSliceWithMode[T any](items []T, itemVarName, celPredicate string, mode QueryMode) ([]T, error)` | Filters `[]T` returning either `QueryModeMatch` or `QueryModeNonMatch` items. |
| `FilterGraphObject[T]` | `func FilterGraphObject[T any](root T, collectionPath, itemVarName, celPredicate string, mode ...QueryMode) (T, error)` | **Copy-on-Write**: Prunes a deep nested slice inside `root` along `collectionPath` and returns a new `T` without mutating `root`. |
| `ApplyObjectFieldMask[T]` | `func ApplyObjectFieldMask[T any](source T, maskPaths []string) (T, error)` | **Copy-on-Write**: Projects an AIP-157 FieldMask onto a native Go struct graph, zeroing unmasked fields on a cloned spine without mutating `source`. |
| **SQL / GORM & AIP-157 / AIP-158** | | |
| `ApplyCelFilter` | `func ApplyCelFilter(db *gorm.DB, filter string, fieldMap map[string]string, opts ...cel.EnvOption) (*gorm.DB, error)` | Compiles an AIP-160 CEL filter into parameterized GORM SQL `WHERE` clauses. |
| `ApplyFieldMask` | `func ApplyFieldMask(db *gorm.DB, mask *fieldmaskpb.FieldMask, fieldMap map[string]string, mandatoryColumns ...string) *gorm.DB` | Projects an AIP-157 `google.protobuf.FieldMask` into a GORM `.Select(...)` clause. |
| `EncodePageToken` | `func EncodePageToken(offset int, cursorID string) string` | Encodes an AIP-158 opaque Base64 pagination token. |
| `DecodePageToken` | `func DecodePageToken(token string) (*PageCursor, error)` | Decodes an AIP-158 Base64 `page_token` into offset and cursor ID. |
| **JSON, XML/SOAP & Protobuf** | | |
| `EvaluateJSON` / `QueryJSON` | `func EvaluateJSON(filter, rootVar string, jsonInput any) (bool, error)` | Evaluates CEL boolean filters or arbitrary queries over JSON bytes/strings/maps. |
| `FilterJSON` / `FilterGraphJSON` | `func FilterJSON(jsonInput any, collectionPath, itemVar, celPredicate string) ([]byte, error)` | Prunes a nested JSON array at `collectionPath` using a CEL predicate. |
| `EvaluateXML` / `QueryXML` | `func EvaluateXML(filter, rootVar string, xmlInput any) (bool, error)` | Namespace-agnostic SOAP/XML evaluation with `@attr` attribute access. |
| `FilterXML` | `func FilterXML(xmlInput any, collectionPath, itemVar, celPredicate string) ([]byte, error)` | Prunes repeating XML elements in-place while preserving envelopes and namespaces. |
| `EvaluateProto` / `QueryProto` | `func EvaluateProto(filter, rootVar string, msg proto.Message) (bool, error)` | Zero-copy `protoreflect` evaluation over `google.golang.org/protobuf/proto.Message`. |
| `FilterProto` | `func FilterProto(msg proto.Message, fieldPath, itemVar, celPredicate string) (proto.Message, error)` | Clones and filters repeated fields inside a Protobuf message. |

---

## 3. Hello Graph: Native Go Object Graph User Guide (`evaluators/object`)

Let's define a realistic domain object graph with **embedded structs**, **nullable intermediate pointers**, **time.Time timestamps**, and **nested slices**:

```go
package main

import "time"

// AuditMetadata is an embedded anonymous struct whose fields are promoted to OrderGraph.
type AuditMetadata struct {
	TenantID  string    `cel:"tenant_id" json:"tenantId"`
	CreatedAt time.Time `json:"createdAt"`
}

type AddressNode struct {
	City    string `json:"city"`
	Country string `json:"country"`
}

type CustomerNode struct {
	ID      string       `json:"id"`
	Name    string       `json:"name"`
	Tier    string       `json:"tier"`
	Address *AddressNode `json:"address"` // Nullable intermediate pointer
}

type OrderItemNode struct {
	SKU       string  `json:"sku"`
	Quantity  int     `json:"qty"`
	UnitPrice float64 `json:"unitPrice"`
}

type OrderGraph struct {
	AuditMetadata                 // Promoted fields: tenant_id / tenantId / TenantID
	OrderID       string          `json:"orderId"`
	Status        string          `json:"status"`
	TotalAmount   float64         `json:"totalAmount"`
	Customer      *CustomerNode   `json:"customer"` // Nullable intermediate pointer
	Items         []OrderItemNode `json:"items"`
	Notes         *string         `json:"notes"`
}
```

---

### 3.1 Mode 1 — Zero-Ceremony Hot-Load ("Hello Graph")

By default (`StrictColdLoadOnly == false`), you can pass **any** Go struct, pointer, slice, or map directly to `EvaluateObject`, `QueryObject`, or `FilterSlice`. On the first encounter of a `reflect.Type`, `cel-queryengine` reflects its fields once and stores the metadata in the bounded Hot-Load LRU cache (`DefaultMaxHotLoadedTypes = 2048`):

```go
package main

import (
	"fmt"
	"time"

	celqueryengine "github.com/e-component/cel-queryengine"
)

func main() {
	order := &OrderGraph{
		AuditMetadata: AuditMetadata{
			TenantID:  "TENANT-GLOBAL-01",
			CreatedAt: time.Now().UTC(),
		},
		OrderID:     "ORD-2026-9001",
		Status:      "BOOKED",
		TotalAmount: 1450.00,
		Customer: &CustomerNode{
			ID:      "CUST-42",
			Name:    "Acme Corp",
			Tier:    "ENTERPRISE",
			Address: nil, // Intermediate pointer is nil!
		},
		Items: []OrderItemNode{
			{SKU: "CEL-GW-PRO", Quantity: 2, UnitPrice: 500.00},
			{SKU: "SANDBOX-ADDON", Quantity: 1, UnitPrice: 450.00},
		},
	}

	// 1. Boolean Evaluation (supports json tag camelCase, cel tag snake_case, and Go PascalCase!)
	// Also demonstrates Null-Safe Navigation: order.customer.address is nil, so
	// `order.customer.address.city == "GRU"` safely evaluates to false without panicking!
	matched, err := celqueryengine.EvaluateObject(
		`order.status == "BOOKED" &&
		 order.tenant_id == "TENANT-GLOBAL-01" &&
		 order.customer.tier == "ENTERPRISE" &&
		 !has(order.customer.address) &&
		 order.customer.address.city != "GRU" &&
		 order.items.exists(i, i.sku == "CEL-GW-PRO" && i.qty >= 2)`,
		"order",
		order,
	)
	if err != nil {
		panic(err)
	}
	fmt.Println("Order matched:", matched) // true

	// 2. Arbitrary CEL Projection / Computation (`QueryObject`)
	skus, err := celqueryengine.QueryObject(
		`order.items.filter(i, i.unitPrice >= 500.0).map(i, i.sku)`,
		"order",
		order,
	)
	if err != nil {
		panic(err)
	}
	fmt.Println("High-value SKUs:", skus) // [CEL-GW-PRO]

	// 3. Generic Top-Level Slice Filtering (`FilterSlice[T]`)
	highQtyItems, err := celqueryengine.FilterSlice(
		order.Items,
		"item",
		`item.qty >= 2 && item.unitPrice >= 100.0`,
	)
	if err != nil {
		panic(err)
	}
	fmt.Println("Filtered slice count:", len(highQtyItems)) // 1
}
```

---

### 3.2 Copy-on-Write Deep Graph Pruning (`FilterGraphObject`) & FieldMask (`ApplyObjectFieldMask`)

Both `FilterGraphObject` and `ApplyObjectFieldMask` enforce **strict Copy-on-Write (`COW`) semantics**: your original `order` instance and its nested slices/pointers are **never mutated**.

```go
// 1. Copy-on-Write Deep Slice Pruning (`FilterGraphObject`)
// Prunes `order.Items` where `item.qty >= 2`, returning a brand-new *OrderGraph spine.
prunedOrder, err := celqueryengine.FilterGraphObject(
	order,
	"items", // or nested path like "customer.orders"
	"item",
	`item.qty >= 2`,
)
if err != nil {
	panic(err)
}
fmt.Println(len(order.Items))       // Still 2 (original is untouched!)
fmt.Println(len(prunedOrder.Items)) // 1 (only "CEL-GW-PRO")

// Need the complement (rejected items)? Pass QueryModeNonMatch:
rejectedOrder, _ := celqueryengine.FilterGraphObject(
	order,
	"items",
	"item",
	`item.qty >= 2`,
	celqueryengine.QueryModeNonMatch,
)
fmt.Println(rejectedOrder.Items[0].SKU) // "SANDBOX-ADDON"

// 2. Copy-on-Write AIP-157 FieldMask Projection (`ApplyObjectFieldMask`)
// Retains ONLY orderId, customer.name, and items.sku; zeroes all other fields on the cloned graph.
maskedOrder, err := celqueryengine.ApplyObjectFieldMask(order, []string{
	"orderId",
	"customer.name",
	"items.sku",
})
if err != nil {
	panic(err)
}
fmt.Println(order.TotalAmount)       // Still 1450.00 (original untouched!)
fmt.Println(maskedOrder.TotalAmount) // 0.0 (unmasked field zeroed on clone)
fmt.Println(maskedOrder.Customer.Name, maskedOrder.Customer.Tier) // "Acme Corp", ""
fmt.Println(maskedOrder.Items[0].SKU, maskedOrder.Items[0].UnitPrice) // "CEL-GW-PRO", 0.0
```

---

### 3.3 Mode 2 — Startup Cold-Load (`RegisterGraphType` & `GraphTypeToken`)

For latency-critical microservices that want **zero reflection traversal on the first request**, call `RegisterGraphType[T]()` at package initialization (`init()` or `main()`).

`RegisterGraphType[T]()` recursively walks `T` and every reachable struct, pointer, slice element, and map value in its Directed Acyclic Graph (cycle-safe), pinning their structural metadata in the lock-free Cold-Load `sync.Map` and returning a `GraphTypeToken[T]`:

```go
package main

import celqueryengine "github.com/e-component/cel-queryengine"

// Cold-load the entire OrderGraph DAG (OrderGraph -> AuditMetadata, CustomerNode, AddressNode, OrderItemNode) once at startup:
var OrderGraphToken = celqueryengine.RegisterGraphType[*OrderGraph]()

func EvaluateIncomingOrder(order *OrderGraph, celFilter string) (bool, error) {
	// Zero reflection discovery on first hit; compile-time verified via OrderGraphToken:
	return celqueryengine.EvaluateTypedObject(OrderGraphToken, celFilter, "order", order)
}
```

---

### 3.4 Mode 3 — Maximum Performance Chasers: Compile-Time `cel_strict_cold_load`

If you are building an ultra-low-latency trading, telemetry, or multi-tenant gateway where **dynamic runtime type reflection must be strictly forbidden**, compile your binary or tests with the **`cel_strict_cold_load`** build tag:

```bash
go build -tags cel_strict_cold_load ./...
go test -tags cel_strict_cold_load ./...
```

When `-tags cel_strict_cold_load` is active:
1. `celqueryengine.StrictColdLoadOnly` is a compile-time `true` constant (`evaluators/object/strict_cold_load_on.go`).
2. The Hot-Load LRU reflection path is **completely disabled**.
3. Any attempt to evaluate, filter, or mask a struct type that was not pre-registered at startup via `RegisterGraphType[T]()` or `RegisterGraphTypes(...)` fails immediately in **$O(1)$** with a descriptive error:
   ```text
   strict cold-load mode enabled (-tags cel_strict_cold_load): struct type "main.UnregisteredStruct" was not pre-registered via RegisterGraphType[T]() at startup
   ```

---

## 4. Relational Database Guide: AIP-160 SQL/GORM, AIP-157 FieldMask & AIP-158 Pagination

```go
package repository

import (
	"cel.dev/cel-go/cel"
	celqueryengine "github.com/e-component/cel-queryengine"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"gorm.io/gorm"
)

func ListOrders(
	db *gorm.DB,
	celFilter string,
	readMask *fieldmaskpb.FieldMask,
	pageSize int32,
	pageToken string,
) ([]OrderDAO, string, error) {
	fieldMap := map[string]string{
		"orderId":     "OrderID",
		"status":      "Status",
		"totalAmount": "TotalAmount",
		"createdAt":   "CreatedAt",
	}

	// 1. AIP-157 FieldMask SQL SELECT projection (always preserving primary key "OrderID")
	query := celqueryengine.ApplyFieldMask(db.Model(&OrderDAO{}), readMask, fieldMap, "OrderID")

	// 2. AIP-160 CEL Filter -> Parameterized SQL WHERE clause (100% SQL-injection safe)
	compiler, err := celqueryengine.NewCelCompiler(cel.Variable("order", cel.DynType))
	if err != nil {
		return nil, "", err
	}
	query, err = compiler.ApplyFilter(query, celFilter, fieldMap)
	if err != nil {
		return nil, "", err
	}

	// 3. AIP-158 Cursor Pagination
	cursor, err := celqueryengine.DecodePageToken(pageToken)
	if err != nil {
		return nil, "", err
	}
	limit := int(pageSize)
	if limit <= 0 || limit > 100 {
		limit = 25
	}
	query = query.Offset(cursor.Offset).Limit(limit + 1)

	var rows []OrderDAO
	if err := query.Find(&rows).Error; err != nil {
		return nil, "", err
	}

	var nextToken string
	if len(rows) > limit {
		rows = rows[:limit]
		nextToken = celqueryengine.EncodePageToken(cursor.Offset+limit, rows[limit-1].OrderID)
	}
	return rows, nextToken, nil
}
```

---

## 5. IDE-First Strongly-Typed Syntax Sugar: `QueryBuilder[T]`, `protoc-gen-cel-descriptors` & `gorm/gen` Bridge

Unlike C# (which has compiler-generated `Expression<Func<T, bool>>` ASTs for lambda expressions), Go evaluates `func(o Order) bool` closures into opaque machine code that cannot be inspected at runtime.

To deliver **100% IDE autocomplete, compile-time type safety, refactoring safety, and zero magic strings** in Go — while remaining 100% compatible with standard AIP-160 CEL strings over gRPC/HTTP — `cel-queryengine` provides:
1. **Generic Field Descriptors** (`StringField[T]`, `NumberField[T, N]`, `BoolField[T]`, `TimeField[T]`, `EnumField[T, E]`, `SliceField[T, E]`, `MapField[T, K, V]`).
2. **`protoc-gen-cel-descriptors`**: A `protoc` / `buf` compiler plugin that automatically generates `<Message>CEL` descriptor structs (`*_cel.pb.go`) from your `.proto` contracts.
3. **`QueryBuilder[T]`**: A fluent builder that composes typed CEL predicates (`Where`, `And`, `Or`, `AndNot`) and AIP-157 FieldMasks (`SelectMask`) into canonical CEL strings, parameterized SQL, `*gorm.DB` scopes, or in-memory object graph operations.
4. **`gorm.io/gen` Bridge**: Zero-codegen wrappers (`FromGormString`, `FromGormNumber`, `FromGormBool`, `FromGormTime`) that turn existing `gorm.io/gen` DAO columns directly into typed CEL fields.

### 5.1 Zero-Magic-String Descriptors (`StringField[T]`, `NumberField[T, N]`, `EnumField[T, E]`, `SliceField[T, E]`)

| Descriptor Type | Supported IDE Methods | Generated AIP-160 CEL Output |
| :--- | :--- | :--- |
| `StringField[T]` | `.Eq(v)`, `.Neq(v)`, `.In(v1, v2)`, `.NotIn(...)`, `.Contains(s)`, `.StartsWith(p)`, `.EndsWith(s)`, `.Matches(re)`, `.IsEmpty()`, `.IsNotEmpty()`, `.Has()` | `status == "BOOKED"`, `orderId.startsWith("ORD-")`, `has(notes)` |
| `NumberField[T, N]` | `.Eq(n)`, `.Neq(n)`, `.Gt(n)`, `.Gte(n)`, `.Lt(n)`, `.Lte(n)`, `.Between(min, max)`, `.In(...)`, `.NotIn(...)`, `.Has()` | `totalAmount >= 250.5 && totalAmount <= 1000` |
| `BoolField[T]` | `.Eq(b)`, `.Neq(b)`, `.IsTrue()`, `.IsFalse()`, `.Has()` | `isEscalated == false` |
| `TimeField[T]` | `.Eq(t)`, `.Neq(t)`, `.Before(t)`, `.BeforeOrEqual(t)`, `.After(t)`, `.AfterOrEqual(t)`, `.Between(t1, t2)`, `.Has()` | `createdAt >= "2026-11-05T12:00:00Z"` |
| `EnumField[T, E]` | `.Eq(e)`, `.Neq(e)`, `.In(e1, e2)`, `.NotIn(...)` | `status in ["BOOKED", "PAID"]` |
| `SliceField[T, E]` | `.Contains(elem)`, `.SizeEq(n)`, `.SizeGt(n)`, `.SizeGte(n)`, `.IsEmpty()`, `.IsNotEmpty()`, `.Exists(var, fn)`, `.All(var, fn)` | `items.exists(i, i.sku == "CEL-ENT" && i.unitPrice > 500)` |
| `MapField[T, K, V]` | `.HasKey(k)`, `.KeyEq(k, v)` | `"acquirer" in customer.tags`, `customer.tags["acquirer"] == "MERCADO_PAGO"` |

---

### 5.2 Automated Protobuf Codegen (`protoc-gen-cel-descriptors`)

Install the compiler plugin directly from `cel-queryengine`:

```bash
go install github.com/e-component/cel-queryengine/cmd/protoc-gen-cel-descriptors@latest
```

Add `protoc-gen-cel-descriptors` to your `buf.gen.yaml` (or `scripts/generate-protos.sh`):

```yaml
version: v2
plugins:
  - local: protoc-gen-go
    out: generated
    opt: paths=source_relative
  - local: protoc-gen-cel-descriptors
    out: generated
    opt: paths=source_relative
```

For every message in your `.proto` file (e.g., `message SupportTicket`), `protoc-gen-cel-descriptors` emits `<file>_cel.pb.go` containing:
- `var SupportTicketCEL = NewSupportTicketCelFields("")` (root singleton with full IDE dot-completion for all scalar, enum, timestamp, map, repeated, and nested sub-message fields).
- `SupportTicketCEL.WithRoot("ticket")` (prefixes all paths with `"ticket."` for root-scoped in-memory object graph evaluation).
- `SupportTicketCEL.Query()` (returns a `*celqueryengine.QueryBuilder[*SupportTicket]` pre-wired with `SupportTicketCEL.FieldMap()`).

---

### 5.3 Fluent `QueryBuilder[T]` (CEL + FieldMask + GORM + Native Graph)

```go
package main

import (
	"fmt"
	"time"

	celqueryengine "github.com/e-component/cel-queryengine"
	modelv1 "your-org/generated/model/v1"
)

func ExampleTypedQueryAndGraphEvaluation(db *gorm.DB, order *DomainOrder) {
	cutoff := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)

	// 1. Build a strongly-typed query + AIP-157 FieldMask with full GoLand / VS Code autocomplete:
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

	// Emit canonical AIP-160 CEL string (e.g., to send over a gRPC / REST client request):
	fmt.Println(q.ToCel())
	// -> status in ["BOOKED", "PAID"] && totalAmount >= 250.5 && orderId.startsWith("ORD-2026-") && createdAt >= "2026-11-05T12:00:00Z"

	// Emit *fieldmaskpb.FieldMask for gRPC requests:
	readMask := q.FieldMask() // paths: ["orderId", "status", "totalAmount"]

	// Or apply directly to GORM (both WHERE filter and SELECT FieldMask projection):
	scopedDB, err := q.ApplyGorm(db.Model(&DomainOrder{}))

	// 2. Evaluate nested comprehensions & maps against an in-memory Go struct graph:
	orderDesc := DomainOrderCEL.WithRoot("order")
	expr := celqueryengine.And(
		orderDesc.Status.Eq(OrderLifecycleBooked),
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

	matched, err := celqueryengine.EvaluateObjectExpr(expr, "order", order)

	// 3. Copy-on-Write Graph Pruning & Typed FieldMask without a single magic string:
	itemDesc := NewOrderLineItemCelFields("item")
	prunedOrder, err := celqueryengine.FilterGraphObjectExpr(
		order,
		DomainOrderCEL.Items,
		"item",
		itemDesc.UnitPrice.Gt(0.0).And(itemDesc.Quantity.Gte(2)),
	)

	maskedOrder, err := celqueryengine.ApplyObjectTypedFieldMask(
		prunedOrder,
		DomainOrderCEL.OrderID,
		DomainOrderCEL.Customer.Name,
		DomainOrderCEL.Customer.Address.City,
	)
	_ = readMask
	_ = scopedDB
	_ = matched
	_ = maskedOrder
	_ = err
}
```

---

### 5.4 Zero-Codegen `gorm.io/gen` Bridge (`FromGormString`, `FromGormNumber`, `FromGormBool`, `FromGormTime`)

If your data repository already generates `gorm.io/gen` query descriptors (`DataModel/dao/query`), you can wrap any `query.<Entity>.<Field>` directly into a typed CEL descriptor with zero extra code generation:

```go
import (
	celqueryengine "github.com/e-component/cel-queryengine"
	"your-org/dependencies/continuum-data/DataModel/dao/model"
	"your-org/dependencies/continuum-data/DataModel/dao/query"
)

func BuildSupportTicketExpr() celqueryengine.Expr {
	ticketNumber := celqueryengine.FromGormString[*model.SupportTicket](query.SupportTicket.TicketNumber)
	roundCount   := celqueryengine.FromGormNumber[*model.SupportTicket, int32](query.SupportTicket.RoundCount)
	isEscalated  := celqueryengine.FromGormBool[*model.SupportTicket](query.SupportTicket.IsEscalated)

	return celqueryengine.And(
		ticketNumber.StartsWith("CNT-2026-"),
		roundCount.Between(1, 3),
		isEscalated.IsFalse(),
	)
}
```

---

## 6. Wire Payloads Guide: JSON, SOAP/XML & Protobuf

### 6.1 JSON Evaluation & Graph Pruning (`evaluators/json`)

```go
// Boolean evaluation over raw JSON bytes, string, or map[string]any
matched, err := celqueryengine.EvaluateJSON(
	`order.recordLocator == "ABCDEF" && order.passengers.exists(p, p.ptc == "ADT")`,
	"order",
	rawJSONBytes,
)

// Deep array pruning inside a JSON payload (returns pruned []byte JSON)
prunedJSON, err := celqueryengine.FilterGraphJSON(
	catalogQuoteJSON,
	"response.dataLists.catalogSegmentList.catalogSegment",
	"segment",
	`segment.providerCode == "ACME"`,
	celqueryengine.QueryModeMatch,
)
```

### 6.2 Enterprise SOAP / XML Evaluation (`evaluators/xml`)

Automatically strips namespace prefixes (`soapenv:`, `ns2:`), exposes XML attributes via `@attr` or `_attr`, and preserves original XML envelopes during `FilterXML`:

```go
matched, err := celqueryengine.EvaluateXML(
	`Envelope.Body.CatalogQuoteRS.Response.Items.Item.all(i, i.Category == "STD")`,
	"Envelope",
	soapXMLBytes,
)

prunedXML, err := celqueryengine.FilterXML(
	iso20022Pain001XML,
	"Document.CstmrCdtTrfInitn.PmtInf.CdtTrfTxInf",
	"tx",
	`double(tx.Amt.InstdAmt.value) >= 100000.0`,
)
```

### 6.3 Zero-Copy Protobuf Evaluation (`evaluators/proto`)

```go
matched, err := celqueryengine.EvaluateProto(
	`event.status == "ACTIVE" && size(event.items) > 0`,
	"event",
	protoMessage,
)
```

---

## 7. Built-In CEL Extension Macros (`celext`)

Every evaluator in `cel-queryengine` includes the standard Google CEL `strings`, `math`, and `encoders` libraries plus `celext` domain helpers:

| Macro / Function | Example | Description |
| :--- | :--- | :--- |
| `now()` / `datetime.now()` | `order.createdAt <= now()` | Current UTC timestamp (`google.protobuf.Timestamp`). |
| `addDays(ts, int)` | `addDays(now(), 7)` | Adds `N` days to a timestamp or RFC3339 string. |
| `addHours(ts, int)` / `addMinutes(ts, int)` | `addHours(now(), -24)` | Adds hours or minutes to a timestamp. |
| `format(ts, layout)` | `format(now(), "2006-01-02")` | Formats a timestamp using Go layout or ISO-8601 tokens (`YYYY-MM-DD`). |
| `uuid()` | `uuid()` | Generates a v4 UUID string. |
| `randomInt(min, max)` | `randomInt(1000, 9999)` | Generates a random integer in `[min, max]`. |
| `randomLetters(len)` | `randomLetters(6)` | Generates an uppercase random alphabetic string (e.g. PNR record locator). |

---

## 8. License & Companion Projects

- **`.NET 8 / .NET 9` Companion Port**: [`e-component/cel-queryengine-dotnet`](https://github.com/e-component/cel-queryengine-dotnet) (`EComponent.Cel.QueryEngine` — EF Core `IQueryable<T>`, Dapper Multi-Dialect SQL, Compiled Expression Tree + `ConditionalWeakTable` Object Graph Evaluator, `System.Text.Json`, and `XDocument`).
- **CEL Studio (Desktop & Enterprise Web)**: [https://www.cel-studio.io](https://www.cel-studio.io)

Copyright © 2026 **e-Component Computing LLC** (`https://github.com/e-component`).  
Licensed under the **Apache License, Version 2.0**. See [LICENSE](LICENSE) for details.
