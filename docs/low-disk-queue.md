# Low disk space and the queue

A run needs at least 3 GB free on the disk of its working folder.

- **Queued sessions wait:** a queue worker skips a session while its disk is low, so it stays `queued` instead of being started and paused. `GET /concurrency` reports `blocked_reason: "low disk space"`.
- **Started sessions pause:** a chat or manual start on a full disk ends as `paused` with metadata `paused_low_disk: true`. The next run that starts clears it.
- **Recovery:** the concurrency monitor checks every 10 s. Once space is freed it moves marked sessions to their project queue and wakes held queues.
- **Not requeued automatically:** archived sessions, delegated children (their parent already got the failure) and scheduled loops (the next tick starts a fresh session).
- **Manual move:** `POST /sessions/queue/requeue` with `session_ids` puts paused, failed or completed sessions back into the project queue. `/sessions/queue/continue` instead starts them as soon as global limits allow.

Code: `internal/agent/disk_space.go`, `internal/http/low_disk_queue.go`, `internal/http/serial_session_queue.go`.
