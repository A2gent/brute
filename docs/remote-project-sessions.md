# Project sessions on other devices

A project can be mapped to a folder on the user's other machines. The local Brute lists, creates and
moves sessions there by calling the existing HTTP API of the remote Brute, so the remote may run an
older version. Code: `internal/http/project_remote_client.go`, `project_remote_sessions.go`,
`project_session_transfer.go`.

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

Body: `{"device_id","session_ids":[...]}`. Moves sessions that never started; the others are returned in
`skipped` with a reason.

- The run lease and a queue claim are held during the whole move, so the local queue cannot start the
  session meanwhile.
- Serial sessions stay serial, paused stay paused, manually queued stay manual. A named queue becomes the
  default queue of the remote project.
- After the remote create is confirmed, the local session is dismissed and archived with
  `moved_to_device_id`, `moved_to_device_name` and `moved_to_session_id` in its metadata.
- If the remote did not answer, the session stays local and the reason says that a copy may exist on the
  device. The remaining sessions of the request are not tried.
- A linked task is not changed, same as for a normal dismiss: it keeps pointing to the local session.
- A moved session cannot be restored from the archive, because the task would run on both devices.
- Chat sessions waiting for a concurrency slot (Telegram) are skipped as starting.
- Not carried over: a manually edited title, the parent session and the loop of a loop run. For the loop,
  the local run ends the same way as after a dismiss.
