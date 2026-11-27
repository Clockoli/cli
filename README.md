# Clockoli CLI

Local-first AI agent activity collector for Clockoli. GitHub remains the storage and synchronization backend; no Clockoli-hosted backend is required.

## Bootstrap

The repository was initialized from [WakaTime CLI](https://github.com/wakatime/wakatime-cli) at commit `7ab26b5db6fe233fd7ead543bf70ffae2dd7c188` (BSD-3-Clause). Preserve its original copyright, license and history.

The complete upstream source and Git history are retained. The inherited CI/CD workflows were removed from the active tree. This is a reference baseline, not a usable Clockoli executable. The Go module, entrypoint and WakaTime API implementation still belong to upstream: do not run or install the inherited binary or supply it with Clockoli credentials. Remove the upstream service integration, update module and executable names, and add Clockoli-specific tests before releasing or installing.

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
