package agent

import (
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/A2gent/brute/internal/llm"
)

const (
	runtimeReasoningMaxBytes  = 32 * 1024
	runtimeToolOutputMaxBytes = 64 * 1024
	runtimeWarningsMaxCount   = 100
)

type runtimeObservabilityAccumulator struct {
	provenance         *llm.Provenance
	turnID             string
	persistReasoning   bool
	reasoning          string
	reasoningTruncated bool
	cost               map[string]interface{}
	warnings           []map[string]interface{}
	warningKeys        map[string]struct{}
	tools              map[string]map[string]interface{}
	// toolRunStarts marks when a CLI runtime received a tool's full input and began
	// running it; the gap to its output is the tool's own duration.
	toolRunStarts map[string]time.Time
	nativeRuntime bool
	// ttftMS is the time to the first assistant content or tool delta; -1 until seen.
	ttftMS int64
	// textUnits counts UTF-16 code units of assistant text seen so far, so the
	// UI can place each tool call at the point in the text where it started.
	textUnits int
	// text keeps the streamed answer so a failed or canceled call still saves it.
	text                    strings.Builder
	providerSessionCursor   string
	providerSessionCaughtUp bool
}

func newRuntimeObservabilityAccumulator(turnID string, persistReasoning bool) *runtimeObservabilityAccumulator {
	return &runtimeObservabilityAccumulator{
		turnID:           turnID,
		ttftMS:           -1,
		persistReasoning: persistReasoning,
		warningKeys:      make(map[string]struct{}),
		tools:            make(map[string]map[string]interface{}),
		toolRunStarts:    make(map[string]time.Time),
	}
}

func (a *runtimeObservabilityAccumulator) observe(ev llm.StreamEvent) {
	switch ev.Type {
	case llm.StreamEventContentDelta:
		a.textUnits += len(utf16.Encode([]rune(ev.ContentDelta)))
		a.text.WriteString(ev.ContentDelta)
	case llm.StreamEventReasoningDelta:
		a.observeReasoning(ev.ReasoningDelta)
	case llm.StreamEventToolStarted, llm.StreamEventToolUpdated,
		llm.StreamEventToolInputCompleted, llm.StreamEventToolCompleted:
		a.observeToolLifecycle(ev)
	case llm.StreamEventToolOutput:
		a.observeToolOutput(ev)
	case llm.StreamEventCost:
		a.cost = map[string]interface{}{
			"total_cost_usd":  ev.TotalCostUSD,
			"duration_ms":     ev.DurationMS,
			"duration_api_ms": ev.DurationAPIMS,
			"num_turns":       ev.NumTurns,
		}
	case llm.StreamEventRuntimeWarning:
		a.observeWarning(ev.RuntimeStatus, ev.RuntimeWarning)
	}
}

func (a *runtimeObservabilityAccumulator) observeProviderSession(ev llm.StreamEvent) {
	a.providerSessionCursor = ev.ProviderSessionCursor
	a.providerSessionCaughtUp = ev.ProviderSessionCaughtUp
}

func (a *runtimeObservabilityAccumulator) providerSessionState() (string, bool) {
	if a == nil {
		return "", false
	}
	return a.providerSessionCursor, a.providerSessionCaughtUp
}

// resetText drops the text of a previous attempt when the fallback chain starts
// a new one, so a later failure does not save both attempts glued together.
func (a *runtimeObservabilityAccumulator) resetText() {
	a.text.Reset()
	a.textUnits = 0
}

func (a *runtimeObservabilityAccumulator) observeReasoning(delta string) {
	if !a.persistReasoning || delta == "" {
		return
	}
	combined := a.reasoning + delta
	truncated, wasTruncated := truncateUTF8Bytes(combined, runtimeReasoningMaxBytes)
	a.reasoning = truncated
	if wasTruncated {
		a.reasoningTruncated = true
	}
}

func (a *runtimeObservabilityAccumulator) observeWarning(status, message string) {
	if status == "" && message == "" {
		return
	}
	key := status + "\x00" + message
	if _, exists := a.warningKeys[key]; exists {
		return
	}
	if len(a.warnings) >= runtimeWarningsMaxCount {
		return
	}
	a.warningKeys[key] = struct{}{}
	a.warnings = append(a.warnings, map[string]interface{}{
		"status":  status,
		"message": message,
	})
}

func (a *runtimeObservabilityAccumulator) observeToolLifecycle(ev llm.StreamEvent) {
	toolID := ev.ToolCallID
	if toolID == "" {
		return
	}
	a.nativeRuntime = true
	entry := a.tools[toolID]
	if entry == nil {
		entry = make(map[string]interface{})
	}
	if _, seen := entry["text_offset"]; !seen {
		entry["text_offset"] = a.textUnits
	}
	if _, seen := entry["started_at"]; !seen {
		entry["started_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	}
	switch ev.Type {
	case llm.StreamEventToolStarted:
		if _, seen := a.toolRunStarts[toolID]; !seen {
			a.toolRunStarts[toolID] = time.Now()
		}
	case llm.StreamEventToolInputCompleted:
		a.toolRunStarts[toolID] = time.Now()
	case llm.StreamEventToolCompleted:
		if started, ok := a.toolRunStarts[toolID]; ok && entry["duration_ms"] == nil {
			entry["duration_ms"] = time.Since(started).Milliseconds()
		}
	}
	entry["native_runtime"] = true
	entry["lifecycle"] = string(ev.Type)
	if ev.ToolCallName != "" {
		entry["name"] = ev.ToolCallName
	}
	if ev.ToolCallIndex != 0 || entry["index"] == nil {
		entry["index"] = ev.ToolCallIndex
	}
	if ev.ToolInputDelta != "" {
		entry["input_json"] = ev.ToolInputDelta
	}
	a.tools[toolID] = entry
}

func (a *runtimeObservabilityAccumulator) observeToolOutput(ev llm.StreamEvent) {
	toolID := ev.ToolCallID
	if toolID == "" {
		return
	}
	a.nativeRuntime = true
	entry := a.tools[toolID]
	if entry == nil {
		entry = make(map[string]interface{})
	}
	entry["native_runtime"] = true
	if ev.ToolCallName != "" {
		entry["name"] = ev.ToolCallName
	}
	output, truncated := truncateUTF8Bytes(ev.ToolOutput, runtimeToolOutputMaxBytes)
	if output != "" {
		entry["output"] = output
	}
	entry["is_error"] = ev.ToolIsError
	if ev.ToolDurationMS != nil {
		entry["duration_ms"] = *ev.ToolDurationMS
	} else if started, ok := a.toolRunStarts[toolID]; ok && entry["duration_ms"] == nil {
		entry["duration_ms"] = time.Since(started).Milliseconds()
	}
	if truncated {
		entry["output_truncated"] = true
	}
	a.tools[toolID] = entry
}

func (a *runtimeObservabilityAccumulator) toolDurationMS(toolID string) (int64, bool) {
	if a == nil || toolID == "" {
		return 0, false
	}
	entry := a.tools[toolID]
	if entry == nil {
		return 0, false
	}
	d, ok := entry["duration_ms"].(int64)
	return d, ok
}

func (a *runtimeObservabilityAccumulator) toolStartedAt(toolID string) string {
	if a == nil || toolID == "" {
		return ""
	}
	entry := a.tools[toolID]
	if entry == nil {
		return ""
	}
	startedAt, _ := entry["started_at"].(string)
	return startedAt
}

func (a *runtimeObservabilityAccumulator) hasDurablePayload() bool {
	if a == nil {
		return false
	}
	if a.nativeRuntime || a.cost != nil || len(a.warnings) > 0 || len(a.tools) > 0 || strings.TrimSpace(a.text.String()) != "" {
		return true
	}
	return a.persistReasoning && (a.reasoning != "" || a.reasoningTruncated)
}

func mergeRuntimeMetadata(base map[string]interface{}, acc *runtimeObservabilityAccumulator) map[string]interface{} {
	if acc == nil {
		return base
	}
	runtime := acc.metadata()
	if base == nil {
		return runtime
	}
	merged := make(map[string]interface{}, len(base)+len(runtime))
	for key, value := range base {
		merged[key] = value
	}
	for key, value := range runtime {
		// A provider-measured TTFT is more accurate than the agent-side estimate.
		if _, exists := base[key]; exists && key == "llm_ttft_ms" {
			continue
		}
		merged[key] = value
	}
	return merged
}

func (a *runtimeObservabilityAccumulator) metadata() map[string]interface{} {
	md := map[string]interface{}{
		"runtime_turn_id": a.turnID,
	}
	if a.ttftMS >= 0 {
		md["llm_ttft_ms"] = a.ttftMS
	}
	if a.provenance != nil {
		md["llm_provenance"] = *a.provenance
		md["llm_provider"] = a.provenance.Provider
		md["llm_model"] = a.provenance.Model
	}
	if a.nativeRuntime {
		md["runtime_native"] = true
	}
	if len(a.tools) > 0 {
		md["runtime_tools"] = a.tools
	}
	if a.cost != nil {
		md["runtime_cost"] = a.cost
	}
	if len(a.warnings) > 0 {
		md["runtime_warnings"] = a.warnings
	}
	if a.persistReasoning && a.reasoning != "" {
		md["runtime_reasoning"] = a.reasoning
	}
	if a.reasoningTruncated {
		md["runtime_reasoning_truncated"] = true
	}
	return md
}

func truncateUTF8Bytes(value string, maxBytes int) (string, bool) {
	if maxBytes <= 0 || len(value) <= maxBytes {
		return value, false
	}
	truncated := value[:maxBytes]
	for len(truncated) > 0 && !utf8.ValidString(truncated) {
		truncated = truncated[:len(truncated)-1]
	}
	return truncated, true
}
