package http

import (
	"strings"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/speechcache"
	"github.com/A2gent/brute/internal/storage"
	"github.com/A2gent/brute/internal/tools"
)

func TestBuildSystemPromptForSessionStableAcrossTime(t *testing.T) {
	store, err := storage.NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	manager := session.NewManager(store)
	server := NewServer(config.DefaultConfig(), nil, tools.NewManager("."), manager, store, speechcache.New(0), 0)
	sess, err := manager.Create("build")
	if err != nil {
		t.Fatal(err)
	}
	sess.CreatedAt = sess.CreatedAt.In(time.FixedZone("local", 3*60*60))
	first, err := server.buildSystemPromptForSession(sess)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(first, "- Session created at: "+sess.CreatedAt.UTC().Format(time.RFC3339)) {
		t.Errorf("expected immutable session creation time in UTC")
	}
	if strings.Contains(first, "- Current time:") {
		t.Errorf("system prompt must not claim to contain the current time")
	}

	// Cross a wall-clock second to catch time.Now() even when a snapshot is rebuilt.
	time.Sleep(1100 * time.Millisecond)
	reloaded, err := manager.Get(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if second, err := server.buildSystemPromptForSession(reloaded); err != nil || first != second {
		t.Fatal("persisted snapshot changed across turns")
	}
	if rebuilt := server.composeSystemPromptSnapshot(reloaded).CombinedPrompt; first != rebuilt {
		t.Fatalf("recomposed prompt changed across time for the same session\nfirst: %s\nrebuilt: %s", first, rebuilt)
	}
}

func TestEnvironmentContextWithoutSessionOmitsTime(t *testing.T) {
	server := &Server{config: config.DefaultConfig()}
	for _, sess := range []*session.Session{nil, {}} {
		content, _ := server.resolveEnvironmentContextSection(sess)
		if strings.Contains(content, "time:") || strings.Contains(content, "Session created at:") {
			t.Fatal("missing creation time must not fall back to the wall clock")
		}
	}
}

func TestEnvironmentContextListsConfiguredProjectDatabases(t *testing.T) {
	store, err := storage.NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	now := time.Now()
	projectID := "project-db"
	if err := store.SaveProject(&storage.Project{ID: projectID, Name: "DB Project", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	server := NewServer(config.DefaultConfig(), nil, tools.NewManager("."), session.NewManager(store), store, speechcache.New(0), 0)
	sess := &session.Session{ProjectID: &projectID, CreatedAt: now}

	if empty := server.resolveProjectDatabasesSection(sess); empty != "" {
		t.Fatalf("project without databases must not list a database section:\n%s", empty)
	}

	secret := "postgres://user:super-secret@localhost/app"
	if err := store.SaveProjectDatabase(&storage.ProjectDatabase{
		ID: "db-1", ProjectID: projectID, Name: "orders", Engine: "postgres",
		DSN: secret, Environment: "staging", IsReadOnly: true,
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	content := server.resolveProjectDatabasesSection(sess)
	for _, want := range []string{"Configured Project Databases:", "Name: orders", "Environment: staging", "Engine: postgres", "(Read-only)"} {
		if !strings.Contains(content, want) {
			t.Fatalf("database section missing %q:\n%s", want, content)
		}
	}
	if strings.Contains(content, secret) || strings.Contains(content, "super-secret") {
		t.Fatal("database section must not include the database DSN")
	}
	if environment, _ := server.resolveEnvironmentContextSection(sess); strings.Contains(environment, "Configured Project Databases:") {
		t.Fatalf("database list must stay out of the session-layer environment context:\n%s", environment)
	}

	settings := map[string]string{}
	withSQL := server.composeSystemPromptSnapshotForTools(sess, settings, newPromptToolSet(promptDefs("read", "sql_query"), false))
	block := snapshotBlockOfType(withSQL, projectDatabasesBlockType)
	if block == nil || !strings.Contains(withSQL.CombinedPrompt, "Name: orders") || block.EstimatedTokens != estimateTokensApprox(content) {
		t.Fatalf("sql_query run must list databases with their own token estimate: %+v", block)
	}
	withoutSQL := server.composeSystemPromptSnapshotForTools(sess, settings, newPromptToolSet(promptDefs("read"), false))
	if snapshotBlockOfType(withoutSQL, projectDatabasesBlockType) != nil || strings.Contains(withoutSQL.CombinedPrompt, "Configured Project Databases:") {
		t.Fatalf("database list must follow the sql_query tool:\n%s", withoutSQL.CombinedPrompt)
	}
}

func snapshotBlockOfType(snapshot *systemPromptSnapshot, blockType string) *systemPromptBlockSnapshot {
	for i := range snapshot.Blocks {
		if snapshot.Blocks[i].Type == blockType {
			return &snapshot.Blocks[i]
		}
	}
	return nil
}

func TestEnvironmentContextPointsToAutoRouterRules(t *testing.T) {
	cfg := config.DefaultConfig()
	server := &Server{config: cfg}
	if content := server.resolveRouterRulesSection(); content != "" {
		t.Fatal("hint must be omitted while the router is not configured")
	}
	cfg.Providers[string(config.ProviderAutoRouter)] = config.Provider{RouterProvider: "lmstudio"}
	content := server.resolveRouterRulesSection()
	for _, want := range []string{config.GetConfigPath(), "providers.automatic_router.router_rules", "/providers/automatic_router"} {
		if !strings.Contains(content, want) {
			t.Fatalf("router rules section missing %q:\n%s", want, content)
		}
	}
}

func TestPromptFieldsLessDeterministicTies(t *testing.T) {
	cases := []struct{ left, right []string }{
		{[]string{"A", "x"}, []string{"a", "x"}},
		{[]string{"a", "b|c"}, []string{"a|b", "c"}},
		{[]string{"server", "stdio", "global", "1", "10"}, []string{"server", "stdio", "project", "1", "10"}},
	}
	for _, tc := range cases {
		if !promptFieldsLess(tc.left, tc.right) || promptFieldsLess(tc.right, tc.left) {
			t.Errorf("unstable ordering for %q and %q", tc.left, tc.right)
		}
	}
	if promptFieldsLess([]string{"same"}, []string{"same"}) {
		t.Fatal("identical fields must compare equal")
	}
}

func TestBuildSystemPromptPreservesLegacySnapshot(t *testing.T) {
	store, err := storage.NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	manager := session.NewManager(store)
	server := NewServer(config.DefaultConfig(), nil, tools.NewManager("."), manager, store, speechcache.New(0), 0)
	sess, err := manager.Create("build")
	if err != nil {
		t.Fatal(err)
	}
	legacy := "Environment context:\n- Current time: 2026-10-14T18:33:24+03:00 (Local)"
	attachSessionSystemPromptSnapshot(sess, &systemPromptSnapshot{BasePrompt: "Legacy", CombinedPrompt: legacy})
	if got, err := server.buildSystemPromptForSession(sess); err != nil || got != legacy {
		t.Fatal("legacy snapshot migration would invalidate an existing cached prefix")
	}
}
