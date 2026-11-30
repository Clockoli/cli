# Clockoli CLI

Local-first AI agent activity collector for Clockoli. GitHub remains the storage and synchronization backend; no Clockoli-hosted backend is required.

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

Persistent local collection supports Codex and Claude JSONL plus Hermes and OpenCode SQLite. It reads agent sources without modifying them and stores only normalized metadata in a local database with keyed, source-stable identities. Hermes streams bounded message and session pages from one verified SQLite read transaction into a private replacement stage; only a complete snapshot is published. OpenCode publishes a verified full SQLite replacement atomically. Failed reads retain previously published evidence, and only successful exhaustive discovery can mark a vanished source missing. An agent with no installed history is reported as unavailable, not as a collector failure. No observations are synchronized to GitHub; matching and daemon lifecycle remain unimplemented. The ephemeral `scan` command retains its separate per-run identities.

OpenCode SQLite collection has synthetic test coverage only, not validation against installed OpenCode history. The local SQLite-driver fork verifies the connection's opened main file against the held source handle while retaining the default WAL-capable VFS; native Windows handle/WAL behavior has not yet been tested. Hermes discovery, a read-only full metadata snapshot, and one local durable metadata collection completed against a single local source. This does not establish every profile, continuously changing source, or cross-platform runtime behavior. These limits must not be described as four-harness real-world validation.

## Persistent collection reports

`clockoli collect --harness codex` reports `state` for the selected harness run, while `summary` describes every source already stored in the database. Thus a complete Codex run may have `summary.partial: true` because a different harness remains partial. Per-harness `observations` and `usage_events` count rows committed by this run; a replacement staged across several runs reports all staged rows only after successful promotion, and partial staging reports zero. These are row counts, not token totals.

With `--db PATH`, the database's parent is also the private identity-key directory. On Unix, it must have `0700` permissions; on Windows, it must have a protected, token-user-owned ACL granting access only to that user, SYSTEM and Administrators. The CLI creates missing private directories and files with these protections, but refuses an existing unsafe parent rather than changing its permissions or ACL. On Windows, the database parent must also grant inheritable full access to the token user even when the identity key is stored elsewhere, because SQLite sidecars inherit its ACL. Existing SQLite WAL, SHM and journal files must be private regular files; unsafe sidecars are refused before the key is created or SQLite is opened. Read commands do not create or change storage.

## Clockoli-first issue attribution design

The [attribution contract](docs/clockoli-first-attribution.md) uses validated Clockoli work-record intervals as the primary future task candidates. A versioned index prepares stored observations for future bounded UTC interval queries, including retrospective reconciliation after a late time-entry edit. Collection remains independent of assignments and token accounting; time-record import, matching, manual decisions, and GitHub synchronization are not implemented.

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
