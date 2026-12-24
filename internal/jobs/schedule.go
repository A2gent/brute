package jobs

import (
	"fmt"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
)

var cronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

// NextRun returns the earliest run after the given time. One cron expression cannot hold
// arbitrary time slots such as 05:00 and 11:30, so a schedule may join several with ";".
func NextRun(schedule string, after time.Time) (time.Time, error) {
	var earliest time.Time
	for _, expr := range strings.Split(schedule, ";") {
		parsed, err := cronParser.Parse(strings.TrimSpace(expr))
		if err != nil {
			return time.Time{}, fmt.Errorf("invalid cron expression: %w", err)
		}
		next := parsed.Next(after)
		if earliest.IsZero() || (!next.IsZero() && next.Before(earliest)) {
			earliest = next
		}
	}
	return earliest, nil
}
