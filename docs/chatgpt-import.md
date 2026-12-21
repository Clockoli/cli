# Local ChatGPT history import

The shared three-service command and capability table are in [chats-export.md](chats-export.md). The commands below remain supported compatibility aliases and retain the original ChatGPT source, observation, and decision identities.

The Go importer accepts a `conversations.json` array or an unpacked directory containing `conversations.json` and numbered `conversations-1.json` / `conversations_001.json` files. Other archive JSON files and ZIP files are not imported. [A synthetic example](../internal/chatgptimport/testdata/conversations.json) is included. Real user exports have not yet been tested.

```sh
clockoli import-chatgpt --source /absolute/export/conversations.json --account personal --dry-run
clockoli import-chatgpt --source /absolute/export --account personal
clockoli match-chatgpt --account personal --from 2026-08-26 --to 2026-08-27 --provider codex --ack-codex-read-only-risk
```

`--db /absolute/private/activity.sqlite` selects an isolated ActivityStore for all three commands. Import does not call a provider. Matching uses the authorized local Clockoli task catalog and the ordinary session matching request, response, receipt and decision path; it can transmit selected conversation text only when explicitly invoked with the acknowledgement. The dates are UTC and the end date is exclusive. The matching result contains task links and `null` execution and token fields because the export has no native resource evidence. User messages with no native timestamp are retained locally but withheld from matching. Assistant replies are retained for possible future context support and are not classified.

The JSON report counts added, updated, repeated and skipped records, unsupported parts, unknown timestamps and branch points. Malformed JSON exits with a partial result; rerunning after repair preserves already imported native IDs. Account scope and conversation/message IDs determine identity, not the export path. Changing a selected branch or editing text retires affected automatic decisions; manual decisions remain intact.

Run the complete local inert provider test without an external model:

```sh
GOPROXY=off go test ./internal/chatgptimport ./internal/activitystore ./internal/clockoli -run 'Test(ChatGPT|BranchOrderParts|AmbiguousCycle|RegeneratedAssistant|FilesAndCorrupt|LargeStream)' -count=1
```

When a real export is available, verify filename variants, optional node/message fields, parent and children consistency, part-object shapes, timestamp units, archive size, reimport after a new branch, and whether ChatGPT's exported content contains source-specific resources. No resources should be inferred from question/answer spacing.
