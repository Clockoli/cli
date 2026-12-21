# Clockoli CLI

Local-first AI agent activity collector for Clockoli. GitHub remains the storage and synchronization backend; no Clockoli-hosted backend is required.

[WakaTime parser reuse and explicit source enrollment](docs/native-generic/phase5/README.md)

## Ordinary local attribution

Connect the private Clockoli bridge folder in the browser extension, then run:

```sh
clockoli attribution sync --consent-history
clockoli attribution background enable
clockoli attribution background status
```

The first command grants local history collection and inference consent and performs the same session-based matching used by the background job. By default, the job collects every 3 minutes and matches every 30 minutes when work is due. `clockoli attribution background disable` stops the job. Background scheduling uses launchd on macOS, the systemd user session on Linux, and Task Scheduler on Windows. An existing launchd job keeps its configured intervals until disabled and enabled again; old jobs with an algorithm flag continue to tick with a migration warning. Historical experiment replay is available through `clockoli attribution replay`. The installed CLI and scheduler are not changed merely by building this branch.


Ordinary sync periodically removes disposable attribution preparations after 14 days, or sooner to keep the disposable portion of each managed cache at about 512 MiB and 512 workspaces. Local diagnostics and rebuildable resource markers have separate 30-day retention and size limits. The live session matcher keeps its verified catalog graph in memory instead of writing a new copy for each revision.

The browser bridge retains up to eight recent completed exports for the active account and repository under ordinary use. Sync also expires exports older than 48 hours while retaining the latest two. The active request, newly completed exports that a reader may still be using, and unrecognized files are protected. Copy a snapshot to a separate private directory if you need it for offline replay.

The database, assignments, verified provider receipts, and reservations for uncertain requests are durable and outside the disposable cache limit. Maintenance leaves caller-supplied offline replay directories alone.

## Bootstrap

The repository was initialized from [WakaTime CLI](https://github.com/wakatime/wakatime-cli) at commit `7ab26b5db6fe233fd7ead543bf70ffae2dd7c188` (BSD-3-Clause). Preserve its original copyright, license and history.

The upstream history and license are retained. Clockoli now has its own local-only entrypoint; the upstream packages remain in the tree for reuse. The Go module is github.com/Clockoli/cli; upstream history and copyright notices are retained. Do not use the inherited WakaTime installer or release scripts.

## Development snapshot

```sh
go build -o clockoli .
./clockoli version
./clockoli scan --since 2026-11-25T00:00:00Z
./clockoli scan --harness hermes
```

The scan outputs allowlisted JSON observations from Codex, Claude Code, Hermes and OpenCode. Codex also has explicit lifecycle turns; Hermes reads timestamped user, assistant and tool messages from committed SQLite/WAL data and deduplicates copied messages by their source UID. These are evidence, not fabricated turn durations. Other sources currently expose observations only. Local Claude snapshots read whole transcripts, including usage-only assistant records; oversized records are skipped with a partial-scan warning, while the inherited incremental parser still uses its bounded tail. Recent Hermes scans select candidate sessions from message timestamps rather than session activity metadata, so stale session metadata does not hide late messages. Scans are snapshots with isolated temporary cursors and per-run pseudonymous IDs, not a durable daemon or synchronization format. Token totals, model names and project paths are not included in the JSON report. No API key, network submission, WakaTime config changes, or raw prompt output is required. A partial scan exits nonzero while retaining its JSON report. Zero observations does not prove the agent is absent.

Persistent local collection supports Codex and Claude JSONL plus Hermes and OpenCode SQLite. It reads agent sources without modifying them and stores only normalized metadata in a local database with keyed, source-stable identities. Claude's incremental JSONL reader accepts complete records up to 16 MiB per line; malformed or larger records remain partial without advancing past them, and other agents retain their existing bounds. Hermes streams bounded message and session pages from one verified SQLite read transaction into a private replacement stage; only a complete snapshot is published. A changed Hermes main file causes at most one fresh-stage retry; persistent changes remain `partial/io` without publishing staged rows. OpenCode publishes a verified full SQLite replacement atomically. Failed reads retain previously published evidence, and only successful exhaustive discovery can mark a vanished source missing. An agent with no installed history is reported as unavailable, not as a collector failure. No observations are synchronized to GitHub; the ephemeral `scan` command retains its separate per-run identities. There is no background daemon.

OpenCode SQLite collection has synthetic test coverage only, not validation against installed OpenCode history. The local SQLite-driver fork verifies the connection's opened main file against the held source handle while retaining the default WAL-capable VFS; native Windows handle/WAL behavior has not yet been tested. Hermes discovery, a read-only full metadata snapshot, and one local durable metadata collection completed against a single local source. This does not establish every profile, continuously changing source, or cross-platform runtime behavior. These limits must not be described as four-harness real-world validation.

## Persistent collection reports

`clockoli collect --harness codex` reports `state` for the selected harness run, while `summary` describes every source already stored in the database. Thus a complete Codex run may have `summary.partial: true` because a different harness remains partial. Per-harness `observations` and `usage_events` count rows committed by this run; a replacement staged across several runs reports all staged rows only after successful promotion, and partial staging reports zero. These are row counts, not token totals.

With `--db PATH`, the database's parent is also the private identity-key directory. On Unix, it must have `0700` permissions; on Windows, it must have a protected, token-user-owned ACL granting access only to that user, SYSTEM and Administrators. The CLI creates missing private directories and files with these protections, but refuses an existing unsafe parent rather than changing its permissions or ACL. On Windows, the database parent must also grant inheritable full access to the token user even when the identity key is stored elsewhere, because SQLite sidecars inherit its ACL. Existing SQLite WAL, SHM and journal files must be private regular files; unsafe sidecars are refused before the key is created or SQLite is opened. Read commands do not create or change storage.

## Local Clockoli time import and attribution

The [attribution contract](docs/clockoli-first-attribution.md) describes the separate local time-entry projection and evidence-based matching. Supply an explicit Clockoli v1 monthly file for a partial, additive import or an explicitly authorized **complete personal-branch export directory** for an authoritative import:

```sh
clockoli import --source ./export/times/2026-11/example.jsonl --destination github:123 --db ./private/activity.db
clockoli import --source ./export --destination github:123 --complete --db ./private/activity.db
clockoli enrich --days 30 --db ./private/activity.db
clockoli match --days 7 --db ./private/activity.db
clockoli report --days 7 --db ./private/activity.db
clockoli candidates --days 7 --db ./private/activity.db
```

`github:123` is the **immutable numeric ID of the private time repository**, not the issue's repository and not an ID inferred from a directory name. Never use `--complete` with a filtered or incomplete export: only that explicit assertion permits deletion of missing records within its validated actor scope. A complete directory requires `.clockoli/user.json` and `.clockoli/tasks.json`; the index must agree with all completed monthly records, but even that cannot prove a consistently filtered copy is complete. Empty `active/.gitkeep` and `times/.gitkeep` scaffolding from an initialized personal branch is accepted; unexpected or nonempty files are rejected. Running records are validated, excluded from matching, and counted as `running_excluded`. Parse/validation fails before private storage is opened. Imports retain keyed task identities and intervals, not descriptions or raw logs; source and collector writes stay independent. Matching considers individual observations within half-open UTC intervals. Temporal overlap alone is a low-confidence candidate, **not a confirmed issue assignment**; multiple candidate tasks remain ambiguous. `clockoli enrich` inspects only bounded first-line Codex metadata for already-collected sources in its rolling window; it stores keyed repository and narrowly parsed branch-issue evidence, never working directories or raw branches. A verified repository agreement can produce a medium-confidence candidate; a mismatch suppresses it, while no rule automatically confirms a task. Initial session context is limited to four hours and does not claim later tasks in a long-running session. A partial enrichment result must be retried or disclosed; unavailable repository metadata remains unknown, not a failed collector. `clockoli candidates` supplies opaque local handles for `clockoli explain --observation HANDLE`, then `clockoli decide --observation HANDLE --task HANDLE --action confirm|reject|unreject` records a manual decision with a bounded local history. To reconcile older edits or inspect history, pass `--days N` and optionally `--at RFC3339` to `enrich`, `match`, `report`, or `candidates`. Repeated `match` calls drain bounded pending work; check `partial` before treating a report as complete. Reports do not allocate cumulative or session-level token usage or infer active execution duration from session wall-clock span. No GitHub OAuth, issue enumeration, project scans, LLM, remote synchronization, or daemon is involved.

Enrichment verifies the collector's committed prefix SHA-256 and physical source identity, streaming at most 128 MiB without parsing transcript content. Changed or oversized sources are rejected until recollected or handled separately; partial JSON results exit nonzero. `--limit` bounds relevant source metadata reads, not discovery of known Codex history roots or database lookups; the command also has a 60-second deadline. Issue evidence belongs to each validated overlapping time record, not every record sharing a stable task ID; conflicting repository or issue keys stay low-confidence. Replacing a source, reparenting an observation to another session, or changing an evidence anchor invalidates affected derived candidates before bounded reconciliation, preserving manual decisions.

`clockoli candidates` returns an `items` page and `has_more`. If more remain, repeat with the same `--at` and `--days`, passing `next_after_ms` as `--after-ms` and `next_after_id` as `--after-id`; pin `--at` for stable page boundaries. Matching fails transactionally instead of silently omitting candidates when over 1,000 distinct non-rejected tasks overlap one observation. A copied directory whose index and records were both filtered consistently still cannot be proved complete.

Matching also fails without publishing partial candidates if both the indexed past-side and future-side scans exceed 4,096 time entries for an observation, even when only a few distinct tasks actually overlap. This bounded-work tradeoff needs a future indexed interval-search implementation for dense histories; `--limit` alone cannot overcome it. Do not use a filtered `--complete` import to bypass the limit.

## Scope

- One Go executable for macOS, Linux and Windows, including remote servers.
- Automatic local discovery and read-only collection from Codex, Claude Code, Hermes and OpenCode.
- Reuse upstream parsers, checkpointing, Git context and offline queue algorithms.
- Preserve observed turn boundaries and distinguish uncertain timing; never infer human inactivity from absent agent events.
- Match against actual Clockoli timer records locally, without mandatory paid LLM APIs.
- Keep any future export limited to allowlisted metadata; no raw prompts, code, tool output, secrets or absolute paths. No agent observations are currently synchronized to GitHub.
- Optional harness integrations may trigger collection; never require project instructions or MCP configuration.
- Keep agent observations separate from human billing records.

The browser extension lives at https://github.com/Clockoli/clockoli.

## CLI distribution notices

The native Linux/macOS/Windows CI artifacts package the root BSD `LICENSE`, `UPSTREAM.txt`, target-specific third-party notices and a binary-matched compiled dependency manifest. See [third-party notices and verification](docs/third-party-licenses.md) for local generation, the supported artifact scope and the legal-review boundary.
