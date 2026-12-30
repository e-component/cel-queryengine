package protoeval_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	protoeval "github.com/e-component/cel-queryengine/evaluators/proto"
)

func TestProtoEvaluator_Evaluate(t *testing.T) {
	evaluator := protoeval.NewProtoEvaluator()

	t.Run("Empty filter returns true", func(t *testing.T) {
		ts := timestamppb.Now()
		res, err := evaluator.Evaluate("", "ts", ts)
		assert.NoError(t, err)
		assert.True(t, res)

		res, err = evaluator.Evaluate("   ", "ts", ts)
		assert.NoError(t, err)
		assert.True(t, res)
	})

	t.Run("Nil message returns error for non-empty filter", func(t *testing.T) {
		_, err := evaluator.Evaluate("ts.seconds > 0", "ts", nil)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "nil proto.Message")
	})

	t.Run("Evaluate Timestamp message with native CEL timestamp functions", func(t *testing.T) {
		fixedTime := time.Date(2026, time.September, 21, 15, 0, 0, 0, time.UTC)
		ts := timestamppb.New(fixedTime)

		matched, err := evaluator.Evaluate(`ts == timestamp("2026-09-21T15:00:00Z")`, "ts", ts)
		assert.NoError(t, err)
		assert.True(t, matched)

		matched, err = evaluator.Evaluate(`ts.getFullYear() == 2026 && ts.getMonth() == 8`, "ts", ts) // 0-indexed month in CEL (8 == Sept)
		assert.NoError(t, err)
		assert.True(t, matched)
	})

	t.Run("Evaluate FieldMask message with repeated paths", func(t *testing.T) {
		mask := &fieldmaskpb.FieldMask{
			Paths: []string{"trace_id", "order_id", "total_amount"},
		}

		matched, err := evaluator.Evaluate(`mask.paths.size() == 3 && "trace_id" in mask.paths`, "mask", mask)
		assert.NoError(t, err)
		assert.True(t, matched)

		matched, err = evaluator.Evaluate(`"non_existent" in mask.paths`, "mask", mask)
		assert.NoError(t, err)
		assert.False(t, matched)
	})

	t.Run("Evaluate Struct message with native dynamic key access", func(t *testing.T) {
		st, err := structpb.NewStruct(map[string]any{
			"orderId":     "ORD-12345",
			"totalAmount": 990.0,
			"isConfirmed": true,
		})
		assert.NoError(t, err)

		matched, err := evaluator.Evaluate(`st.orderId == "ORD-12345" && st.isConfirmed == true && st.totalAmount < 1000.0`, "st", st)
		assert.NoError(t, err)
		assert.True(t, matched)
	})

	t.Run("Evaluate with default payload root name", func(t *testing.T) {
		mask := &fieldmaskpb.FieldMask{
			Paths: []string{"active"},
		}

		matched, err := evaluator.Evaluate(`payload.paths.size() == 1`, "", mask)
		assert.NoError(t, err)
		assert.True(t, matched)
	})

	t.Run("Package level EvaluateProto helper", func(t *testing.T) {
		mask := &fieldmaskpb.FieldMask{
			Paths: []string{"status"},
		}

		matched, err := protoeval.EvaluateProto(`m.paths.size() == 1`, "m", mask)
		assert.NoError(t, err)
		assert.True(t, matched)
	})

	t.Run("Invalid CEL syntax returns error", func(t *testing.T) {
		ts := timestamppb.Now()
		_, err := evaluator.Evaluate(`invalid == syntax &&&`, "ts", ts)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "invalid CEL expression")
	})
}

func TestProtoEvaluator_Query(t *testing.T) {
	evaluator := protoeval.NewProtoEvaluator()

	t.Run("Query repeated strings via comprehension filter", func(t *testing.T) {
		mask := &fieldmaskpb.FieldMask{
			Paths: []string{"trace_id", "order_id", "order_status", "total_fare"},
		}

		res, err := evaluator.Query(`mask.paths.filter(p, p.startsWith("order_"))`, "mask", mask)
		assert.NoError(t, err)
		assert.Equal(t, []any{"order_id", "order_status"}, res)
	})

	t.Run("Query timestamp year calculation", func(t *testing.T) {
		fixedTime := time.Date(2026, time.September, 21, 15, 0, 0, 0, time.UTC)
		ts := timestamppb.New(fixedTime)

		res, err := evaluator.Query(`ts.getFullYear()`, "ts", ts)
		assert.NoError(t, err)
		assert.Equal(t, int64(2026), res)
	})

	t.Run("Package level QueryProto helper", func(t *testing.T) {
		mask := &fieldmaskpb.FieldMask{
			Paths: []string{"a", "b", "c"},
		}
		res, err := protoeval.QueryProto(`m.paths.size()`, "m", mask)
		assert.NoError(t, err)
		assert.Equal(t, int64(3), res)
	})
}

func TestProtoEvaluator_FilterProto(t *testing.T) {
	evaluator := protoeval.NewProtoEvaluator()

	t.Run("Filter repeated scalar field with zero mutation on original message", func(t *testing.T) {
		originalMask := &fieldmaskpb.FieldMask{
			Paths: []string{"trace_id", "order_id", "order_status", "total_fare"},
		}

		filteredMsg, err := evaluator.FilterProto(originalMask, "paths", "p", `p.startsWith("order_")`)
		assert.NoError(t, err)
		assert.NotNil(t, filteredMsg)

		filteredMask, ok := filteredMsg.(*fieldmaskpb.FieldMask)
		assert.True(t, ok)

		// Filtered must only contain order_* paths
		assert.Equal(t, []string{"order_id", "order_status"}, filteredMask.Paths)

		// Original message must NOT be modified
		assert.Equal(t, []string{"trace_id", "order_id", "order_status", "total_fare"}, originalMask.Paths)
	})

	t.Run("Package level FilterProto helper", func(t *testing.T) {
		mask := &fieldmaskpb.FieldMask{
			Paths: []string{"keep_me", "drop_me", "keep_me_too"},
		}

		filteredMsg, err := protoeval.FilterProto(mask, "paths", "p", `p.startsWith("keep_")`)
		assert.NoError(t, err)

		filteredMask := filteredMsg.(*fieldmaskpb.FieldMask)
		assert.Equal(t, []string{"keep_me", "keep_me_too"}, filteredMask.Paths)
	})
}
