package agent

import (
	"context"
	"fmt"
	"testing"

	"github.com/A2gent/brute/internal/llm"
	"github.com/A2gent/brute/internal/llm/jev"
	"github.com/A2gent/brute/internal/llm/jev/jeveval"
	"github.com/A2gent/brute/internal/session"
)

func TestJevModelEvalStall(t *testing.T) {
	var fixtures []struct {
		ID, Task, State, Progress string
		Calls                     []struct {
			Tool, Args, Result string
			Error              bool
			Repeat             int
		}
	}
	jeveval.Load(t, "stall.json", &fixtures)
	var cases []jeveval.Case
	for _, f := range fixtures {
		body := jeveval.Capture(t, func(client *jev.Client, _ string) {
			detector := &StallDetector{Client: client}
			tracker := &stallTracker{}
			for i, c := range f.Calls {
				for n := range max(c.Repeat, 1) {
					id := fmt.Sprintf("%d-%d", i, n)
					tracker.observe(detector,
						[]session.ToolCall{{ID: id, Name: c.Tool, Input: []byte(c.Args)}},
						[]llm.ToolResult{{ToolCallID: id, Name: c.Tool, Content: c.Result, IsError: c.Error}})
				}
			}
			sess := session.New("eval")
			sess.AddUserMessage(f.Task)
			(&Agent{config: Config{StallDetector: detector}}).checkStall(context.Background(), sess, tracker, detector.interval())
		})
		cases = append(cases, jeveval.Case{ID: f.ID, Body: body, Expect: map[string][]string{"state": {f.State}, "progress": {f.Progress}}})
	}
	jeveval.Run(t, "stall", cases)
}
