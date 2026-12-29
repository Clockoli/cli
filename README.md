# Clockoli CLI

Clockoli matches local AI agent work to existing Clockoli tasks and stores confirmed analytics in your personal time-data branch.

```sh
clockoli init
clockoli start
clockoli status
clockoli stop
```

### Install on macOS

Download the CI artifact for your Mac (`arm64` for Apple Silicon, `amd64` for Intel). From the extracted artifact directory run:

```sh
shasum -a 256 -c SHA256SUMS &&
  mkdir -p "$HOME/.local/bin" &&
  install -m 755 ./clockoli "$HOME/.local/bin/clockoli"
```

Add `export PATH="$HOME/.local/bin:$PATH"` to `~/.zshrc` once, then open a new terminal or run `source ~/.zshrc`. Run `clockoli version` to check the source revision and platform.

The current CI binaries are ad hoc signed. If macOS blocks a verified copy on first launch, dismiss the alert and use **System Settings → Privacy & Security → Open Anyway** to approve that copy. [Apple’s instructions](https://support.apple.com/en-gb/guide/mac-help/mh40617/mac).

`init` connects to your existing Clockoli time repository using Git and your GitHub SSH account. Enter a repository or personal-branch URL, or use `owner/repository`. Clockoli verifies branch ownership and access. An existing valid connection is reused.

`start` starts the native background job. Clockoli reads local agent histories, uses the authenticated Codex CLI for task attribution, and publishes confirmed analytics to the connected personal branch. Ordinary collection runs every 3 minutes and semantic matching runs every 30 minutes when due. New confirmed resources also publish after collection-only cycles. The first start includes eligible historical work already confirmed in the local ledger.

Native collection supports Codex, Claude Code, Hermes and OpenCode. Coverage depends on the available histories and their native measurements. Published records include confirmed task references, AI execution intervals, models when available and native resource measurements. Agent conversations, prompts, outputs and attribution receipts are kept out of the repository. Human time stays in its existing files. The CLI can operate with Chrome closed. The browser extension reads published results in AI Analytics from the same authorized Git repository, including from another computer.

`status` shows the repository, scheduler, recent work, Git publication, and any action needed. If Git or SSH is temporarily unavailable, the background job keeps collecting locally and retries. `stop` safely finishes the in-flight cycle and pauses future work. Restarting keeps the connection, measured resources and pending work. Historical Git revisions retain records already published. If status is degraded, check the source and publication diagnostics before reconnecting an already initialized installation.

Requires Git, OpenSSH, an SSH key available to your user session and an authenticated Codex CLI. Background jobs use launchd on macOS, systemd on Linux and Task Scheduler on Windows.

[AI Record v1](docs/git-ai-record-v1.md) · [Developer diagnostics](docs/cli-diagnostics.md) · [WakaTime parser reuse](docs/native-generic/phase5/README.md)
