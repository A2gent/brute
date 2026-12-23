// Package jeveval compares Jev models on labelled decisions. Requests are captured from the
// production callers, so the evaluation always uses the prompts that production sends.
package jeveval

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/llm/jev"
)

const (
	forward  = "forward"
	reversed = "reversed"
)

var (
	models         = []string{"jev-1.14.0", "jev-1.16.0"}
	privatePattern = regexp.MustCompile(`(?i)/Users/|/home/|a2gent|[a-z0-9._%+-]+@(?:[a-z0-9-]+\.)*(?:com|net|org|io|ai|ee)\b`)
)

// Case is one captured request plus the accepted answers per question.
type Case struct {
	ID     string
	Body   []byte
	Expect map[string][]string
}

type question struct {
	Type         string          `json:"type"`
	Instructions json.RawMessage `json:"instructions"`
	Criteria     json.RawMessage `json:"criteria"`
}

type request struct {
	State     json.RawMessage     `json:"state"`
	Questions map[string]question `json:"questions"`
}

type record struct {
	Op            string             `json:"op"`
	Case          string             `json:"case"`
	Question      string             `json:"question"`
	Type          string             `json:"type"`
	Model         string             `json:"model"`
	Order         string             `json:"order"`
	Rep           int                `json:"rep"`
	Expect        []string           `json:"expect"`
	Answer        string             `json:"answer"`
	Value         float64            `json:"value"`
	Confidence    float64            `json:"confidence"`
	Probabilities map[string]float64 `json:"probabilities,omitempty"`
	FirstOption   string             `json:"first_option,omitempty"`
	LatencyMs     float64            `json:"latency_ms"`
	InputTokens   int                `json:"input_tokens"`
}

func Load(t *testing.T, name string, target any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "jev_eval", name))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, target); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

// Capture returns the single System One body sent by a production caller.
func Capture(t *testing.T, call func(client *jev.Client, baseURL string)) []byte {
	t.Helper()
	bodies := make(chan []byte, 10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies <- body
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	call(jev.NewClient("capture-only", "", server.URL), server.URL)
	if len(bodies) != 1 {
		t.Fatalf("captured %d requests, want 1", len(bodies))
	}
	return <-bodies
}

// Run always validates the dataset. It calls Jev only when JEV_EVAL_OUT and JEV_API_KEY are set.
// JEV_EVAL_PREFIX limits the live part to case ids with that prefix.
func Run(t *testing.T, op string, cases []Case) {
	t.Helper()
	key := os.Getenv("JEV_API_KEY")
	parsed := make([]request, len(cases))
	seen := map[string]bool{}
	for i, c := range cases {
		if seen[c.ID] {
			t.Errorf("%s: duplicate case id", c.ID)
		}
		seen[c.ID] = true
		parsed[i] = check(t, c, key)
	}
	out := os.Getenv("JEV_EVAL_OUT")
	if t.Failed() || out == "" {
		return
	}
	if key == "" {
		t.Fatal("JEV_API_KEY is required with JEV_EVAL_OUT")
	}
	file, err := os.Create(filepath.Join(out, op+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	reps := 3
	if raw := os.Getenv("JEV_EVAL_REPS"); raw != "" {
		if reps, err = strconv.Atoi(raw); err != nil {
			t.Fatal(err)
		}
	}
	client := jev.NewClient(key, "", os.Getenv("JEV_BASE_URL"))
	warmup := jev.SystemOneRequest{State: "hello", Questions: map[string]jev.Question{"ok": {Type: "noul", Instructions: "Is this a greeting?"}}}
	for _, model := range models {
		warmup.Model = model
		if _, _, err := ask(client, warmup); err != nil {
			t.Fatalf("%s: %v", model, err)
		}
	}
	encoder := json.NewEncoder(file)
	turn := 0
	for rep := range reps {
		for i, c := range cases {
			if !strings.HasPrefix(c.ID, os.Getenv("JEV_EVAL_PREFIX")) {
				continue
			}
			for _, order := range []string{forward, reversed} {
				payload, first, reordered := build(t, parsed[i], order)
				if order == reversed && !reordered {
					continue
				}
				turn++
				for offset := range models {
					payload.Model = models[(turn+offset)%len(models)]
					response, latency, err := ask(client, payload)
					if err != nil {
						t.Fatalf("%s/%s %s %s: %v", op, c.ID, payload.Model, order, err)
					}
					if response.Model != payload.Model {
						t.Fatalf("asked %s, answered by %s", payload.Model, response.Model)
					}
					for name, expect := range c.Expect {
						r := grade(t, response.Answers[name], parsed[i].Questions[name].Type)
						r.Op, r.Case, r.Question, r.Model, r.Order, r.Rep = op, c.ID, name, payload.Model, order, rep
						r.Expect, r.FirstOption = expect, first[name]
						r.LatencyMs = float64(latency.Microseconds()) / 1000
						r.InputTokens = response.Usage.InputTokens
						if err := encoder.Encode(r); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
		}
	}
}

func check(t *testing.T, c Case, key string) request {
	t.Helper()
	if !jev.SafeEgressText(string(c.Body), []string{key}) {
		t.Errorf("%s: blocked by the egress guard", c.ID)
	}
	if match := privatePattern.Find(c.Body); match != nil {
		t.Errorf("%s: private marker %q", c.ID, match)
	}
	var parsed request
	if err := json.Unmarshal(c.Body, &parsed); err != nil {
		t.Fatalf("%s: %v", c.ID, err)
	}
	if len(c.Expect) == 0 {
		t.Errorf("%s: no labels", c.ID)
	}
	for name, expect := range c.Expect {
		q, ok := parsed.Questions[name]
		if !ok || len(expect) == 0 {
			t.Errorf("%s: question %q missing or unlabelled", c.ID, name)
			continue
		}
		offered := []string{"yes", "no"}
		switch q.Type {
		case "choice":
			offered = optionKeys(t, q.Criteria)
		case "score":
			var levels []string
			if err := json.Unmarshal(q.Criteria, &levels); err != nil {
				t.Fatal(err)
			}
			offered = nil
			for level := range levels {
				offered = append(offered, strconv.Itoa(level))
			}
		}
		for _, label := range expect {
			if !slices.Contains(offered, label) {
				t.Errorf("%s/%s: label %q not in %v", c.ID, name, label, offered)
			}
		}
	}
	return parsed
}

// optionKeys returns choice options in the order production sends them: encoding/json sorts map keys.
func optionKeys(t *testing.T, criteria json.RawMessage) []string {
	t.Helper()
	var options map[string]json.RawMessage
	if err := json.Unmarshal(criteria, &options); err != nil {
		t.Fatal(err)
	}
	keys := make([]string, 0, len(options))
	for key := range options {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func build(t *testing.T, parsed request, order string) (jev.SystemOneRequest, map[string]string, bool) {
	t.Helper()
	payload := jev.SystemOneRequest{State: parsed.State, Questions: map[string]jev.Question{}}
	first := map[string]string{}
	reordered := false
	for name, q := range parsed.Questions {
		criteria := q.Criteria
		if q.Type == "choice" {
			keys := optionKeys(t, q.Criteria)
			if order == reversed {
				slices.Reverse(keys)
				reordered = true
			}
			first[name] = keys[0]
			criteria = orderedObject(t, q.Criteria, keys)
		}
		question := jev.Question{Type: q.Type, Instructions: q.Instructions}
		if len(criteria) > 0 {
			question.Criteria = criteria
		}
		payload.Questions[name] = question
	}
	return payload, first, reordered
}

func orderedObject(t *testing.T, raw json.RawMessage, keys []string) json.RawMessage {
	t.Helper()
	var values map[string]json.RawMessage
	if err := json.Unmarshal(raw, &values); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	out.WriteByte('{')
	for i, key := range keys {
		if i > 0 {
			out.WriteByte(',')
		}
		name, _ := json.Marshal(key)
		out.Write(name)
		out.WriteByte(':')
		out.Write(values[key])
	}
	out.WriteByte('}')
	return out.Bytes()
}

// ask retries rate limits only; the reported latency covers the successful attempt.
func ask(client *jev.Client, payload jev.SystemOneRequest) (*jev.SystemOneResponse, time.Duration, error) {
	var err error
	for attempt := range 5 {
		started := time.Now()
		var response *jev.SystemOneResponse
		response, err = client.SystemOne(context.Background(), payload)
		if err == nil {
			return response, time.Since(started), nil
		}
		if !strings.Contains(err.Error(), fmt.Sprintf("HTTP %d", http.StatusTooManyRequests)) {
			return nil, 0, err
		}
		time.Sleep(time.Second << attempt)
	}
	return nil, 0, err
}

func grade(t *testing.T, answer jev.Answer, kind string) record {
	t.Helper()
	r := record{Type: kind, Confidence: answer.Confidence, Probabilities: answer.Probabilities}
	switch {
	case kind == "choice" && answer.Choice != "":
		r.Answer = answer.Choice
	case kind == "score" && answer.Score != nil:
		r.Value = *answer.Score
		r.Answer = strconv.Itoa(int(math.Round(r.Value)))
	case kind == "noul" && answer.Noul != nil:
		r.Value = *answer.Noul
		r.Confidence = math.Abs(2*r.Value - 1)
		r.Answer = "no"
		if r.Value >= 0.5 {
			r.Answer = "yes"
		}
	default:
		t.Fatalf("invalid %s answer: %+v", kind, answer)
	}
	return r
}
