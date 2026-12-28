package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	nethttp "net/http"
	"net/url"
	"time"

	"github.com/A2gent/brute/internal/agent"
	"github.com/A2gent/brute/internal/logging"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
)

func sessionNeverStarted(sess *session.Session) bool {
	return sess.Status == session.StatusQueued && !sess.HasAssistantMessage()
}

func (s *Server) startedSessionBlockReason(sess *session.Session) string {
	pending, err := s.sessionManager.ListPendingMessages(sess.ID)
	if err != nil {
		return "failed to read waiting messages: " + err.Error()
	}
	if len(pending) > 0 {
		return "the session has messages waiting to be sent"
	}
	all, err := s.sessionManager.List()
	if err != nil {
		return "failed to read child sessions: " + err.Error()
	}
	children := map[string]bool{}
	for _, id := range sessionSubtreeIDs(all, sess.ID)[1:] {
		children[id] = true
	}
	for _, child := range all {
		if !children[child.ID] || sessionArchivedAt(child) != nil {
			continue
		}
		if s.sessionIsBusy(child) {
			return "a child session is still running"
		}
		if worktree, err := s.store.GetSessionWorktree(child.ID); err != nil || worktree != nil {
			return "a child session uses an existing worktree"
		}
	}
	return ""
}

func (s *Server) historyForRemote(sess *session.Session, project *storage.Project, device projectDevice) (*sessionHistory, string) {
	if len(sess.Messages) == 0 {
		return nil, "the session has no message"
	}
	mapText := func(text string) string { return mapProjectFolder(text, project.Folder, device.Folder) }
	entries, err := s.sessionManager.ListCompressionEntries(sess.ID)
	if err != nil {
		return nil, "failed to read compressed tool results: " + err.Error()
	}
	for i := range entries {
		entries[i].Original = mapText(entries[i].Original)
		entries[i].Compressed = mapText(entries[i].Compressed)
	}
	history := &sessionHistory{
		Title:              mapText(sess.Title),
		Summary:            mapText(sess.Summary),
		Status:             string(sess.Status),
		TaskProgress:       mapText(sess.TaskProgress),
		Messages:           make([]session.Message, len(sess.Messages)),
		CompressionEntries: entries,
	}
	for i, msg := range sess.Messages {
		if msg.Metadata[session.MessageLLMContentKey] != nil {
			return nil, "the session has channel context that cannot be moved"
		}
		msg.Content = mapText(msg.Content)
		msg.Metadata = mapMetadataStrings(agent.WithoutProviderState(msg.Metadata), mapText)
		images := make([]session.ImageAttachment, len(msg.Images))
		for j, img := range msg.Images {
			payload, err := remoteImagePayload(img)
			if err != nil {
				return nil, "failed to read an attached image: " + err.Error()
			}
			images[j] = session.ImageAttachment{Name: payload.Name, MediaType: payload.MediaType, DataBase64: payload.DataBase64, URL: payload.URL}
		}
		msg.Images = images
		calls := make([]session.ToolCall, len(msg.ToolCalls))
		for j, call := range msg.ToolCalls {
			call.Input = mapJSONStrings(call.Input, mapText)
			call.ThoughtSignature = ""
			calls[j] = call
		}
		msg.ToolCalls = calls
		results := make([]session.ToolResult, len(msg.ToolResults))
		for j, result := range msg.ToolResults {
			result.Content = mapText(result.Content)
			result.Metadata = mapMetadataStrings(result.Metadata, mapText)
			results[j] = result
		}
		msg.ToolResults = results
		history.Messages[i] = msg
	}
	return history, ""
}

func mapJSONStrings(raw json.RawMessage, mapText func(string) string) json.RawMessage {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value interface{}
	if decoder.Decode(&value) != nil {
		encoded, _ := json.Marshal(string(raw))
		return encoded
	}
	mapped, err := json.Marshal(mapStrings(value, mapText))
	if err != nil {
		return raw
	}
	return mapped
}

func mapStrings(value interface{}, mapText func(string) string) interface{} {
	switch typed := value.(type) {
	case string:
		return mapText(typed)
	case []interface{}:
		mapped := make([]interface{}, len(typed))
		for i, item := range typed {
			mapped[i] = mapStrings(item, mapText)
		}
		return mapped
	case map[string]interface{}:
		return mapMetadataStrings(typed, mapText)
	}
	return value
}

func mapMetadataStrings(metadata map[string]interface{}, mapText func(string) string) map[string]interface{} {
	mapped := make(map[string]interface{}, len(metadata))
	for key, item := range metadata {
		mapped[key] = mapStrings(item, mapText)
	}
	return mapped
}

func (d projectDevice) importSession(ctx context.Context, req CreateSessionRequest, history *sessionHistory) (string, error) {
	var created importSessionResponse
	err := d.call(ctx, remoteSessionWriteTimeout, nethttp.MethodPost, "/sessions/import", importSessionRequest{Session: req, History: *history}, &created)
	var statusErr *remoteStatusError
	if errors.As(err, &statusErr) && (statusErr.Status == nethttp.StatusNotFound || statusErr.Status == nethttp.StatusMethodNotAllowed) {
		return "", &remoteStatusError{Status: statusErr.Status, Message: "its Brute version cannot receive a session with history, update it first"}
	}
	if err != nil {
		return "", err
	}
	if created.ID == "" {
		return "", errors.New("imported session has no id")
	}
	if created.MessageCount != len(history.Messages) {
		message := fmt.Sprintf("only %d of %d messages arrived", created.MessageCount, len(history.Messages))
		if err := d.deleteSession(ctx, created.ID); err != nil {
			message += ", and a copy remains on the device as " + created.ID
		}
		return "", &remoteStatusError{Status: nethttp.StatusConflict, Message: message}
	}
	return created.ID, nil
}

func (d projectDevice) deleteSession(ctx context.Context, id string) error {
	return d.call(ctx, remoteSessionWriteTimeout, nethttp.MethodDelete, "/sessions/"+url.PathEscape(id), nil, nil)
}

func (s *Server) archiveMovedSession(id string, sentMessages int, now time.Time, moved map[string]interface{}) bool {
	s.sessionTreeMu.Lock()
	defer s.sessionTreeMu.Unlock()
	sess, err := s.sessionManager.Get(id)
	if err != nil || s.sessionIsBusy(sess) || len(sess.Messages) != sentMessages {
		return false
	}
	if reason := s.startedSessionBlockReason(sess); reason != "" {
		logging.Warn("Session %s changed while it was moved: %s", id, reason)
		return false
	}
	sess.Metadata = storage.SetSessionMetadataTime(sess.Metadata, storage.SessionArchivedAtKey, &now)
	for key, value := range moved {
		sess.Metadata[key] = value
	}
	if sess.Status == session.StatusQueued {
		sess.SetStatus(session.StatusDismissed)
	}
	if err := s.sessionManager.Save(sess); err != nil {
		logging.Warn("Failed to archive moved session %s: %v", id, err)
		return false
	}
	s.archiveMovedChildren(id, now)
	return true
}

func (s *Server) archiveMovedChildren(id string, now time.Time) {
	all, err := s.sessionManager.List()
	if err != nil {
		logging.Warn("Failed to list child sessions of moved session %s: %v", id, err)
		return
	}
	children, followUps := sessionDeleteCascade(all, id, isQueuedFollowUp)
	update := func(childID string, change func(*session.Session)) {
		_, release, err := s.sessionManager.AcquireRun(context.Background(), childID)
		if err != nil {
			return
		}
		defer release()
		child, err := s.sessionManager.Get(childID)
		if err != nil || s.sessionIsBusy(child) || sessionArchivedAt(child) != nil {
			return
		}
		change(child)
		if err := s.sessionManager.Save(child); err != nil {
			logging.Warn("Failed to update child %s of moved session %s: %v", childID, id, err)
		}
	}
	for _, childID := range children[1:] {
		update(childID, func(child *session.Session) {
			child.Metadata = storage.SetSessionMetadataTime(child.Metadata, storage.SessionArchivedAtKey, &now)
		})
	}
	for _, followUp := range followUps {
		update(followUp.ID, func(child *session.Session) { child.ParentID = nil })
		s.triggerSerialSessionQueueForSession(followUp)
	}
}
