package antigravitycli

import "testing"

func TestParseUsageOutputGroupsRows(t *testing.T) {
	out := []byte("Gemini Models\tWeekly Limit Remaining\t31%\t2026-12-08T10:49:57Z\n" +
		"Gemini Models\tFive Hour Limit Remaining\t93%\t2026-12-04T17:51:46Z\n" +
		"Claude and GPT models\tWeekly Limit Remaining\t100%\t1970-01-01T00:00:00Z\n" +
		"not a usage row\n")

	summary, err := ParseUsageOutput(out)
	if err != nil {
		t.Fatalf("ParseUsageOutput: %v", err)
	}
	if len(summary.Groups) != 2 {
		t.Fatalf("groups = %+v, want 2", summary.Groups)
	}
	gemini := summary.Groups[0]
	if gemini.DisplayName != "Gemini Models" || len(gemini.Buckets) != 2 {
		t.Fatalf("gemini group = %+v", gemini)
	}
	weekly := gemini.Buckets[0]
	if weekly.Window != "weekly" || weekly.RemainingFraction != 0.31 || weekly.ResetTime != "2026-12-08T10:49:57Z" {
		t.Fatalf("weekly bucket = %+v", weekly)
	}
	if fiveHour := gemini.Buckets[1]; fiveHour.Window != "5h" || fiveHour.RemainingFraction != 0.93 {
		t.Fatalf("5h bucket = %+v", fiveHour)
	}
}

func TestParseUsageOutputRejectsEmptyOutput(t *testing.T) {
	if _, err := ParseUsageOutput([]byte("Usage unavailable\n")); err == nil {
		t.Fatal("expected error for output without quota rows")
	}
}

func TestParseUsageOutputParsesJSONAndSkipsDisabledBuckets(t *testing.T) {
	out := []byte(`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[` +
		`{"name":"Gemini Models","buckets":[` +
		`{"window":"weekly","remaining_fraction":0.86,"reset_time":"2026-12-24T11:22:46Z"},` +
		`{"window":"5h","remaining_fraction":0.76,"reset_time":"2026-12-18T02:22:46Z"}]},` +
		`{"name":"Claude and GPT models","buckets":[` +
		`{"window":"weekly","remaining_fraction":0,"reset_time":"2026-12-19T22:52:52Z"},` +
		`{"window":"5h","disabled":true,"remaining_fraction":1}]}]}}}`)

	summary, err := ParseUsageOutput(out)
	if err != nil {
		t.Fatalf("ParseUsageOutput: %v", err)
	}
	if len(summary.Groups) != 2 {
		t.Fatalf("groups = %+v, want 2", summary.Groups)
	}
	if got := summary.Groups[0]; got.DisplayName != "Gemini Models" || len(got.Buckets) != 2 || got.Buckets[0].RemainingFraction != 0.86 || got.Buckets[1].Window != "5h" {
		t.Fatalf("gemini group = %+v", got)
	}
	if got := summary.Groups[1]; got.DisplayName != "Claude and GPT models" || len(got.Buckets) != 1 || got.Buckets[0].Window != "weekly" {
		t.Fatalf("3p group = %+v", got)
	}
}
