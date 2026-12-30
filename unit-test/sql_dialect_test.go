package celqueryengine_test

import (
	"testing"

	"cel.dev/cel-go/cel"
	gormeval "github.com/e-component/cel-queryengine/evaluators/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSQLDialectTranslation_All5RDBMS(t *testing.T) {
	baseEval, err := gormeval.NewGormEvaluator(
		cel.Variable("email", cel.DynType),
		cel.Variable("is_active", cel.BoolType),
		cel.Variable("status", cel.DynType),
		cel.Variable("orders", cel.DynType),
	)
	require.NoError(t, err)

	fieldMap := map[string]string{
		"email":        "email",
		"is_active":    "is_active",
		"status":       "status",
		"orders.total": "orders.total",
	}

	dialects := []struct {
		name           string
		dialect        gormeval.SQLDialect
		expectedQuote  string
		expectedQual   string
		expectedEscape string
		expectedBool   string
		expectedIn     string
		expectedNull   string
	}{
		{
			name:           "MySQL",
			dialect:        gormeval.DialectMySQL,
			expectedQuote:  "`status` = ?",
			expectedQual:   "`orders`.`total` >= ?",
			expectedEscape: "`email` LIKE ? ESCAPE '\\\\'",
			expectedBool:   "`is_active` = 1",
			expectedIn:     "`status` IN (?)",
			expectedNull:   "`status` IS NULL",
		},
		{
			name:           "PostgreSQL",
			dialect:        gormeval.DialectPostgres,
			expectedQuote:  `"status" = ?`,
			expectedQual:   `"orders"."total" >= ?`,
			expectedEscape: `"email" LIKE ? ESCAPE '\'`,
			expectedBool:   `"is_active" = TRUE`,
			expectedIn:     `"status" IN (?)`,
			expectedNull:   `"status" IS NULL`,
		},
		{
			name:           "SQLite",
			dialect:        gormeval.DialectSQLite,
			expectedQuote:  `"status" = ?`,
			expectedQual:   `"orders"."total" >= ?`,
			expectedEscape: `"email" LIKE ? ESCAPE '\'`,
			expectedBool:   `"is_active" = 1`,
			expectedIn:     `"status" IN (?)`,
			expectedNull:   `"status" IS NULL`,
		},
		{
			name:           "SQLServer",
			dialect:        gormeval.DialectSQLServer,
			expectedQuote:  `[status] = ?`,
			expectedQual:   `[orders].[total] >= ?`,
			expectedEscape: `[email] LIKE ? ESCAPE '\'`,
			expectedBool:   `[is_active] = 1`,
			expectedIn:     `[status] IN (?)`,
			expectedNull:   `[status] IS NULL`,
		},
		{
			name:           "Oracle",
			dialect:        gormeval.DialectOracle,
			expectedQuote:  `"status" = ?`,
			expectedQual:   `"orders"."total" >= ?`,
			expectedEscape: `"email" LIKE ? ESCAPE '\'`,
			expectedBool:   `"is_active" = 1`,
			expectedIn:     `"status" IN (?)`,
			expectedNull:   `"status" IS NULL`,
		},
	}

	for _, tc := range dialects {
		t.Run(tc.name, func(t *testing.T) {
			ev := baseEval.WithDialect(tc.dialect)

			sqlStr, args, err := ev.CompileAndTranslate(`status == "ACTIVE"`, fieldMap)
			require.NoError(t, err)
			assert.Equal(t, tc.expectedQuote, sqlStr)
			assert.Equal(t, []any{"ACTIVE"}, args)

			sqlStr, args, err = ev.CompileAndTranslate(`orders.total >= 100`, fieldMap)
			require.NoError(t, err)
			assert.Equal(t, tc.expectedQual, sqlStr)
			assert.Equal(t, []any{int64(100)}, args)

			// LIKE with wildcard meta characters must emit dialect-safe ESCAPE clause
			sqlStr, args, err = ev.CompileAndTranslate(`email.contains("ops_team%")`, fieldMap)
			require.NoError(t, err)
			assert.Equal(t, tc.expectedEscape, sqlStr)
			assert.Equal(t, []any{`%ops\_team\%%`}, args)

			// Bare boolean identifier
			sqlStr, args, err = ev.CompileAndTranslate(`is_active`, fieldMap)
			require.NoError(t, err)
			assert.Equal(t, tc.expectedBool, sqlStr)
			assert.Nil(t, args)

			// IN list
			sqlStr, args, err = ev.CompileAndTranslate(`status in ["A", "B"]`, fieldMap)
			require.NoError(t, err)
			assert.Equal(t, tc.expectedIn, sqlStr)
			assert.Equal(t, []any{[]any{"A", "B"}}, args)

			// IS NULL & IS NOT NULL
			sqlStr, args, err = ev.CompileAndTranslate(`status == null`, fieldMap)
			require.NoError(t, err)
			assert.Equal(t, tc.expectedNull, sqlStr)
			assert.Nil(t, args)

			sqlStr, args, err = ev.CompileAndTranslate(`status != null`, fieldMap)
			require.NoError(t, err)
			assert.NotContains(t, sqlStr, "= ?")
			assert.Contains(t, sqlStr, "IS NOT NULL")
			assert.Nil(t, args)
		})
	}
}
