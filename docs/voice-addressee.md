# Voice addressee check

Brute decides whether an overheard utterance was meant for the voice assistant. The macOS adapter keeps the mic open for 20 s after a command or reply, so follow-ups work without the wake phrase. Each finished utterance is sent as text to `POST /speech/addressee`. The accepted text is shown with a cancel button and then sent to the agent. A missed command means the user repeats it with the wake phrase. A false accept starts an unwanted agent run unless it is cancelled.

## Contract

Request:

```json
{"utterance": "can you pass me the keys", "last_request": "open the notes", "seconds_since_last_command": 8, "task_running": false, "in_call": false}
```

Only `utterance`, `task_running` and `in_call` are required. `last_request` and `seconds_since_last_command` are optional.

| Status | When |
|---|---|
| 200 | `{"addressed": bool, "probability": 0..1, "threshold": 0..1}` |
| 403 | any `Origin` header is present (browsers only; the native client sends none) |
| 400 | invalid JSON, blank utterance, utterance over 2000 runes, or body over 16 KiB |
| 422 | the utterance fails `jev.SafeEgressText` (secret-looking or private URL); nothing is sent to Jev |
| 503 | System One is not configured |
| 502 | Jev error, timeout (3 s), missing answer or null probability |

`last_request` is cut to 500 runes and dropped if it fails `SafeEgressText`. Error bodies and logs never contain the utterance, `last_request` or the upstream body; a 502 uses a fixed message.

## Model, prompt and threshold

- Jev backend: model pinned to `jev-1.16.0` (`voiceAddresseeJevModel`), ignoring `A2GENT_SYSTEM_ONE_MODEL`, because the threshold is only valid for the model it was measured on.
- LM Studio and OpenRouter backends: the user's model is kept and the same threshold is used. This combination is not measured.
- Prompt: one `noul` question (`voiceAddresseeInstructions` in `internal/http/voice_addressee.go`). The state is the request JSON. The idea is to separate computer commands from speech aimed at people in the room, on a call, or from media. Russian and English are both covered by the instructions. The prompt is written for this agent, not copied from another project.
- Threshold `0.80`: few false accepts with missed commands at or below about 5% in each language, and at least two sweep steps (0.10) below the cliff at 0.90. 0.85 has one fewer false accept but sits one step from the cliff. `addressed` is `probability >= threshold`.
- One threshold for all tasks. In_call and task_running did not clearly need their own: the only in_call misses were two filler questions, and a lower in_call threshold would trade them for false accepts in call remarks.

## Tuning

Data: `internal/http/testdata/voice_addressee/tuning.json`, 176 cases (44 commands and 44 side remarks per language), 3 repeats each. Labels were fixed before the first live run. Prompt v2 came after reviewing the misses of v1 on this same file.

Sweep, jev-1.16.0, prompt v2 (missed commands / false accepts, per language):

| threshold | ru | en |
|---|---|---|
| 0.50 | 0/132 / 14/132 | 0/132 / 10/132 |
| 0.60 | 2/132 / 14/132 | 3/132 / 9/132 |
| 0.70 | 3/132 / 10/132 | 3/132 / 1/132 |
| 0.75 | 3/132 / 4/132 | 4/132 / 0/132 |
| 0.80 | 3/132 / 3/132 | 6/132 / 0/132 |
| 0.85 | 3/132 / 2/132 | 6/132 / 0/132 |
| 0.90 | 7/132 / 0/132 | 10/132 / 0/132 |

Sweep, jev-1.14.0, prompt v2: at 0.80 it misses 22/132 (ru) and 18/132 (en) commands, because its command probabilities cluster around 0.7 to 0.8. Its best threshold with misses at or below 5% and at least two steps from its cliff (0.70) is 0.60, with 3 and 3 false accepts. jev-1.16.0 at 0.80 has 3 and 0 false accepts, with misses of 3 and 6.

Chosen point (jev-1.16.0, 0.80):
- ru: missed 3/132 (1 of 44 cases, "эээ слушай, сколько там до конца рабочего дня осталось"); false accepts 3/132 (1 case, "блин опять тормозит ну и ладно").
- en: missed 6/132 (2 of 44 cases, "um so how much time is left until the end of the day" and "do you remember what we said last time about the holiday"); false accepts 0/132.

Latency (jev-1.16.0, 528 Jev calls): p50 155 ms, p95 265 ms, max 503 ms.

## Privacy

- Utterances and `last_request` reach Jev only after `SafeEgressText` passes, with the configured API key as an extra redaction secret.
- The endpoint stores nothing. Logs contain only the fixed error messages.
- Browser requests are rejected, so a website cannot spend the Jev quota.

## Reproduce

```
VOICE_ADDRESSEE_EVAL_OUT=/tmp/voice-addressee TYPESAFE_API_KEY=... \
  go test ./internal/http -run TestVoiceAddresseeEval -v -timeout 60m
```

- Without `VOICE_ADDRESSEE_EVAL_OUT` the test only validates the dataset and makes no external call.
- `VOICE_ADDRESSEE_EVAL_SET` selects another dataset file. `VOICE_ADDRESSEE_EVAL_MODELS` (default `jev-1.14.0,jev-1.16.0`) and `VOICE_ADDRESSEE_EVAL_REPS` (default 3) control the run. Jev calls = cases x models x reps, and the test refuses plans above 3000.
- The output directory gets one JSONL line per answer and a `report.txt`. `-v` prints the tables.
- Only HTTP 429 is retried.

## Held-out results

Pending
