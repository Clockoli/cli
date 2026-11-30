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

GitHub sync, durable identities, matching, daemon lifecycle and non-Codex turn reconstruction are not implemented yet.

## Scope

- One Go executable for macOS, Linux and Windows, including remote servers.
- Automatic local discovery and read-only collection from Codex, Claude Code, Hermes and OpenCode.
- Reuse upstream parsers, checkpointing, Git context and offline queue algorithms.
- Preserve observed turn boundaries and distinguish uncertain timing; never infer human inactivity from absent agent events.
- Match against actual Clockoli timer records locally, without mandatory paid LLM APIs.
- Export only allowlisted metadata to private GitHub storage; no raw prompts, code, tool output, secrets or absolute paths.
- Optional harness integrations may trigger collection; never require project instructions or MCP configuration.
- Keep agent observations separate from human billing records.

The browser extension lives at https://github.com/Clockoli/clockoli.

## CLI distribution notices

The native Linux/macOS/Windows CI artifacts package the root BSD `LICENSE`, `UPSTREAM.txt`, target-specific third-party notices and a binary-matched compiled dependency manifest. See [third-party notices and verification](docs/third-party-licenses.md) for local generation, the supported artifact scope and the legal-review boundary.
