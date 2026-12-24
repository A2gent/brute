package session

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/A2gent/brute/internal/storage"
	"github.com/google/uuid"
)

// Manager manages sessions
type Manager struct {
	runLeases   sync.Map
	store       storage.Store
	jsonlWriter *JSONLWriter
	writeLocks  sync.Map
	writeMu     sync.Mutex
	changeMu    sync.RWMutex
	onChange    func(Change)
}

// NewManager creates a new session manager
func NewManager(store storage.Store) *Manager {
	return &Manager{store: store}
}

// SetJSONLWriter configures the JSONL writer used to persist session events.
// Pass nil to disable JSONL persistence.
func (m *Manager) SetJSONLWriter(w *JSONLWriter) {
	m.jsonlWriter = w
}

// SetJSONLFolder updates the folder used for JSONL persistence.
// If the writer has not been initialised yet it is created. Passing "" disables writing.
func (m *Manager) SetJSONLFolder(folder string) {
	folder = expandTilde(folder)
	if folder == "" {
		if m.jsonlWriter != nil {
			m.jsonlWriter.SetFolder("")
		}
		return
	}
	if m.jsonlWriter == nil {
		m.jsonlWriter = NewJSONLWriter(folder)
	} else {
		m.jsonlWriter.SetFolder(folder)
	}
}

// JSONLPath returns the per-session JSONL log path when JSONL persistence is enabled.
func (m *Manager) JSONLPath(sessionID string) string {
	if m == nil || m.jsonlWriter == nil || !safeJSONLSessionID(sessionID) {
		return ""
	}
	folder := m.jsonlWriter.Folder()
	if folder == "" {
		return ""
	}
	return filepath.Join(folder, sessionID+".jsonl")
}

func safeJSONLSessionID(sessionID string) bool {
	trimmed := strings.TrimSpace(sessionID)
	if trimmed == "" || trimmed != sessionID {
		return false
	}
	// WHY: session IDs are file names for JSONL logs; allow only file-name-safe
	// identifier characters so callers cannot escape the sessions folder or inject
	// surprising characters into the download filename header.
	for _, r := range sessionID {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			continue
		}
		return false
	}
	return true
}

// expandTilde replaces ~ with the user's home directory.
func expandTilde(path string) string {
	if !strings.HasPrefix(path, "~") {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return path
	}
	if path == "~" {
		return home
	}
	return filepath.Join(home, path[2:])
}

// Create creates a new session
func (m *Manager) Create(agentID string) (*Session, error) {
	sess := New(agentID)
	if err := m.createAndNotify(sess); err != nil {
		return nil, fmt.Errorf("failed to save session: %w", err)
	}
	return sess, nil
}

// CreateQueued creates a new queued session (not started)
func (m *Manager) CreateQueued(agentID string) (*Session, error) {
	sess := NewQueued(agentID)
	if err := m.createAndNotify(sess); err != nil {
		return nil, fmt.Errorf("failed to save session: %w", err)
	}
	return sess, nil
}

// CreateWithParent creates a new sub-session
func (m *Manager) CreateWithParent(agentID, parentID string) (*Session, error) {
	sess := NewWithParent(agentID, parentID)
	if err := m.createAndNotify(sess); err != nil {
		return nil, fmt.Errorf("failed to save session: %w", err)
	}
	return sess, nil
}

// CreateWithJob creates a new session associated with a recurring job
func (m *Manager) CreateWithJob(agentID, jobID string) (*Session, error) {
	sess := NewWithJob(agentID, jobID)
	if err := m.createAndNotify(sess); err != nil {
		return nil, fmt.Errorf("failed to save session: %w", err)
	}
	return sess, nil
}

// Get retrieves a session by ID
func (m *Manager) Get(id string) (*Session, error) {
	ss, err := m.store.GetSession(id)
	if err != nil {
		return nil, err
	}
	return m.fromStorage(ss), nil
}

// GetSummary retrieves lightweight session fields without loading the message transcript.
func (m *Manager) GetSummary(id string) (*Session, error) {
	ss, err := m.store.GetSessionSummary(id)
	if err != nil {
		return nil, err
	}
	return m.fromStorage(ss), nil
}

// Save saves a session and appends new messages to the JSONL log (if configured).
func (m *Manager) Save(sess *Session) error {
	return m.save(sess, "")
}

// SaveWithSystemPromptSnapshotFrom atomically creates a continuation and copies
// its source's frozen provider prefix before notifying observers of the new session.
func (m *Manager) SaveWithSystemPromptSnapshotFrom(sess *Session, sourceID string) error {
	return m.save(sess, sourceID)
}

func (m *Manager) save(sess *Session, snapshotSourceID string) error {
	unlock := m.lockSession(sess.ID)
	defer unlock()
	if err := m.saveImages(sess); err != nil {
		return err
	}
	var err error
	if store, ok := m.store.(interface {
		SaveSessionIncremental(*storage.Session, []string, map[string]bool, func(int) storage.Message) error
	}); ok {
		ids := make([]string, len(sess.Messages))
		for i, message := range sess.Messages {
			ids[i] = message.ID
		}
		row := sess.storageState()
		row.SystemPromptSnapshotSourceID = snapshotSourceID
		err = store.SaveSessionIncremental(row, ids, sess.dirtyMessageIDs, func(i int) storage.Message { return messageToStorage(sess.Messages[i]) })
	} else {
		row := sess.ToStorage()
		row.SystemPromptSnapshotSourceID = snapshotSourceID
		err = m.store.SaveSession(row)
	}
	if err != nil {
		return err
	}
	sess.dirtyMessageIDs = nil
	m.notify(Change{Kind: ChangeUpdated, ID: sess.ID, Session: sess})
	// Best-effort JSONL flush – do not fail the save if writing fails.
	if m.jsonlWriter != nil {
		if err := m.jsonlWriter.Flush(sess); err != nil {
			// Log to stderr; the logging package is not imported here to keep
			// the session package free of heavy dependencies.
			fmt.Fprintf(os.Stderr, "session jsonl flush warning: %v\n", err)
		}
	}
	return nil
}

// List lists all sessions
func (m *Manager) List() ([]*Session, error) {
	stored, err := m.store.ListSessions()
	if err != nil {
		return nil, err
	}

	sessions := make([]*Session, len(stored))
	for i, ss := range stored {
		sessions[i] = m.fromStorage(ss)
	}
	return sessions, nil
}

// SearchDialogueSessionIDs returns sessions matching user or assistant dialogue text.
func (m *Manager) SearchDialogueSessionIDs(query, projectID string) (map[string]struct{}, error) {
	ids, err := m.store.SearchSessionDialogues(query, projectID)
	if err != nil {
		return nil, err
	}
	matches := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		matches[id] = struct{}{}
	}
	return matches, nil
}

// Delete deletes a session
func (m *Manager) Delete(id string) error {
	unlock := m.lockSession(id)
	defer unlock()
	removed := m.deletedSubtree(id)

	if err := m.store.DeleteSession(id); err != nil {
		return err
	}
	for _, change := range removed {
		if root := m.ImageRoot(); root != "" && safeJSONLSessionID(change.ID) {
			dir, err := os.OpenRoot(root)
			if err == nil {
				err = dir.RemoveAll(filepath.Join("sessions", change.ID, "images"))
				_ = dir.Close()
			}
			if err != nil {
				fmt.Fprintf(os.Stderr, "session image cleanup warning: %v\n", err)
			}
		}
		m.notify(change)
	}
	return nil
}

// QuestionData represents a question asked to the user
type QuestionData struct {
	Question string           `json:"question"`
	Header   string           `json:"header"`
	Options  []QuestionOption `json:"options"`
	Multiple bool             `json:"multiple"`
	Custom   bool             `json:"custom"`
}

// QuestionOption represents a single answer choice
type QuestionOption struct {
	Label       string `json:"label"`
	Description string `json:"description"`
	ImageURL    string `json:"image_url,omitempty"`
	AudioURL    string `json:"audio_url,omitempty"`
}

// SetPendingQuestion stores a pending question in session metadata
func (m *Manager) SetPendingQuestion(sessionID string, data *QuestionData) error {
	sess, err := m.Get(sessionID)
	if err != nil {
		return fmt.Errorf("session not found: %w", err)
	}

	if sess.Metadata == nil {
		sess.Metadata = make(map[string]interface{})
	}

	sess.Metadata["pending_question"] = data
	return m.Save(sess)
}

// GetPendingQuestion retrieves pending question from session metadata
func (m *Manager) GetPendingQuestion(sessionID string) (*QuestionData, error) {
	sess, err := m.Get(sessionID)
	if err != nil {
		return nil, fmt.Errorf("session not found: %w", err)
	}

	if sess.Status != StatusInputRequired {
		return nil, nil
	}

	data, ok := sess.Metadata["pending_question"]
	if !ok {
		return nil, nil
	}

	// Convert map to QuestionData
	jsonBytes, err := json.Marshal(data)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal question data: %w", err)
	}

	var question QuestionData
	if err := json.Unmarshal(jsonBytes, &question); err != nil {
		return nil, fmt.Errorf("failed to unmarshal question data: %w", err)
	}

	return &question, nil
}

// AnswerQuestion handles user's answer to a pending question
func (m *Manager) AnswerQuestion(sessionID string, answer string) error {
	sess, err := m.Get(sessionID)
	if err != nil {
		return fmt.Errorf("session not found: %w", err)
	}

	if sess.Status != StatusInputRequired {
		return fmt.Errorf("session is not waiting for input")
	}

	// Remove pending question
	delete(sess.Metadata, "pending_question")

	// Add user answer as a message
	sess.AddMessage(Message{
		Role:    "user",
		Content: answer,
	})

	// Resume session
	sess.SetStatus(StatusRunning)

	return m.Save(sess)
}

// InjectUserMessage appends a user message to an existing session without changing
// the run status. Active agent loops will pick it up after the current LLM request
// or tool batch finishes and before the next LLM request is built.
func (m *Manager) InjectUserMessage(sessionID string, content string, images []ImageAttachment) (*Session, error) {
	sess, err := m.Get(sessionID)
	if err != nil {
		return nil, fmt.Errorf("session not found: %w", err)
	}

	sess.AddUserMessageWithImagesAndMetadata(content, images, map[string]interface{}{
		"injected_during_run": true,
	})
	store, ok := m.store.(interface {
		AppendMessage(string, storage.Message) error
	})
	if !ok {
		return sess, m.Save(sess)
	}
	unlock := m.lockSession(sessionID)
	defer unlock()
	if err := m.saveImages(sess); err != nil {
		return nil, err
	}
	note := &sess.Messages[len(sess.Messages)-1]
	note.Timestamp = time.Now()
	if err := store.AppendMessage(sessionID, messageToStorage(*note)); err != nil {
		return nil, err
	}
	m.notify(Change{Kind: ChangeUpdated, ID: sessionID})
	return sess, nil
}

// SetSessionStatus updates session status (used by question tool)
func (m *Manager) SetSessionStatus(sessionID string, status string) error {
	sess, err := m.Get(sessionID)
	if err != nil {
		return fmt.Errorf("session not found: %w", err)
	}

	sess.SetStatus(Status(status))
	return m.Save(sess)
}

// SetSessionSummary persists only the session summary. Stores without a
// column-level update fall back to a full load+save.
func (m *Manager) SetSessionSummary(sessionID, summary string) error {
	if store, ok := m.store.(interface {
		UpdateSessionSummary(id, summary string) error
	}); ok {
		unlock := m.lockSession(sessionID)
		defer unlock()
		if err := store.UpdateSessionSummary(sessionID, summary); err != nil {
			return err
		}
		m.notify(Change{Kind: ChangeUpdated, ID: sessionID})
		return nil
	}
	sess, err := m.Get(sessionID)
	if err != nil {
		return fmt.Errorf("session not found: %w", err)
	}
	sess.SetSummary(summary)
	return m.Save(sess)
}

// GetSessionTaskProgress retrieves task progress for a session
func (m *Manager) GetSessionTaskProgress(sessionID string) (string, error) {
	sess, err := m.Get(sessionID)
	if err != nil {
		return "", fmt.Errorf("session not found: %w", err)
	}
	return sess.TaskProgress, nil
}

// SetSessionTaskProgress updates task progress for a session
func (m *Manager) SetSessionTaskProgress(sessionID string, progress string) error {
	sess, err := m.Get(sessionID)
	if err != nil {
		return fmt.Errorf("session not found: %w", err)
	}
	sess.TaskProgress = progress
	return m.Save(sess)
}

// ListIntegrations returns all configured integrations.
func (m *Manager) ListIntegrations() ([]*storage.Integration, error) {
	return m.store.ListIntegrations()
}

// SaveIntegration creates or updates an integration.
func (m *Manager) SaveIntegration(integration *storage.Integration) error {
	return m.store.SaveIntegration(integration)
}

// DeleteIntegration deletes an integration by ID.
func (m *Manager) DeleteIntegration(id string) error {
	return m.store.DeleteIntegration(id)
}

// Project represents a project for grouping sessions
type Project struct {
	ID        string
	Name      string
	Folder    *string
	IsSystem  bool
	CreatedAt string
	UpdatedAt string
}

// ListProjects returns all projects
func (m *Manager) ListProjects() ([]*Project, error) {
	stored, err := m.store.ListProjects()
	if err != nil {
		return nil, err
	}

	projects := make([]*Project, len(stored))
	for i, sp := range stored {
		projects[i] = &Project{
			ID:        sp.ID,
			Name:      sp.Name,
			Folder:    sp.Folder,
			IsSystem:  sp.IsSystem,
			CreatedAt: sp.CreatedAt.Format("2006-01-02 15:04:05"),
			UpdatedAt: sp.UpdatedAt.Format("2006-01-02 15:04:05"),
		}
	}
	return projects, nil
}

// GetProject retrieves a project by ID
func (m *Manager) GetProject(id string) (*Project, error) {
	sp, err := m.store.GetProject(id)
	if err != nil {
		return nil, err
	}
	return &Project{
		ID:        sp.ID,
		Name:      sp.Name,
		Folder:    sp.Folder,
		IsSystem:  sp.IsSystem,
		CreatedAt: sp.CreatedAt.Format("2006-01-02 15:04:05"),
		UpdatedAt: sp.UpdatedAt.Format("2006-01-02 15:04:05"),
	}, nil
}

// SetSessionProject associates a session with a project
func (m *Manager) SetSessionProject(sessionID string, projectID *string) error {
	sess, err := m.Get(sessionID)
	if err != nil {
		return fmt.Errorf("session not found: %w", err)
	}

	sess.ProjectID = projectID
	return m.Save(sess)
}

// GetForDisplay leaves agent-only compression data in storage.
func (m *Manager) GetForDisplay(id string, includeMessages bool) (*Session, error) {
	if store, ok := m.store.(interface {
		GetSessionForDisplay(string, bool) (*storage.Session, error)
	}); ok {
		stored, err := store.GetSessionForDisplay(id, includeMessages)
		if err != nil {
			return nil, err
		}
		return m.fromStorage(stored), nil
	}
	return m.Get(id)
}

func (m *Manager) ListForDisplay(projectID string) ([]*Session, error) {
	if store, ok := m.store.(interface {
		ListSessionsForDisplay(string) ([]*storage.Session, error)
	}); ok {
		stored, err := store.ListSessionsForDisplay(projectID)
		if err != nil {
			return nil, err
		}
		sessions := make([]*Session, len(stored))
		for i, row := range stored {
			sessions[i] = m.fromStorage(row)
		}
		return sessions, nil
	}
	return m.List()
}

func (m *Manager) ListActiveForDisplay(projectID string) ([]*Session, error) {
	store, ok := m.store.(interface {
		ListActiveSessionsForDisplay(string) ([]*storage.Session, error)
	})
	if !ok {
		return m.ListForDisplay(projectID)
	}
	stored, err := store.ListActiveSessionsForDisplay(projectID)
	if err != nil {
		return nil, err
	}
	sessions := make([]*Session, len(stored))
	for i, row := range stored {
		sessions[i] = m.fromStorage(row)
	}
	return sessions, nil
}

// ListRelatedForDisplay reads only the parent and immediate children of a session.
func (m *Manager) ListRelatedForDisplay(projectID, sessionID string) ([]*Session, error) {
	if store, ok := m.store.(interface {
		ListRelatedSessionsForDisplay(string, string) ([]*storage.Session, error)
	}); ok {
		stored, err := store.ListRelatedSessionsForDisplay(projectID, sessionID)
		if err != nil {
			return nil, err
		}
		sessions := make([]*Session, len(stored))
		for i, row := range stored {
			sessions[i] = m.fromStorage(row)
		}
		return sessions, nil
	}
	rows, err := m.ListForDisplay(projectID)
	if err != nil {
		return nil, err
	}
	current, err := m.GetSummary(sessionID)
	if err != nil {
		return nil, err
	}
	var related []*Session
	for _, row := range rows {
		if (row.ParentID != nil && *row.ParentID == sessionID) || (current.ParentID != nil && row.ID == *current.ParentID) {
			related = append(related, row)
		}
	}
	return related, nil
}

func (m *Manager) GetPageForDisplay(id string, limit int, before string) (*Session, bool, error) {
	if store, ok := m.store.(interface {
		GetSessionPageForDisplay(string, int, string) (*storage.Session, bool, error)
	}); ok {
		row, more, err := store.GetSessionPageForDisplay(id, limit, before)
		if err != nil {
			return nil, false, err
		}
		return m.fromStorage(row), more, nil
	}
	row, err := m.GetForDisplay(id, true)
	return row, false, err
}

// PendingMessage is a user message queued while the session had an active run.
type PendingMessage struct {
	ID        string
	SessionID string
	Content   string
	Images    []ImageAttachment
	CreatedAt time.Time
}

func (m *Manager) LLMLatencySamples(sessionID string) ([]storage.LLMLatencySample, error) {
	store, ok := m.store.(storage.LLMLatencyStore)
	if !ok {
		return nil, nil
	}
	return store.ListLLMLatencySamples(sessionID)
}

func (m *Manager) pendingStore() (storage.PendingMessageStore, error) {
	ps, ok := m.store.(storage.PendingMessageStore)
	if !ok {
		return nil, fmt.Errorf("message queue is not supported by this storage backend")
	}
	return ps, nil
}

func (m *Manager) pendingFromStorage(raw *storage.PendingMessage) *PendingMessage {
	if raw == nil {
		return nil
	}
	out := &PendingMessage{ID: raw.ID, SessionID: raw.SessionID, Content: raw.Content, CreatedAt: raw.CreatedAt}
	if raw.Images != "" {
		_ = json.Unmarshal([]byte(raw.Images), &out.Images)
		for i := range out.Images {
			out.Images[i].Root = m.ImageRoot()
		}
	}
	return out
}

// QueuePendingMessage stores a message to be delivered after the active run finishes
// (or promoted into it later via TakePendingMessage). It never touches the transcript.
func (m *Manager) QueuePendingMessage(sessionID, content string, images []ImageAttachment) (*PendingMessage, error) {
	ps, err := m.pendingStore()
	if err != nil {
		return nil, err
	}
	if _, err := m.Get(sessionID); err != nil {
		return nil, fmt.Errorf("session not found: %w", err)
	}
	// Reuse the transcript boundary so queued attachments never enter SQLite inline.
	queued := &Session{ID: sessionID, Messages: []Message{{Images: append([]ImageAttachment(nil), images...)}}}
	if err := m.saveImages(queued); err != nil {
		return nil, err
	}
	images = queued.Messages[0].Images
	imagesJSON := ""
	if len(images) > 0 {
		raw, err := json.Marshal(images)
		if err != nil {
			return nil, err
		}
		imagesJSON = string(raw)
	}
	msg := &storage.PendingMessage{
		ID:        uuid.New().String(),
		SessionID: sessionID,
		Content:   content,
		Images:    imagesJSON,
		CreatedAt: time.Now(),
	}
	if err := ps.AddPendingMessage(msg); err != nil {
		return nil, err
	}
	return m.pendingFromStorage(msg), nil
}

func (m *Manager) ListPendingMessages(sessionID string) ([]*PendingMessage, error) {
	ps, err := m.pendingStore()
	if err != nil {
		return nil, err
	}
	raws, err := ps.ListPendingMessages(sessionID)
	if err != nil {
		return nil, err
	}
	out := make([]*PendingMessage, 0, len(raws))
	for _, raw := range raws {
		out = append(out, m.pendingFromStorage(raw))
	}
	return out, nil
}

func (m *Manager) UpdatePendingMessage(sessionID, id, content string) (bool, error) {
	ps, err := m.pendingStore()
	if err != nil {
		return false, err
	}
	return ps.UpdatePendingMessageContent(sessionID, id, content)
}

// TakePendingMessage removes one queued message and returns it (nil when already gone).
func (m *Manager) TakePendingMessage(sessionID, id string) (*PendingMessage, error) {
	ps, err := m.pendingStore()
	if err != nil {
		return nil, err
	}
	raw, err := ps.TakePendingMessage(sessionID, id)
	return m.pendingFromStorage(raw), err
}

// TakeNextPendingMessage removes and returns the oldest queued message (nil when empty).
func (m *Manager) TakeNextPendingMessage(sessionID string) (*PendingMessage, error) {
	ps, err := m.pendingStore()
	if err != nil {
		return nil, err
	}
	raw, err := ps.TakeNextPendingMessage(sessionID)
	return m.pendingFromStorage(raw), err
}
