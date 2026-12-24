# Clockoli CLI

Clockoli matches local AI agent work to existing Clockoli tasks and stores confirmed analytics in your personal time-data branch.

```sh
clockoli init
clockoli start
clockoli status
clockoli stop
```

`init` connects to your existing Clockoli time repository using Git and your GitHub SSH account. Enter a repository or personal-branch URL, or use `owner/repository`. Clockoli verifies branch ownership and access. An existing valid connection is reused.

`start` starts the native background job. Clockoli reads local agent histories, uses the authenticated Codex CLI for task attribution, and publishes confirmed analytics to the connected personal branch. Ordinary collection runs every 3 minutes and semantic matching runs every 30 minutes when due. New confirmed resources also publish after collection-only cycles. The first start includes eligible historical work already confirmed in the local ledger.

Native collection supports Codex, Claude Code, Hermes and OpenCode. Coverage depends on the available histories and their native measurements. Published records include confirmed task references, AI execution intervals, models when available and native resource measurements. Agent conversations, prompts, outputs and attribution receipts are kept out of the repository. Human time stays in its existing files. The CLI can operate with Chrome closed. The browser extension reads published results in AI Analytics from the same authorized Git repository, including from another computer.

`status` shows the repository, scheduler, recent work, Git publication, and any action needed. If Git or SSH is temporarily unavailable, the background job keeps collecting locally and retries. `stop` safely finishes the in-flight cycle and pauses future work. Restarting keeps the connection, measured resources and pending work. Historical Git revisions retain records already published. If status is degraded, check the source and publication diagnostics before reconnecting an already initialized installation.

Requires Git, OpenSSH, an SSH key available to your user session and an authenticated Codex CLI. Background jobs use launchd on macOS, systemd on Linux and Task Scheduler on Windows.

[AI Record v1](docs/git-ai-record-v1.md) · [Developer diagnostics](docs/cli-diagnostics.md) · [WakaTime parser reuse](docs/native-generic/phase5/README.md)
