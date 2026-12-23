# Waiting sessions

A running session holds its concurrency slot even while it only waits for a long tool: a Bash test suite, `wait_until`, another agent. Measured: 87 of 90 tool hours are calls longer than 10 s. A waiting session frees its slot for queued sessions, stays `running` for the user, and keeps priority when the tool ends.

- **Waiting:** at least one tool is executing, no tool input is still being written by the model, and no `assistant_delta` or `reasoning_delta` arrived for 10 s. Any tool name counts.
- **Never waits:** `Task`, `Agent` and the in-process `task` tool run model work inside the call. A delegation tool without a tracked live child is treated as busy.
- **Events:** runtime `tool_started` and `tool_input_completed` move a tool to executing, `tool_output` and `tool_completed` remove one, model deltas un-park and restart the timer, `done` and `error` drop the entry; progress and status events are ignored.
- **Tree slot:** the slot belongs to the root session and its delegated children. The tree frees the slot only when the root and all live children are waiting. Children stay exempt from limits.
- **Delegated children:** a Docker or host delegation registers its child session while it runs, feeds the child stream events and drops it on return.
- **Priority:** a returning session continues at once; it never waits for queued sessions. Overshoot is accepted and bounded.
- **Bounds:** for limit `L`, `free = min(L - running, loaded(L) - running - waiting)`, where `loaded(1) = 1` and `loaded(L) = 2*L` for `L >= 2`. A scope is full when `free <= 0`. The same formula applies to global, project and named queue limits.
- **Limit 1:** a waiting session keeps its slot on purpose, so serial sessions never share one working folder.
- **Queue workers:** for limits `>= 2` a scope may run `min(limit + waiting claimed sessions, 2*limit)` workers; limit 1 stays 1.
- **Status is in memory:** no new session status. The state lives on the Server and is dropped when the last active run ends or is cancelled.
- **API:** `SessionResponse` and `SessionListItem` gain `"waiting": {"tool": "...", "since": "<RFC3339>"}` when the session status is `running` and the session itself waits (even if a child keeps the tree slot busy). Omitted otherwise. With several tools the first started is shown.
- **Usage:** `GET /concurrency` counts active trees and adds `waiting`, `waiting_projects` and `waiting_queues`.

Code: `internal/http/session_activity.go`, `internal/http/concurrency_admission.go`, `internal/http/serial_session_queue.go`, `internal/http/session_active_runs.go`, `internal/http/agent_dispatch_tool.go`.
