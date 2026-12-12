package config

import "testing"

func TestNormalizeRuleTaskEffort(t *testing.T) {
	cases := map[string]string{"": "", "any": "", " ANY ": "", "low": "low", " Medium ": "medium", "high": "high"}
	for raw, want := range cases {
		got, err := NormalizeRuleTaskEffort(raw)
		if err != nil || got != want {
			t.Fatalf("NormalizeRuleTaskEffort(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	if _, err := NormalizeRuleTaskEffort("extreme"); err == nil {
		t.Fatal("expected error for invalid rule effort")
	}
	if _, err := NormalizeSessionTaskEffort("any"); err == nil {
		t.Fatal("session effort must not accept any")
	}
}

func TestFilterRouterRulesByTaskEffort(t *testing.T) {
	rules := []RouterRule{
		{Match: "quick", TaskEffort: "low"},
		{Match: "hard", TaskEffort: "high"},
		{Match: "general"},
		{Match: "explicit any", TaskEffort: "any"},
	}
	matches := func(effort string) []string {
		var out []string
		for _, rule := range FilterRouterRulesByTaskEffort(rules, effort) {
			out = append(out, rule.Match)
		}
		return out
	}

	if got := matches("high"); len(got) != 3 || got[0] != "hard" || got[1] != "general" || got[2] != "explicit any" {
		t.Fatalf("high effort rules = %v", got)
	}
	if got := matches(""); len(got) != 2 || got[0] != "general" || got[1] != "explicit any" {
		t.Fatalf("no-effort rules = %v", got)
	}
	if got := matches("medium"); len(got) != 2 {
		t.Fatalf("medium effort rules = %v", got)
	}
}
