package http

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/tools"
	"github.com/go-chi/chi/v5"
)

const maxOpenSuggestionsSettingKey = "AAGENT_MAX_OPEN_SUGGESTIONS_PER_SESSION"

func parseMaxOpenSuggestionsSetting(raw string) (int, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return tools.DefaultMaxOpenSuggestionsPerSession, nil
	}
	value, err := strconv.Atoi(trimmed)
	if err != nil || value < 0 {
		return 0, fmt.Errorf("%s must be a non-negative integer", maxOpenSuggestionsSettingKey)
	}
	return value, nil
}

func maxOpenSuggestionsLimitFromSettings(settings map[string]string) int {
	if settings == nil {
		return tools.DefaultMaxOpenSuggestionsPerSession
	}
	value, err := parseMaxOpenSuggestionsSetting(settings[maxOpenSuggestionsSettingKey])
	if err != nil {
		return tools.DefaultMaxOpenSuggestionsPerSession
	}
	return value
}

type serverSuggestSessionLimiter struct {
	server *Server
}

func (s *Server) suggestSessionLimiter() tools.OpenSuggestionLimiter {
	return &serverSuggestSessionLimiter{server: s}
}

func (l *serverSuggestSessionLimiter) CheckAndTrackSuggestion(ctx context.Context, _ tools.SuggestSessionParams, cardKey string) (int, int, bool) {
	if l == nil || l.server == nil {
		return 0, tools.DefaultMaxOpenSuggestionsPerSession, true
	}
	sessionID, _ := ctx.Value("session_id").(string)
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return 0, tools.DefaultMaxOpenSuggestionsPerSession, true
	}

	settings, err := l.server.store.GetSettings()
	if err != nil {
		settings = nil
	}
	limit := maxOpenSuggestionsLimitFromSettings(settings)
	if limit <= 0 {
		return 0, 0, true
	}

	l.server.openSuggestionsMu.Lock()
	defer l.server.openSuggestionsMu.Unlock()

	openKeys := l.server.collectOpenSuggestionKeysLocked(sessionID)
	if _, alreadyOpen := openKeys[cardKey]; alreadyOpen {
		return len(openKeys), limit, true
	}
	if len(openKeys) >= limit {
		return len(openKeys), limit, false
	}
	if l.server.openSuggestions == nil {
		l.server.openSuggestions = make(map[string]map[string]struct{})
	}
	if l.server.openSuggestions[sessionID] == nil {
		l.server.openSuggestions[sessionID] = make(map[string]struct{})
	}
	l.server.openSuggestions[sessionID][cardKey] = struct{}{}
	return len(openKeys) + 1, limit, true
}

func (s *Server) collectOpenSuggestionKeysLocked(parentSessionID string) map[string]struct{} {
	openKeys := make(map[string]struct{})
	closedKeys := make(map[string]struct{})

	parentSess, err := s.sessionManager.Get(parentSessionID)
	if err == nil && parentSess != nil {
		for key := range dismissedSuggestionKeysFromMetadata(parentSess.Metadata) {
			closedKeys[key] = struct{}{}
		}
	}

	if allSessions, listErr := s.sessionManager.List(); listErr == nil {
		for _, child := range allSessions {
			if child == nil || child.ParentID == nil || strings.TrimSpace(*child.ParentID) != parentSessionID {
				continue
			}
			if metadataString(child.Metadata["source"]) != tools.SessionActionCardSource {
				continue
			}
			cardKey := strings.TrimSpace(metadataString(child.Metadata[tools.SessionActionCardKeyMetadataKey]))
			isOpenChild := child.Status == session.StatusQueued && sessionArchivedAt(child) == nil
			if isOpenChild {
				if cardKey != "" {
					openKeys[cardKey] = struct{}{}
				} else {
					openKeys["session:"+child.ID] = struct{}{}
				}
			} else if cardKey != "" {
				closedKeys[cardKey] = struct{}{}
			}
		}
	}

	if parentSess != nil {
		for _, cardKey := range extractPersistedSuggestionCardKeys(parentSess) {
			if _, closed := closedKeys[cardKey]; !closed {
				openKeys[cardKey] = struct{}{}
			}
		}
	}

	if s.openSuggestions != nil {
		for cardKey := range s.openSuggestions[parentSessionID] {
			if _, closed := closedKeys[cardKey]; closed {
				delete(s.openSuggestions[parentSessionID], cardKey)
				continue
			}
			openKeys[cardKey] = struct{}{}
		}
	}

	return openKeys
}

func extractPersistedSuggestionCardKeys(sess *session.Session) []string {
	if sess == nil {
		return nil
	}
	seen := make(map[string]struct{})
	keys := make([]string, 0)
	addCard := func(card tools.SuggestSessionParams, explicitKey string) {
		if card.Completed {
			return
		}
		key := strings.TrimSpace(explicitKey)
		if key == "" {
			key = tools.SessionActionCardKey(card)
		}
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		keys = append(keys, key)
	}

	for _, msg := range sess.Messages {
		for _, res := range msg.ToolResults {
			if res.IsError {
				continue
			}
			if res.Metadata != nil {
				if card, ok := tools.ExtractSessionActionCardFromAny(res.Metadata["card"]); ok {
					addCard(card, metadataString(res.Metadata["card_key"]))
					continue
				}
			}
			for _, card := range tools.ExtractSessionActionCardsFromContent(res.Content) {
				addCard(card, "")
			}
		}
		if strings.EqualFold(strings.TrimSpace(msg.Role), "assistant") {
			for _, card := range tools.ExtractSessionActionCardsFromContent(msg.Content) {
				addCard(card, "")
			}
		}
	}
	return keys
}

func dismissedSuggestionKeysFromMetadata(metadata map[string]interface{}) map[string]struct{} {
	result := make(map[string]struct{})
	if metadata == nil {
		return result
	}
	raw, ok := metadata[tools.DismissedSessionActionCardsMetadataKey]
	if !ok || raw == nil {
		return result
	}
	switch items := raw.(type) {
	case []string:
		for _, item := range items {
			if trimmed := strings.TrimSpace(item); trimmed != "" {
				result[trimmed] = struct{}{}
			}
		}
	case []interface{}:
		for _, item := range items {
			if text, ok := item.(string); ok {
				if trimmed := strings.TrimSpace(text); trimmed != "" {
					result[trimmed] = struct{}{}
				}
			}
		}
	}
	return result
}

type DismissSessionSuggestionsRequest struct {
	CardKeys []string `json:"card_keys"`
}

type DismissSessionSuggestionsResponse struct {
	DismissedCardKeys   []string        `json:"dismissed_card_keys"`
	DismissedSessionIDs []string        `json:"dismissed_session_ids"`
	Session             SessionResponse `json:"session"`
}

func (s *Server) handleDismissSessionSuggestions(w http.ResponseWriter, r *http.Request) {
	sessionID := strings.TrimSpace(chi.URLParam(r, "sessionID"))
	var req DismissSessionSuggestionsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Invalid request body: "+err.Error())
		return
	}

	keysToDismiss := make(map[string]struct{}, len(req.CardKeys))
	for _, rawKey := range req.CardKeys {
		trimmed := strings.TrimSpace(rawKey)
		if trimmed != "" {
			keysToDismiss[trimmed] = struct{}{}
		}
	}
	if len(keysToDismiss) == 0 {
		s.errorResponse(w, http.StatusBadRequest, "card_keys is required")
		return
	}

	sess, err := s.sessionManager.Get(sessionID)
	if err != nil {
		s.errorResponse(w, http.StatusNotFound, "Session not found: "+err.Error())
		return
	}

	merged := dismissedSuggestionKeysFromMetadata(sess.Metadata)
	for key := range keysToDismiss {
		merged[key] = struct{}{}
	}
	sortedKeys := make([]string, 0, len(merged))
	for key := range merged {
		sortedKeys = append(sortedKeys, key)
	}
	sort.Strings(sortedKeys)

	if sess.Metadata == nil {
		sess.Metadata = make(map[string]interface{})
	}
	sess.Metadata[tools.DismissedSessionActionCardsMetadataKey] = sortedKeys
	if err := s.sessionManager.Save(sess); err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "Failed to save dismissed suggestions: "+err.Error())
		return
	}

	s.openSuggestionsMu.Lock()
	if s.openSuggestions != nil && s.openSuggestions[sessionID] != nil {
		for key := range keysToDismiss {
			delete(s.openSuggestions[sessionID], key)
		}
	}
	s.openSuggestionsMu.Unlock()

	dismissedSessionIDs := make([]string, 0)
	if allSessions, listErr := s.sessionManager.List(); listErr == nil {
		now := time.Now()
		for _, child := range allSessions {
			if child == nil || child.ParentID == nil || strings.TrimSpace(*child.ParentID) != sessionID {
				continue
			}
			if metadataString(child.Metadata["source"]) != tools.SessionActionCardSource {
				continue
			}
			childCardKey := strings.TrimSpace(metadataString(child.Metadata[tools.SessionActionCardKeyMetadataKey]))
			if _, match := keysToDismiss[childCardKey]; !match {
				continue
			}
			if s.dismissNeverStartedQueuedSession(r.Context(), child.ID, now) {
				dismissedSessionIDs = append(dismissedSessionIDs, child.ID)
			}
		}
	}

	s.jsonResponse(w, http.StatusOK, DismissSessionSuggestionsResponse{
		DismissedCardKeys:   sortedKeys,
		DismissedSessionIDs: dismissedSessionIDs,
		Session:             s.sessionToResponse(sess),
	})
}
