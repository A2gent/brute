package jobs

import (
	"testing"
	"time"
)

func TestScaleScheduleRoundTrip(t *testing.T) {
	cron, human, ok := ScaleSchedule("30 1 * * 1,3,5", "every Mon, Wed, Fri at 01:30", 60, 60)
	if !ok {
		t.Fatal("expected round-trip scale to succeed")
	}
	if cron != "30 1 * * 1,3,5" || human != "every Mon, Wed, Fri at 01:30" {
		t.Fatalf("got (%q, %q), want exact baseline", cron, human)
	}
}

func TestScaleScheduleProportionalCases(t *testing.T) {
	cases := []struct {
		name       string
		baseCron   string
		baseTick   int
		targetTick int
		wantCron   string
	}{
		{
			name:       "3h loop doubled to 90m",
			baseCron:   "45 */3 * * *",
			baseTick:   60,
			targetTick: 30,
			wantCron:   "15 2,5,8,11,14,17,20,23 * * *;45 */3 * * *",
		},
		{
			name:       "3h loop 12x to 15m",
			baseCron:   "45 */3 * * *",
			baseTick:   60,
			targetTick: 5,
			wantCron:   "*/15 * * * *",
		},
		{
			name:       "6h loop 4x to 90m",
			baseCron:   "15 2,8,14,20 * * *",
			baseTick:   60,
			targetTick: 15,
			wantCron:   "15 2,5,8,11,14,17,20,23 * * *;45 */3 * * *",
		},
		{
			name:       "6h loop 6x to 1h preserving phase",
			baseCron:   "15 2,8,14,20 * * *",
			baseTick:   60,
			targetTick: 10,
			wantCron:   "15 * * * *",
		},
		{
			name:       "12h loop 2x to 6h preserving phase",
			baseCron:   "30 7,19 * * *",
			baseTick:   60,
			targetTick: 30,
			wantCron:   "30 1,7,13,19 * * *",
		},
		{
			name:       "12h loop 12x to 1h",
			baseCron:   "30 7,19 * * *",
			baseTick:   60,
			targetTick: 5,
			wantCron:   "30 * * * *",
		},
		{
			name:       "daily loop 4x to 6h preserving phase",
			baseCron:   "30 11 * * *",
			baseTick:   60,
			targetTick: 15,
			wantCron:   "30 5,11,17,23 * * *",
		},
		{
			name:       "daily loop 12x to 2h",
			baseCron:   "30 11 * * *",
			baseTick:   60,
			targetTick: 5,
			wantCron:   "30 1,3,5,7,9,11,13,15,17,19,21,23 * * *",
		},
		{
			name:       "weekly loop 2x to twice a week",
			baseCron:   "30 1 * * 0",
			baseTick:   60,
			targetTick: 30,
			wantCron:   "30 1 * * 0,4",
		},
		{
			name:       "3x/week loop 2x to 6x/week",
			baseCron:   "30 1 * * 1,3,5",
			baseTick:   60,
			targetTick: 30,
			wantCron:   "30 1 * * 0,1,2,3,5,6",
		},
		{
			name:       "15m loop scaled 12x clamped to 5m floor",
			baseCron:   "*/15 * * * *",
			baseTick:   60,
			targetTick: 5,
			wantCron:   "*/5 * * * *",
		},
		{
			name:       "daily loop slowed 2x to 4x/week",
			baseCron:   "30 11 * * *",
			baseTick:   60,
			targetTick: 120,
			wantCron:   "30 11 * * 0,2,4,5",
		},
		{
			name:       "weekly loop slowed 2x to every 14 days",
			baseCron:   "30 1 * * 0",
			baseTick:   60,
			targetTick: 120,
			wantCron:   "30 1 */14 * *",
		},
		{
			name:       "3h loop slowed 2x to 6h",
			baseCron:   "45 */3 * * *",
			baseTick:   60,
			targetTick: 120,
			wantCron:   "45 */6 * * *",
		},
	}

	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotCron, gotHuman, ok := ScaleSchedule(tc.baseCron, "", tc.baseTick, tc.targetTick)
			if !ok {
				t.Fatalf("ScaleSchedule(%q) failed", tc.baseCron)
			}
			if gotCron != tc.wantCron {
				t.Fatalf("cron = %q, want %q (human=%q)", gotCron, tc.wantCron, gotHuman)
			}
			if gotHuman == "" {
				t.Fatal("expected non-empty human description")
			}
			if _, err := NextRun(gotCron, now); err != nil {
				t.Fatalf("NextRun(%q) error: %v", gotCron, err)
			}
		})
	}
}

func TestScaleScheduleEnforcesFiveMinuteMinimumGap(t *testing.T) {
	gotCron, _, ok := ScaleSchedule("*/5 * * * *", "every 5 minutes", 60, 5)
	if !ok {
		t.Fatal("expected scale to succeed")
	}
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	first, err := NextRun(gotCron, now)
	if err != nil {
		t.Fatal(err)
	}
	second, err := NextRun(gotCron, first)
	if err != nil {
		t.Fatal(err)
	}
	if gap := second.Sub(first); gap < 5*time.Minute {
		t.Fatalf("gap = %v, want >= 5m (cron=%q)", gap, gotCron)
	}
}

func TestScaleScheduleRejectsInvalidAndSkipsUnsupported(t *testing.T) {
	if _, _, ok := ScaleSchedule("0 5 * * *", "", 60, 4); ok {
		t.Fatal("expected tick < 5 to be rejected")
	}
	if _, _, ok := ScaleSchedule("0 5 * * *", "", 60, 1441); ok {
		t.Fatal("expected tick > 1440 to be rejected")
	}
	if _, _, ok := ScaleSchedule("0 9 1 1 *", "", 60, 30); ok {
		t.Fatal("expected month-pinned cron to be skipped")
	}
	if _, _, ok := ScaleSchedule("", "", 60, 30); ok {
		t.Fatal("expected empty cron to be skipped")
	}
}
