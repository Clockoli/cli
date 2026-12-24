# Capability matrix and provenance

The [upstream registry](https://github.com/wakatime/wakatime-cli/blob/7ab26b5db6fe233fd7ead543bf70ffae2dd7c188/pkg/ai/ai.go)
contains many more parsers than are safe to select. This review covers the
22 generic targets inherited from Phase 3B. Hermes keeps its specialized
collector. None of the following providers is authorized or active by default.

| Provider | Profile and grant | Instruction / session evidence | Resource support |
|---|---|---|---|
| Kimi | Opt-in JSONL | Wire input, folder, workspace and shell history | Closed wire turns and identified step deltas |
| KiloCode | Opt-in UI JSON | Task history, folder, workspace and resume feedback | Latest API record image, unknown duration |
| Crush | Opt-in SQLite | Native message and session IDs, parent, channel, nested blocks | Assistant model observable. No proven task usage or duration |
| Droid | Dormant | Header session and nested user role | Message fields |
| Cline CLI | Dormant | Lead container and user records | Request metrics and reasoning rule |
| Cursor Agent | Dormant | Conversation ID and query blocks | Model observations |
| Forge | Dormant | Conversation container | Actual wrapper counters |
| Mistral Vibe | Dormant | Message stream and metadata | Session snapshots only |
| Codebuff | Dormant | Typed user records | Unknown |
| OMP | Dormant | Header and native message IDs | Message totals |
| CodeWhale, Devin, IBM Bob, Kimi Code, LingTai TUI, Mux, Open Design, Quick Desktop, Warp, ZCode, Zed, Zerostack | Upstream only | No selectable profile | No collection |

`generic list` returns the ten declared profiles. Its flags describe available
fields. Each record needs its own evidence and each source its own grant. All three selectable
profiles have synthetic coverage. None was verified on a live installation.
The seven dormant profiles retain typed rules with partial tests. No event
enters the generic pipeline through their registration.

## Origin and workspace

An operator authorizes a root and a project. Both must be canonical absolute
directories. Only a single unambiguous GitHub origin in the project's local
`.git/config` is accepted. Linked worktree indirection, includes and custom
Git remotes are unsupported. No Git command, repository search or network
lookup resolves the project. Native files must be regular, canonical and
single-linked. Provider-specific filenames, required fields and keyed
source namespaces separate this path from specialized collectors.

Direct evidence here means a corroborated interactive channel. There is no
cryptographic proof of a person at the keyboard. A role alone is at most
probable. Generated, child, service and unknown records cannot enter matching.
Probable evidence is usable for local structural analysis only. The MVP
collectors already validate source-specific envelopes and exclude tool,
worker and generated content. The additional witness for these formats is
needed because the reviewed native writers reuse user-shaped records for
automation. There is no trial-supplied interactive bit. Approval settings,
writing style, activity during a human timer and project authorization do
not prove authorship.

### Kimi

The grant root is the share directory. Local [work directory metadata](https://github.com/MoonshotAI/kimi-cli/blob/9ab1286b8fe4e6bcd116949a27ce5e0ac3389c82/src/kimi_cli/metadata.py#L20)
and the native path hash select `sessions/<md5>/<session>/wire.jsonl`.
MD5 only reproduces the folder convention. The [wire header](https://github.com/MoonshotAI/kimi-cli/blob/9ab1286b8fe4e6bcd116949a27ce5e0ac3389c82/src/kimi_cli/wire/file.py#L18)
is accepted at byte zero for 1.1 through 1.10. Legacy records without
a header are accepted. Normal turns and [flow-generated turns](https://github.com/MoonshotAI/kimi-cli/blob/9ab1286b8fe4e6bcd116949a27ce5e0ac3389c82/src/kimi_cli/soul/kimisoul.py#L1960)
can use the same boundaries. Require a unique matching submission in the
[project shell history](https://github.com/MoonshotAI/kimi-cli/blob/9ab1286b8fe4e6bcd116949a27ce5e0ac3389c82/src/kimi_cli/ui/shell/prompt.py#L2077)
at `user-history/<md5>.jsonl`. Repeated matching wire submissions in the
authorized repository cannot reuse a single undated witness for review.
Non-shell, attachment-transformed and ambiguous submissions can be missed.
An old shell entry coinciding with a single unrelated automated turn cannot
be ruled out. The history has no turn ID and deduplicates consecutive text.
A future local channel receipt bound to the session and turn could improve
this. Do not grant unattended activation on this evidence.

A closed, unambiguous TurnBegin/TurnEnd pair supplies a derived duration
from native timestamps. Interruption, steering and overlapping starts
prevent attribution of an uncertain span. An open start survives collection
until closure. [StatusUpdate](https://github.com/MoonshotAI/kimi-cli/blob/9ab1286b8fe4e6bcd116949a27ce5e0ac3389c82/src/kimi_cli/wire/types.py#L176)
reports current step usage. Require a step ID for allocation. Sum other input,
cache reads, cache creations and output once. Omitted optional cache fields
use the [native defaults](https://github.com/MoonshotAI/kimi-cli/blob/9ab1286b8fe4e6bcd116949a27ce5e0ac3389c82/packages/kosong/src/kosong/chat_provider/__init__.py#L99).
Context-window size is not a usage delta. No independent reasoning or
per-step model is assumed.

### KiloCode

The supported layout is the legacy extension. Use a private export of the
native [taskHistory](https://github.com/Kilo-Org/kilocode-legacy/blob/ae046acafd17993bdf12dce0f81d9ac948e17ee8/src/core/task-persistence/taskMetadata.ts#L115)
array in `globalState.json` under the grant root, with `tasks/<id>/ui_messages.json`.
Only native workspace matches qualify. Parent and root links block delegated
tasks. The CLI does not read the editor's live settings database. An initial
text record or ordinary follow-up is ambiguous. [Automated answers](https://github.com/Kilo-Org/kilocode-legacy/blob/ae046acafd17993bdf12dce0f81d9ac948e17ee8/src/core/task/Task.ts#L1480)
make generic feedback insufficient. Require a complete resume prompt
immediately followed by [message feedback](https://github.com/Kilo-Org/kilocode-legacy/blob/ae046acafd17993bdf12dce0f81d9ac948e17ee8/src/core/task/Task.ts#L2187).
This verifies the UI path in the reviewed writer. Alternate writers or
automation driving the same UI remain untested.

Only embedded API telemetry belongs to an eligible preceding request.
[Input includes both cache categories](https://github.com/Kilo-Org/kilocode-legacy/blob/ae046acafd17993bdf12dce0f81d9ac948e17ee8/src/shared/cost.ts#L66).
Add output once. Missing cache details remain null. Cancellation, invalid
numbers and contradictory counters cannot create a complete measurement.
Ignore the embedded request body. Replacing a message supersedes its image.
UI gaps cannot establish execution duration.

### Crush

The source must be the authorized project's [local data directory](https://github.com/charmbracelet/crush/blob/369836bad980770468125bd099fc034781517f52/internal/config/config.go#L544),
`.crush/crush.db`. A consistent snapshot reads session IDs, native parents
and channels, followed by ordered user and assistant records. The reviewed
[schema](https://github.com/charmbracelet/crush/blob/369836bad980770468125bd099fc034781517f52/internal/db/models.go#L77)
is required. Exclude hidden [text parts](https://github.com/charmbracelet/crush/blob/369836bad980770468125bd099fc034781517f52/internal/message/content.go#L84),
summaries, tool results, shell and worker reports. Treat nonempty channels
conservatively. A local root user role is still compatible with
noninteractive execution. No direct attribution is authorized. Message
timestamps, parent links and models are independent useful evidence.
Session context counters and costs do not establish per-message deltas.
No parent or child resource is projected without a verified owner.

## Bounds and remaining blockers

- 64 KiB of grant JSON, 1–32 grants, 512 sources overall and at most 512
  immediate Kimi session-directory entries per project. Git config 256 KiB,
  Kimi metadata 2 MiB, shell history or editor state 8 MiB, history scanner
  256 KiB per line and 50,000 distinct history entries.
- 192 MiB per native image including the WAL. JSONL line and UI element
  budgets are 10 MiB. Oversized user parts in Crush are rejected at 10 MiB.
  Up to 200,000 input rows, 20,000 projected events, 8 MiB of projected
  fields per read and 256 KiB per instruction. Embedded telemetry is
  bounded at 1 MiB. Review accepts at most 20,000 requests and 32 MiB of
  body bytes. Store search previews are UTF-8-safe up to 2,048 bytes.
  The downstream corpus receives the full validated bodies. The existing
  publication APIs also cap decisions and per-source enumeration at 8,192.
- Invalid grants, unsupported versions, changing images and exceeded limits
  return an incomplete operation. There is no implicit partial publication,
  background retry or general-purpose streaming editor integration.
  Source commits are atomic per source. A multi-source run is not a global
  transaction. A stable read is required. Constant WAL churn can cause retries.
- The private shell-history witness, legacy editor export, partial Crush
  provenance, missing granular counters and lack of live trials block
  automatic deployment. Do not promote inferred durations, missing counts
  or session totals to confirmed work.
