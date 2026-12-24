package jobs

import (
	"testing"
	"time"
)

func TestNextRunPicksEarliestOfJoinedCrons(t *testing.T) {
	const schedule = "0 5 * * *; 30 11 * * *"
	at := func(day, hour, minute int) time.Time { return time.Date(2026, 3, day, hour, minute, 0, 0, time.UTC) }
	for _, tc := range []struct{ after, want time.Time }{
		{at(2, 4, 0), at(2, 5, 0)},
		{at(2, 5, 0), at(2, 11, 30)},
		{at(2, 11, 30), at(3, 5, 0)},
	} {
		got, err := NextRun(schedule, tc.after)
		if err != nil || !got.Equal(tc.want) {
			t.Errorf("NextRun after %v = %v, %v; want %v", tc.after, got, err, tc.want)
		}
	}
	for _, bad := range []string{"", "0 5 * * *;", "0 5 * * *;nope"} {
		if _, err := NextRun(bad, at(2, 4, 0)); err == nil {
			t.Errorf("NextRun(%q) must fail", bad)
		}
	}
}
