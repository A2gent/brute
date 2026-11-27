package gemini

import "testing"

func TestRequestReasoningEffort(t *testing.T) {
	cases := []struct {
		model  string
		effort string
		want   string
	}{
		{"gemini-3-pro-preview", " High ", "high"},
		{"models/gemini-2.5-flash", "low", "low"},
		{"gemini-2.0-flash", "low", ""},
		{"gemini-3-pro-preview", "", ""},
	}
	for _, tc := range cases {
		if got := requestReasoningEffort(tc.model, tc.effort); got != tc.want {
			t.Errorf("requestReasoningEffort(%q, %q) = %q, want %q", tc.model, tc.effort, got, tc.want)
		}
	}
}
