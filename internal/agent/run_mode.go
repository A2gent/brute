package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/tools"
)

const requestWriteToolName = "request_write"

const ReadOnlyRunPromptNotice = "Read-only run: you can read and search files; call request_write before editing, running commands or external effects."

func readOnlyToolUnavailableMessage(name string) string {
	return fmt.Sprintf("%s is unavailable in read-only mode. To list or search files use find_files, grep, read. Call request_write only if you must modify something or run commands.", name)
}

// Use an allowlist: shell, arbitrary code, SQL, delegation and unknown integration
// tools can all write, even when their names do not look like file-editing tools.
var readOnlyDefaultTools = map[string]struct{}{
	"read": {}, "grep": {}, "find_files": {}, "man": {}, "context_retrieve": {}, requestWriteToolName: {},
}

var readOnlyOptInTools = map[string]struct{}{
	"glob": {}, "file_search": {}, "content_search": {}, "filter": {}, "classify": {}, "relevance_gate": {},
	"current_time": {}, "random_number": {}, "parallel": {}, "pipeline": {}, "project_session_history": {},
	"archived_sessions": {}, "brave_search_query": {}, "exa_search": {}, "tavily_search": {},
	"perplexity_search": {}, "fetch_url": {}, "youtube_transcript": {},
}

func readOnlyToolAllowed(name string, extras []string) bool {
	if _, ok := readOnlyDefaultTools[name]; ok {
		return true
	}
	if _, ok := readOnlyOptInTools[name]; !ok {
		return false
	}
	return slices.Contains(extras, name)
}

type requestWriteTool struct{}

func (requestWriteTool) Name() string { return requestWriteToolName }
func (requestWriteTool) Description() string {
	return "Request write access by stopping this read-only run and moving the session to its project's serial queue. Call before editing, committing, pushing, running commands or causing external effects. Work resumes automatically when the queue grants write access."
}
func (requestWriteTool) Schema() map[string]interface{} {
	return map[string]interface{}{"type": "object", "properties": map[string]interface{}{}}
}
func (requestWriteTool) Execute(context.Context, json.RawMessage) (*tools.Result, error) {
	return &tools.Result{Success: true, Output: "Write access requested. This session will resume in the project serial queue."}, nil
}

func readOnlyExecutionContext(ctx context.Context, requested *atomic.Bool, extras []string) context.Context {
	return tools.WithExecutionGuard(ctx, func(name string) error {
		if !readOnlyToolAllowed(name, extras) {
			return errors.New(readOnlyToolUnavailableMessage(name))
		}
		if name == requestWriteToolName {
			requested.Store(true)
		}
		return nil
	})
}

func (a *Agent) queueReadOnlyEscalation(sess *session.Session) error {
	sess.Metadata["queue_mode"] = "serial"
	sess.Metadata["queue_auto_start"] = true
	sess.Metadata[session.RunModeWriteRequestedKey] = true
	sess.SetStatus(session.StatusQueued)
	return a.sessionManager.Save(sess)
}

// Native CLI tools bypass the manager guard; run those providers serially.
func readOnlyRequiresSerialRuntime(provider string) bool {
	return config.IsClaudeProviderRef(provider) || provider == string(config.ProviderKimiCLI) || provider == string(config.ProviderCursor) || provider == string(config.ProviderFallback) || config.IsFallbackAggregateRef(provider)
}

func (a *Agent) readOnlyNeedsSerialRuntime(sess *session.Session) bool {
	if !sess.IsAutoReadOnly() {
		return false
	}
	if a.providerRequiresSerialRuntime(a.config.Provider) {
		return true
	}
	// Target-side transition compaction can invoke the native client before the
	// normal model step, so check the pending target before crossing that boundary.
	t := session.CurrentProviderTransition(sess)
	return t != nil && !t.Terminal() && a.providerRequiresSerialRuntime(t.Target.Provider)
}

func (a *Agent) providerRequiresSerialRuntime(provider string) bool {
	return readOnlyRequiresSerialRuntime(provider) || (a.config.HasNativeTools != nil && a.config.HasNativeTools(provider))
}
