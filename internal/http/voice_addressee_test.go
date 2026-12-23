package http

import (
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/llm/jev"
)

const voiceAddresseeTestKey = "typesafe-test-key-1234567"

type voiceJevSpy struct {
	mu    sync.Mutex
	calls int
	raw   string
}

func (s *voiceJevSpy) record(raw string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	s.raw = raw
}

func (s *voiceJevSpy) sent(t *testing.T) (int, jev.SystemOneRequest, string) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	var request jev.SystemOneRequest
	if s.raw != "" {
		if err := json.Unmarshal([]byte(s.raw), &request); err != nil {
			t.Fatal(err)
		}
	}
	return s.calls, request, s.raw
}

func newVoiceJevServer(t *testing.T, reply func(http.ResponseWriter, *http.Request)) (*httptest.Server, *voiceJevSpy) {
	t.Helper()
	spy := &voiceJevSpy{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		spy.record(string(raw))
		reply(w, r)
	}))
	t.Cleanup(server.Close)
	return server, spy
}

func voiceJevNoul(probability float64) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(jev.SystemOneResponse{Answers: map[string]jev.Answer{
			voiceAddresseeQuestionKey: {Type: "noul", Noul: &probability},
		}})
	}
}

func newVoiceAddresseeServer(t *testing.T, reply func(http.ResponseWriter, *http.Request)) (*Server, *voiceJevSpy) {
	t.Helper()
	t.Setenv("TYPESAFE_API_KEY", "")
	jevServer, spy := newVoiceJevServer(t, reply)
	server, _ := newClassifyRegistrationTestServer(t, config.Provider{APIKey: voiceAddresseeTestKey, BaseURL: jevServer.URL}, nil)
	return server, spy
}

func postVoiceAddressee(server *Server, origins []string, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, "/speech/addressee", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	for _, origin := range origins {
		request.Header.Add("Origin", origin)
	}
	recorder := httptest.NewRecorder()
	server.handleVoiceAddressee(recorder, request)
	return recorder
}

func decodeVoiceAddresseeResponse(t *testing.T, recorder *httptest.ResponseRecorder) voiceAddresseeResponse {
	t.Helper()
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var got voiceAddresseeResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func sentVoiceState(t *testing.T, request jev.SystemOneRequest) map[string]any {
	t.Helper()
	state, ok := request.State.(map[string]any)
	if !ok {
		t.Fatalf("state = %#v, want object", request.State)
	}
	return state
}

func TestVoiceAddresseeContract(t *testing.T) {
	server, spy := newVoiceAddresseeServer(t, voiceJevNoul(0.83))
	recorder := postVoiceAddressee(server, nil, `{"utterance":"open the notes","last_request":"make a note about rain","seconds_since_last_command":7,"task_running":true,"in_call":false}`)
	got := decodeVoiceAddresseeResponse(t, recorder)
	if got != (voiceAddresseeResponse{Addressed: true, Probability: 0.83, Threshold: voiceAddresseeThreshold}) {
		t.Fatalf("response = %+v", got)
	}
	calls, sent, _ := spy.sent(t)
	if calls != 1 || sent.Model != voiceAddresseeJevModel {
		t.Fatalf("calls = %d, model = %q", calls, sent.Model)
	}
	question := sent.Questions[voiceAddresseeQuestionKey]
	if question.Type != "noul" || question.InstructionsString() != voiceAddresseeInstructions {
		t.Fatalf("question = %+v", question)
	}
	state := sentVoiceState(t, sent)
	if state["utterance"] != "open the notes" || state["last_request"] != "make a note about rain" || state["seconds_since_last_command"] != float64(7) || state["task_running"] != true || state["in_call"] != false {
		t.Fatalf("state = %+v", state)
	}

	postVoiceAddressee(server, nil, `{"utterance":"hello there"}`)
	_, sent, _ = spy.sent(t)
	state = sentVoiceState(t, sent)
	if _, ok := state["last_request"]; ok {
		t.Fatalf("empty last_request was sent: %+v", state)
	}
	if _, ok := state["seconds_since_last_command"]; ok {
		t.Fatalf("absent seconds were sent: %+v", state)
	}
}

func TestVoiceAddresseeRejectsBadRequests(t *testing.T) {
	server, spy := newVoiceAddresseeServer(t, voiceJevNoul(0.9))
	cases := []struct {
		name    string
		origins []string
		body    string
		want    int
	}{
		{"website origin", []string{"https://evil.example"}, `{"utterance":"open the notes"}`, http.StatusForbidden},
		{"empty origin header", []string{""}, `{"utterance":"open the notes"}`, http.StatusForbidden},
		{"extension origin", []string{"chrome-extension://abc"}, `{"utterance":"open the notes"}`, http.StatusForbidden},
		{"invalid JSON", nil, `{"utterance":`, http.StatusBadRequest},
		{"missing utterance", nil, `{"task_running":true}`, http.StatusBadRequest},
		{"blank utterance", nil, `{"utterance":" \n "}`, http.StatusBadRequest},
		{"utterance over 2000 runes", nil, `{"utterance":"` + strings.Repeat("я", voiceAddresseeMaxUtteranceRunes+1) + `"}`, http.StatusBadRequest},
		{"body over 16 KiB", nil, `{"utterance":"` + strings.Repeat("a", voiceAddresseeMaxBodyBytes) + `"}`, http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := postVoiceAddressee(server, tc.origins, tc.body).Code; got != tc.want {
				t.Fatalf("status = %d, want %d", got, tc.want)
			}
		})
	}
	if calls, _, _ := spy.sent(t); calls != 0 {
		t.Fatalf("rejected requests reached Jev %d times", calls)
	}
}

func TestVoiceAddresseeAcceptsUtteranceAtRuneLimit(t *testing.T) {
	server, spy := newVoiceAddresseeServer(t, voiceJevNoul(0.2))
	utterance := strings.Repeat("я", voiceAddresseeMaxUtteranceRunes)
	decodeVoiceAddresseeResponse(t, postVoiceAddressee(server, nil, `{"utterance":"`+utterance+`"}`))
	if calls, _, _ := spy.sent(t); calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
}

func TestVoiceAddresseeReportsUnconfiguredSystemOne(t *testing.T) {
	t.Setenv("TYPESAFE_API_KEY", "")
	server, _ := newClassifyRegistrationTestServer(t, config.Provider{}, nil)
	if got := postVoiceAddressee(server, nil, `{"utterance":"open the notes"}`).Code; got != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", got)
	}
}

func TestVoiceAddresseeThresholdBoundary(t *testing.T) {
	cases := []struct {
		name        string
		probability float64
		want        bool
	}{
		{"exactly at threshold", voiceAddresseeThreshold, true},
		{"just below threshold", math.Nextafter(voiceAddresseeThreshold, 0), false},
		{"zero", 0, false},
		{"one", 1, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server, _ := newVoiceAddresseeServer(t, voiceJevNoul(tc.probability))
			got := decodeVoiceAddresseeResponse(t, postVoiceAddressee(server, nil, `{"utterance":"open the notes"}`))
			if got.Addressed != tc.want || got.Probability != tc.probability || got.Threshold != voiceAddresseeThreshold {
				t.Fatalf("response = %+v, want addressed %v", got, tc.want)
			}
		})
	}
}

func TestVoiceAddresseeKeepsSecretsOutOfJev(t *testing.T) {
	server, spy := newVoiceAddresseeServer(t, voiceJevNoul(0.9))
	cases := []struct {
		name   string
		body   string
		secret string
	}{
		{"secret-looking utterance", `{"utterance":"my token is sk-abcdefghijklmnopqrstuvwx"}`, "sk-abcdefghijklmnopqrstuvwx"},
		{"configured key in utterance", `{"utterance":"use ` + voiceAddresseeTestKey + ` for it"}`, voiceAddresseeTestKey},
		{"URL with a query string", `{"utterance":"open https://reports.example.com/export?session=abc123"}`, "session=abc123"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recorder := postVoiceAddressee(server, nil, tc.body)
			if recorder.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d, want 422", recorder.Code)
			}
			if strings.Contains(recorder.Body.String(), tc.secret) {
				t.Fatalf("error echoes the utterance: %s", recorder.Body.String())
			}
		})
	}
	if calls, _, _ := spy.sent(t); calls != 0 {
		t.Fatalf("secret-looking utterance reached Jev %d times", calls)
	}
}

func TestVoiceAddresseeDropsSecretLastRequestAndKeepsUtterance(t *testing.T) {
	server, spy := newVoiceAddresseeServer(t, voiceJevNoul(0.9))
	decodeVoiceAddresseeResponse(t, postVoiceAddressee(server, nil, `{"utterance":"yes do it","last_request":"save with password: hunter2"}`))
	_, sent, raw := spy.sent(t)
	if strings.Contains(raw, "hunter2") {
		t.Fatalf("secret last_request reached Jev: %s", raw)
	}
	state := sentVoiceState(t, sent)
	if state["utterance"] != "yes do it" {
		t.Fatalf("utterance = %v", state["utterance"])
	}
	if _, ok := state["last_request"]; ok {
		t.Fatalf("secret last_request was not dropped: %+v", state)
	}
}

func TestVoiceAddresseeCutsLongLastRequest(t *testing.T) {
	server, spy := newVoiceAddresseeServer(t, voiceJevNoul(0.9))
	decodeVoiceAddresseeResponse(t, postVoiceAddressee(server, nil, `{"utterance":"again","last_request":"`+strings.Repeat("я", 600)+`"}`))
	_, sent, _ := spy.sent(t)
	last, _ := sentVoiceState(t, sent)["last_request"].(string)
	if utf8.RuneCountInString(last) != voiceAddresseeMaxLastRequestRunes {
		t.Fatalf("last_request has %d runes, want %d", utf8.RuneCountInString(last), voiceAddresseeMaxLastRequestRunes)
	}
}

func TestVoiceAddresseeUpstreamFailuresReturn502WithoutEcho(t *testing.T) {
	const utterance = "marker-utterance-7731 open the notes"
	const marker = "marker-utterance-7731"
	cases := []struct {
		name  string
		reply func(http.ResponseWriter, *http.Request)
	}{
		{"HTTP error echoing the utterance", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"bad input: ` + utterance + `"}`))
		}},
		{"invalid JSON", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("not json " + utterance)) }},
		{"no answer", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"answers":{}}`)) }},
		{"null noul", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"answers":{"addressed":{"type":"noul"}}}`))
		}},
		{"probability above one", voiceJevNoul(1.5)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server, _ := newVoiceAddresseeServer(t, tc.reply)
			recorder := postVoiceAddressee(server, nil, `{"utterance":"`+utterance+`"}`)
			if recorder.Code != http.StatusBadGateway {
				t.Fatalf("status = %d, want 502", recorder.Code)
			}
			if strings.Contains(recorder.Body.String(), marker) {
				t.Fatalf("502 body echoes the utterance: %s", recorder.Body.String())
			}
		})
	}
}

func TestVoiceAddresseeTimesOutAsBadGateway(t *testing.T) {
	server, _ := newVoiceAddresseeServer(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	})
	started := time.Now()
	recorder := postVoiceAddressee(server, nil, `{"utterance":"open the notes"}`)
	if recorder.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", recorder.Code)
	}
	if elapsed := time.Since(started); elapsed > voiceAddresseeTimeout+3*time.Second {
		t.Fatalf("request took %s, want about %s", elapsed, voiceAddresseeTimeout)
	}
}

func TestVoiceAddresseePinsJevModelOverSavedModel(t *testing.T) {
	server, spy := newVoiceAddresseeServer(t, voiceJevNoul(0.9))
	if err := server.store.SaveSettings(map[string]string{systemOneBackendSettingKey: systemOneBackendJev, systemOneModelSettingKey: "some-other-model"}); err != nil {
		t.Fatal(err)
	}
	decodeVoiceAddresseeResponse(t, postVoiceAddressee(server, nil, `{"utterance":"open the notes"}`))
	if _, sent, _ := spy.sent(t); sent.Model != voiceAddresseeJevModel {
		t.Fatalf("model = %q, want pinned %q", sent.Model, voiceAddresseeJevModel)
	}
}

func TestVoiceAddresseeLMStudioKeepsUserModel(t *testing.T) {
	var gotModel string
	lmstudio := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotModel = body.Model
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": `{"addressed": {"yes": 0.8, "no": 0.2}}`}}},
		})
	}))
	defer lmstudio.Close()
	t.Setenv("A2GENT_PARENT_PROXY_URL", "")
	t.Setenv("LM_STUDIO_BASE_URL", lmstudio.URL+"/v1")
	server, _ := newVoiceAddresseeServer(t, voiceJevNoul(0))
	if err := server.store.SaveSettings(map[string]string{systemOneBackendSettingKey: systemOneBackendLMStudio, systemOneModelSettingKey: "local/model"}); err != nil {
		t.Fatal(err)
	}
	got := decodeVoiceAddresseeResponse(t, postVoiceAddressee(server, nil, `{"utterance":"open the notes"}`))
	if gotModel != "local/model" || got.Probability != 0.8 || got.Threshold != voiceAddresseeThreshold {
		t.Fatalf("model = %q, response = %+v", gotModel, got)
	}
}

func TestVoiceAddresseeOpenRouterKeepsUserModel(t *testing.T) {
	openRouter, spy := newVoiceJevServer(t, voiceJevNoul(0.7))
	server, _ := newVoiceAddresseeServer(t, voiceJevNoul(0))
	server.config.Providers[string(config.ProviderOpenRouter)] = config.Provider{APIKey: "or-test-key", BaseURL: openRouter.URL}
	if err := server.store.SaveSettings(map[string]string{systemOneBackendSettingKey: systemOneBackendOpenRouter, systemOneModelSettingKey: "vendor/decider"}); err != nil {
		t.Fatal(err)
	}
	got := decodeVoiceAddresseeResponse(t, postVoiceAddressee(server, nil, `{"utterance":"open the notes"}`))
	if _, sent, _ := spy.sent(t); sent.Model != "vendor/decider" || got.Probability != 0.7 {
		t.Fatalf("model = %q, response = %+v", sent.Model, got)
	}
}
