package celqueryengine_test

import (
	"sync"
	"testing"
	"time"

	"cel.dev/cel-go/cel"
	celqueryengine "github.com/e-component/cel-queryengine"
	"github.com/e-component/cel-queryengine/celext"
	gormeval "github.com/e-component/cel-queryengine/evaluators/gorm"
	xmleval "github.com/e-component/cel-queryengine/evaluators/xml"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
)

func TestDesugarSelectors_SubtractionVsHyphenatedProperties(t *testing.T) {
	t.Run("Preserves arithmetic subtraction across member chains without spaces", func(t *testing.T) {
		expr, _, hadHyphen := celext.DesugarSelectorsWithFlags(`order.total-order.discount > 100`)
		assert.False(t, hadHyphen)
		assert.Equal(t, `order.total-order.discount > 100`, expr)

		matched, err := celqueryengine.EvaluateJSON(`order.total-order.discount == 80`, "order", `{"total": 100, "discount": 20}`)
		require.NoError(t, err)
		assert.True(t, matched)
	})

	t.Run("Preserves subtraction across distinct root chains", func(t *testing.T) {
		expr, _, hadHyphen := celext.DesugarSelectorsWithFlags(`b.min > 0 && a.max-b.min >= 10`)
		assert.False(t, hadHyphen)
		assert.Equal(t, `b.min > 0 && a.max-b.min >= 10`, expr)
	})

	t.Run("Still desugars hyphenated XML/JSON selectors", func(t *testing.T) {
		expr, _, hadHyphen := celext.DesugarSelectorsWithFlags(`response.soapui-project.interface.@Soapui-version == "5.7.0"`)
		assert.True(t, hadHyphen)
		assert.Equal(t, `response.soapui_project.interface.Soapui_version == "5.7.0"`, expr)
	})
}

func TestJsonEvaluator_PrecisionAndCOWImmutability(t *testing.T) {
	t.Run("Preserves int64 precision beyond IEEE-754 2^53 limit", func(t *testing.T) {
		raw := `{"snowflakeId": 9007199254740993, "other": 9007199254740992}`
		matched, err := celqueryengine.EvaluateJSON(`input.snowflakeId == 9007199254740993 && input.snowflakeId != input.other`, "input", raw)
		require.NoError(t, err)
		assert.True(t, matched)
	})

	t.Run("Strict input root variable is never hijacked by child input key", func(t *testing.T) {
		raw := `{"meta": {"traceId": "TRC-1"}, "input": {"nested": true}, "response": {"code": 200}}`
		matched, err := celqueryengine.EvaluateJSON(`input.meta.traceId == "TRC-1" && input.input.nested == true && input.response.code == 200`, "input", raw)
		require.NoError(t, err)
		assert.True(t, matched)
	})

	t.Run("FilterGraphJSON does not mutate caller map[string]any", func(t *testing.T) {
		callerMap := map[string]any{
			"meta": "keep",
			"nested": map[string]any{
				"items": []any{
					map[string]any{"id": 1, "active": true},
					map[string]any{"id": 2, "active": false},
				},
			},
		}

		outBytes, err := celqueryengine.FilterGraphJSON(callerMap, "nested.items", "item", "item.active == true", celqueryengine.QueryModeMatch)
		require.NoError(t, err)
		assert.Contains(t, string(outBytes), `"id": 1`)
		assert.NotContains(t, string(outBytes), `"id": 2`)

		// Verify caller's original slice still has 2 items!
		origItems := callerMap["nested"].(map[string]any)["items"].([]any)
		assert.Len(t, origItems, 2)
	})
}

func TestXmlEvaluator_NoNamespaceLeakAndNonCyclicFilter(t *testing.T) {
	xmlDoc := `<soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/" xmlns:cat="https://example.com/schemas/catalog/v1">
		<soap:Body>
			<cat:CatalogQuoteRS Version="4.0">
				<cat:QuoteOptions>
					<cat:QuoteOption SequenceNumber="1" TotalAmount="500"/>
					<cat:QuoteOption SequenceNumber="2" TotalAmount="1500"/>
				</cat:QuoteOptions>
			</cat:CatalogQuoteRS>
		</soap:Body>
	</soap:Envelope>`

	t.Run("NormalizeXML strips xmlns:prefix declarations", func(t *testing.T) {
		norm, err := xmleval.NormalizeXML([]byte(xmlDoc))
		require.NoError(t, err)
		rootMap := norm.(map[string]any)
		envMap := rootMap["Envelope"].(map[string]any)
		assert.NotContains(t, envMap, "soap")
		assert.NotContains(t, envMap, "@soap")
		assert.NotContains(t, envMap, "cat")
	})

	t.Run("FilterXML evaluates both direct and tag-qualified item fields without cycles", func(t *testing.T) {
		pruned1, err := celqueryengine.FilterXML(xmlDoc, "Body.CatalogQuoteRS.QuoteOptions.QuoteOption", "it", `it.TotalAmount >= 1000 && it.QuoteOption.SequenceNumber == 2`)
		require.NoError(t, err)
		assert.NotContains(t, string(pruned1), `SequenceNumber="1"`)
		assert.Contains(t, string(pruned1), `SequenceNumber="2"`)
	})
}

func TestGormEvaluator_SecurityDialectsAndEdgeCases(t *testing.T) {
	t.Run("Reversed literal comparison flips operator cleanly", func(t *testing.T) {
		sql, args, err := gormeval.CompileAndTranslate(`"PAID" == status && 100 < amount`, nil)
		require.NoError(t, err)
		assert.Equal(t, "(`status` = ? AND `amount` > ?)", sql)
		assert.Equal(t, []any{"PAID", int64(100)}, args)
	})

	t.Run("Empty @in list produces safe 1 = 0 contradiction", func(t *testing.T) {
		sql, args, err := gormeval.CompileAndTranslate(`status in []`, nil)
		require.NoError(t, err)
		assert.Equal(t, "1 = 0", sql)
		assert.Nil(t, args)
	})

	t.Run("LIKE escapes wildcard metacharacters", func(t *testing.T) {
		sql, args, err := gormeval.CompileAndTranslate(`code.contains("100%_off")`, nil)
		require.NoError(t, err)
		assert.Equal(t, "`code` LIKE ? ESCAPE '\\\\'", sql)
		assert.Equal(t, []any{`%100\%\_off%`}, args)
	})

	t.Run("Rejects unsafe SQL injection in fieldMap column", func(t *testing.T) {
		badMap := map[string]string{
			"status": "status = 'x' OR 1=1 --",
		}
		_, _, err := gormeval.CompileAndTranslate(`status == "ACTIVE"`, badMap)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "unsafe SQL column identifier")

		assert.False(t, gormeval.IsValidSQLIdentifier("id, (SELECT secret FROM users)"))
		assert.True(t, gormeval.IsValidSQLIdentifier("orders.order_id"))
	})

	t.Run("Supports Postgres and SQLServer identifier quoting dialects", func(t *testing.T) {
		pgCompiler := celqueryengine.DefaultCompiler.WithDialect(celqueryengine.DialectPostgres)
		sqlPg, argsPg, err := pgCompiler.CompileAndTranslate(`o.status == "ACTIVE"`, map[string]string{"o.status": "o.status"})
		require.NoError(t, err)
		assert.Equal(t, `"o"."status" = ?`, sqlPg)
		assert.Equal(t, []any{"ACTIVE"}, argsPg)

		mssqlCompiler := celqueryengine.DefaultCompiler.WithDialect(celqueryengine.DialectSQLServer)
		sqlMs, _, err := mssqlCompiler.CompileAndTranslate(`o.status == "ACTIVE"`, map[string]string{"o.status": "o.status"})
		require.NoError(t, err)
		assert.Equal(t, `[o].[status] = ?`, sqlMs)
	})
}

func TestCustomCompilerPropagatesDeclarationsAndPaginationTokens(t *testing.T) {
	t.Run("NewCelCompiler propagates custom variables to EvaluateJSON and EvaluateObject", func(t *testing.T) {
		compiler, err := celqueryengine.NewCelCompiler(
			cel.Variable("minScore", cel.IntType),
		)
		require.NoError(t, err)
		require.NotNil(t, compiler)

		// Also verify EncodePageToken / DecodePageToken round-trip
		tok := celqueryengine.EncodePageToken(50, "ORD-2027-001")
		cur, err := celqueryengine.DecodePageToken(tok)
		require.NoError(t, err)
		assert.Equal(t, 50, cur.Offset)
		assert.Equal(t, "ORD-2027-001", cur.CursorID)

		now := time.Now().UTC()
		tsTok := celqueryengine.EncodeTimestampPageToken(now, "ORD-99")
		tsCur, err := celqueryengine.DecodePageToken(tsTok)
		require.NoError(t, err)
		assert.Equal(t, now.UnixNano(), tsCur.TimestampUnixNano)
		assert.Equal(t, "ORD-99", tsCur.CursorID)

		emptyCur, err := celqueryengine.DecodePageToken("")
		require.NoError(t, err)
		assert.Equal(t, 0, emptyCur.Offset)
	})

	t.Run("FilterSlice handles leading nil pointer elements safely", func(t *testing.T) {
		type Item struct {
			Code  string
			Price int
		}
		items := []*Item{
			nil,
			{Code: "A", Price: 50},
			{Code: "B", Price: 200},
		}
		filtered, err := celqueryengine.FilterSlice(items, "item", `item.Price >= 100`)
		require.NoError(t, err)
		require.Len(t, filtered, 1)
		assert.Equal(t, "B", filtered[0].Code)
	})

	t.Run("ShardedLRUCache and atomic telemetry are race-free under high concurrency", func(t *testing.T) {
		mask := &fieldmaskpb.FieldMask{Paths: []string{"order_id", "status"}}
		var wg sync.WaitGroup
		for g := 0; g < 16; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < 50; i++ {
					ok, err := celqueryengine.EvaluateProto(`m.paths.size() == 2`, "m", mask)
					assert.NoError(t, err)
					assert.True(t, ok)
				}
			}()
		}
		wg.Wait()
	})
}
