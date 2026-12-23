package llm

import (
	"context"
	"os"
	"slices"
	"testing"
)

func TestEnvWithSessionIDReplacesAnInheritedID(t *testing.T) {
	inherited := []string{"PATH=/bin", "A2GENT_SESSION_ID=stale", "A2GENT_SESSION_ID_OTHER=kept"}
	want := []string{"PATH=/bin", "A2GENT_SESSION_ID_OTHER=kept", "A2GENT_SESSION_ID=current"}
	if got := EnvWithSessionID(inherited, "current"); !slices.Equal(got, want) {
		t.Fatalf("got %q", got)
	}
	if got := EnvWithSessionID(inherited, ""); !slices.Equal(got, want[:2]) {
		t.Fatalf("an unknown session must not keep the inherited ID: %q", got)
	}
	if inherited[1] != "A2GENT_SESSION_ID=stale" {
		t.Fatal("the source environment was changed")
	}
}

func TestUnsetSessionMarksLeavesTheRestOfTheEnvironment(t *testing.T) {
	marks := []string{"A2GENT_SESSION_ID", "CLAUDE_CODE_SESSION_ID", "CLAUDE_PID", "CLAUDE_CODE_CHILD_NOTES_DIR"}
	for _, name := range append(marks, "CLAUDE_CONFIG_DIR") {
		t.Setenv(name, "set")
	}
	UnsetSessionMarks()
	for _, name := range marks {
		if value, found := os.LookupEnv(name); found {
			t.Errorf("%s is still %q", name, value)
		}
	}
	if os.Getenv("CLAUDE_CONFIG_DIR") != "set" {
		t.Error("CLAUDE_CONFIG_DIR was removed")
	}
}

func TestSessionIDFromContext(t *testing.T) {
	if got := SessionIDFromContext(context.WithValue(context.Background(), "session_id", " s1 ")); got != "s1" {
		t.Fatalf("got %q", got)
	}
	if got := SessionIDFromContext(context.Background()); got != "" {
		t.Fatalf("got %q", got)
	}
}
