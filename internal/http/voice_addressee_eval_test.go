package http

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/A2gent/brute/internal/llm/jev"
)

const (
	voiceAddresseeEvalDefaultSet    = "testdata/voice_addressee/tuning.json"
	voiceAddresseeEvalDefaultModels = "jev-1.14.0,jev-1.16.0"
	voiceAddresseeEvalDefaultReps   = 3
	voiceAddresseeEvalMaxCalls      = 3000
	voiceAddresseeEvalMaxAttempts   = 5
	voiceAddresseeEvalCallTimeout   = 60 * time.Second
)

var voiceAddresseeCommandKinds = map[string]bool{"refine": true, "fragment": true, "correct": true, "answer": true, "question": true, "new": true}

var voiceAddresseeSideKinds = map[string]bool{"order": true, "talk": true, "call": true, "self": true, "media": true}

type voiceAddresseeCase struct {
	ID        string `json:"id"`
	Lang      string `json:"lang"`
	Kind      string `json:"kind"`
	Addressed bool   `json:"addressed"`
	voiceAddresseeRequest
}

type voiceAddresseeAnswer struct {
	ID          string  `json:"id"`
	Lang        string  `json:"lang"`
	Kind        string  `json:"kind"`
	Model       string  `json:"model"`
	Rep         int     `json:"rep"`
	Addressed   bool    `json:"addressed"`
	Probability float64 `json:"probability"`
	LatencyMs   int64   `json:"latency_ms"`
}

func TestVoiceAddresseeEval(t *testing.T) {
	setPath := strings.TrimSpace(os.Getenv("VOICE_ADDRESSEE_EVAL_SET"))
	if setPath == "" {
		setPath = voiceAddresseeEvalDefaultSet
	}
	cases := loadVoiceAddresseeCases(t, setPath)
	validateVoiceAddresseeCases(t, cases)

	outDir := strings.TrimSpace(os.Getenv("VOICE_ADDRESSEE_EVAL_OUT"))
	if outDir == "" {
		t.Logf("validated %d cases; set VOICE_ADDRESSEE_EVAL_OUT and TYPESAFE_API_KEY to run the live evaluation", len(cases))
		return
	}
	key := strings.TrimSpace(os.Getenv("TYPESAFE_API_KEY"))
	if key == "" {
		t.Skip("TYPESAFE_API_KEY is not set")
	}
	models := splitVoiceAddresseeModels(os.Getenv("VOICE_ADDRESSEE_EVAL_MODELS"))
	reps := voiceAddresseeEvalReps(t)
	if planned := len(cases) * len(models) * reps; planned > voiceAddresseeEvalMaxCalls {
		t.Fatalf("plan has %d Jev calls, limit is %d", planned, voiceAddresseeEvalMaxCalls)
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	jsonlPath := filepath.Join(outDir, "voice-addressee-"+time.Now().Format("20060102-150405")+".jsonl")
	file, err := os.Create(jsonlPath)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	encoder := json.NewEncoder(file)

	clients := make(map[string]*jev.Client, len(models))
	for _, model := range models {
		clients[model] = jev.NewClient(key, model, "")
	}
	var answers []voiceAddresseeAnswer
	var failures []string
	for rep := 1; rep <= reps; rep++ {
		for _, c := range cases {
			payload, ok := voiceAddresseePayload(c.voiceAddresseeRequest, key)
			if !ok {
				t.Fatalf("case %s is not sendable", c.ID)
			}
			for _, model := range models {
				probability, latency, err := askVoiceAddresseeEval(clients[model], payload)
				if err != nil {
					failures = append(failures, fmt.Sprintf("%s %s rep %d: %v", c.ID, model, rep, err))
					continue
				}
				row := voiceAddresseeAnswer{ID: c.ID, Lang: c.Lang, Kind: c.Kind, Model: model, Rep: rep, Addressed: c.Addressed, Probability: probability, LatencyMs: latency.Milliseconds()}
				if err := encoder.Encode(row); err != nil {
					t.Fatal(err)
				}
				answers = append(answers, row)
			}
		}
	}

	report := voiceAddresseeReport(answers, models, voiceAddresseeThreshold)
	if err := os.WriteFile(filepath.Join(outDir, "report.txt"), []byte(report), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("answers: %s\n%s", jsonlPath, report)
	if len(failures) > 0 {
		t.Errorf("%d calls failed:\n%s", len(failures), strings.Join(failures, "\n"))
	}
}

func loadVoiceAddresseeCases(t *testing.T, path string) []voiceAddresseeCase {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cases []voiceAddresseeCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return cases
}

func validateVoiceAddresseeCases(t *testing.T, cases []voiceAddresseeCase) {
	t.Helper()
	seen := make(map[string]bool, len(cases))
	present := map[string]bool{}
	for _, c := range cases {
		if c.ID == "" || c.Lang == "" || c.Kind == "" || c.Utterance == "" {
			t.Errorf("case %q has an empty required field", c.ID)
			continue
		}
		if seen[c.ID] {
			t.Errorf("duplicate case id %q", c.ID)
		}
		seen[c.ID] = true
		if !voiceAddresseeCommandKinds[c.Kind] && !voiceAddresseeSideKinds[c.Kind] {
			t.Errorf("case %q: unknown kind %q", c.ID, c.Kind)
		} else if c.Addressed != voiceAddresseeCommandKinds[c.Kind] {
			t.Errorf("case %q: kind %q does not match addressed=%v", c.ID, c.Kind, c.Addressed)
		}
		if utf8.RuneCountInString(c.Utterance) > voiceAddresseeMaxUtteranceRunes {
			t.Errorf("case %q: utterance is longer than %d runes", c.ID, voiceAddresseeMaxUtteranceRunes)
		}
		if c.SecondsSinceLastCommand != nil && *c.SecondsSinceLastCommand < 0 {
			t.Errorf("case %q: negative seconds_since_last_command", c.ID)
		}
		if !jev.SafeEgressText(c.Utterance, nil) || !jev.SafeEgressText(c.LastRequest, nil) {
			t.Errorf("case %q fails SafeEgressText", c.ID)
		}
		hasCyrillic := strings.ContainsFunc(c.Utterance, func(r rune) bool { return unicode.Is(unicode.Cyrillic, r) })
		switch c.Lang {
		case "ru":
			if !hasCyrillic {
				t.Errorf("case %q is marked ru but has no Cyrillic text", c.ID)
			}
		case "en":
			if hasCyrillic {
				t.Errorf("case %q is marked en but has Cyrillic text", c.ID)
			}
		default:
			t.Errorf("case %q: unknown lang %q", c.ID, c.Lang)
		}
		present[c.Lang+" "+strconv.FormatBool(c.Addressed)] = true
	}
	for _, want := range []string{"ru true", "ru false", "en true", "en false"} {
		if !present[want] {
			t.Errorf("dataset has no case for %q", want)
		}
	}
}

func askVoiceAddresseeEval(client *jev.Client, payload jev.SystemOneRequest) (float64, time.Duration, error) {
	for attempt := 1; ; attempt++ {
		started := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), voiceAddresseeEvalCallTimeout)
		response, err := client.SystemOne(ctx, payload)
		cancel()
		latency := time.Since(started)
		var statusErr *jev.StatusError
		if errors.As(err, &statusErr) {
			if statusErr.StatusCode == http.StatusTooManyRequests && attempt < voiceAddresseeEvalMaxAttempts {
				time.Sleep(time.Duration(attempt) * 2 * time.Second)
				continue
			}
			return 0, latency, fmt.Errorf("HTTP %d", statusErr.StatusCode)
		}
		if err != nil {
			return 0, latency, err
		}
		answer, ok := response.Answers[voiceAddresseeQuestionKey]
		if !ok || answer.Noul == nil {
			return 0, latency, errors.New("no addressee answer")
		}
		return *answer.Noul, latency, nil
	}
}

func splitVoiceAddresseeModels(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		raw = voiceAddresseeEvalDefaultModels
	}
	var models []string
	for _, model := range strings.Split(raw, ",") {
		if model = strings.TrimSpace(model); model != "" {
			models = append(models, model)
		}
	}
	return models
}

func voiceAddresseeEvalReps(t *testing.T) int {
	t.Helper()
	raw := strings.TrimSpace(os.Getenv("VOICE_ADDRESSEE_EVAL_REPS"))
	if raw == "" {
		return voiceAddresseeEvalDefaultReps
	}
	reps, err := strconv.Atoi(raw)
	if err != nil || reps < 1 {
		t.Fatalf("VOICE_ADDRESSEE_EVAL_REPS must be a positive integer, got %q", raw)
	}
	return reps
}

func voiceAddresseeReport(answers []voiceAddresseeAnswer, models []string, threshold float64) string {
	var out strings.Builder
	for _, model := range models {
		var rows []voiceAddresseeAnswer
		for _, row := range answers {
			if row.Model == model {
				rows = append(rows, row)
			}
		}
		fmt.Fprintf(&out, "model %s, threshold %.2f\n", model, threshold)
		for _, lang := range []string{"ru", "en"} {
			langRows := voiceAddresseeFilter(rows, lang)
			missed, missedCases, missedByKind := voiceAddresseeErrors(langRows, threshold, true)
			accepted, acceptedCases, acceptedByKind := voiceAddresseeErrors(langRows, threshold, false)
			fmt.Fprintf(&out, "  %s missed commands %d/%d (cases %d/%d), false accepts %d/%d (cases %d/%d)\n",
				lang, missed, voiceAddresseeCount(langRows, true), missedCases, voiceAddresseeDistinct(langRows, true),
				accepted, voiceAddresseeCount(langRows, false), acceptedCases, voiceAddresseeDistinct(langRows, false))
			fmt.Fprintf(&out, "     missed by kind: %s\n", voiceAddresseeKindLine(missedByKind, voiceAddresseeKinds(true)))
			fmt.Fprintf(&out, "     false accepts by kind: %s\n", voiceAddresseeKindLine(acceptedByKind, voiceAddresseeKinds(false)))
		}
		latencies := make([]int64, 0, len(rows))
		for _, row := range rows {
			latencies = append(latencies, row.LatencyMs)
		}
		sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
		if len(latencies) > 0 {
			fmt.Fprintf(&out, "  latency ms p50 %d, p95 %d, max %d\n", voiceAddresseePercentile(latencies, 0.50), voiceAddresseePercentile(latencies, 0.95), latencies[len(latencies)-1])
		}
		out.WriteString("  threshold sweep (missed commands / false accepts)\n")
		for pct := 50; pct <= 95; pct += 5 {
			sweep := float64(pct) / 100
			fmt.Fprintf(&out, "    %.2f", sweep)
			for _, lang := range []string{"ru", "en"} {
				langRows := voiceAddresseeFilter(rows, lang)
				missed, _, _ := voiceAddresseeErrors(langRows, sweep, true)
				accepted, _, _ := voiceAddresseeErrors(langRows, sweep, false)
				fmt.Fprintf(&out, "  %s %d/%d / %d/%d", lang, missed, voiceAddresseeCount(langRows, true), accepted, voiceAddresseeCount(langRows, false))
			}
			out.WriteString("\n")
		}
	}
	return out.String()
}

func voiceAddresseeFilter(rows []voiceAddresseeAnswer, lang string) []voiceAddresseeAnswer {
	var out []voiceAddresseeAnswer
	for _, row := range rows {
		if row.Lang == lang {
			out = append(out, row)
		}
	}
	return out
}

func voiceAddresseeErrors(rows []voiceAddresseeAnswer, threshold float64, command bool) (int, int, map[string][2]int) {
	wrong := 0
	wrongCases := map[string]bool{}
	byKind := map[string][2]int{}
	for _, row := range rows {
		if row.Addressed != command {
			continue
		}
		counts := byKind[row.Kind]
		counts[1]++
		if (command && row.Probability < threshold) || (!command && row.Probability >= threshold) {
			wrong++
			counts[0]++
			wrongCases[row.ID] = true
		}
		byKind[row.Kind] = counts
	}
	return wrong, len(wrongCases), byKind
}

func voiceAddresseeCount(rows []voiceAddresseeAnswer, command bool) int {
	n := 0
	for _, row := range rows {
		if row.Addressed == command {
			n++
		}
	}
	return n
}

func voiceAddresseeDistinct(rows []voiceAddresseeAnswer, command bool) int {
	ids := map[string]bool{}
	for _, row := range rows {
		if row.Addressed == command {
			ids[row.ID] = true
		}
	}
	return len(ids)
}

func voiceAddresseeKinds(command bool) []string {
	if command {
		return []string{"new", "question", "refine", "fragment", "correct", "answer"}
	}
	return []string{"order", "talk", "call", "self", "media"}
}

func voiceAddresseeKindLine(byKind map[string][2]int, kinds []string) string {
	parts := make([]string, 0, len(kinds))
	for _, kind := range kinds {
		counts := byKind[kind]
		parts = append(parts, fmt.Sprintf("%s %d/%d", kind, counts[0], counts[1]))
	}
	return strings.Join(parts, ", ")
}

func voiceAddresseePercentile(sorted []int64, p float64) int64 {
	rank := int(math.Ceil(p * float64(len(sorted))))
	return sorted[max(rank-1, 0)]
}
