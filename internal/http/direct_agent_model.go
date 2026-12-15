package http

import (
	"context"
	nethttp "net/http"
	"path/filepath"
	"time"

	"github.com/A2gent/brute/internal/logging"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
)

const directAgentModelTimeout = 2 * time.Second

// recordDirectAgentModel copies the model that answered in the child to the
// parent. WHY: only the child knew it, so the parent could not name its model
// once the agent process stopped. The run context may already be canceled.
func recordDirectAgentModel(ctx context.Context, sess *session.Session, client *nethttp.Client, apiURL, childID string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), directAgentModelTimeout)
	defer cancel()
	child, err := fetchDockerSession(ctx, client, dockerSessionCandidate{APIURL: apiURL}, childID, false)
	if err != nil {
		logging.Warn("Direct agent: model lookup in child %s of %s failed: %v", childID, sess.ID, err)
		return
	}
	setDirectAgentModel(sess, child.Metadata)
}

func setDirectAgentModel(sess *session.Session, childMetadata map[string]interface{}) bool {
	child := &session.Session{Metadata: childMetadata}
	provider, model := sessionProviderAndModel(child)
	fallbackProvider, fallbackModel := sessionFallbackActiveProviderAndModel(child)
	routedProvider, routedModel := sessionRoutedProviderAndModel(child)
	provider, model = sessionAnsweringLLMForContext(child, provider, model, fallbackProvider, fallbackModel, routedProvider, routedModel)
	if provider == "" {
		return false
	}
	if sess.Metadata == nil {
		sess.Metadata = map[string]interface{}{}
	}
	sess.Metadata["last_llm_provider"] = provider
	sess.Metadata["last_llm_model"] = model
	return true
}

// hydrateDirectAgentModel fills the model, for display only, of sessions saved
// before recordDirectAgentModel existed. The agent process is usually stopped,
// so its database file is read instead of its API.
func (s *Server) hydrateDirectAgentModel(ctx context.Context, sess *session.Session) {
	if !s.hasDirectAgentTarget(sess) || sess.Status == session.StatusRunning || sessionMetadataString(sess.Metadata, "last_llm_provider") != "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, directAgentModelTimeout)
	defer cancel()
	entries := dockerChildSessionEntries(sess.Metadata["docker_child_sessions"])
	for i := len(entries) - 1; i >= 0 && ctx.Err() == nil; i-- {
		name, childID := metadataString(entries[i]["agent_name"]), metadataString(entries[i]["child_session_id"])
		if name == "" || name == ".." || filepath.Base(name) != name || childID == "" {
			continue
		}
		logPath, err := hostAgentLogPath(name)
		if err != nil {
			return
		}
		metadata, err := storage.ReadSessionMetadataFile(ctx, filepath.Join(filepath.Dir(logPath), "aagent.db"), childID)
		if err != nil {
			logging.Debug("Direct agent: stored model lookup in child %s of %s failed: %v", childID, sess.ID, err)
			continue
		}
		if metadataString(metadata["source"]) == "direct_agent_session" && metadataString(metadata["parent_session_id"]) == sess.ID && setDirectAgentModel(sess, metadata) {
			return
		}
	}
}
