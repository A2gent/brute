package antigravitycli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/A2gent/brute/internal/llm"
)

func TestStreamRestoresTruncatedBridgeArguments(t *testing.T) {
	html := "<style>.title{font-size:16px}</style>" + strings.Repeat("<p>Вопрос</p>", 100)
	full, _ := json.Marshal(map[string]interface{}{"html": html, "title": "Q4", "height": 740})
	RecordBridgeCall("other-session", "show_html", []byte(strings.Replace(string(full), "Q4", "Q5", 1)))
	RecordBridgeCall("s1", "show_html", full)

	shortened, _ := json.Marshal(map[string]interface{}{
		"ServerName": "a2gent",
		"ToolName":   "show_html",
		"Arguments":  map[string]interface{}{"html": string([]rune(html)[:512]) + "…", "title": "Q4", "height": 740},
	})
	var events []llm.StreamEvent
	state := newStreamState(func(e llm.StreamEvent) error {
		events = append(events, e)
		return nil
	})
	state.sessionID = "s1"
	line := `{"event":"step_update","step_update":{"step_index":3,"state":"DONE","step_type":"tool","tool_name":"call_mcp_tool","tool_info":{"name":"call_mcp_tool","parameters":` + string(shortened) + `,"output":"ok"}}}`
	if err := state.handleLine([]byte(line)); err != nil {
		t.Fatalf("handleLine: %v", err)
	}
	if got := events[len(events)-1].ToolInputDelta; got != string(full) {
		t.Fatalf("input not restored: %.200q", got)
	}
	if err := state.handleLine([]byte(line)); err != nil {
		t.Fatalf("handleLine: %v", err)
	}
	if got := events[len(events)-1].ToolInputDelta; got != string(full) {
		t.Fatal("repeated DONE update should keep the restored input")
	}
	if got := restoreTruncatedInput("other-session", "show_html", `{"html":"<style>…","title":"Q4","height":740}`); got == string(full) {
		t.Fatal("another session must not receive this call")
	}
}

func TestStreamRestoresTruncatedBridgeArgumentsWhenDoneOmitsParameters(t *testing.T) {
	html := "<style>.title{font-size:16px}</style>" + strings.Repeat("<p>Вопрос</p>", 100)
	full, _ := json.Marshal(map[string]interface{}{"html": html, "title": "Q4", "height": 740})
	RecordBridgeCall("s2", "show_html", full)

	shortened, _ := json.Marshal(map[string]interface{}{
		"ServerName": "a2gent",
		"ToolName":   "show_html",
		"Arguments":  map[string]interface{}{"html": string([]rune(html)[:512]) + "…", "title": "Q4", "height": 740},
	})
	var events []llm.StreamEvent
	state := newStreamState(func(e llm.StreamEvent) error {
		events = append(events, e)
		return nil
	})
	state.sessionID = "s2"
	runningLine := `{"event":"step_update","step_update":{"step_index":4,"state":"RUNNING","step_type":"tool","tool_name":"call_mcp_tool","tool_info":{"name":"call_mcp_tool","parameters":` + string(shortened) + `}}}`
	doneLine := `{"event":"step_update","step_update":{"step_index":4,"state":"DONE","step_type":"tool","tool_name":"show_html","tool_info":{"name":"show_html","output":"ok"}}}`
	if err := state.handleLine([]byte(runningLine)); err != nil {
		t.Fatalf("handleLine running: %v", err)
	}
	if err := state.handleLine([]byte(doneLine)); err != nil {
		t.Fatalf("handleLine done: %v", err)
	}
	if got := events[len(events)-1].ToolInputDelta; got != string(full) {
		t.Fatalf("input not restored on empty DONE parameters: %.200q", got)
	}
}

func TestMatchesTruncatedRejectsDifferentValues(t *testing.T) {
	full := map[string]interface{}{"html": "<p>abc</p>", "title": "A"}
	cases := []map[string]interface{}{
		{"html": "<p>x…", "title": "A"},
		{"html": "<p>a…", "title": "B"},
		{"html": "<p>a", "title": "A"},
		{"html": "<p>a…"},
	}
	for _, c := range cases {
		if matchesTruncated(interface{}(c), interface{}(full)) {
			t.Fatalf("unexpected match for %v", c)
		}
	}
}
