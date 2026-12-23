package jeveval

import (
	"encoding/json"
	"testing"
)

func TestBuildReversesOnlyChoiceOptions(t *testing.T) {
	var parsed request
	body := `{"state":"x","questions":{"pick":{"type":"choice","instructions":"i","criteria":{"b":"2","a":"1","c":"3"}},"level":{"type":"score","instructions":"i","criteria":["low","high"]}}}`
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		t.Fatal(err)
	}
	for order, want := range map[string]string{forward: `{"a":"1","b":"2","c":"3"}`, reversed: `{"c":"3","b":"2","a":"1"}`} {
		payload, _, _ := build(t, parsed, order)
		raw, err := json.Marshal(payload.Questions["pick"].Criteria)
		if err != nil || string(raw) != want {
			t.Errorf("%s: %s, %v", order, raw, err)
		}
		if raw, _ = json.Marshal(payload.Questions["level"].Criteria); string(raw) != `["low","high"]` {
			t.Errorf("score levels changed: %s", raw)
		}
	}
}
