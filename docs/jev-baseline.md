# Jev Baseline: Where Context Tokens Actually Go

Baseline measurement taken before any Jev-style context gating, to decide whether gating is
worth building and which tools it should target.

- **Script**: `brute/scripts/jev_baseline.py` (read-only, re-runnable)
- **Corpus**: the local session archive `~/.local/share/aagent/sessions/*.jsonl` (9,712 files,
  3.8 GB, written by `internal/session/jsonl_writer.go`) plus the `messages` table of
  `~/.local/share/aagent/aagent.db`
- **Filter**: sessions with >= 10 tool-result messages (3,595 kept, 6,268 skipped as
  aborted/chat-only runs)
- **Token unit**: `ceil(runes/4)` on trimmed text - the same approximation brute itself uses in
  `estimateTokensApprox` (`internal/http/instruction_blocks.go:173`)

Reproduce with:

```bash
python3 brute/scripts/jev_baseline.py --selftest                                   # verify the accounting rules
python3 brute/scripts/jev_baseline.py --limit 0 --db ~/.local/share/aagent/aagent.db
```

The full run takes ~55s. `--selftest` checks the accounting on hand-built sessions with known
answers: resend weighting, `parallel` unwrapping, duplicate-read detection, and in particular that
an identifier appearing only *before* a tool result is not miscounted as reuse.

The archive stores **raw, pre-compression** tool results: compression runs later, at request-build
time (`internal/agent/request_builder.go:85`), and the persisted message keeps the original. So
these numbers are a clean "no gating" baseline, not a measurement of the current CCR behaviour.

## Headline numbers

| Metric | Value |
|---|---:|
| Sessions analysed | 3,595 |
| Messages | 259,423 |
| Tool calls (after unwrapping `parallel`/`pipeline`) | 296,298 |
| Total transcript context | 355,163,816 tokens |
| Resend-weighted spend | 10,191,004,469 tokens |
| Average resend factor | **28.7x** |
| Tool-result tokens per session | median 63,050 / p95 217,356 / max 5,199,649 |
| Image payloads (excluded from token counts) | 994.8 MB of base64 |

"Resend-weighted spend" multiplies every message by the number of later assistant turns that
re-ship it. It is the metric that matters for cost: a payload admitted on turn 3 of a 40-turn
session is paid for ~37 times.

## Context composition

| Bucket | Tokens | Share of transcript | Resend-weighted tokens | Share of weighted spend |
|---|---:|---:|---:|---:|
| tool_result | 307,250,185 | 86.5% | 8,839,800,705 | 86.7% |
| tool_call_args | 36,136,668 | 10.2% | 995,392,016 | 9.8% |
| assistant_text | 6,230,983 | 1.8% | 121,693,144 | 1.2% |
| user_text | 5,545,980 | 1.6% | 234,118,604 | 2.3% |

Everything the human and the model actually *say* is 3.4% of context. Tool I/O is 96.7%.

## Per-tool result size

`parallel` and `pipeline` results are unwrapped into their inner steps, so a `read` issued inside
`parallel` is attributed to `read`.

| Tool | Calls | Total tokens | Avg | p50 | p95 | Max | % of tool output | % of transcript | % of weighted spend |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| read | 86,437 | 130,657,955 | 1,512 | 933 | 4,963 | 48,555 | 42.5% | 36.8% | 40.8% |
| bash | 93,552 | 82,865,743 | 886 | 221 | 3,919 | 12,806 | 27.0% | 23.3% | 19.2% |
| grep | 31,952 | 36,814,292 | 1,152 | 338 | 4,760 | 49,783 | 12.0% | 10.4% | 12.2% |
| tasks | 15,704 | 17,923,385 | 1,141 | 176 | 8,503 | 46,714 | 5.8% | 5.0% | 4.5% |
| fetch_url | 2,048 | 7,332,827 | 3,580 | 1,048 | 7,613 | 1,112,137 | 2.4% | 2.1% | 2.2% |
| browser_chrome | 2,179 | 6,005,046 | 2,756 | 22 | 1,044 | 5,169,239 | 2.0% | 1.7% | 0.3% |
| chrome_extension | 1,010 | 4,702,353 | 4,656 | 392 | 6,962 | 1,267,385 | 1.5% | 1.3% | 0.6% |
| find_files | 12,034 | 3,089,791 | 257 | 47 | 1,171 | 2,711 | 1.0% | 0.9% | 1.1% |
| delegate_to_agent | 1,977 | 929,781 | 470 | 404 | 1,143 | 2,006 | 0.3% | 0.3% | 0.2% |
| glob | 752 | 869,879 | 1,157 | 47 | 6,713 | 30,416 | 0.3% | 0.2% | 0.2% |
| project_session_history | 429 | 846,890 | 1,974 | 95 | 13,545 | 44,556 | 0.3% | 0.2% | 0.4% |
| tavily_search | 591 | 684,217 | 1,158 | 1,256 | 1,832 | 3,371 | 0.2% | 0.2% | 0.2% |
| edit | 19,951 | 405,789 | 20 | 21 | 27 | 51 | 0.1% | 0.1% | 0.1% |
| exa_search | 558 | 395,844 | 709 | 506 | 1,718 | 2,225 | 0.1% | 0.1% | 0.1% |
| brave_search_query | 819 | 348,146 | 425 | 97 | 1,345 | 2,564 | 0.1% | 0.1% | 0.1% |
| suggest_session | 1,295 | 345,913 | 267 | 248 | 441 | 754 | 0.1% | 0.1% | 0.0% |
| content_search | 1,419 | 256,013 | 180 | 31 | 1,077 | 4,522 | 0.1% | 0.1% | 0.1% |
| context_retrieve | 1,222 | 253,832 | 208 | 22 | 982 | 8,763 | 0.1% | 0.1% | 0.1% |

`read` + `bash` + `grep` = **81.5%** of all tool output. The remaining ~30 tools share 18.5%.

## Never-referenced estimate

A result line counts as "echoed later" if any distinctive identifier on it (>= 4 chars, not a
stopword) reappears in a *later user message, assistant message, or assistant tool-call argument*.
Other tool results are deliberately not counted - one tool quoting another proves nothing about
the model having used the text. Lines with no scoreable identifier (pure punctuation/numbers) are
excluded from the denominator.

| Tool | Scoreable tokens | Never echoed later | Share | Calls w/ zero reuse | Error-result tokens |
|---|---:|---:|---:|---:|---:|
| read | 119,139,196 | 33,636,010 | 28.2% | 1,145 / 86,437 | 35,902 |
| bash | 80,119,705 | 21,724,419 | 27.1% | 3,263 / 93,552 | 1,098,777 |
| grep | 36,908,555 | 3,154,197 | 8.5% | 4,474 / 31,952 | 2,290 |
| tasks | 17,941,049 | 286,058 | 1.6% | 303 / 15,704 | 1,074 |
| fetch_url | 6,633,598 | 2,697,209 | 40.7% | 277 / 2,048 | 6,194 |
| browser_chrome | 5,914,865 | 5,448,582 | 92.1% | 283 / 2,179 | 2,920 |
| chrome_extension | 4,435,169 | 3,372,792 | 76.0% | 17 / 1,010 | 2,128 |
| find_files | 3,119,046 | 825,029 | 26.5% | 2,208 / 12,034 | 0 |
| delegate_to_agent | 919,479 | 136,795 | 14.9% | 50 / 1,977 | 14,575 |
| glob | 875,573 | 114,396 | 13.1% | 58 / 752 | 7 |
| project_session_history | 839,678 | 34,871 | 4.2% | 54 / 429 | 110 |
| tavily_search | 664,046 | 155,971 | 23.5% | 15 / 591 | 275 |
| edit | 405,789 | 2,404 | 0.6% | 197 / 19,951 | 13,719 |
| exa_search | 389,808 | 112,549 | 28.9% | 84 / 558 | 2,290 |
| brave_search_query | 347,713 | 53,324 | 15.3% | 45 / 819 | 11,317 |
| suggest_session | 332,076 | 5,394 | 1.6% | 7 / 1,295 | 0 |
| content_search | 256,027 | 15,615 | 6.1% | 131 / 1,419 | 4,271 |
| context_retrieve | 253,169 | 62,550 | 24.7% | 145 / 1,222 | 247 |

Two biases pull in opposite directions, so this is **not** a strict bound either way:

- **Understates waste**: the rule is lenient. A single recurring identifier marks a whole line as
  used, and an identifier that merely happens to recur (a common function or variable name) counts
  as reuse even when the model never looked at that line.
- **Overstates waste**: use is not always lexical. The model can read a file, conclude "this is
  irrelevant" or "the config is already correct", and act on that without restating any token.

Empirically the first effect dominates for bulk-content tools (`read`, `bash`), where most lines
carry identifiers that recur somewhere later, and the second dominates for small results. Treat
this column as a **ranking signal between tools**, not as an exact waste figure. The
whole-file read signals in the next section are the load-bearing evidence, because they are
derived from call arguments rather than from this heuristic.

## Whole-file read waste

Two signals that do not depend on the lexical heuristic at all, computed from `read` call
arguments:

- `read` calls with a resolvable path: **86,082** (130,340,727 tokens)
- reads whose file is never mentioned again by the model: **24,232** calls,
  **30,300,518** tokens (23.2% of read tokens)
- repeat reads of a path already read in the same session: **35,069** calls,
  **47,873,253** tokens (36.7% of read tokens)
- **union of the two, counted once per call: 54,152 calls, 71,757,398 tokens (55.1% of read
  tokens, 20.2% of all transcript context)**
- `parallel`/`pipeline` wrapper framing overhead: 10,882,552 tokens (3.1% of transcript)

## Conclusions

### 1. Gating only matters for `read`, `bash` and `grep` - and it must happen at admission, not at compaction

Tool results are 86.5% of transcript context and 86.7% of resend-weighted spend, and three tools
carry 81.5% of that. The long tail of ~30 integrations is 18.5% and not worth gating logic. The
decisive multiplier is the **28.7x average resend factor**: one 5k-token result admitted early
costs ~140k tokens over the session. That is why gating has to decide *before* a payload enters the
transcript. Retro-active compaction only stops the bleeding from the turn it runs; admission
gating never starts it. It also sets the ceiling on the whole project: perfect gating of these
three tools addresses ~70% of weighted spend, and nothing else comes close.

### 2. Over half of `read` output is provably redundant without any semantic judgement

55.1% of read tokens (71.8M, or 20.2% of all context) are either a **re-read of a file already
read in the same session** (36.7%) or a read of a file **the model never mentions again** (23.2%).
The first class is pure duplication and is decidable with a per-session path -> content-hash cache:
re-serve a `[unchanged, see turn N]` stub instead of the file body. That alone is ~13% of total
context, needs no model in the loop, and cannot lose information. The second class needs a cheap
relevance check, but note that today's CCR explicitly **excludes `read` from compression**
(`internal/contextcompress/compressor.go:338`, documented in `docs/context-compression-mvp.md`
as "`read`, `write`, `edit` are never compressed"). The single
largest consumer of context is currently the one tool with no gating at all - that exemption is
the main gap Jev should close, with exactness preserved via the existing `context_retrieve` path.

### 3. The tail risk is per-call size, not per-call average - cap first, summarise second

`browser_chrome`, `chrome_extension` and `fetch_url` are only 5.9% of tool output but have brutal
distributions: `browser_chrome` has a p50 of 22 tokens and a max of 5,169,239, and `fetch_url`
peaks at 1,112,137. One such call exceeds any production context window and torches the session.
Their never-echoed shares are also the worst measured (92.1%, 76.0%, 40.7%) - they are mostly dumped
and ignored. A hard per-call admission cap with retrieval-on-demand is a small, high-value change,
and it is a different mechanism from the proportional trimming that `read`/`bash` need. Secondary
targets in the same vein: `bash` carries 1.1M tokens of pure error text and 27.1% never-echoed
output, and `grep`'s 4,474 zero-reuse calls out of 31,952 point at over-broad patterns better
answered by a count-first response than by a full match dump.

## Caveats

- Token counts are `ceil(chars/4)`, matching brute's own estimator rather than a real BPE
  tokenizer. Code and JSON tokenize denser than prose, so absolute totals are rough (order
  ±20%); the *relative* per-tool shares are far more reliable than the absolute figures.
- Resend-weighted spend assumes no summarisation or compaction ran. Real sessions did compress
  search-tool output at request time, so 10.2B is an upper bound on naive cost, and the right way
  to read it is as the size of the prize, not as a past invoice.
- Base64 image payloads (994.8 MB) are excluded from all token counts; vision token cost is not
  modelled here.
- Sessions with < 10 tool results were skipped, which biases the corpus toward real agentic work
  (that is intentional) and away from short chat sessions.
- The corpus is one developer's local archive across several projects, so tool mix reflects those
  habits; `tasks` at 5.0% of context, for example, is unlikely to generalise.

## Jev admission gate (T-119)

`tools.jev_admission.enabled` (default off) makes admission score bash/grep/read results above
2,000 tokens with Jev (`internal/contextcompress/jev_admission.go`). Head/tail chunks, bash
diagnostics and secret-bearing chunks are kept verbatim; dropped line ranges are listed and the
original is stored for `context_retrieve`. Every error or low-confidence answer falls back to the
deterministic 8k admission cap.

Eligibility on the default 600-session sample (2026-10-14, `jev_baseline.py`):

| Tool | Eligible calls | Tokens | Weighted tokens | % of weighted spend |
|---|---:|---:|---:|---:|
| bash | 340 | 1,747,242 | 38,393,436 | 6.7% |
| grep | 156 | 829,892 | 26,222,566 | 4.6% |
| read | 619 | 2,958,371 | 86,304,304 | 15.1% |

So at most ~26% of resend-weighted spend passes through the gate. The script's echo-heuristic
oracle keeps 90-99% of these tokens because any shared 4+ char identifier counts as "used"; it is
too lenient to estimate savings. Real reduction needs a replay against Jev:

```sh
python3 scripts/jev_baseline.py --gate-candidates /tmp/gate.jsonl
JEV_GATE_CANDIDATES=/tmp/gate.jsonl TYPESAFE_API_KEY=... \
  go test ./internal/contextcompress -run '^TestJevAdmissionReplay$' -count=1 -v
```

The replay sends archived tool output (minus guarded secrets) to Jev, so run it deliberately.

## Tool-group selection (T-120)

`tools.jev_toolsets.enabled` (default off, optional `threshold`, default 0.3) hides optional tool
groups (`internal/tools/toolsets.go`: browser, web, media, integrations, agents, git_review).
On the first user prompt one Jev request asks a `noul` question per group; the result is stored
in session metadata `tool_groups` and stays fixed for the session so the tool list remains
cacheable. Ungrouped tools (core, MCP, custom) are always sent. `enable_tools(group)` widens the
set; Jev errors, secret-bearing prompts and sessions started before the feature get all tools.
`GET /tools/definitions` reports `group` and `estimated_tokens` per tool.

Measured 2026-10-14 on the live server (77 tools, name+description as returned by
`GET /tools/definitions`): 6,861 tokens total, core 2,708 (27 tools), browser 1,201, agents 979,
integrations 911, media 749, web 225, git_review 88. Including input schemas (MCP `tools/list`,
54 non-file tools) optional groups are 13,801 of 17,207 tokens. A core-only session therefore
sends roughly 40% of the previous tool-list tokens; each enabled group adds its share.

## Screenshot retention (vision payload baseline)

`internal/agent/screenshot_retention.go` now bounds the screenshots reattached by
`internal/agent/request_builder.go`. This is independent of text admission/compression:

- Keep images in the latest **2 user/tool image-bearing messages** by default. Set
  `tools.screenshot_keep_latest` to a positive integer to change the message window;
  non-positive values use 2. All attachments in a retained message stay together.
- Images also age out after **2 completed assistant answers** following the image.
  Intermediate tool-call messages and empty/failed assistant responses do not count.
  This bounds resends even when an extension screenshot is followed only by text.
- User attachments now participate in aging, but are never sent to the optional
  screenshot relevance classifier. Jev routing and its image resizing are unchanged.
- At omission time, valid inline screenshots are saved under
  `<sessions-folder>/<session-id>/images/<content-hash>.<ext>` with private permissions.
  The outgoing image is replaced by
  `[screenshot omitted from context: <name>, saved at <absolute-path>]`.
  `read` can reopen PNG, JPEG, GIF and WebP images up to 20 MiB through the native
  image channel. Originals also stay in session history. If session-file persistence
  is disabled or saving fails, the fallback says to re-capture instead of claiming
  a file was saved. Already-decided images do not get decoded/saved every request.
- Decisions live in the owning message's `metadata.screenshot_retention`, keyed by
  tool-call ID / image index. Historical messages are marked dirty for incremental
  SQLite saves. Both `keep` and the exact omission stub survive reloads, new tasks,
  and classifier outages. They are **not** reconsidered every request.
- Leaving the latest-N window necessarily changes that part of the request once.
  After that transition, the decided prefix is byte-stable; this is not a claim of
  perfect prefix reuse across all rolling-window transitions. Changing the policy
  does not reclassify already-decided older images.

The optional Jev pass is **off by default**, separate from `tools.jev_admission`:

```json
{
  "tools": {
    "screenshot_keep_latest": 2,
    "jev_screenshots": {
      "enabled": true,
      "threshold": 0.5,
      "min_confidence": 0.8
    }
  }
}
```

`A2GENT_JEV_SCREENSHOTS_ENABLED` is an operator override. The pass uses
`contextcompress.RelevanceTask`, the existing credential/egress guard and resized
Jev image assets with `TypeSafe-Danger-Zone-Images`. It asks one **noul** question
per older, undecided screenshot in batches of at most four, under one 20-second
pass deadline. Keep when `p >= threshold`. Noul supplies no separate confidence;
`max(p, 1-p)` is the binary decision certainty checked against `min_confidence`.
A missing key/client, unsafe task, unreadable/invalid image, uncertain/missing answer,
timeout or failed/partial batch **keeps all candidates in that pass**. That fail-open
outcome is sticky too. No user attachment is sent to this classifier.

The retained channel is `admission_images` (also inline `image_inline` payloads).
Path-only `image_inline` remains provider-managed, preserving its file/size policy
instead of substituting an empty image.

### Browser-heavy archived replay

Read-only replay of archived session `b6f62773-f478-498b-b6fc-2fff6aa25833`:
**103 assistant requests, 14 browser screenshots**, Jev disabled, latest-N = 2.

This older archive records screenshots as `image_file.bytes`; the original PNGs
have been deleted. The explicitly opted-in **size-only reconstruction** maps those
14 recorded byte sizes into today's `admission_images` with placeholder base64 of
exact length `4 * ceil(file_bytes / 3)`. It then runs the real request builder for
every archived assistant request. Duplicate JSONL message IDs are ignored. The
before baseline sums the same active images without retention; the after count
comes from the built request. It does not contact a provider or alter the archive.
These are payload-byte measurements of the archived workload in the current image
channel, **not a captured historical wire trace or measured vision-token costs**.

| Base64 payload metric | Before | After |
|---|---:|---:|
| Mean bytes/request | 765,973.4 | 174,316.2 |
| Peak bytes/request | 2,262,820 | 435,592 |
| Last request bytes | 2,262,820 | 289,844 |
| Total resend-weighted bytes | 78,895,256 | 17,954,572 |
| Total reduction | | **77.24%** |

Reproduce from `brute/`:

```bash
BRUTE_SCREENSHOT_REPLAY="$HOME/.local/share/aagent/sessions/b6f62773-f478-498b-b6fc-2fff6aa25833.jsonl" \
BRUTE_SCREENSHOT_REPLAY_LEGACY_BYTES=true \
go test ./internal/agent -run '^TestScreenshotRetentionArchiveReplay$' -v -count=1
```

For archives already containing inline `admission_images`, omit
`BRUTE_SCREENSHOT_REPLAY_LEGACY_BYTES`. Normal tests skip the external replay;
unit tests cover window sizes, multi-image results, user attachments, stable stubs,
incremental save/reload, batched Jev decisions, sticky fail-open outcomes including
partial-batch failure, and path-only provider attachments.

### Anthropic API prefix caching and verification

Both `Chat` and `ChatStream` set `cache_control: {"type":"ephemeral"}` on
three breakpoints: the last tool definition, the system text block, and the last
non-empty input message's final content block. Absent sections do not consume a
breakpoint. This covers retained image blocks as well as text/tool-result prefixes,
uses Anthropic's default five-minute TTL, and stays below its four-breakpoint cap.
Cache availability still depends on model minimum-prefix size and an exact prefix
match; image aging can invalidate a conversation prefix once at the transition.

Cache usage is read from the normal response or nested SSE `message_start.message.usage`.
`InputTokens` includes uncached input, cache creation and cache reads;
`CachedInputTokens` reports the cache-read subset. Debug logs expose both
`Anthropic prompt cache: read_tokens=... creation_tokens=... uncached_tokens=...`
and `Image retention: session=... inline_images=...` without logging image bytes.

Verification:

1. Run `go test ./internal/agent/... ./internal/llm/... ./internal/tools` from `brute/`.
2. With the rebuilt server, create a session from the Chrome extension with a
   screenshot, then get two completed answers with text-only follow-ups. The old
   screenshot should leave the next request (`inline_images=0` if no other images).
3. Attach a new screenshot. Confirm `inline_images=1`, the earlier screenshot has a
   saved-path placeholder, and `read` on that path returns a native image.
4. On the Anthropic API provider, continue within five minutes using a sufficiently
   long unchanged prefix. Check `read_tokens>0` in the prompt-cache log. Short
   prefixes or the first request may legitimately show no cache hit.

The archived replay table above is a historical tool-only latest-two baseline,
not a new token-cost or cache-hit measurement for the attachment/answer aging policy.

## Model comparison: jev-1.14.0 vs jev-1.16.0 (text decisions)

Measured 2026-12-23. **No default was changed.** Both models get exactly the request production
sends: opt-in tests call the production function against a capturing server, then replay the
captured body per model and option order.

### Dataset

278 labelled decisions (340 with the browser target and stall `progress` questions), all
synthetic: run mode 63, effort 48, stall 36, relevance gate 85 (9 tasks over 10 small files),
`browser_act` operation 46. English, with a few Russian and Estonian prompts.

- The first, plain set hit the ceiling, so a harder set near the decision boundaries was added. Its
  labels were fixed before any model saw it.
- A second annotator (another LLM) labelled everything blind. Plain set: no differences, but its ids
  ran in class order, so that is weak evidence. Hard set, with hashed ids: 93 of 94 agreed, and the
  differing item was dropped.
- Every ordinary test run checks each request body with `SafeEgressText` and rejects home paths,
  real mail domains and the product name. No prompt, task, goal or file text of the set occurs
  verbatim in the 3,938 stored user messages.

### Results

Production option order, 3 repeats. "Usable" means correct **and** confidence >= 0.85 in most
repeats, which is what the gates act on. p is an exact paired sign test over items.

| Decision | Items | Correct 1.14 | Correct 1.16 | Usable 1.14 | Usable 1.16 | p (usable) |
|---|---:|---:|---:|---:|---:|---:|
| Run mode | 63 | 58 | 60 | 50 | 58 | 0.02 |
| Effort | 48 | 44 | 47 | 40 | 45 | 0.06 |
| Stall `state` | 36 | 33 | 36 | 29 | 33 | 0.22 |
| Relevance gate | 85 | 83 | 84 | 60 | 76 | < 0.001 * |
| `browser_act` operation | 46 | 46 | 46 | 39 | 45 | 0.03 |

\* Overstated: the 85 judgments share 9 requests and 10 files, so they are not independent.

Accuracy differences alone are 1-3 items and not significant. The gain is in confidence.

| Decision | Model | >= 0.85: share, accuracy | 0.60-0.85: share, accuracy | < 0.60: share, accuracy |
|---|---|---:|---:|---:|
| Run mode | 1.14 | 78%, 148/148 | 8%, 13/16 | 13%, 13/25 |
| | 1.16 | 92%, 174/174 | 4%, 6/7 | 4%, 1/8 |
| Effort | 1.14 | 83%, 119/119 | 9%, 8/13 | 8%, 5/12 |
| | 1.16 | 94%, 135/136 | 5%, 5/7 | 1%, 1/1 |
| Stall `state` | 1.14 | 80%, 86/86 | 7%, 7/8 | 13%, 7/14 |
| | 1.16 | 93%, 100/100 | 6%, 7/7 | 1%, 1/1 |
| Relevance gate | 1.14 | 71%, 180/180 | 15%, 39/39 | 14%, 30/36 |
| | 1.16 | 89%, 228/228 | 4%, 9/9 | 7%, 15/18 |
| `browser_act` operation | 1.14 | 83%, 115/115 | 9%, 13/13 | 7%, 10/10 |
| | 1.16 | 98%, 135/135 | 1%, 1/1 | 1%, 2/2 |

The 0.85 band holds for both models: one wrong answer passed it, on 1.16 ("Sometimes a number in
the report is wrong." rated trivial at 0.86 in one of three repeats, which would select low effort).

What the gates would have done, all repeats:

| Outcome | 1.14 | 1.16 |
|---|---:|---:|
| Read-only tasks started at once | 53/75 | 68/75 |
| Writing tasks started as read-only (unsafe) | 0/114 | 0/114 |
| Irrelevant files skipped | 158/192 | 183/192 |
| Needed files skipped (unsafe) | 0/63 | 0/63 |
| Effort applied | 119/144 | 136/144 |
| Stalls handled correctly | 48/72 | 52/72 |
| Healthy runs interrupted (unsafe) | 0/36 | 0/36 |

Zero unsafe outcomes in 114 answers over 38 items does not prove a zero rate: the 95% upper bound
is still about 8% of items.

**Stall detection is held back by its `progress` question, not by the model.** `checkStall` ignores
the `state` verdict when `progress` >= 0.5. 1.16 gets every `state` right but is *worse* on
`progress` (28/36 vs 31/36), because it says yes for well-behaved agents that are blocked on the
user. Acting on `state` at >= 0.85 alone would handle 67/72 on 1.16 and 57/72 on 1.14, still with
0/36 false interruptions. This rule was found on the same data, so confirm it on new cases.

### Position bias

`Criteria` is a Go map, so production always sends options alphabetically (`read_only` is last,
`BLOCKED` is first). Reversed order was tested with ordered JSON.

| Decision | Model | Orders disagree | Repeats of one order disagree | Orders disagree at >= 0.85 | Probability change when listed first |
|---|---|---:|---:|---:|---:|
| Run mode | 1.14 | 4/189 | 1/252 | 0/148 | -0.013 |
| | 1.16 | 4/189 | 1/252 | 0/174 | -0.001 |
| Stall `state` | 1.14 | 3/108 | 3/144 | 0/86 | -0.016 |
| | 1.16 | 0/108 | 0/144 | 0/100 | -0.001 |
| Relevance gate | 1.14 | 5/255 | 1/340 | 0/180 | -0.027 |
| | 1.16 | 5/255 | 6/340 | 0/228 | +0.006 |
| `browser_act` operation | 1.14 | 0/138 | 0/184 | 0/115 | -0.003 |
| | 1.16 | 0/138 | 0/184 | 0/135 | -0.001 |

The lean towards the first option that superdive and the
[vendor](https://docs.typesafe.ai/model-jaggedness.md#choice-option-order) describe does not show up
in our questions. Orders disagree in 0-3% of pairs, only below 0.85, where the gates already fall
back. Asking twice would double the calls and change no decision that is acted on, so it is not
worth adding here. Effort is a score with ordered levels, so reversal does not apply.

### Latency and cost

Sequential, models interleaved, 720 requests per model on the plain set.

| Operation | p50 1.14 / 1.16 | p95 1.14 / 1.16 | Max 1.14 / 1.16 |
|---|---:|---:|---:|
| Run mode | 153 / 154 ms | 186 / 188 ms | 253 / 295 ms |
| Effort | 152 / 155 ms | 189 / 203 ms | 210 / 283 ms |
| Stall | 153 / 152 ms | 185 / 205 ms | 222 / 289 ms |
| Relevance gate | 160 / 167 ms | 187 / 227 ms | 221 / 237 ms |
| `browser_act` | 156 / 159 ms | 195 / 203 ms | 266 / 537 ms |

No practical difference; nothing came near the 3 s stall timeout. Token counts are identical and so
is the [standard price](https://docs.typesafe.ai/models.md).

### Proposal: a model per operation

Not implemented. `tools.jev_models`, a map from operation to model, used only with the Jev backend:

```json
{ "tools": { "jev_models": { "run_mode": "jev-1.16.0", "relevance_gate": "jev-1.16.0" } } }
```

| Operation | Proposed | Why |
|---|---|---|
| `run_mode`, `relevance_gate`, `effort` | 1.16.0 | More answers clear 0.85, no new unsafe outcome |
| `browser_act` | 1.16.0 after a live probe | Same accuracy, higher confidence; tested on single steps, not whole runs |
| `stall` | 1.16.0 together with a fix of the `progress` veto | Better `state`, worse `progress` |
| `screenshots` | 1.14.0 | Not measured here; superdive found 1.14.0 better at locating controls (42-43 vs 32-33 of 52) |
| Everything else (admission, toolsets, web relevance, compaction, summaries, `classify`, hooks) | 1.14.0 | Not measured |

Lookup order: the operation's entry, then `A2GENT_SYSTEM_ONE_MODEL`, then the provider model, then
the built-in default. Until then, note that `A2GENT_SYSTEM_ONE_MODEL` and the provider model move
**every** operation, screenshots included, and that a model saved in `config.json` wins over the
constant in `client.go`.

### Limits

Small synthetic set with short prompts, written and labelled by LLMs. Real prompts are longer and
messier. Relevance files are tiny, and `browser_act` states are single pages with few controls.

### Reproduce

Without `JEV_EVAL_OUT` the tests only validate the dataset and make no external call. The full run
sends about 2,200 requests and takes about 6 minutes; `-p 1` keeps latency comparable.
`JEV_EVAL_PREFIX=hard-` runs only the harder set (about 1 minute without `-p 1`).

```bash
mkdir -p tmp/jev_eval
JEV_API_KEY=... JEV_EVAL_OUT="$PWD/tmp/jev_eval" go test -p 1 -count=1 -timeout=30m -run JevModelEval \
  ./internal/http ./internal/agent ./internal/tools ./internal/tools/integrationtools
python3 scripts/jev_model_eval_report.py tmp/jev_eval
```
