package claudecli

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"time"
)

const (
	defaultPersistentStopTimeout = time.Second
	stopPollInterval             = 50 * time.Millisecond
)

var interruptSequence atomic.Uint64

type interruptRequest struct {
	Type      string `json:"type"`
	RequestID string `json:"request_id"`
	Request   struct {
		Subtype string `json:"subtype"`
	} `json:"request"`
}

type controlResponse struct {
	Response struct {
		Subtype   string `json:"subtype"`
		RequestID string `json:"request_id"`
	} `json:"response"`
}

type backgroundTasksLine struct {
	Type    string          `json:"type"`
	Subtype string          `json:"subtype"`
	Tasks   json.RawMessage `json:"tasks"`
}

type persistentStop struct {
	p         *persistentProcess
	processor *streamProcessor
	timing    *turnTiming
	deadline  time.Time
	started   bool

	interruptSent bool
	interruptID   string
	controlAcked  bool
	resultRead    bool
	gateStopped   bool
	gateOpen      <-chan struct{}
}

func (c *Client) persistentStopTimeout() time.Duration {
	if c.options.PersistentStopTimeout == 0 {
		return defaultPersistentStopTimeout
	}
	return c.options.PersistentStopTimeout
}

func (c *Client) stopPersistentTurn(p *persistentProcess, processor *streamProcessor, timing *turnTiming, started bool) bool {
	began := time.Now()
	timeout := c.persistentStopTimeout()
	if timeout < 0 {
		timing.recordStop("killed", "interrupt_disabled", time.Since(began))
		return false
	}
	s := &persistentStop{p: p, processor: processor, timing: timing, started: started, deadline: began.Add(timeout)}
	keep, reason := s.run()
	elapsed := time.Since(began)
	switch {
	case !keep:
		timing.recordStop("killed", reason, elapsed)
	case s.interruptSent:
		timing.recordStop("interrupted", "", elapsed)
	default:
		timing.recordStop("completed", "", elapsed)
	}
	return keep
}

func (s *persistentStop) run() (bool, string) {
	timer := time.NewTimer(time.Until(s.deadline))
	defer timer.Stop()
	poll := time.NewTicker(stopPollInterval)
	defer poll.Stop()
	if !s.started {
		s.stopGate()
	}
	_ = s.refreshToolGroups()
	checkTools := true
	for {
		if !time.Now().Before(s.deadline) {
			return s.expire()
		}
		if reason := s.advance(); reason != "" {
			return false, reason
		}
		if s.settled() {
			s.processor.stopConfirmed = !s.p.backgroundAtStart
			if s.p.turnBackground {
				return false, "background_tasks"
			}
			if checkTools {
				if err := s.refreshToolGroups(); err != nil {
					return false, "process_list"
				}
				if len(s.p.toolGroups) == 0 {
					return true, ""
				}
				checkTools = false
			}
		}
		select {
		case <-timer.C:
			return s.expire()
		case <-s.p.stop:
			return false, "shutdown"
		case <-s.gateOpen:
			s.gateOpen = nil
		case <-poll.C:
			checkTools = true
		case line, ok := <-s.p.lines:
			if !ok || line.err != nil {
				return false, "stream_ended"
			}
			if reason := s.handleLine(line.text); reason != "" {
				return false, reason
			}
		}
	}
}

func (s *persistentStop) advance() string {
	if s.started && !s.interruptSent && !s.resultRead {
		if err := s.sendInterrupt(); err != nil {
			return "interrupt_write"
		}
	}
	if !s.gateStopped && (s.interruptSent || s.resultRead) {
		s.stopGate()
	}
	return ""
}

func (s *persistentStop) expire() (bool, string) {
	if !s.settled() {
		return false, "timeout"
	}
	s.processor.stopConfirmed = !s.p.backgroundAtStart
	if s.p.turnBackground {
		return false, "background_tasks"
	}
	if err := s.refreshToolGroups(); err != nil {
		return false, "process_list"
	}
	killProcessGroups(s.p.toolGroups)
	if err := s.refreshToolGroups(); err != nil {
		return false, "process_list"
	}
	if len(s.p.toolGroups) > 0 {
		return false, "tool_groups"
	}
	return true, ""
}

func (s *persistentStop) refreshToolGroups() error {
	groups, err := toolProcessGroups(s.p.cmd.Process.Pid, s.p.toolGroups)
	if err != nil {
		return err
	}
	s.p.toolGroups = groups
	return nil
}

func (s *persistentStop) settled() bool {
	return s.resultRead && (!s.interruptSent || s.controlAcked) && s.gateStopped && s.gateOpen == nil
}

func (s *persistentStop) stopGate() {
	s.gateStopped = true
	s.gateOpen = s.p.gate.Stop()
}

func (s *persistentStop) sendInterrupt() error {
	s.interruptSent = true
	s.interruptID = fmt.Sprintf("a2gent-interrupt-%d", interruptSequence.Add(1))
	var request interruptRequest
	request.Type = "control_request"
	request.RequestID = s.interruptID
	request.Request.Subtype = "interrupt"
	data, err := json.Marshal(request)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	deadliner, bounded := s.p.stdin.(interface{ SetWriteDeadline(time.Time) error })
	if bounded {
		_ = deadliner.SetWriteDeadline(s.deadline)
	}
	_, err = s.p.stdin.Write(data)
	if bounded {
		_ = deadliner.SetWriteDeadline(time.Time{})
	}
	return err
}

func (s *persistentStop) handleLine(text string) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	s.p.observeBackground(text)
	event, err := parseCLIStreamEnvelope(text)
	if err != nil {
		return "malformed_line"
	}
	if event.isNotificationResult() {
		if s.interruptSent {
			return "notification_turn"
		}
		s.started = false
		return ""
	}
	s.timing.observe(event)
	switch event.Type {
	case "control_response":
		return s.handleControlResponse(text)
	case "result":
		if !stopResultAccepted(event) {
			return "result_error"
		}
		s.resultRead = true
		if event.SessionID != "" {
			s.processor.providerSessionCursor = event.SessionID
		}
		return ""
	}
	if isTurnLine(event) {
		s.started = true
	}
	_ = s.processor.handleEnvelope(event)
	return ""
}

func (s *persistentStop) handleControlResponse(text string) string {
	var response controlResponse
	if err := json.Unmarshal([]byte(text), &response); err != nil {
		return "malformed_line"
	}
	if !s.interruptSent || response.Response.RequestID != s.interruptID {
		return ""
	}
	if response.Response.Subtype != "success" {
		return "control_error"
	}
	s.controlAcked = true
	return ""
}

func stopResultAccepted(event cliStreamEnvelope) bool {
	return event.Subtype == "error_during_execution" || (event.Subtype == "success" && !event.IsError)
}

func isTurnLine(event cliStreamEnvelope) bool {
	switch event.Type {
	case "stream_event", "assistant", "user", "result":
		return true
	case "system":
		return event.Subtype == "init"
	}
	return false
}

func (p *persistentProcess) observeBackground(text string) {
	if !strings.Contains(text, "background_tasks_changed") {
		return
	}
	var line backgroundTasksLine
	if err := json.Unmarshal([]byte(text), &line); err != nil || line.Type != "system" || line.Subtype != "background_tasks_changed" {
		return
	}
	p.background = backgroundTasksRunning(line.Tasks)
	p.turnBackground = p.turnBackground || p.background
}

func backgroundTasksRunning(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var tasks []json.RawMessage
	if err := json.Unmarshal(raw, &tasks); err != nil {
		return true
	}
	return len(tasks) > 0
}

func (p *persistentProcess) hasStaleOutput() bool {
	for {
		select {
		case line, ok := <-p.lines:
			if !ok || line.err != nil || p.staleLine(line.text) {
				return true
			}
		default:
			return false
		}
	}
}

func (p *persistentProcess) staleLine(text string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	wasRunning := p.background
	p.observeBackground(text)
	if wasRunning && !p.background {
		return true
	}
	event, err := parseCLIStreamEnvelope(text)
	if err != nil {
		return true
	}
	return isTurnLine(event)
}
