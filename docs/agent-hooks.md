# Agent session hooks

A hook (`trigger_type: webhook`) with `trigger_source: agent` listens to the sessions of this Brute instance instead of an external webhook, so one finished session can start the next one.

| Event | Fires when a session settles as |
|---|---|
| `session_completed` | `completed` |
| `session_failed` | `failed` |
| `session_input_required` | `input_required` |

The new session gets the hook's instructions plus the finished session's ID, title, first request and last answer. `trigger_condition` ("Only if") is checked against the same data.

`trigger_agent_id` and `trigger_job_id` narrow the hook to sessions of one agent or one loop/hook. Both are optional; when both are set, both must match. `builtin:host-agent` matches sessions without an agent.

## Rules

- **Scope:** a hook with a project sees only that project's sessions; a hook without one sees all.
- **Settle delay:** a status must hold for 2 seconds. Stopped runs end as `paused` and never fire. An event inside this window is lost if Brute restarts.
- **Sub-agents:** delegated sessions do not fire, their parent does. Review and continuation sessions do.
- **No loops:** `hook_chain` in the session metadata lists the jobs that led to it. A hook never runs for a session it caused, directly or through other hooks, `recurring_jobs run_now` or a provider continuation.
- **No fan-out:** hooks that match everything run once per originating turn (`hook_root`), not once per session in the chain.
- **Webhooks:** external deliveries cannot trigger an `agent` hook, and `generic` hooks do not receive session events.

Code: `internal/http/agent_hooks.go`, `internal/session/hook_chain.go`.
