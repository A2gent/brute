# Project sessions on other devices

A project can be mapped to a folder on the user's other machines. The local Brute lists, creates and
moves sessions there by calling the existing HTTP API of the remote Brute, so the remote may run an
older version. Code: `internal/http/project_remote_client.go`, `project_remote_sessions.go`,
`project_session_transfer.go`,
`project_session_history.go`, `handlers_session_import.go`.

The mapping is the project setting `A2GENT_PROJECT_DEVICE_FOLDERS`:
`[{"device_id":"..","folder":"/path"}]`. Devices come from `GET /agent-devices`. Unknown devices and the
current one are ignored. The remote project is the one with the same folder: trailing separators are
ignored, Windows paths are compared case-insensitively.

## GET /projects/{id}/remote-sessions

Asks all mapped devices in parallel, 5 seconds each. An offline device has `online: false`, an `error`
and empty `sessions`. Session rows are passed through unchanged. The filters `search`,
`include_metadata`, `metadata_keys` and `archived` are forwarded.

## POST /projects/{id}/remote-sessions

Body: `{"device_id","session":<CreateSessionRequest>}`.

- A missing remote project is created with the local name and the mapped folder.
- `parent_id`, `link_type` and `task_id` are dropped. A Docker agent or a worktree of another local
  session is an error. The local project folder in the task text is replaced by the mapped folder.
- Attached images are sent inline. Agent, provider and model ids are sent as is.
- Nobody opens a chat on the remote, so a session that is not queued is started explicitly. It is
  created as serial and paused, then `POST /sessions/{id}/start` runs it in the background. If
  `queue_mode: auto` resolved to "now", the session first goes through `POST /sessions/{id}/run-mode`
  with `serial`, because `/start` accepts only queued sessions. This keeps its read-only guard.
- If the start fails, the response is still 201 and has a `warning`.
- As for any queued session, an explicit provider or model is ignored when an agent is selected.

## POST /projects/{id}/sessions/transfer

Body: `{"device_id","session_ids":[...]}`. Moves idle sessions, started or not. Sessions that
cannot be moved are returned in `skipped` with a reason.

Skipped: archived, running or waiting for an external reply, starting, prompt being edited, with messages
waiting to be sent, with a local Docker agent, with an existing worktree, with a running child session, with
a child session that has its own worktree, from another project, or with channel context (Slack).

- The run lease and a queue claim are held during the whole move, so the local queue cannot start the
  session meanwhile.
- `POST /sessions/{id}/inject` and `POST /sessions/{id}/queue` answer 409 during the move.
- A session that never started keeps its queue state: serial stays serial, paused stays paused, manually
  queued stays manual. A named queue becomes the default queue of the remote project. The queue state of a
  started session is not moved, see below.
- After the remote create is confirmed, the local session is archived with `moved_to_device_id`,
  `moved_to_device_name` and `moved_to_session_id` in its metadata. A session that never started is also
  dismissed. A started session keeps its status, except that `queued` becomes `dismissed`.
- If the remote did not answer, the session stays local and the reason says that a copy may exist on the
  device. The remaining sessions of the request are not tried.
- A linked task is not changed, same as for a normal dismiss: it keeps pointing to the local session.
- A moved session cannot be restored from the archive or continued locally, because the task would run on both
  devices. Chat, inject, queue, answers and provider switches answer 409 with the name of the device.
- Chat sessions waiting for a concurrency slot (Telegram) are skipped as starting.
- Not carried over: the parent session, the loop of a loop run and, for a session that never started, a
  manually edited title. For the loop, the local run ends the same way as after a dismiss.

### Sessions with history

A session that has started is cloned with `POST /sessions/import` on the device instead of `POST /sessions`.

Body: `{"session":<CreateSessionRequest>,"history":{"title","summary","status","task_progress","messages":[...],
"compression_entries":[...]}}`. Response: `{"id","status","message_count"}`.

- All messages are sent: user, assistant and tool messages with tool calls, tool results, timestamps and
  metadata. Attached images are sent inline. Originals of compressed tool results are sent too.
- The local project folder is replaced by the mapped folder in texts, tool inputs, tool results, their metadata
  and the originals of compressed tool results.
- The device keeps only these keys of `session.metadata`: the Telegram sync opt-out, the feedback flag,
  `plan_spec` and `reasoning_effort`. Agents, the provider and the worktree are read from their own fields.
- Invalid input, such as an image that cannot be decoded or a worktree that cannot be created, answers 400 and
  leaves no session.
- The system prompt, provider session cursors, reasoning items and thought signatures are not sent. The device
  builds its own prompt, and the next turn sends the whole transcript to the provider.
- The clone never starts on its own. `completed` and `failed` are kept, every other status becomes `paused`.
  The user continues it on the device. A pending question stays only as text in the history.
- An older Brute answers 404 or 405 and creates nothing. If `message_count` differs from the number of sent
  messages, the clone is deleted. In both cases the local session stays unchanged.
- Before archiving, the local session is checked again. If it got new messages, a running child session or
  a child with a worktree during the move, the clone is deleted and the local session stays.
- The local session is archived with its transcript. Idle child sessions are archived with it and are not
  moved. Queued follow-ups are detached and stay local.
- Not carried over: usage totals, provider switch history, the Telegram topic link, and files that tools saved
  on the local disk.
