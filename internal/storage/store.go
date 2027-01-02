package storage

import (
	"encoding/json"
	"time"
)

// Session represents a stored session (storage layer copy to avoid import cycle)
type Session struct {
	ID            string
	AgentID       string
	ParentID      *string
	JobID         *string // Associated recurring job (nil for regular sessions)
	ProjectID     *string // Associated project (nil for ungrouped sessions)
	Title         string
	Summary       string // Concise one-sentence label for dense session lists.
	Status        string
	Messages      []Message
	Metadata      map[string]interface{}
	TaskProgress  string // Temporary task planning and progress tracking
	ToolCallCount int
	CreatedAt     time.Time
	UpdatedAt     time.Time

	// Messages holds only part of the transcript (lists, summaries, pages), so a
	// save must not treat absent messages as removed.
	MessagesPartial bool

	// Copy the frozen prefix in the session-save transaction, without loading it.
	SystemPromptSnapshotSourceID string
}

// Message represents a stored message
type Message struct {
	ID          string
	Role        string
	Content     string
	ToolCalls   json.RawMessage
	ToolResults json.RawMessage
	Metadata    map[string]interface{}
	Timestamp   time.Time
}

// SessionTemplate stores reusable text for pre-filling new session prompts.
type SessionTemplate struct {
	ID        string
	Name      string
	Content   string
	AgentID   string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// RecurringJob represents a scheduled recurring job
type RecurringJob struct {
	ID               string
	ProjectID        *string // Optional project this job is tied to
	Name             string
	ScheduleHuman    string // Human-readable schedule (e.g., "every Monday at 9am")
	ScheduleCron     string // Parsed cron expression (e.g., "0 9 * * 1")
	TaskPrompt       string // The actual task instructions for the agent
	TaskPromptSource string // "text" | "file"
	TaskPromptFile   string // Absolute path when TaskPromptSource is "file"
	RunTarget        string // "agent"; legacy values remain unsupported
	LaunchAgentID    string
	LaunchAgentName  string
	LaunchAgentRun   string // host | docker
	UnifiedAgentID   string
	DockerAgentID    string
	LLMProvider      string // Optional provider override for this job
	LLMModel         string // Optional model override for host-agent runs
	QueueSerial      bool   // Run sessions through the serial per-project queue instead of starting immediately
	QueueName        string // Named queue (pipeline) inside the project; empty = default project queue
	GateTool         string // Optional read-only fetch tool (e.g. gmail_query) run before the LLM; empty disables the Jev gate
	GateParams       string // JSON params for GateTool
	GateQuestion     string // Optional Jev noul question; defaults to the job task prompt

	IgnoreResourceLimits bool // Start the run even while CPU/RAM/GPU limits block; session, project and queue limits still apply
	// Event trigger ("hook"): TriggerType "webhook" runs on inbound events instead of the cron schedule.
	TriggerType          string // "schedule" (default) | "webhook"
	TriggerSource        string // "github" | "bitbucket" | "circleci" | "generic" (any webhook) | "agent" (local session events)
	TriggerEvents        string // Comma-separated normalized (ci_failed) or raw (workflow_run) event types; empty = any
	TriggerBranches      string // Comma-separated branch globs; empty = any
	TriggerCondition     string // Optional plain-text condition checked by Jev against the event
	TriggerRepository    string // Repository URL or owner/name this hook watches; empty = any
	TriggerAgentID       string // Agent whose sessions this hook watches; empty = any
	TriggerJobID         string // Loop or hook whose sessions this hook watches; empty = any
	TriggerRepeatDelay   int    // Agent-source hook: seconds before it runs again after its own session finishes; 0 = off
	WebhookEndpointID    string // Square webhook endpoint relaying events to this hook
	WebhookURL           string // Public Square URL (includes ?secret=) to paste into the provider
	WebhookSigningSecret string // HMAC secret for X-Hub-Signature(-256) verification
	Enabled              bool
	LastRunAt            *time.Time
	NextRunAt            *time.Time
	QuotaWaitUntil       *time.Time // set while the job is deferred until its provider quota resets
	QuotaWaitProvider    string
	Position             int
	CreatedAt            time.Time
	UpdatedAt            time.Time
}

// JobExecution represents a single execution of a recurring job
type JobExecution struct {
	ID         string
	JobID      string
	SessionID  string // Reference to the agent session created for this execution
	Status     string // "running", "success", "failed", "skipped" (Jev gate found nothing actionable), "waiting_quota"
	Output     string // Summary of what the agent did
	Error      string // Error message if failed
	StartedAt  time.Time
	FinishedAt *time.Time
}

// Integration represents an external channel integration configuration.
type Integration struct {
	ID       string
	Provider string
	Name     string
	Mode     string // "notify_only" | "duplex"
	Enabled  bool
	Config   map[string]string
	// ProjectID binds the integration to one project; "" means global.
	ProjectID string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// LeonardoGeneration tracks a legacy async Leonardo image generation request.
// The current leonardo_generate_image tool polls the Leonardo API synchronously
// and no longer writes to this table.
type LeonardoGeneration struct {
	ID            string
	SessionID     string
	ToolCallID    string
	IntegrationID string
	GenerationID  string
	Status        string // "pending" | "completed" | "failed"
	Prompt        string
	RequestJSON   string
	ResponseJSON  string
	Error         string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// MCPServer represents a configured MCP server endpoint.
type MCPServer struct {
	ID                  string
	ProjectID           *string
	Name                string
	Transport           string // "stdio" | "http"
	Enabled             bool
	Config              map[string]string
	LastTestAt          *time.Time
	LastTestSuccess     *bool
	LastTestMessage     string
	LastEstimatedTokens *int
	LastToolCount       *int
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

// AgentDefinitionRecord stores a unified agent definition (YAML) as a local
// installation. Saved sub_agents are also converted to Docker definitions at
// execution/export time; this table holds imported docker/remote definitions
// and their machine-specific bindings.
type AgentDefinitionRecord struct {
	ID             string
	Name           string
	Runtime        string // "docker" | "remote"
	ProjectID      *string
	DefinitionYAML string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// SubAgent represents a reusable sub-agent configuration.
type SubAgent struct {
	ID                string
	Name              string
	ProjectID         *string  // Optional project this sub-agent is tied to
	Provider          string   // LLM provider type (e.g., "anthropic", "openai")
	Model             string   // Optional model override
	EnabledTools      []string // Tool names to enable (empty = all tools)
	InstructionBlocks string   // JSON-encoded instruction blocks array
	// ProjectIntegrationsOnly limits integration tools to the agent's project
	// integrations, hiding global ones.
	ProjectIntegrationsOnly bool
	CreatedAt               time.Time
	UpdatedAt               time.Time
}

// Project represents a session grouping container optionally tied to a folder.
type Project struct {
	ID          string
	Name        string
	Folder      *string           // Single optional folder path
	Settings    map[string]string // Project-scoped settings, such as project-only system prompt blocks.
	URLPatterns []string          // URLPattern-compatible absolute patterns used by browser extensions for project auto-detection.
	IsSystem    bool              // System projects (Body, Soul) cannot be deleted
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// ProjectPRDescription stores an editable pull request description for a project branch comparison.
type ProjectPRDescription struct {
	ProjectID  string
	RepoPath   string
	Branch     string
	BaseBranch string
	Content    string
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// ProjectTestCache stores branch-scoped test and coverage API results.
type ProjectTestCache struct {
	ProjectID            string
	RepoPath             string
	Branch               string
	BaseBranch           string
	ScopeHash            string
	TestResponseJSON     string
	CoverageResponseJSON string
	CreatedAt            time.Time
	UpdatedAt            time.Time
}

type ProjectDatabase struct {
	ID          string
	ProjectID   string
	Name        string
	Engine      string // postgres, mysql, sqlite, redis, elasticsearch
	DSN         string
	Environment string
	IsReadOnly  bool
	Schema      string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// Store defines the interface for session storage
type Store interface {
	// Session operations
	SaveSession(sess *Session) error
	GetSession(id string) (*Session, error)
	GetSessionSummary(id string) (*Session, error)
	ListSessions() ([]*Session, error) // Returns only non-job sessions
	SearchSessionDialogues(query, projectID string) ([]string, error)
	ListSessionsByJob(jobID string) ([]*Session, error) // Returns sessions for a specific job
	DeleteSession(id string) error

	// Session template operations
	SaveSessionTemplate(template *SessionTemplate) error
	GetSessionTemplate(id string) (*SessionTemplate, error)
	ListSessionTemplates() ([]*SessionTemplate, error)
	DeleteSessionTemplate(id string) error

	// Project operations
	SaveProject(project *Project) error
	GetProject(id string) (*Project, error)
	ListProjects() ([]*Project, error)
	DeleteProject(id string) error
	SaveProjectPRDescription(description *ProjectPRDescription) error
	GetProjectPRDescription(projectID string, repoPath string, branch string, baseBranch string) (*ProjectPRDescription, error)
	SaveProjectTestCache(cache *ProjectTestCache) error
	GetProjectTestCache(projectID string, repoPath string, branch string, baseBranch string, scopeHash string) (*ProjectTestCache, error)
	CreateSessionWorktree(wt *SessionWorktree) error
	GetSessionWorktree(sessionID string) (*SessionWorktree, error)
	ListSessionWorktrees() (map[string]*SessionWorktree, error)
	DeleteSessionWorktree(sessionID string) error
	JoinSessionWorktree(sessionID string, ownerSessionID string) error
	ListSessionWorktreeJoins() (map[string]string, error)

	// Project task operations. Every operation requires an explicit project scope.
	CreateTask(projectID string, input TaskCreate) (*Task, error)
	ListTasks(projectID string) ([]*Task, error)
	GetTask(projectID string, taskRef string) (*Task, error)
	UpdateTask(projectID string, taskRef string, update TaskUpdate) (*Task, error)
	DeleteTask(projectID string, taskRef string) error

	// Recurring job operations
	SaveJob(job *RecurringJob) error
	// UpdateExistingJob updates an existing job and returns false when the row is gone.
	// Post-run schedule updates must use this so a deleted loop is not re-inserted.
	UpdateExistingJob(job *RecurringJob) (bool, error)
	GetJob(id string) (*RecurringJob, error)
	ListJobs() ([]*RecurringJob, error)
	DeleteJob(id string) error
	SaveJobOrder(projectID string, jobIDs []string) error
	// DetachQueuesFromJobs clears queue bindings of a project's loops whose queue is not in keep.
	DetachQueuesFromJobs(projectID string, keep []string) (int64, error)
	GetDueJobs(now time.Time) ([]*RecurringJob, error)

	// Job execution operations
	SaveJobExecution(exec *JobExecution) error
	GetJobExecution(id string) (*JobExecution, error)
	ListJobExecutions(jobID string, limit int) ([]*JobExecution, error)

	// Settings operations
	GetSettings() (map[string]string, error)
	SaveSettings(settings map[string]string) error

	// Integrations operations
	SaveIntegration(integration *Integration) error
	GetIntegration(id string) (*Integration, error)
	ListIntegrations() ([]*Integration, error)
	DeleteIntegration(id string) error

	// Leonardo async image generation operations
	SaveLeonardoGeneration(generation *LeonardoGeneration) error
	GetLeonardoGenerationByGenerationID(generationID string) (*LeonardoGeneration, error)
	ClaimLeonardoGenerationByGenerationID(generationID string, fromStatus string, toStatus string) (*LeonardoGeneration, bool, error)

	// MCP server operations
	SaveMCPServer(server *MCPServer) error
	GetMCPServer(id string) (*MCPServer, error)
	ListMCPServers() ([]*MCPServer, error)
	DeleteMCPServer(id string) error

	// Sub-agent operations
	SaveSubAgent(sa *SubAgent) error
	GetSubAgent(id string) (*SubAgent, error)
	ListSubAgents() ([]*SubAgent, error)
	DeleteSubAgent(id string) error

	// Stored unified agent definition operations
	SaveAgentDefinition(def *AgentDefinitionRecord) error
	GetAgentDefinition(id string) (*AgentDefinitionRecord, error)
	ListAgentDefinitions() ([]*AgentDefinitionRecord, error)
	DeleteAgentDefinition(id string) error

	// Project Database operations
	SaveProjectDatabase(db *ProjectDatabase) error
	GetProjectDatabase(id string) (*ProjectDatabase, error)
	ListProjectDatabases(projectID string) ([]*ProjectDatabase, error)
	DeleteProjectDatabase(id string) error

	// Close closes the store
	Close() error
}
