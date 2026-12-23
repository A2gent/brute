package claudecli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"syscall"

	"github.com/A2gent/brute/internal/llm"
	"github.com/A2gent/brute/internal/logging"
)

const (
	resumeAfterKillPrompt = "The Claude CLI process of this session was killed by another process on this machine and has been restarted. Continue the task from where you stopped. Commands and tool calls that were running may have completed, partly completed, not run at all or may still be running: check their effect and running processes before repeating them."
	interruptedToolOutput = "Interrupted: the Claude CLI process was killed while this tool was running."
)

// killedError reports a CLI that was signalled by something other than A2gent.
type killedError struct{ cause error }

func (e *killedError) Error() string {
	return fmt.Sprintf("Claude CLI was killed by another process on this machine (%v). This is not a model or A2gent error; a broad `pkill -f` or `killall` from another session is the usual cause", e.cause)
}

func (e *killedError) Unwrap() error { return e.cause }

func asKilled(err error) error {
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return nil
	}
	status, ok := exitErr.Sys().(syscall.WaitStatus)
	signalled := ok && status.Signaled() && (status.Signal() == syscall.SIGTERM || status.Signal() == syscall.SIGKILL)
	// The CLI traps SIGTERM and exits with 128+15 itself.
	if signalled || exitErr.ExitCode() == 143 || exitErr.ExitCode() == 137 {
		return &killedError{cause: err}
	}
	return nil
}

// streamWithKillRecovery resumes a turn once when the CLI was killed from outside.
// This is not a replay: tools that already ran stay in the resumed CLI transcript.
func (c *Client) streamWithKillRecovery(ctx context.Context, request *llm.ChatRequest, model string, onEvent func(llm.StreamEvent) error) (*llm.ChatResponse, error) {
	processor := newStreamProcessor(onEvent)
	resp, err := c.streamTurn(ctx, request, model, processor)
	if err != nil && ctx.Err() != nil {
		c.emitStoppedProviderSession(processor)
		return resp, err
	}
	var killed *killedError
	if !errors.As(err, &killed) {
		return resp, err
	}
	retry := *request
	if processor.hasOutput() {
		cursor := c.providerSessionCursor(processor.providerSessionCursor)
		if cursor == "" {
			return nil, err
		}
		retry.ProviderSessionCursor = cursor
		retry.Messages = []llm.Message{{Role: "user", Content: resumeAfterKillPrompt}}
	}
	logging.Warn("Claude CLI killed from outside, resuming once: session=%s cause=%v", request.SessionID, killed.cause)
	if err := processor.interrupt(killed.Error() + ". The session was resumed automatically."); err != nil {
		return nil, llm.UnsafeForRetry(err)
	}
	resp, err = c.streamTurn(ctx, &retry, model, processor)
	if err != nil && ctx.Err() != nil {
		c.emitStoppedProviderSession(processor)
	}
	return resp, err
}

func (p *streamProcessor) hasOutput() bool {
	return len(p.toolsByID) > 0 || p.content.Len() > 0
}

func (c *Client) emitStoppedProviderSession(processor *streamProcessor) {
	caughtUp := processor.stopConfirmed
	if !caughtUp && !processor.hasOutput() {
		return
	}
	cursor := c.providerSessionCursor(processor.providerSessionCursor)
	if cursor == "" {
		return
	}
	if err := processor.emit(llm.StreamEvent{Type: llm.StreamEventProviderSession, ProviderSessionCursor: cursor, ProviderSessionCaughtUp: caughtUp}); err != nil {
		logging.Warn("Claude CLI provider session cursor was not delivered: %v", err)
	}
}

// interrupt closes the open parts of a killed attempt, so that the resumed
// attempt can continue in the same turn.
func (p *streamProcessor) interrupt(warning string) error {
	if partial := p.legacyAssistantText.String()[p.legacyTextMatched:]; partial != "" {
		p.assistantContent.WriteString(partial + "\n\n")
		p.content.WriteString("\n\n")
		p.legacyTextMatched = p.legacyAssistantText.Len()
		if err := p.emit(llm.StreamEvent{Type: llm.StreamEventContentDelta, ContentDelta: "\n\n"}); err != nil {
			return err
		}
	}
	output, _ := json.Marshal(interruptedToolOutput)
	for id := range p.toolsByID {
		if err := p.emitToolOutput(id, "", output, true); err != nil {
			return err
		}
	}
	p.blocksByIndex = make(map[int]*toolBlockState)
	p.interrupted = p.live.total(0)
	p.usage = llm.TokenUsage{ContextTokens: p.usage.ContextTokens, CacheTTLSeconds: p.usage.CacheTTLSeconds}
	return p.emit(llm.StreamEvent{Type: llm.StreamEventRuntimeWarning, RuntimeStatus: "cli_killed", RuntimeWarning: warning})
}
