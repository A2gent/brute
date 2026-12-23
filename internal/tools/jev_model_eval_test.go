package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/A2gent/brute/internal/llm/jev"
	"github.com/A2gent/brute/internal/llm/jev/jeveval"
)

func TestJevModelEvalRelevance(t *testing.T) {
	var fixture struct {
		Files []struct{ Path, Content string }
		Tasks []struct {
			ID, Task string
			Expect   map[string][]string
		}
	}
	jeveval.Load(t, "relevance.json", &fixture)
	dir := t.TempDir()
	var paths []string
	for _, f := range fixture.Files {
		path := filepath.Join(dir, f.Path)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(f.Content), 0o644); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, f.Path)
	}
	var cases []jeveval.Case
	for _, task := range fixture.Tasks {
		body := jeveval.Capture(t, func(client *jev.Client, _ string) {
			params, _ := json.Marshal(RelevanceGateParams{Paths: paths, TaskContext: task.Task})
			if _, err := NewRelevanceGateTool(dir, client).Execute(context.Background(), params); err != nil {
				t.Fatal(err)
			}
		})
		expect := map[string][]string{}
		for i, path := range paths {
			if labels := task.Expect[path]; labels != nil {
				expect[fmt.Sprintf("file_%d", i)] = labels
			}
		}
		if len(expect) != len(task.Expect) {
			t.Fatalf("%s: labels name unknown files", task.ID)
		}
		cases = append(cases, jeveval.Case{ID: task.ID, Body: body, Expect: expect})
	}
	jeveval.Run(t, "relevance", cases)
}
