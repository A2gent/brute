package claudecli

import (
	"slices"
	"testing"

	"github.com/A2gent/brute/internal/llm"
)

func TestBuildArgsPassesEffort(t *testing.T) {
	c := NewClientWithOptions("haiku", Options{})
	args := c.buildStreamArgs(&llm.ChatRequest{ReasoningEffort: "XHigh"}, "haiku", "hi", mcpBridgeInvocation{})
	i := slices.Index(args, "--effort")
	if i < 0 || args[i+1] != "xhigh" {
		t.Fatalf("expected --effort xhigh in %v", args)
	}
	args = c.buildArgs(&llm.ChatRequest{ReasoningEffort: "none"}, "haiku", "hi", mcpBridgeInvocation{})
	if slices.Contains(args, "--effort") {
		t.Fatalf("unsupported effort must be dropped: %v", args)
	}
}

func TestSidecarRunRequestPassesEffort(t *testing.T) {
	req, err := buildSidecarRunRequest(&llm.ChatRequest{ReasoningEffort: "max"}, "opus", Options{}, "")
	if err != nil || req.Options["effort"] != "max" {
		t.Fatalf("expected effort max, got %v %v", req.Options["effort"], err)
	}
}
