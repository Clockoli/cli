# Local exported chat histories

The built-in `chatexport` source reads unpacked ChatGPT, Claude web/Desktop, and Gemini Apps Activity exports. It uses the existing ActivityStore and Strategy D session matcher. With a date range, one command imports, matches changed instructions, saves decisions and publishes the current calendar. Without a date range, it imports without inference. No separate process, database, login, or WakaTime parser changes are required.

```sh
clockoli import-chats --source /absolute/export --account personal --from 2026-08-26 --to 2026-08-27 --provider codex --ack-codex-read-only-risk --dry-run
clockoli import-chats --source /absolute/export --account personal --from 2026-08-26 --to 2026-08-27 --provider codex --ack-codex-read-only-risk
```

`--from` is inclusive UTC; `--to` is exclusive UTC. `--format chatgpt|claude|gemini` resolves ambiguous input. `--dry-run` reports import volume and the classification plan without writing or calling the model. It reports a limited plan if the authorized local task catalog is unavailable. `--db /absolute/private/activity.sqlite` selects an isolated store; calendar publication from a custom database also requires an explicitly configured isolated bridge directory. Matching requires the existing authorized local Clockoli task catalog and explicit transmission acknowledgement. Repeating an unchanged import reuses decisions without inference. `match-chats` remains available for existing scripts, as do the legacy `import-chatgpt` and `match-chatgpt` commands.

| Source | Supported input | Native conversation/message IDs | Context and branch evidence | Other evidence | Current limit |
| --- | --- | --- | --- | --- | --- |
| ChatGPT | `conversations.json`, numbered JSON parts | Conversation and node IDs; message ID may fall back to node ID | `mapping`, `current_node`, selected branch and order | Title, role, text parts, optional time; unsupported parts counted | Ambiguous branch without `current_node` is withheld |
| Claude web/Desktop | Conversation JSON array or object containing `conversations`; `chat_messages` with `uuid`, `sender`, `content`/`text`, `created_at` | Conversation UUID; message UUID where available, otherwise position scoped to conversation | Export order; nonlinear parent references are withheld without a verified selected branch | Name/title, text blocks, optional time, attachment counts | Position fallback can change after insertion; local Claude Code remains a separate source |
| Gemini Apps Activity | Takeout `MyActivity.json` and `MyActivity.html`, including numbered parts | Event ID if supplied; otherwise content/time/URL fingerprint plus occurrence number. No inferred conversation ID | Each prompt is an isolated instruction; no time-based chat reconstruction | `Prompted ...` user text; `safeHtmlItem`/HTML response where identifiable; optional time and attachment counts | Derived ID can change when prompt metadata changes or identical events are repartitioned; HTML needs recognizable `outer-cell` and `<time datetime>` for dated instructions |

Gemini's Takeout **My Activity → Gemini Apps** is the activity source; the separate Gemini product selection contains Gems and scheduled actions. Google documents My Activity as JSON or HTML with service-dependent fields. Claude confirms that its web/Desktop export includes conversations, but does not publish a complete stable JSON schema. The adapters therefore report missing and unsupported fields and have only been tested with synthetic fixtures. See [ChatGPT](../internal/chatgptimport/testdata/conversations.json), [Claude](../internal/chatexport/testdata/claude-conversations.json), [Gemini JSON](../internal/chatexport/testdata/MyActivity.json), and [Gemini HTML](../internal/chatexport/testdata/MyActivity.html).

The import report includes a `capabilities` count by conversation, plus added, updated, repeated, unsupported, unknown-time, and skipped counts. Nontext parts are counted and never turned into invented instructions. Unknown timestamps remain unknown and are not included in a dated matching window. Missing conversations in a partial export are retained. Manual decisions survive changed native content; dependent automatic decisions are retired and reconsidered. Exported chats have **unknown** execution time and native tokens; task links report `null` for both. Existing local-agent usage totals are unaffected. Calendar publication refreshes the current reporting week; exported chats without measured execution intervals cannot produce a timed AI strip. The installed calendar bridge displays timed work from its four supported live agent types; chat links remain available in the command result and ActivityStore.

To add a fourth source, implement a reader that emits `model.Conversation` and register it in `internal/chatexport/registry.go`, including structural detection and tests. ActivityStore, the matcher, and the report path use the shared model and require no service-specific table or matching rule.

Targeted local verification, using an inert provider:

```sh
GOCACHE=/private/tmp/clockoli-go-cache GOPROXY=off go test ./internal/chatexport ./internal/chatgptimport ./internal/activitystore ./internal/clockoli -run 'Test(SyntheticFormats|UnknownTimeAndRepeatedGeminiPrompt|MalformedAndMixedExports|GeminiSplitArchiveMoveAndIdenticalInstructions|SharedChatExport|ChatExportMigration|AllChatExportsStrategyDInertCycle|ImportChatsOneCommand|ChatGPT)' -count=1
```
