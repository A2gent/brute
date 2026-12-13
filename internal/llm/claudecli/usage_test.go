package claudecli

import (
	"context"
	"errors"
	"testing"
)

const usageSample = `You are currently using your subscription to power your Claude Code usage

Current session: 22% used · resets 3pm (Europe/Tallinn)
Current week (all models): 11% used · resets Dec 11 at 5am (Europe/Tallinn)
Current week (Fable): 4% used · resets Dec 11 at 5am (Europe/Tallinn)

Last 24h · 11862 requests · 577 sessions
`

func TestParseUsageOutputReadsSessionAndAllModelsWeek(t *testing.T) {
	windows := ParseUsageOutput(usageSample)
	if len(windows) != 2 {
		t.Fatalf("windows = %+v, want session and all-models week only", windows)
	}
	if windows[0].Weekly || windows[0].UsedPercent != 22 || windows[0].ResetText != "3pm (Europe/Tallinn)" {
		t.Fatalf("unexpected session window: %+v", windows[0])
	}
	if !windows[1].Weekly || windows[1].UsedPercent != 11 || windows[1].ResetText != "Dec 11 at 5am (Europe/Tallinn)" {
		t.Fatalf("unexpected weekly window: %+v", windows[1])
	}
}

func TestParseUsageOutputSkipsExtraSegmentsBeforeReset(t *testing.T) {
	windows := ParseUsageOutput("Current week (all models): 23% used · day 3 of 7 · resets Dec 18 at 5am (Europe/Tallinn)\nCurrent week (Fable): 15% used · resets Dec 18 at 5am (Europe/Tallinn)\n")
	if len(windows) != 1 || !windows[0].Weekly || windows[0].UsedPercent != 23 || windows[0].ResetText != "Dec 18 at 5am (Europe/Tallinn)" {
		t.Fatalf("windows = %+v", windows)
	}
}

type fakeUsageRunner struct {
	stdout string
	err    error
	args   []string
}

func (f *fakeUsageRunner) Run(_ context.Context, _ string, args []string, _ []string) (string, string, error) {
	f.args = args
	return f.stdout, "", f.err
}

func TestFetchUsageRunsPrintModeUsageCommand(t *testing.T) {
	runner := &fakeUsageRunner{stdout: usageSample}
	windows, err := FetchUsage(context.Background(), Options{Executable: "/bin/sh", Environment: []string{"PATH=/bin"}}, runner)
	if err != nil {
		t.Fatalf("FetchUsage() error = %v", err)
	}
	if len(windows) != 2 {
		t.Fatalf("windows = %+v", windows)
	}
	if len(runner.args) != 2 || runner.args[0] != "-p" || runner.args[1] != "/usage" {
		t.Fatalf("args = %v, want [-p /usage]", runner.args)
	}
}

func TestFetchUsageReturnsErrorWhenNoRowsParsed(t *testing.T) {
	runner := &fakeUsageRunner{stdout: "nothing useful"}
	if _, err := FetchUsage(context.Background(), Options{Executable: "/bin/sh"}, runner); err == nil {
		t.Fatal("expected error when /usage output has no rows")
	}
}

func TestFetchUsageReturnsErrorWhenCommandFails(t *testing.T) {
	runner := &fakeUsageRunner{err: errors.New("exit status 1")}
	if _, err := FetchUsage(context.Background(), Options{Executable: "/bin/sh"}, runner); err == nil {
		t.Fatal("expected error when claude exits with failure")
	}
}
