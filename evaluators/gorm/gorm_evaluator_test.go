package gormeval_test

import (
	"testing"

	"cel.dev/cel-go/cel"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	gormeval "github.com/e-component/cel-queryengine/evaluators/gorm"
)

func TestGormEvaluator_CompileAndTranslate(t *testing.T) {
	evaluator, err := gormeval.NewGormEvaluator(
		cel.Variable("event", cel.DynType),
		cel.Variable("order", cel.DynType),
	)
	require.NoError(t, err)

	fieldMap := map[string]string{
		"pointOfSale": "pointOfSale",
		"carrierCode": "carrierCode",
		"status":      "currentStatus",
		"isDivided":   "isDivided",
		"totalAmount": "totalAmount",
		"hasErrors":   "hasErrors",
		"durationMs":  "totalDurationMs",
	}

	t.Run("Empty filter returns empty SQL", func(t *testing.T) {
		sql, args, err := evaluator.CompileAndTranslate("", fieldMap)
		assert.NoError(t, err)
		assert.Empty(t, sql)
		assert.Nil(t, args)
	})

	t.Run("Equality and numeric comparisons", func(t *testing.T) {
		sql, args, err := evaluator.CompileAndTranslate(`event.pointOfSale == "TST-BTO-01" && event.totalAmount > 1250.50`, fieldMap)
		assert.NoError(t, err)
		assert.Equal(t, "(`pointOfSale` = ? AND `totalAmount` > ?)", sql)
		assert.Equal(t, []any{"TST-BTO-01", 1250.50}, args)
	})

	t.Run("Inequality and Boolean comparisons", func(t *testing.T) {
		sql, args, err := evaluator.CompileAndTranslate(`event.carrierCode != "ACME" && event.isDivided == true`, fieldMap)
		assert.NoError(t, err)
		assert.Equal(t, "(`carrierCode` != ? AND `isDivided` = ?)", sql)
		assert.Equal(t, []any{"ACME", true}, args)
	})

	t.Run("In list operator", func(t *testing.T) {
		sql, args, err := evaluator.CompileAndTranslate(`order.status in ["BOOKED", "TICKETED", "CANCELLED"]`, fieldMap)
		assert.NoError(t, err)
		assert.Equal(t, "`currentStatus` IN (?)", sql)
		assert.Equal(t, []any{[]any{"BOOKED", "TICKETED", "CANCELLED"}}, args)
	})

	t.Run("Null and Not Null checks", func(t *testing.T) {
		sql, args, err := evaluator.CompileAndTranslate(`order.status == null`, fieldMap)
		assert.NoError(t, err)
		assert.Equal(t, "`currentStatus` IS NULL", sql)
		assert.Nil(t, args)

		sql, args, err = evaluator.CompileAndTranslate(`order.status != null`, fieldMap)
		assert.NoError(t, err)
		assert.Equal(t, "`currentStatus` IS NOT NULL", sql)
		assert.Nil(t, args)
	})

	t.Run("Compound nested AND / OR logic", func(t *testing.T) {
		sql, args, err := evaluator.CompileAndTranslate(`(event.pointOfSale == "TST" || event.carrierCode == "ACME") && event.durationMs > 1500`, fieldMap)
		assert.NoError(t, err)
		assert.Equal(t, "((`pointOfSale` = ? OR `carrierCode` = ?) AND `totalDurationMs` > ?)", sql)
		assert.Equal(t, []any{"TST", "ACME", int64(1500)}, args)
	})

	t.Run("Single boolean identifier flag", func(t *testing.T) {
		boolEvaluator, err := gormeval.NewGormEvaluator(cel.Variable("hasErrors", cel.BoolType))
		require.NoError(t, err)

		sql, args, err := boolEvaluator.CompileAndTranslate(`hasErrors`, fieldMap)
		assert.NoError(t, err)
		assert.Equal(t, "`hasErrors` = 1", sql)
		assert.Nil(t, args)
	})

	t.Run("CompileAndTranslate with custom evaluator", func(t *testing.T) {
		codeEvaluator, err := gormeval.NewGormEvaluator(cel.Variable("code", cel.StringType))
		require.NoError(t, err)

		sql, args, err := codeEvaluator.CompileAndTranslate(`code == "XYZ"`, map[string]string{"code": "status_code"})
		assert.NoError(t, err)
		assert.Equal(t, "`status_code` = ?", sql)
		assert.Equal(t, []any{"XYZ"}, args)
	})

	t.Run("Invalid CEL syntax returns error", func(t *testing.T) {
		_, _, err := evaluator.CompileAndTranslate(`invalid === syntax`, fieldMap)
		assert.Error(t, err)
	})

	t.Run("Multi-table qualified column mapping and string LIKE functions", func(t *testing.T) {
		multiEval, err := gormeval.NewGormEvaluator(
			cel.Variable("subscriptions", cel.DynType),
			cel.Variable("customerAccounts", cel.DynType),
		)
		require.NoError(t, err)

		multiMap := map[string]string{
			"subscriptions.status":         "s.status",
			"subscriptions.maxSeats":       "s.max_seats",
			"customerAccounts.countryCode": "c.country_code",
			"customerAccounts.email":       "c.email",
			"subscriptions.deletedAt":      "s.deleted_at",
		}

		sql, args, err := multiEval.CompileAndTranslate(
			`subscriptions.status == "ACTIVE" && customerAccounts.countryCode == "BR" && customerAccounts.email.endsWith("@example.com") && has(subscriptions.deletedAt)`,
			multiMap,
		)
		require.NoError(t, err)
		assert.Equal(t, "((`s`.`status` = ? AND `c`.`country_code` = ?) AND (`c`.`email` LIKE ? AND `s`.`deleted_at` IS NOT NULL))", sql)
		assert.Equal(t, []any{"ACTIVE", "BR", "%@example.com"}, args)
	})
}

func TestToSnakeCase(t *testing.T) {
	assert.Equal(t, "point_of_sale", gormeval.ToSnakeCase("pointOfSale"))
	assert.Equal(t, "point_of_sale", gormeval.ToSnakeCase("PointOfSale"))
	assert.Equal(t, "trace_id", gormeval.ToSnakeCase("traceId"))
	assert.Equal(t, "total_duration_ms", gormeval.ToSnakeCase("totalDurationMs"))
}
