# Native formats and independent resource checks

These results apply to the inspected versions and record shapes. The
[capability matrix](CAPABILITIES.md) records evidence strength separately.
The seven fixture probes run inside the original WakaTime tests on their
generated files. Only the home setup and a second read are inserted in
temporary copies. The original heartbeat assertions still run. These are
upstream test data, with no sampling of installed agents.

## What the original fixtures yielded

Counts below refer to records with a field. A dash means unavailable.
Input is the raw input field. Read and write refer to the cache. The last
column gives independent expectations before any work allocation.

| Fixture | Text | Model | Input | Read | Write | Output | Expected total |
|---|---:|---:|---:|---:|---:|---:|---|
| [Kimi](../../pkg/ai/kimi_internal_test.go) | 1 | 0 | 100 | 25 | 0 | 40 | 165, one step |
| [Cursor Agent JSONL](../../pkg/ai/cursor_agent_internal_test.go) | 1 | 0 | – | – | – | – | – |
| [Cursor Agent SQLite](../../pkg/ai/cursor_agent_sqlite_internal_test.go) | 0 | 1 | – | – | – | – | – |
| [KiloCode](../../pkg/ai/kilo_code_internal_test.go) | 0 | 0 | 12 | – | – | 4 | 16, one API image |
| [Droid](../../pkg/ai/droid_internal_test.go) | 1 | 1 | 120 | 20 | 5 | 30 | 175, one response |
| [Forge](../../pkg/ai/forge_internal_test.go) | 2 | 4 | 100 / 30 | 40 / 5 | – | 25 / 10 | 125 and 40, two responses |
| [Mistral Vibe](../../pkg/ai/mistral_vibe_internal_test.go) | 0 | 1 | 2,000 | 400 | – | 3,000 | 5,000, session snapshot |

No fixture above has a verified human channel, paired instruction start
and end, or independently identifiable reasoning count. A numeric total
applies to the indicated unit. It does not confer task ownership.

## Three previously lossy formats

**Kimi.** The [session writer](https://github.com/MoonshotAI/kimi-cli/blob/9ab1286b8fe4e6bcd116949a27ce5e0ac3389c82/src/kimi_cli/session.py#L146)
creates a directory per session. The [wire writer](https://github.com/MoonshotAI/kimi-cli/blob/9ab1286b8fe4e6bcd116949a27ce5e0ac3389c82/src/kimi_cli/wire/file.py#L120)
uses fractional seconds. [Turn events](https://github.com/MoonshotAI/kimi-cli/blob/9ab1286b8fe4e6bcd116949a27ce5e0ac3389c82/src/kimi_cli/wire/types.py#L37)
carry a string or ordered content parts at `message.payload.user_input`.
Pair a single begin with a later end in the same file and session.
Interruption, steering, overlapping begins and missing ends leave duration
unknown. The begin offset identifies a turn only within a verified source
generation. A [flow can generate turns](https://github.com/MoonshotAI/kimi-cli/blob/9ab1286b8fe4e6bcd116949a27ce5e0ac3389c82/src/kimi_cli/soul/kimisoul.py#L1960).
The wire alone cannot certify a human or an active model.

[StatusUpdate](https://github.com/MoonshotAI/kimi-cli/blob/9ab1286b8fe4e6bcd116949a27ce5e0ac3389c82/src/kimi_cli/wire/types.py#L176)
separates current-step `token_usage` and optional `message_id` from
context occupancy. The [step writer](https://github.com/MoonshotAI/kimi-cli/blob/9ab1286b8fe4e6bcd116949a27ce5e0ac3389c82/src/kimi_cli/soul/kimisoul.py#L1240)
reads the result after retries. [Kosong's contract](https://github.com/MoonshotAI/kimi-cli/blob/9ab1286b8fe4e6bcd116949a27ce5e0ac3389c82/packages/kosong/src/kosong/chat_provider/__init__.py#L99)
defines disjoint other input, cache read and creation, the latter two
defaulting to zero. Add these and output once. Unreported attempts stay
unknown. The original fixture has neither a step ID nor a turn end. Its
165 tokens cannot be booked to a request. The synthetic test measures
3,375 ms from native timestamps, strips a non-text part, ignores context
5,000, collapses a repeated 18-token step (9 + 3 + 2 + 4) and retains a
distinct 3-token step (1 + 0 + 0 + 2) after compaction. Expected sum 21.

**Cursor Agent.** [Cursor describes its transcript format](https://cursor.com/changelog/cli-feb-18-2026).
The two linked WakaTime fixtures supply the field-level evidence. A
JSONL user record can carry a conversation identifier, timestamp, content
or typed text blocks. The synthetic check unwraps a user query. File
change rows in `ai_code_hashes` carry a hash, conversation, timestamp
and model. They document file activity. Matching conversation IDs allow
grouping, with no proof of request ownership or simultaneous execution.
The mixed test reads one JSONL candidate, ignores a duplicate plain text
file and retains two SQL rows, one in another conversation. The candidate
acquires no SQL model, elapsed time or estimated token charge.

**KiloCode.** This profile targets the [legacy task writer](https://github.com/Kilo-Org/kilocode-legacy/blob/ae046acafd17993bdf12dce0f81d9ac948e17ee8/src/core/task/Task.ts#L2058)
used by the upstream UI parser. The task directory scopes `ui_messages.json`.
Only initial `say=text` at position zero and [user feedback](https://github.com/Kilo-Org/kilocode-legacy/blob/ae046acafd17993bdf12dce0f81d9ac948e17ee8/src/core/task/Task.ts#L2188)
are candidates. [Parent task metadata](https://github.com/Kilo-Org/kilocode-legacy/blob/ae046acafd17993bdf12dce0f81d9ac948e17ee8/src/core/task/Task.ts#L536)
needs a separate verified join. A delegated task may also have initial
text. The [API placeholder](https://github.com/Kilo-Org/kilocode-legacy/blob/ae046acafd17993bdf12dce0f81d9ac948e17ee8/src/core/task/Task.ts#L2737)
is [updated in place](https://github.com/Kilo-Org/kilocode-legacy/blob/ae046acafd17993bdf12dce0f81d9ac948e17ee8/src/core/task/Task.ts#L2895).
The timestamp is insufficient for completion. Decode only the embedded
counter object, never a prompt from its request body. The [cost functions](https://github.com/Kilo-Org/kilocode-legacy/blob/ae046acafd17993bdf12dce0f81d9ac948e17ee8/src/shared/cost.ts#L66)
normalize both layouts to total input including cache. Charge one current
image. Withhold partial, failed, cancelled or missing usage. Synthetic
24 + 8 = 32 includes 5 read and 6 written. A failed stream with 8 and 4
is unallocated. Its subsequent successful image gives 14 + 2 = 16.
No claim about other Kilo storage generations.

## Four original profiles

* **Droid** uses a header followed by dated JSONL messages. The original
  test expects 125 non-read input (120 + 5 creation), 20 cached and 30
  output. This supports disjoint accounting for this Anthropic-style
  shape only. Without a known layout or required categories, keep the
  total unknown. No provider-wide guarantee about retries or billing.
* **Cline CLI** uses the [v1 messages contract](https://github.com/cline/cline/blob/353e68ab17fc0ef39b2921fa30707c00c5e52990/sdk/packages/core/docs/messages-contract-v1.md).
  Read only lead user text for candidates. A user-role tool result and a
  worker are excluded. Terminal assistant messages can carry per-turn
  metrics, and retries can preserve earlier metrics. The [writer fallback](https://github.com/cline/cline/blob/353e68ab17fc0ef39b2921fa30707c00c5e52990/sdk/packages/core/src/services/session-data.ts#L169)
  can instead store final run usage when turn metrics are absent. The
  [usage adapter](https://github.com/cline/cline/blob/353e68ab17fc0ef39b2921fa30707c00c5e52990/sdk/packages/core/src/services/agent-events.ts#L143)
  describes inclusive input, backend exceptions and separate reasoning.
  The file can omit reasoning. Retain the raw fields, withhold complete
  totals and avoid allocation across ambiguous runs. Test values
  (21, 3, 1, 8) and retry (12, 2, 0, 4), (10, 3, 0, 2) are in
  input/read/write/output order. Intermediate messages carry no charge.
* **Forge** exposes [nested or flattened text](https://github.com/antinomyhq/forge/blob/a22b49288856d5b3f3ca57e8532683d54a662c8c/crates/forge_domain/src/context.rs#L298)
  in a conversation row. Prefer original text when present. The fixture
  verifies independent counts on assistants. Require [actual counts](https://github.com/antinomyhq/forge/blob/a22b49288856d5b3f3ca57e8532683d54a662c8c/crates/forge_domain/src/message.rs#L25)
  and reject estimates. Cache is inside prompt. The two responses sum to
  165. Row timestamps only date the conversation record. Pruning can erase
  earlier evidence.
* **Mistral Vibe** uses the legacy [message file](https://github.com/mistralai/mistral-vibe/blob/d33db9fff8876b2653ab160e265cbb4388964975/vibe/core/session/session_logger.py#L179)
  and [accumulated session stats](https://github.com/mistralai/mistral-vibe/blob/d33db9fff8876b2653ab160e265cbb4388964975/vibe/core/agent_loop.py#L653).
  The WakaTime fixture independently verifies the cached subset. Active
  model and end time belong to the session. Metadata owns the snapshot.
  Do not add per-message usage or attribute that model to every request.
  One overlapping source pair yields 100 + 50 = 150 once. Replacement
  images yield 17, 17, 3, with no basis to infer a reset delta.

## Additional providers selected after the freeze

* **Codebuff.** The [history test](https://github.com/CodebuffAI/codebuff/blob/c1a77e7390c5763d3d78d95faeb0856161bf8b39/cli/src/utils/__tests__/chat-history.test.ts#L19)
  supplies the user variant, id, timestamp and content shape. The reduced
  array yields one candidate scoped by chat directory. The chat export
  tested here supplies no trusted lifetime or counter stream.
* **OMP.** The [session contract](https://github.com/can1357/oh-my-pi/blob/c94a106bd29bdacaab03c7b7b76c84c250f0e2aa/docs/session.md)
  describes a tree. An entry parent is conversation ancestry, insufficient
  to infer delegation. The probe recovers the header ID, message ID, time,
  text, model and usage. The [provider adapter](https://github.com/can1357/oh-my-pi/blob/c94a106bd29bdacaab03c7b7b76c84c250f0e2aa/packages/ai/src/providers/anthropic.ts#L901)
  adds disjoint fields. One response gives 50 + 4 + 2 + 10 = 66.
  Two physical copies of another response give 12 + 4 + 2 + 6 = 24 once.
  A conflicting copy fails the scan. Selecting branches, distinguishing
  abandoned attempts and tracing compaction still need native proof.
* **Crush.** [Typed message parts](https://github.com/charmbracelet/crush/blob/369836bad980770468125bd099fc034781517f52/internal/message/message.go#L784)
  use nested text. [Session records](https://github.com/charmbracelet/crush/blob/369836bad980770468125bd099fc034781517f52/internal/db/models.go#L49)
  can identify children. The final reduced SQL probe returns two sessions,
  two user rows and one assistant model. Only one user text survives.
  [Context estimates](https://github.com/charmbracelet/crush/blob/369836bad980770468125bd099fc034781517f52/internal/agent/agent.go#L2616)
  and [last nonzero counters](https://github.com/charmbracelet/crush/blob/369836bad980770468125bd099fc034781517f52/internal/agent/agent.go#L3123)
  cannot establish billed cumulative usage. No charge is derived, even
  when the session carries thousands of prompt tokens.

## Independent replacement and failure controls

[Counter tests](profile_accounting_test.go.txt) compare hard-coded expected
fields with each projection. Each row starts with a fresh object, repeats
the first image and presents lower values. Tuple order is input, cache read,
cache write, output. A dash is unknown. Kimi defaults absent cache to zero.

| Format | First image | First and repeat | Lower image | Expected |
|---|---|---:|---|---:|
| Kimi | 50,7,4,10 | 71 | 2,0,0,3 | 5 |
| Droid | 21,4,1,9 | 35 | 3,–,–,1 | – |
| KiloCode | 9,6,2,5 | 14 | 3,–,–,0 | 3 |
| Cline CLI | 45,30,5,8 | – | 3,0,0,2 | – |
| Forge | 31,20,–,9 | 40 | 5,–,–,1 | 6 |
| Mistral Vibe | 32,20,–,9 | 41 | 8,2,–,3 | 11 |
| OMP | 12,4,2,6 | 24 | 3,1,0,1 | 5 |

This proves field arithmetic and repeatability for individual images.
Only session snapshots and mutable images supersede their earlier version.
Distinct identified steps can both count even if the second is smaller.
The shared identity check collapses identical observations with the same
session, kind and native ID within a parser scan. It rejects conflicts.
A source-relative position cannot prove equivalence across copies.
Missing IDs, ambiguous retries, partial sessions and unexplained resets
must stay out of cross-source totals. Estimates, inconsistent native
totals, negative/fractional counters and impossible cache partitions fail
the relevant tests. Reasoning stays unknown in every accepted fixture.
No extra reasoning amount is added. No observed provider supports a
complete independent audit of hidden retry costs or all model backends.

The [ledger test](harness/trial_pipeline_test.go.txt) separately checks
three identified Kimi steps, each 15 + 4 + 1 + 5 = 25. A further two
steps of 25 each are local evidence only (personal and unresolved).
One linked request lacks a usage observation. Thus 75 of 125 observed
tokens enter work metrics. [Durability tests](harness/trial_durable_test.go.txt)
use the same 25-token unit and check event counts per surviving turn.
The remaining routing fixtures from Phase 3A assert decoder fields only.
For example Zerostack's 80 and 24 have no verified owner or booked total.
