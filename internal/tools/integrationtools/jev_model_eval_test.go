package integrationtools

import (
	"context"
	"strings"
	"testing"

	"github.com/A2gent/brute/internal/llm/jev"
	"github.com/A2gent/brute/internal/llm/jev/jeveval"
)

func TestJevModelEvalBrowserAct(t *testing.T) {
	var fixtures []struct {
		ID, Goal, URL, Title, Text, Target string
		Expect                             []string
		Actions                            []actAction
		History                            []actHistoryEntry
	}
	jeveval.Load(t, "browser_act.json", &fixtures)
	var cases []jeveval.Case
	for _, f := range fixtures {
		var actions []actAction
		for i, a := range f.Actions {
			if a.Node == 0 {
				a.Node = i + 1
			}
			actions = append(actions, a)
			if a.Kind == "fill" {
				a.Kind, a.Label = "click", "Open "+a.Label
				actions = append(actions, a)
			}
		}
		space := buildActSpace(actions)
		body := jeveval.Capture(t, func(client *jev.Client, _ string) {
			snap := &actSnapshot{URL: f.URL, Title: f.Title, Text: f.Text}
			_, _ = decideAct(context.Background(), client, snap, space, f.Goal, f.History)
		})
		expect := map[string][]string{"operation": f.Expect}
		if f.Target != "" {
			for index, action := range space.Targets[f.Expect[0]] {
				if action.Label == f.Target {
					expect[strings.ToLower(f.Expect[0])+"_target"] = []string{index}
				}
			}
			if len(expect) != 2 {
				t.Fatalf("%s: target %q not offered", f.ID, f.Target)
			}
		}
		cases = append(cases, jeveval.Case{ID: f.ID, Body: body, Expect: expect})
	}
	jeveval.Run(t, "browser_act", cases)
}
