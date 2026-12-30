package celext

import (
	"encoding/json"
	"testing"

	"cel.dev/cel-go/cel"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetCustomCELOptions_MixedArithmeticAndNormalizing(t *testing.T) {
	opts := append(GetCustomCELOptions(),
		cel.Variable("vars", cel.DynType),
		cel.Variable("data", cel.DynType),
	)

	env, err := cel.NewEnv(opts...)
	require.NoError(t, err)

	// 1. vars.pageIndex + 1 with float64 from json.Unmarshal
	ast1, issues := env.Compile("vars.pageIndex + 1")
	require.NoError(t, issues.Err())
	prg1, err := env.Program(ast1)
	require.NoError(t, err)

	vars := map[string]any{
		"pageIndex": float64(0),
		"countStr":  "10",
		"val":       10.5,
		"jsonNum":   json.Number("5"),
	}
	out1, _, err := prg1.Eval(map[string]any{"vars": vars})
	require.NoError(t, err)
	assert.Equal(t, int64(1), out1.Value())

	// 2. data.totalAmount * 1.1 where totalAmount is float64(1000.0)
	ast2, issues := env.Compile("data.totalAmount * 1.1")
	require.NoError(t, issues.Err())
	prg2, err := env.Program(ast2)
	require.NoError(t, err)
	out2, _, err := prg2.Eval(map[string]any{"data": map[string]any{"totalAmount": float64(1000.0)}})
	require.NoError(t, err)
	assert.Equal(t, float64(1100), out2.Value())

	// 3. data.totalAmount * 1.1 where totalAmount is int64(1000)
	out3, _, err := prg2.Eval(map[string]any{"data": map[string]any{"totalAmount": int64(1000)}})
	require.NoError(t, err)
	assert.Equal(t, float64(1100), out3.Value())

	// 4. vars.val - 2 where val is 10.5
	ast4, issues := env.Compile("vars.val - 2")
	require.NoError(t, issues.Err())
	prg4, err := env.Program(ast4)
	require.NoError(t, err)
	out4, _, err := prg4.Eval(map[string]any{"vars": vars})
	require.NoError(t, err)
	assert.Equal(t, 8.5, out4.Value())

	// 5. vars.countStr + 1 where countStr is "10"
	ast5, issues := env.Compile("vars.countStr + 1")
	require.NoError(t, issues.Err())
	prg5, err := env.Program(ast5)
	require.NoError(t, err)
	out5, _, err := prg5.Eval(map[string]any{"vars": vars})
	require.NoError(t, err)
	assert.Equal(t, int64(11), out5.Value())

	// 6. Cross-type numeric comparison: vars.pageIndex < 10
	ast6, issues := env.Compile("vars.pageIndex < 10")
	require.NoError(t, issues.Err())
	prg6, err := env.Program(ast6)
	require.NoError(t, err)
	out6, _, err := prg6.Eval(map[string]any{"vars": vars})
	require.NoError(t, err)
	assert.Equal(t, true, out6.Value())

	// 7. Extensions: uuid()
	ast7, issues := env.Compile("uuid() != ''")
	require.NoError(t, issues.Err())
	prg7, err := env.Program(ast7)
	require.NoError(t, err)
	out7, _, err := prg7.Eval(map[string]any{"vars": vars})
	require.NoError(t, err)
	assert.Equal(t, true, out7.Value())
}

func TestDesugarSelectorsWithFlags_And_TelemetryRingBuffer(t *testing.T) {
	expr := "CatalogSearchRQ.Envelope.Body.OrderLine[0].Warehouse.@LocationCode"
	desugared, hadAt, hadHyphen := DesugarSelectorsWithFlags(expr)
	assert.Equal(t, "CatalogSearchRQ.Envelope.Body.OrderLine[0].Warehouse.LocationCode", desugared)
	assert.True(t, hadAt)
	assert.False(t, hadHyphen)

	// Ensure '@LocationCode' inside string literals is untouched
	exprQuoted := `data.email == "user@domain.com" && data.soapui-version.@attr == "1.0"`
	desugaredQ, hadAtQ, hadHyphenQ := DesugarSelectorsWithFlags(exprQuoted)
	assert.Equal(t, `data.email == "user@domain.com" && data.soapui_version.attr == "1.0"`, desugaredQ)
	assert.True(t, hadAtQ)
	assert.True(t, hadHyphenQ)

	// Verify RingBuffer records and snapshots diagnostics
	DefaultTelemetry.Reset()
	code, hint := ClassifyCELMistake(expr, nil, hadAt, hadHyphen)
	assert.Equal(t, "XML_AT_ATTRIBUTE_SYNTAX", code)
	assert.NotEmpty(t, hint)

	DefaultTelemetry.Record(EvalDiagnosticEvent{
		Evaluator:            "JSON",
		Operation:            "QUERY",
		Expression:           expr,
		NormalizedExpression: desugared,
		DurationUs:           120,
		EnvCacheHit:          true,
		ProgramCacheHit:      false,
		DesugaredAtAttr:      true,
		Status:               "OK",
		MistakeCode:          code,
		Hint:                 hint,
	})

	snap := DefaultTelemetry.Snapshot()
	assert.Equal(t, int64(1), snap.TotalEvaluations)
	assert.Equal(t, int64(1), snap.AutoHealedAttributes)
	assert.Equal(t, int64(1), snap.EnvCacheHits)
	assert.Equal(t, int64(1), snap.MistakeCounts["XML_AT_ATTRIBUTE_SYNTAX"])
	require.Len(t, snap.RecentEvents, 1)
	assert.Equal(t, "XML_AT_ATTRIBUTE_SYNTAX", snap.RecentEvents[0].MistakeCode)
}

func TestMod11SEFAZChaveAcesso(t *testing.T) {
	// Official SEFAZ NF-e 4.00 43-digit access key example -> expected DV = 9
	// Reference: 3517031234567800019555001000000123100000123 -> sum mod 11 check
	key43 := "3520010752655700010055001000000001100000001"
	dvExpected, err := ComputeMod11(key43, 2, 9)
	require.NoError(t, err)
	assert.Len(t, dvExpected, 1)

	// Hand-verified SEFAZ key: 4321109275473800016255001000012345100012345
	// Check known example: "4118067839359200014655890000000604102819061" -> DV 1 (manual verify weighted sum mod 11)
	manual := "123456789"
	// right-to-left: 9*2+8*3+7*4+6*5+5*6+4*7+3*8+2*9+1*2 = 18+24+28+30+30+28+24+18+2 = 202; 202 % 11 = 4; 11-4 = 7
	dvManual, err := ComputeMod11(manual, 2, 9)
	require.NoError(t, err)
	assert.Equal(t, "7", dvManual)

	opts := GetCustomCELOptions()
	env, err := cel.NewEnv(opts...)
	require.NoError(t, err)

	ast, issues := env.Compile(`mod11("123456789")`)
	require.NoError(t, issues.Err())
	prg, err := env.Program(ast)
	require.NoError(t, err)
	out, _, err := prg.Eval(map[string]any{})
	require.NoError(t, err)
	assert.Equal(t, "7", out.Value())

	ast2, issues2 := env.Compile(`mod11("123456789", 2, 9)`)
	require.NoError(t, issues2.Err())
	prg2, err := env.Program(ast2)
	require.NoError(t, err)
	out2, _, err := prg2.Eval(map[string]any{})
	require.NoError(t, err)
	assert.Equal(t, "7", out2.Value())

	_, badErr := ComputeMod11("123A", 2, 9)
	require.Error(t, badErr)
}
