- Discover HTTP routes before querying the live API: Brute serves `/sessions` and `/integrations`, not `/api/...`. Bound live diagnostics to selected non-secret fields; full session metadata includes large prompt snapshots. Do not run content_search against individual files; its path must be a directory.
- Discover filenames before batch reads and keep output scoped; a guessed filename can fail a whole shell batch and oversized combined reads hide useful context.
- Bound contexts/retries in negative HTTP tests: Config defaults to three LLM retries, so a small blocking request-capture channel can deadlock a repeated-failure fixture. Reset reused JSON capture maps between requests; decoding does not clear absent keys. Flex fallback must run before generic same-tier retries. Discover current OpenAI model slugs before fetching docs; GPT-6 variants have different effort limits.
- Exact string replacements fail if they contain even one whitespace character not present in the target. Re-read the fragment and copy it verbatim, or use a line-range edit.
- Before delegating edits, check the agent workspace mount mode: read-only agents can review or propose patches but cannot implement them. Use a writable coding agent or apply the reviewed patch locally.
- Scope file discovery to the component repository and verify files/recipes exist before reading them; this workspace root is not a Git repository.
- Discover component repositories and source filenames before Git commands or reads; the workspace root is not a Git worktree and tool interfaces live in `internal/tools/manager.go`, not `tool.go`. Verify delegated compression claims against actual request construction and nested tool outputs.
- If a task-board ref renders with replacement characters and update/get fails, find the task by title or tag before trying an update; do not assume the displayed ref is a usable identifier.
# Playbook
- Cursor provider usage UNAVAILABLE with GetCurrentPeriodUsage 401 usually means Brute is using a stale imported OAuth token from `config.json` while the live `agent login` token in macOS keychain still works. Prefer keychain/session token for usage fetches and resync stored OAuth when the platform token changes. For included-usage UI, use `planUsage.totalPercentUsed` for the bar and summary; `displayMessage` can disagree and Auto/API sub-buckets should not be shown as separate limits.
- If CI job logs require GitHub authentication and `gh` is unavailable, inspect public Actions job step timestamps through the GitHub API, then profile locally; avoid claiming unverified cache-hit status or CI speedups.
- On a locally downloaded Go toolchain missing `pkg/tool/*/covdata`, a full `go test -coverprofile ./...` may fail only for packages without tests; verify coverage on tested packages and run the full suite without coverage before attributing the failure to project code.

- Before delegating repository analysis, verify the selected agent is bound to the current project and can see the expected source tree under `/workspace`.
- Before exact string replacement, read the target fragment and preserve its current tabs, spaces, and alignment.
- When `storage.Store` gains methods, update every hand-rolled test stub (`memStore` and similar) in the same change; add `var _ storage.Store = (*stub)(nil)` so compile fails early.
- For test-fix sessions, first run `go test ./...` without cache assumptions on packages that failed to compile; interface drift often surfaces as `[build failed]` before any assertion runs.
- Git hooks that run `go test` must unset `GIT_DIR`/`GIT_INDEX_FILE`/`GIT_WORK_TREE` (and related) before tests; otherwise nested fixture repos inherit the outer commit index and fail with `invalid object` / `Error building trees`.
- When a Docker sub-agent itself reproduces a provider bootstrap bug, expect delegation to fail before task execution; use the failure as manual reproduction evidence, then perform repository analysis locally until the bootstrap path is fixed.
- Run Git commands from the actual component repository (for example `brute/`), not from the multi-component project container root.
- Before inserting at a numbered line, confirm the current file length and that the line is outside any open function; use append or an exact structural replacement when placement is not safely known.
- If delegation fails with a provider fallback configuration error, do not retry blindly; continue the scoped investigation locally and record the infrastructure failure separately from repository test results.
- A Go auto-toolchain may report `go: no such tool "covdata"` only for coverage runs of packages without test files; verify plain and race tests separately before changing repository code.
- A non-fast-forward push requires fetching and rebasing the local commits onto the updated remote branch before retrying the push.
- Git `--numstat --find-renames` prints `prefix/{old => new}suffix`. Parsing only the right-hand side drops the shared prefix, so merge with `--name-status` fails and the file looks like a plain `M`. Expand the brace form to the destination path and keep `old_path`.
- Python snippets executed with `python -c` must use `True`/`False`. JSON `true`/`false` is a runtime NameError, and Go fakes that return `{"ok":true}` will not catch it. Execute the real script against a stub package. On macOS, `python3` may be 3.9; prefer `python3.11+` for 3.10+ probes.
- Brute pre-commit/pre-push run `go test -race ./...` in the developer shell. Unset `AAGENT_TTS_ENGINE` before those hooks; ambient local TTS settings make `speech_completion_test.go` call a real engine instead of the fake tool.
- `TestHandleGetSessionApprovalReturnsMultiQuestionDTO` failing on `TempDir RemoveAll: directory not empty` is an open SQLite WAL plus a leftover `approvalBroker.Request` goroutine. Close the store in `newBruteHTTPProxyTestServer` and wait for `t.Context()`-canceled Request goroutines before cleanup. Do not treat a retry as the fix.
- When `local-speech-mlx.py` gains a TTS flag, add the same optional argument to every inline `fake-local-speech-mlx.py` (`speechengine_test.go`, `mlx_tts_test.go`, `stt_test.go`). Argparse rejects unknown flags, so `TestSynthesizeWithLanguageQwenRussian` and `TestQwen3TTSToolExecute` fail on `--instruct` even though the real helper already accepts it.
- A stale `caesar/test_output.log` is not current brute status. Re-run `go test` in `brute/` before changing code. Coverage (`-coverprofile`) is the command that surfaces the TempDir flake more often than a cached `go test ./...`.
- Public GitHub Actions pages expose only failure annotations, not private job logs; when `gh` or admin credentials are unavailable, reproduce the workflow in a Linux container with `CI=true` and `GITHUB_ACTIONS=true` rather than inferring the failure from the final exit code.
- Long container test commands can outlive the tool's call timeout and lose their final output; run them detached with log and exit-code files, then inspect those files before claiming success.
- Check the storage interface before setting fixture options: `storage.Store` exposes `SaveSettings(map[string]string)`, not `SetSetting`.

- Preview status must inspect both Chrome product and User-Agent: headless Chrome may report the ordinary Chrome product string. Keep target lifecycle waits scoped per target and cancellation-aware.
- When splitting Go tests into a new file, carry over the imports used by that fragment and compile the focused package immediately.
- A real headless Chrome smoke check found no initial screencast frame within four seconds on an already-loaded static page with everyNthFrame=2. Preserve explicit protocol parameters, report this limitation, and investigate a read-only initial snapshot without resizing the viewport.
- Docker delegation tests that use a fake OpenAI provider must clear both `A2GENT_PARENT_PROXY_URL` and `OPENAI_BASE_URL` with `t.Setenv`; either inherited override redirects requests away from the fixture. If unrelated staged code prevents package compilation, leave it untouched and report any explicit-file test exclusion.

## Jev classify tool
- Locate the component repository before Git commands; the multi-component workspace root has no Git metadata.
- Discover file paths before reads and avoid optional-path shell probes that hide useful output behind a nonzero exit.
- Verify agent research against current API docs: System One score now uses an ordered criteria array, not a levels field; noul does not expose separate confidence.
- Conditional tools must refresh credentials after settings changes. Test integrations through HTTP validation, not only direct database inserts.
- Reject special file descriptors without blocking: a FIFO can hang in os.Open before IsRegular checks or context timeout handling.
- Before removing a tool-local constant, search package-wide users: maxOutputSize in bash.go is also used by code_execution.go.
- Read-cache references need outgoing-request validation after compaction, not just cache invalidation. Keep a recovery snapshot in non-model metadata and strip it from parallel JSON; a result can be compacted between emitting a stub and sending the next request.
- Long full-suite validation can outlive the parallel wrapper's 90-second limit. Use a direct bash call or inspect the completed log before claiming a timeout or rerunning tests. Concurrent test-first edits may temporarily break unrelated package compilation; verify the scoped patch against HEAD.
- During concurrent edits, shared test failures can be transient incomplete code. Re-read the current diff and run focused tests instead of overwriting the other session's files. Run lengthy suites detached with explicit exit files; a tool timeout is not a test result.

## Jev browser_act loop
- Verify third-party API shapes with `go doc` before writing code against them: `gson.JSON.Unmarshal` fails with "value has been parsed" on a value rod already decoded, so `MarshalJSON()` then `json.Unmarshal` is the working path for `page.Eval` results.
- Widening a shared struct field to `any` (jev `SystemOneRequest.State`, `Question.Instructions`) compiles for all string callers but breaks test assertions that use `len`/`strings` on the field. Add `StateString()`/`InstructionsString()` helpers and update only the tests that decode into the real type - a blanket sed also hits tests that declare their own local struct.
- A JS freshness marker must not be captured in a closure on `window`. Closing over the observation's own text/actions makes every later check compare equal; re-run the whole snapshot and read only `.marker`.
- Mutation-check guard tests before trusting them: a `sed` pattern that does not match silently leaves the code unmutated, so the test passes for the wrong reason. Confirm the mutation applied (grep for it) before reading the result.
- Reuse the registered `browser_chrome` instance via `manager.Get("browser_chrome")` rather than constructing a second one; the operation gate is per-instance, so a fresh instance would not serialize against plain browser calls.

## Jev web relevance
- Classifier candidates must fit the state budget in full; a high-confidence verdict on a partial preview cannot justify dropping unseen text.
- Preserve native search boundaries before formatting: snippets can forge numbered headings and URL lines.
- Credential guards must include OAuth, sensitive secrets and credential-bearing environment overrides; failed inventory refresh must replace stale clients with a no-egress fallback.
- Reject malformed UTF-8 before section splitting to guarantee progress, and inspect complete source inputs for secrets before truncation.
- A delegated benchmark prepared before the implementation exists is only a reference renderer. Replace it with the production wrapper and regenerate measurements before reporting savings.
- Scope scripted text replacements to an exact declaration; replacing a field fragment globally can also corrupt function parameter lists. Compile the focused package immediately after structural edits.
- macOS BSD sed needs `sed -i ""`; a bare `sed -i` fails silently in a pipeline and the "mutated" run is really the original. Use python or perl for in-place edits and grep to confirm.
- Read the workspace AGENTS.md before initial Git commands: `/Users/artjomkurapov/git/a2gent` is a multi-component workspace, and Git commands must run in a component repository.
- Linked-context `Truncated` marks the final prompt cap, not every section cap. Tests for image preservation should assert the text length and untouched image bytes rather than require this flag for oversized original messages.
- The read-only dev-code-reviewer container may lack Go. Treat its result as static review and run build, vet, and race tests on the host.
- Leonardo v2 can return HTTP 200 with a JSON array of API errors. Check extensions.statusCode/code before reading generationId or polling; validation details.message and top-level billing messages carry the actionable cause. Confirm model dimensions against live API validation, not stale mock fixtures.
- A bounded full-suite command that times out is not a passing check. Preserve its log, report incomplete verification, and ask whether to rerun with a longer budget rather than bypassing commit hooks.
- Claude CLI applies MCP_TOOL_TIMEOUT to every MCP tool, including delegate_to_agent. Brute sets it to 10 min; longer delegations and media tools fail with "The operation timed out." while the work continues; long-running tools must return a resumable handle (see meshy_generate_3d task_id) instead of blocking.
- `MCP server "a2gent" connection closed before the tool call was answered` is not a bridge timeout. Check the Brute log for `exit status 143` at the same second: on 2026-12-23 04:02:35 an external SIGTERM killed every Claude CLI process at once, and call durations (176-749s) only showed when each wait had started. A real client timeout says `timed out after 600s`. Durations of 2x or 3x 538s are parallel MCP calls the CLI ran one after another.

- `delegate_to_agent` reviews of a multi-file diff can exceed the 300s MCP idle timeout and return nothing. Give the reviewer a narrow scope (a few files, specific questions) or start it before long local validations, and budget for self-review if it times out.
- Read workspace conventions before exploration; restrict discovery to the component instead of running `find ..`, which traverses unrelated repositories and dependency trees and can time out.
- Claude CLI's `read` capability expands to `Glob,Grep,LS,Read`; tests of persistent transport must preserve the existing mapping instead of assuming a single native Read permission.
- Persistent CLI reuse must fingerprint a stable MCP config generation, not only hook presence. A failed bridge hook must fall back before sending input, rather than cache a bridge-less process; do not replay submitted turns because tools may already have side effects.

- Read workspace AGENTS.md before Git discovery; this workspace root is not a repository. Discover concrete filenames before using shell globs in rg.
- Before exploratory commands, read workspace conventions and discover exact filenames; guessed Makefiles/provider helpers and unbounded workspace find waste tool calls. Brute is its own repository and uses justfile.
- Transition request sizing must include system/tool definitions, not just history. Use realistic target windows in tests. Verify stream-local declarations after scripted insertion; fallback tracks progress with hasStreamContent, not a guessed variable name.

- In a shared worktree, distinguish another session's red-phase tests from provenance failures; validate owned patches in an isolated HEAD export before claiming component-wide success. Build typed stream fixtures with all required payload fields.
- For scripted switch edits, anchor on the factory's client constructor, not the first provider case (credential switches use the same labels). Check the diff and compile every touched entry point, including `cmd/aagent`.
- Session persistence tests should use `session.NewManager(store).Get(id)` for a reload; `session.Manager` has no `Load` method.
- A provider transport migration must update all existing factory-based HTTP mocks to the new endpoint, streaming event shape, and token-cap field; otherwise unrelated-looking chat/queue/summary tests fail.
- A configured reviewer may be unavailable when its Docker image is missing. Record the failed review as unavailable, inspect changes locally, and do not treat infrastructure failure as approval.
- Responses content should preserve provider whitespace just like Chat Completions; trimming transport output breaks callers that require complete generated text.
- When a hook fails intermittently, reproduce the named test repeatedly on a clean `git archive HEAD` before changing task code. SQLite history currently sorts by `(timestamp,rowid)`; equal microsecond timestamps can reorder messages across serialization. Track that baseline defect separately and never bypass hooks.
- Use `delegate_to_agent` for built-in reviewer IDs; the legacy subagent alias may not resolve them. Docker review also requires a local `a2gent-brute:latest` image; missing-image/pull-denied is an unavailable review, not approval.
- Prompt-cache totals include the first cold request. Inspect per-turn cached/input usage before diagnosing prefix churn; admission compression can change retrieval instructions even when the retrieval tool is registered from turn one.
- A paid live benchmark can fail its exact-call-count assertion when the model repeats a lookup despite returning the right answer. Preserve the failed run, report the invalid workflow, and rerun rather than treating its aggregate as a comparable result.
- The prompt-cache audit's Docker review could not start because `a2gent-brute:latest` was unavailable. Treat this as an unavailable review, not a code finding; keep targeted race tests and a local diff review explicit.
- Full-suite validation of a git archive needs an initialized Git repository: hook regression tests call git rev-parse. Run long validation/publish commands directly, not inside the parallel wrapper, whose 90-second cap overrides nested bash timeouts.
- The Bitbucket PR feature's independent review could not start: `a2gent-brute:latest` was missing and Docker pull was denied. Report review as unavailable, not approved; rely on explicit local review and tests.
- Build httptest fixtures from the provider docs example response, not from memory: Bitbucket effective-default-reviewers wraps each account in `user`, and a flat-user fixture let a broken parser pass green.
- MLX helpers can exit 1 with the real JSON error on stdout and only Hugging Face progress on stderr. Inspect both streams before diagnosing model download failure; progress at 100% is not itself an error. Keep log searches anchored to actual log records so tool transcript echoes do not swamp diagnostics.
- Full speech tests in a shared worktree may exercise other sessions' staged normalization changes. Reproduce those failures separately, leave their files untouched, and initialize Git before validating an archived clean snapshot because hook tests invoke `git rev-parse`.
- Arithmetic speech normalization must preserve slash-separated dates before matching division; test both dates and numeric division so a new operator rule does not regress path/date handling.
- A test-fix review could not start because the reviewer Docker image `a2gent-brute:latest` was missing and registry access was denied; report review as unavailable and perform explicit local review and validation.
- When replacing a Go test function, replace the full function body rather than only its declaration; run `gofmt` before tests to catch leftover body fragments.
- Read workspace instructions before Git discovery: the workspace root is not a repository. Verify filenames with `file_search` instead of guessing singular/plural names before reads. Complete function-signature edits atomically before concurrent validation reads them.
- `image_inline` can contain only a path and a provider size limit. Normalize only real base64/URL payloads; otherwise preserve the provider metadata and test that path-only images are not replaced by empty attachments.
- `content_search.path` must be a directory (its index root), not a filename. For a single file use `grep` with the containing directory and an include pattern, or read a bounded range.
- Image attachment persistence uses `metadataWithImages` in `internal/session/session.go`; update this serializer when adding reference fields. An in-memory roundtrip alone misses dropped paths and checksums, so assert raw persisted metadata and reload it in tests.
- `Session.MarkMessageChanged` is the dirty-tracking API; inspect existing methods before calling a guessed name.
- `deletedSubtree` intentionally returns nothing without a change listener. Attachment cleanup must query the session tree independently, and deletion tests must cover a manager with no listener.

- In a shared worktree, validate hook failures separately from task changes; never bypass hooks to hide unrelated failures. Frontend pre-push test runners can crash despite a prior passing suite; retain the log and retry explicitly.
- When committing a subset via a temporary `GIT_INDEX_FILE`, build it immediately before committing and verify `HEAD` did not move (`git rev-parse HEAD` before read-tree and after commit, then `git show --stat HEAD`). A concurrent commit in between makes the temp-index tree silently revert it. Prefer `read-tree HEAD` + `git diff <base> <mine> -- files | git apply --cached` + `commit-tree` + `update-ref HEAD <new> <old>`; then `git reset HEAD -- <files>` in the real index so it does not stage reverts.

- Catalog row events may deduplicate metadata-only updates when updated_at is unchanged. Advance the version timestamp and test the catalog subscription, not just the manager callback. Read workspace instructions before Git probes and discover filenames before reads.
- Keep source snapshots under a dot/underscore-prefixed directory (or use non-Go extensions); otherwise `go test/build/vet ./...` discovers incomplete backup packages. When retiring a nullable projection, update SQL-level tests to assert NULL rather than duplicated payloads. An empty delegated reviewer response is unavailable review, not approval; perform local review.
- Read workspace conventions before Git discovery: `/Users/artjomkurapov/git/a2gent` is a multi-repository container; run Brute Git commands from `brute/`.
- Start even targeted Go regression runs in the background when compile time is unknown; a one-second foreground timeout kills compilation instead of yielding a test result. Record the PID, log, and exit-code file.
- Search existing test filenames before guessing feature-based names; session archive endpoint coverage is in `internal/http/session_archive_test.go`, not `handlers_session_archive_test.go`.
- The full `internal/http` Go package can exceed the foreground command timeout after a targeted test passes; run broad Go test commands in the background and poll the log plus exit-code file. On macOS, `mktemp` requires six Xs at the end of the template (or use `mktemp -t name`).
- In multi-repository workspaces, align `workdir` with the repository root before using repository-relative file paths; the workspace root may not contain nested component files directly.
- If a pre-commit hook runs package tests and times out, inspect `HEAD`, the index, and active processes before retrying; validate the staged tree separately so unrelated working-tree changes are not mistaken for hook failures.

- Treat local-checkout delivery and remote publication as separate facts: Complete must verify local main/master ancestry before removing a session worktree; never infer delivery from push success or a preserved branch. Validate failure/retry paths with isolated Git repositories and preserve foreign WIP.
- Background the whole long verification pipeline, including temporary worktree creation, not just its test command. A short foreground timeout can interrupt checkout setup and leave a locked, half-populated scratch worktree. Verify ownership before cleaning only that disposable directory.

- Verify file names and line ranges before reading; range reads require ascending start/end lines.
- Before delegating to local Docker agents, confirm the configured Docker/OrbStack socket is running; if unavailable, continue with explicit local review and report the limitation.
- Claude CLI `result.usage` aggregates internal turns, not current context. Normalize uncached input + cache reads + cache writes, but track the latest assistant/message-start input separately for context occupancy; cache writes are not cache hits.
- Full-suite Go checks can exceed the parallel tool's 90-second step cap even after a fast previous run. Launch them in the background with log and exit-code files, then poll completion instead of losing the final verification to the wrapper timeout.

## 2026-10-26 - Codex: host Claude MCP diagnosis
- Read `AGENTS.md` before Git/build probes: the workspace root is not a repository, and Brute uses `justfile`, not `Makefile`. Discover filenames before bounded reads; indexed searches need a directory root, not a single-file path.
- A Claude tool failure can be a topology issue: host child -> parent OpenAI proxy drops session identity, so the parent's CLI silently starts without the child's MCP bridge. Verify a real CLI -> owning-session MCP call, not just argument construction.
- Fallback chains accept a single model node (validation requires at least one); fixtures that test failover still need two nodes to exercise a switch. Consume secret-bearing bootstrap environment payloads before spawning tools; keep the runtime mode in non-serialized config rather than leaving every profile's credentials in subprocess environments.
- Verify the exact staged tree in an underscore-prefixed snapshot, not only the shared worktree: unrelated WIP can supply declarations missing from HEAD. Restore missing committed-code declarations only with explicit scope approval, without sweeping the rest of that WIP into the commit.

## 2026-10-26 - Codex: Docker Claude reverse MCP relay
- Read workspace conventions before Git discovery; the project root contains component repositories. Use the existing `nhooyr.io/websocket` dependency instead of guessing Gorilla APIs or adding a new transport library.
- A successful WebSocket dial can return a response with a nil body. Only close an error response body when non-nil; verify the real Docker path, not just request construction.
- Inspect storage/approval API signatures before writing fixtures (`SaveSettings`, `PendingForSession`, and `Resolve(requestID, sessionID, DecisionAllowOnce)`). Persist session metadata before another manager lookup; `Get` does not preserve unsaved mutations.
- HTTP error envelopes are not JSON-RPC responses. Negative bridge-auth tests should inspect status with a recorder, not the helper that decodes an MCP RPC response.
- Anchor scripted edits to the actual current source and inspect assertions before running tests. A delegate may legitimately change the shape of a concurrent implementation. Keep task-unrelated cache-key behavior out of a transport fix.

## Codex - Cursor relay live-test lessons (2026-10-26)
- Inspect component guidance before Git commands: the a2gent workspace root is not a repository; use brute/ for this backend task.
- Re-read numbered file ranges immediately before replace_lines; preceding edits change the file length and invalidate remembered endpoints.
- A canceled delegation can still have edited its assigned file. Check the working tree before retrying and keep agent edit scopes disjoint.
- Cursor reads user MCP configuration from ~/.cursor/mcp.json independently of CURSOR_CONFIG_DIR. Assert exact MCP permissions and absence of blanket --approve-mcps; a successful child probe alone is not a confinement check.
- A real Cursor CLI rejects `version` in project .cursor/cli.json even though global cli-config.json requires it. Keep schema assertions for both files; fake CLI success cannot validate the installed CLI schema.

## 2026-11-20 - Antigravity CLI (agy) provider
- agy 1.5.13 has no per-run MCP flag: `--settings` rejects `mcpServers`, and `~/.gemini/config/mcp_config.json` does not expand `${ENV}` in `url`/`headers`. Stdio MCP servers do inherit agy's environment, so a per-session bridge needs a stable stdio relay entry that reads the URL and token from env.
- agy auth lives under HOME (`~/.gemini`); running it with a temp HOME fails with "authentication timed out", so do not isolate it by changing HOME.
- Probe flags with `agy --help` and a real `agy -p ... --output-format stream-json` run. Events are `init`, `step_update` (`step_type` agent_response/tool) and `result` with `status`.

## 2026-12-23 - Loop tests under an inherited child-runtime environment
- A shell started by a child Brute inherits `A2GENT_CHILD_RUNTIME`, `A2GENT_PARENT_PROXY_URL` and `AAGENT_DATA_PATH`. Then provider calls go to the parent proxy and loop tests (for example `TestDirectorLoopStartsWhileProjectIsFull`) fail with "no session started" even on unmodified code. Run `go test ./internal/http` through `env -i` with only HOME, PATH, GOCACHE, GOMODCACHE, GOPATH, GOFLAGS, GOPROXY, GOTOOLCHAIN and a temp `AAGENT_DATA_PATH`; do not unset variables one by one, because `A2GENT_*` names contain digits.
