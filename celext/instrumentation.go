package celext

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// MaxDiagnosticRingEvents is the maximum number of diagnostic events retained in the in-memory ring buffer.
	MaxDiagnosticRingEvents = 100
	// SlowEvalThresholdUs (25ms) marks an evaluation as slow for diagnostic telemetry reporting.
	SlowEvalThresholdUs = 25_000
	// initialSampleEvents is the number of initial non-error evaluations retained to seed cold-start diagnostics.
	initialSampleEvents = 25
)

// EvalDiagnosticEvent represents a single instrumented CEL evaluation, user mistake classification, or performance trace.
type EvalDiagnosticEvent struct {
	Sequence             int64  `json:"sequence"`
	TimestampUTC         string `json:"timestampUtc"`
	Evaluator            string `json:"evaluator"` // "JSON", "XML", "SQL", "OBJECT", "PROTO"
	Operation            string `json:"operation"` // "QUERY", "EVALUATE", "FILTER"
	RootVarName          string `json:"rootVarName,omitempty"`
	Expression           string `json:"expression"`
	NormalizedExpression string `json:"normalizedExpression,omitempty"`
	CompileUs            int64  `json:"compileUs"`
	EvalUs               int64  `json:"evalUs"`
	DurationUs           int64  `json:"durationUs"`
	DurationMs           int64  `json:"durationMs"`
	EnvCacheHit          bool   `json:"envCacheHit"`
	ProgramCacheHit      bool   `json:"programCacheHit"`
	DesugaredAtAttr      bool   `json:"desugaredAtAttr,omitempty"`
	DesugaredHyphen      bool   `json:"desugaredHyphen,omitempty"`
	Status               string `json:"status"` // "OK", "ERROR", "NULL_RESULT"
	MistakeCode          string `json:"mistakeCode,omitempty"`
	ErrorMessage         string `json:"errorMessage,omitempty"`
	Hint                 string `json:"hint,omitempty"`
}

// EngineTelemetrySnapshot represents a point-in-time export of the cel-queryengine telemetry counters and ring buffer.
type EngineTelemetrySnapshot struct {
	TotalEvaluations     int64                 `json:"totalEvaluations"`
	TotalErrors          int64                 `json:"totalErrors"`
	SlowEvaluations      int64                 `json:"slowEvaluations"`
	EnvCacheHits         int64                 `json:"envCacheHits"`
	EnvCacheMisses       int64                 `json:"envCacheMisses"`
	ProgramCacheHits     int64                 `json:"programCacheHits"`
	ProgramCacheMisses   int64                 `json:"programCacheMisses"`
	AutoHealedAttributes int64                 `json:"autoHealedAttributes"`
	AutoHealedHyphens    int64                 `json:"autoHealedHyphens"`
	TotalDurationUs      int64                 `json:"totalDurationUs"`
	MaxDurationUs        int64                 `json:"maxDurationUs"`
	AvgDurationUs        int64                 `json:"avgDurationUs"`
	MistakeCounts        map[string]int64      `json:"mistakeCounts,omitempty"`
	RecentEvents         []EvalDiagnosticEvent `json:"recentEvents,omitempty"`
}

// EngineTelemetryRingBuffer maintains lock-free atomic hot-path counters and a bounded ring buffer of notable CEL evaluations.
type EngineTelemetryRingBuffer struct {
	seq                  atomic.Int64
	totalEvaluations     atomic.Int64
	totalErrors          atomic.Int64
	slowEvaluations      atomic.Int64
	envCacheHits         atomic.Int64
	envCacheMisses       atomic.Int64
	programCacheHits     atomic.Int64
	programCacheMisses   atomic.Int64
	autoHealedAttributes atomic.Int64
	autoHealedHyphens    atomic.Int64
	totalDurationUs      atomic.Int64
	maxDurationUs        atomic.Int64
	ringLen              atomic.Int64

	mu            sync.RWMutex
	mistakeCounts map[string]int64
	ring          []EvalDiagnosticEvent
	observers     []func(EvalDiagnosticEvent)
}

// DefaultTelemetry is the process-wide cel-queryengine telemetry collector and ring buffer.
var DefaultTelemetry = NewEngineTelemetryRingBuffer()

// NewEngineTelemetryRingBuffer constructs an initialized EngineTelemetryRingBuffer.
func NewEngineTelemetryRingBuffer() *EngineTelemetryRingBuffer {
	return &EngineTelemetryRingBuffer{
		mistakeCounts: make(map[string]int64),
		ring:          make([]EvalDiagnosticEvent, 0, MaxDiagnosticRingEvents),
	}
}

// RegisterObserver registers a callback invoked on notable CEL diagnostic events (errors, slow queries, or syntax auto-heals).
func (b *EngineTelemetryRingBuffer) RegisterObserver(fn func(EvalDiagnosticEvent)) {
	if fn == nil {
		return
	}
	b.mu.Lock()
	b.observers = append(b.observers, fn)
	b.mu.Unlock()
}

// Record updates aggregate engine telemetry counters using lock-free atomics on the fast path,
// acquiring the ring-buffer mutex and formatting timestamps only for notable events.
func (b *EngineTelemetryRingBuffer) Record(ev EvalDiagnosticEvent) {
	seq := b.seq.Add(1)
	b.totalEvaluations.Add(1)
	b.totalDurationUs.Add(ev.DurationUs)

	for {
		curMax := b.maxDurationUs.Load()
		if ev.DurationUs <= curMax || b.maxDurationUs.CompareAndSwap(curMax, ev.DurationUs) {
			break
		}
	}

	if ev.DurationUs >= SlowEvalThresholdUs {
		b.slowEvaluations.Add(1)
	}
	if ev.EnvCacheHit {
		b.envCacheHits.Add(1)
	} else {
		b.envCacheMisses.Add(1)
	}
	if ev.ProgramCacheHit {
		b.programCacheHits.Add(1)
	} else {
		b.programCacheMisses.Add(1)
	}
	if ev.DesugaredAtAttr {
		b.autoHealedAttributes.Add(1)
	}
	if ev.DesugaredHyphen {
		b.autoHealedHyphens.Add(1)
	}
	if ev.Status == "ERROR" {
		b.totalErrors.Add(1)
	}

	isNotable := ev.Status == "ERROR" || ev.MistakeCode != "" || ev.DurationUs >= SlowEvalThresholdUs || b.ringLen.Load() < initialSampleEvents
	if !isNotable {
		return
	}

	ev.Sequence = seq
	if ev.TimestampUTC == "" {
		ev.TimestampUTC = time.Now().UTC().Format(time.RFC3339Nano)
	}
	if ev.DurationMs == 0 && ev.DurationUs > 0 {
		ev.DurationMs = ev.DurationUs / 1000
	}

	b.mu.Lock()
	if ev.MistakeCode != "" {
		b.mistakeCounts[ev.MistakeCode]++
	}
	if len(b.ring) >= MaxDiagnosticRingEvents {
		copy(b.ring, b.ring[1:])
		b.ring[len(b.ring)-1] = ev
	} else {
		b.ring = append(b.ring, ev)
		b.ringLen.Store(int64(len(b.ring)))
	}

	var obsCopy []func(EvalDiagnosticEvent)
	if len(b.observers) > 0 {
		obsCopy = make([]func(EvalDiagnosticEvent), len(b.observers))
		copy(obsCopy, b.observers)
	}
	b.mu.Unlock()

	for _, fn := range obsCopy {
		fn(ev)
	}
}

// Snapshot returns a thread-safe copy of the engine telemetry counters and ring buffer.
func (b *EngineTelemetryRingBuffer) Snapshot() EngineTelemetrySnapshot {
	totalEvals := b.totalEvaluations.Load()
	totalDur := b.totalDurationUs.Load()
	var avgUs int64
	if totalEvals > 0 {
		avgUs = totalDur / totalEvals
	}

	b.mu.RLock()
	mistakesCopy := make(map[string]int64, len(b.mistakeCounts))
	for k, v := range b.mistakeCounts {
		mistakesCopy[k] = v
	}
	eventsCopy := make([]EvalDiagnosticEvent, len(b.ring))
	copy(eventsCopy, b.ring)
	b.mu.RUnlock()

	return EngineTelemetrySnapshot{
		TotalEvaluations:     totalEvals,
		TotalErrors:          b.totalErrors.Load(),
		SlowEvaluations:      b.slowEvaluations.Load(),
		EnvCacheHits:         b.envCacheHits.Load(),
		EnvCacheMisses:       b.envCacheMisses.Load(),
		ProgramCacheHits:     b.programCacheHits.Load(),
		ProgramCacheMisses:   b.programCacheMisses.Load(),
		AutoHealedAttributes: b.autoHealedAttributes.Load(),
		AutoHealedHyphens:    b.autoHealedHyphens.Load(),
		TotalDurationUs:      totalDur,
		MaxDurationUs:        b.maxDurationUs.Load(),
		AvgDurationUs:        avgUs,
		MistakeCounts:        mistakesCopy,
		RecentEvents:         eventsCopy,
	}
}

// Reset clears the telemetry ring buffer and resets aggregate counters.
func (b *EngineTelemetryRingBuffer) Reset() {
	b.seq.Store(0)
	b.totalEvaluations.Store(0)
	b.totalErrors.Store(0)
	b.slowEvaluations.Store(0)
	b.envCacheHits.Store(0)
	b.envCacheMisses.Store(0)
	b.programCacheHits.Store(0)
	b.programCacheMisses.Store(0)
	b.autoHealedAttributes.Store(0)
	b.autoHealedHyphens.Store(0)
	b.totalDurationUs.Store(0)
	b.maxDurationUs.Store(0)
	b.ringLen.Store(0)

	b.mu.Lock()
	b.mistakeCounts = make(map[string]int64)
	b.ring = b.ring[:0]
	b.mu.Unlock()
}

// ClassifyCELMistake analyzes an evaluation error and syntax desugaring flags to produce
// a structured mistake code and actionable diagnostic hint.
func ClassifyCELMistake(expr string, err error, hadAtAttr, hadHyphen bool) (mistakeCode string, hint string) {
	if err != nil {
		msg := err.Error()
		lower := strings.ToLower(msg)
		switch {
		case strings.Contains(lower, "index out of bounds") || strings.Contains(lower, "invalid_argument: index"):
			return "INDEX_OUT_OF_BOUNDS", fmt.Sprintf("Array index out of bounds in %q (%s). Verify slice length with size(...) before indexing optional segments.", expr, msg)
		case strings.Contains(lower, "no such key"):
			key := ""
			if idx := strings.Index(msg, "no such key:"); idx != -1 {
				key = strings.TrimSpace(msg[idx+len("no such key:"):])
			}
			if key != "" {
				return "NO_SUCH_KEY", fmt.Sprintf("Property %q was not found on target object in %q. Check root alias or optional parent node.", key, expr)
			}
			return "NO_SUCH_KEY", fmt.Sprintf("Referenced property was not found in %q (%s).", expr, msg)
		case strings.Contains(lower, "undeclared reference to"):
			return "UNDECLARED_REFERENCE", fmt.Sprintf("Undeclared root variable in %q (%s). Verify the bound root variable name.", expr, msg)
		case strings.Contains(lower, "no such overload"):
			return "TYPE_MISMATCH", fmt.Sprintf("Operator or function type mismatch in %q (%s).", expr, msg)
		case strings.Contains(lower, "syntax error") || strings.Contains(lower, "mismatched input") || strings.Contains(lower, "token recognition error"):
			return "CEL_SYNTAX_ERROR", fmt.Sprintf("Invalid CEL syntax in %q (%s).", expr, msg)
		default:
			return "EVAL_ERROR", msg
		}
	}

	if hadAtAttr {
		return "XML_AT_ATTRIBUTE_SYNTAX", "Expression used XPath '@Attribute' notation; auto-normalized to standard CEL dot property access."
	}
	if hadHyphen {
		return "HYPHENATED_SELECTOR", "Expression used hyphenated property selector; auto-normalized to CEL-compatible identifier."
	}
	return "", ""
}
