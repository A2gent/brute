package jobs

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultProjectLoopTickMinutes = 60
	MinProjectLoopTickMinutes     = 5
	MaxProjectLoopTickMinutes     = 1440
)

var cleanSubDayIntervals = []int{
	5, 6, 10, 12, 15, 20, 30, 40, 45, 60, 90, 120, 180, 240, 360, 480, 720, 1440,
}

var weekdayLabels = []string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}

type parsedSchedule struct {
	times   []int
	dom     string
	month   string
	dow     string
	dows    []int
	doms    []int
	dayStep int
}

func expandCronField(field string, minVal, maxVal int) ([]int, bool) {
	seen := make(map[int]struct{})
	for _, part := range strings.Split(field, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, false
		}
		rangePart := part
		step := 1
		hasStep := false
		if idx := strings.Index(part, "/"); idx >= 0 {
			rangePart = part[:idx]
			parsedStep, err := strconv.Atoi(part[idx+1:])
			if err != nil || parsedStep < 1 {
				return nil, false
			}
			step = parsedStep
			hasStep = true
		}
		lo := minVal
		hi := maxVal
		if rangePart != "*" {
			if idx := strings.Index(rangePart, "-"); idx >= 0 {
				a, errA := strconv.Atoi(rangePart[:idx])
				b, errB := strconv.Atoi(rangePart[idx+1:])
				if errA != nil || errB != nil || a > b {
					return nil, false
				}
				lo, hi = a, b
			} else {
				a, errA := strconv.Atoi(rangePart)
				if errA != nil {
					return nil, false
				}
				lo = a
				if hasStep {
					hi = maxVal
				} else {
					hi = a
				}
			}
		}
		if lo < minVal || hi > maxVal {
			return nil, false
		}
		for v := lo; v <= hi; v += step {
			seen[v] = struct{}{}
		}
	}
	if len(seen) == 0 {
		return nil, false
	}
	out := make([]int, 0, len(seen))
	for v := range seen {
		out = append(out, v)
	}
	sort.Ints(out)
	return out, true
}

func parseScalableSchedule(cronExpr string) (*parsedSchedule, bool) {
	parts := strings.Split(strings.TrimSpace(cronExpr), ";")
	if len(parts) == 0 {
		return nil, false
	}
	timesSet := make(map[int]struct{})
	var domField, monthField, dowField string
	for _, raw := range parts {
		fields := strings.Fields(strings.TrimSpace(raw))
		if len(fields) != 5 {
			return nil, false
		}
		minutes, okMin := expandCronField(fields[0], 0, 59)
		hours, okHour := expandCronField(fields[1], 0, 23)
		if !okMin || !okHour {
			return nil, false
		}
		if domField == "" {
			domField, monthField, dowField = fields[2], fields[3], fields[4]
		} else if fields[2] != domField || fields[3] != monthField || fields[4] != dowField {
			return nil, false
		}
		for _, h := range hours {
			for _, m := range minutes {
				timesSet[h*60+m] = struct{}{}
			}
		}
	}
	if monthField != "*" || len(timesSet) == 0 {
		return nil, false
	}
	if domField != "*" && dowField != "*" {
		return nil, false
	}

	times := make([]int, 0, len(timesSet))
	for t := range timesSet {
		times = append(times, t)
	}
	sort.Ints(times)

	parsed := &parsedSchedule{
		times: times,
		dom:   domField,
		month: monthField,
		dow:   dowField,
	}

	if dowField != "*" {
		rawDows, ok := expandCronField(dowField, 0, 7)
		if !ok {
			return nil, false
		}
		dowSet := make(map[int]struct{}, len(rawDows))
		for _, d := range rawDows {
			dowSet[d%7] = struct{}{}
		}
		dows := make([]int, 0, len(dowSet))
		for d := range dowSet {
			dows = append(dows, d)
		}
		sort.Ints(dows)
		parsed.dows = dows
	}

	if domField != "*" {
		if strings.HasPrefix(domField, "*/") {
			step, err := strconv.Atoi(strings.TrimPrefix(domField, "*/"))
			if err != nil || step < 1 {
				return nil, false
			}
			parsed.dayStep = step
		} else {
			doms, ok := expandCronField(domField, 1, 31)
			if !ok {
				return nil, false
			}
			parsed.doms = doms
		}
	}

	return parsed, true
}

func (p *parsedSchedule) basePeriodMinutes() float64 {
	runsPerDay := float64(len(p.times))
	if len(p.dows) > 0 && len(p.dows) < 7 {
		return (7.0 * 1440.0) / (float64(len(p.dows)) * runsPerDay)
	}
	if p.dayStep > 0 {
		return (float64(p.dayStep) * 1440.0) / runsPerDay
	}
	if len(p.doms) > 0 && len(p.doms) < 31 {
		return (30.0 * 1440.0) / (float64(len(p.doms)) * runsPerDay)
	}
	return 1440.0 / runsPerDay
}

func snapSubDayInterval(targetMinutes float64) int {
	if targetMinutes <= float64(cleanSubDayIntervals[0]) {
		return cleanSubDayIntervals[0]
	}
	best := cleanSubDayIntervals[0]
	bestDist := math.Abs(math.Log(targetMinutes / float64(best)))
	for _, candidate := range cleanSubDayIntervals[1:] {
		dist := math.Abs(math.Log(targetMinutes / float64(candidate)))
		if dist < bestDist {
			best = candidate
			bestDist = dist
		}
	}
	return best
}

func formatIntList(values []int) string {
	parts := make([]string, len(values))
	for i, v := range values {
		parts[i] = strconv.Itoa(v)
	}
	return strings.Join(parts, ",")
}

func formatStepField(values []int, minVal, maxVal int) string {
	if len(values) == 1 {
		return strconv.Itoa(values[0])
	}
	list := formatIntList(values)
	maxStep := (maxVal - minVal + 1) / 2
	for step := 1; step <= maxStep; step++ {
		field := "*"
		if step > 1 {
			field = fmt.Sprintf("*/%d", step)
		}
		expanded, ok := expandCronField(field, minVal, maxVal)
		if ok && formatIntList(expanded) == list {
			return field
		}
	}
	return list
}

func formatTimesCron(times []int, days string) string {
	hoursByMinute := make(map[int][]int)
	var minuteKeys []int
	for _, t := range times {
		m := t % 60
		h := t / 60
		if _, exists := hoursByMinute[m]; !exists {
			minuteKeys = append(minuteKeys, m)
		}
		hoursByMinute[m] = append(hoursByMinute[m], h)
	}
	sort.Ints(minuteKeys)

	minutesByHours := make(map[string][]int)
	var hourKeys []string
	for _, m := range minuteKeys {
		hours := hoursByMinute[m]
		sort.Ints(hours)
		hf := formatStepField(hours, 0, 23)
		if _, exists := minutesByHours[hf]; !exists {
			hourKeys = append(hourKeys, hf)
		}
		minutesByHours[hf] = append(minutesByHours[hf], m)
	}

	clauses := make([]string, 0, len(hourKeys))
	for _, hf := range hourKeys {
		mins := minutesByHours[hf]
		sort.Ints(mins)
		mf := formatStepField(mins, 0, 59)
		clauses = append(clauses, fmt.Sprintf("%s %s %s", mf, hf, days))
	}
	return strings.Join(clauses, ";")
}

func formatClock(minutes int) string {
	return fmt.Sprintf("%02d:%02d", minutes/60, minutes%60)
}

func describeScaledSchedule(intervalMinutes int, times []int, days string, dows []int, dayStep int) string {
	if days == "* * *" && intervalMinutes > 0 && intervalMinutes < 1440 {
		if intervalMinutes < 60 {
			return fmt.Sprintf("every %d minutes", intervalMinutes)
		}
		if intervalMinutes%60 == 0 {
			hours := intervalMinutes / 60
			if hours == 1 {
				return fmt.Sprintf("every hour at :%02d", times[0]%60)
			}
			return fmt.Sprintf("every %d hours", hours)
		}
		return fmt.Sprintf("every %d minutes", intervalMinutes)
	}
	if days == "* * *" && len(times) == 1 {
		return fmt.Sprintf("every day at %s", formatClock(times[0]))
	}
	if len(dows) > 0 && len(times) == 1 {
		names := make([]string, len(dows))
		for i, d := range dows {
			names[i] = weekdayLabels[d%7]
		}
		return fmt.Sprintf("every %s at %s", strings.Join(names, ", "), formatClock(times[0]))
	}
	if dayStep > 0 && len(times) == 1 {
		return fmt.Sprintf("every %d days at %s", dayStep, formatClock(times[0]))
	}
	if days == "1 * *" && len(times) == 1 {
		return fmt.Sprintf("on day 1 of every month at %s", formatClock(times[0]))
	}
	return formatTimesCron(times, days)
}

func spreadWeekdays(startDow, count int) []int {
	if count <= 1 {
		return []int{startDow % 7}
	}
	if count >= 7 {
		return []int{0, 1, 2, 3, 4, 5, 6}
	}
	seen := make(map[int]struct{}, count)
	for i := 0; i < count; i++ {
		day := (startDow + int(math.Round(float64(i)*7.0/float64(count)))) % 7
		seen[day] = struct{}{}
	}
	for d := 0; len(seen) < count && d < 7; d++ {
		seen[(startDow+d)%7] = struct{}{}
	}
	out := make([]int, 0, len(seen))
	for d := range seen {
		out = append(out, d)
	}
	sort.Ints(out)
	return out
}

func ScaleSchedule(baseCron, baseHuman string, baseTickMinutes, targetTickMinutes int) (string, string, bool) {
	baseCron = strings.TrimSpace(baseCron)
	if baseCron == "" || targetTickMinutes < MinProjectLoopTickMinutes || targetTickMinutes > MaxProjectLoopTickMinutes {
		return "", "", false
	}
	if baseTickMinutes <= 0 {
		baseTickMinutes = DefaultProjectLoopTickMinutes
	}
	if targetTickMinutes == baseTickMinutes {
		human := strings.TrimSpace(baseHuman)
		if human == "" {
			human = baseCron
		}
		return baseCron, human, true
	}

	parsed, ok := parseScalableSchedule(baseCron)
	if !ok {
		return "", "", false
	}

	scale := float64(baseTickMinutes) / float64(targetTickMinutes)
	targetPeriod := parsed.basePeriodMinutes() / scale
	if targetPeriod < float64(MinProjectLoopTickMinutes) {
		targetPeriod = float64(MinProjectLoopTickMinutes)
	}

	anchor := parsed.times[0]

	var cronOut string
	var humanOut string

	switch {
	case targetPeriod <= 1440.0:
		interval := snapSubDayInterval(targetPeriod)
		phase := anchor % interval
		times := make([]int, 0, 1440/interval)
		for t := phase; t < 1440; t += interval {
			times = append(times, t)
		}
		cronOut = formatTimesCron(times, "* * *")
		humanOut = describeScaledSchedule(interval, times, "* * *", nil, 0)

	case targetPeriod <= 7.0*1440.0:
		runsPerWeek := int(math.Round((7.0 * 1440.0) / targetPeriod))
		if runsPerWeek < 1 {
			runsPerWeek = 1
		}
		if runsPerWeek >= 7 {
			times := []int{anchor}
			cronOut = formatTimesCron(times, "* * *")
			humanOut = describeScaledSchedule(1440, times, "* * *", nil, 0)
		} else {
			startDow := 0
			if len(parsed.dows) > 0 {
				startDow = parsed.dows[0]
			}
			dows := spreadWeekdays(startDow, runsPerWeek)
			days := fmt.Sprintf("* * %s", formatIntList(dows))
			times := []int{anchor}
			cronOut = formatTimesCron(times, days)
			humanOut = describeScaledSchedule(0, times, days, dows, 0)
		}

	default:
		dayStep := int(math.Round(targetPeriod / 1440.0))
		times := []int{anchor}
		if dayStep >= 28 {
			cronOut = formatTimesCron(times, "1 * *")
			humanOut = describeScaledSchedule(0, times, "1 * *", nil, 0)
		} else {
			if dayStep < 8 {
				dayStep = 8
			}
			days := fmt.Sprintf("*/%d * *", dayStep)
			cronOut = formatTimesCron(times, days)
			humanOut = describeScaledSchedule(0, times, days, nil, dayStep)
		}
	}

	if _, err := NextRun(cronOut, time.Now()); err != nil {
		return "", "", false
	}
	return cronOut, humanOut, true
}
