package clockoli

import (
	"fmt"
	"io"
)

func writeDiagnosticsHelp(stdout io.Writer) {
	fmt.Fprintln(stdout, "Clockoli CLI "+Version+"\nUsage: clockoli scan [--since RFC3339] [--harness all|codex|claude|hermes|opencode]\n       clockoli collect [--db PATH] [--harness all|codex|claude|hermes|opencode]\n       clockoli import --source PATH --destination github:ID [--complete] [--db PATH]\n       clockoli enrich [--days 30] [--limit 128] [--at RFC3339] [--db PATH]\n       clockoli match [--days 7] [--limit 512] [--at RFC3339] [--db PATH]\n       clockoli report [--days 7] [--at RFC3339] [--db PATH]\n       clockoli candidates [--days 7] [--limit 512] [--at RFC3339] [--after-ms MS --after-id HANDLE] [--db PATH]\n       clockoli explain --observation HANDLE [--db PATH]\n       clockoli decide --observation HANDLE --task HANDLE --action confirm|reject|unreject [--db PATH]\n       clockoli status [--db PATH]\n       clockoli stats [--db PATH]\n       clockoli diagnose [--db PATH]\n       clockoli attribution init --db ABSOLUTE_PATH\n       clockoli attribution index --harness codex --source PATH [--db PATH]\n       clockoli attribution import --db ABSOLUTE_PATH --directory ABSOLUTE_PATH --storage-login LOGIN --destination SCOPE --actor-kind KIND --actor-id ID [--complete --attest-unfiltered]\n       clockoli attribution reconcile --db ABSOLUTE_PATH --directory ABSOLUTE_PATH --source ABSOLUTE_PATH [--harness codex|hermes] [--relationships ABSOLUTE_OFFLINE_JSON] --storage-login LOGIN --destination SCOPE --actor-kind KIND --actor-id ID --complete --attest-unfiltered --provider test|codex [--codex-executable ABSOLUTE_PATH --codex-model MODEL --task-allowlist ABSOLUTE_PATH --ack-codex-read-only-risk]\n       clockoli attribution preview --db ABSOLUTE_PATH --storage-login LOGIN --destination SCOPE --actor-kind KIND --actor-id ID\n       clockoli attribution proposals [--db PATH]\n       clockoli attribution explain --db ABSOLUTE_PATH --storage-login LOGIN --destination SCOPE --actor-kind KIND --actor-id ID\n       clockoli attribution pending [--db PATH] [--query-stdin]\n       clockoli attribution usage [--db PATH]\n       clockoli version")
	fmt.Fprintln(stdout, "       clockoli attribution replay --snapshot PRIVATE_COPY --out NEW_DIRECTORY --from YYYY-MM-DD --to EXCLUSIVE_DATE [--zone ZONE] [--replay RECEIPTS] [--downstream-only]")
	fmt.Fprintln(stdout, "       clockoli attribution sync [--consent-history]")
	fmt.Fprintln(stdout, "       clockoli attribution bridge setup [ABSOLUTE_BRIDGE_PATH]")
	fmt.Fprintln(stdout, defaults)
	fmt.Fprintln(stdout, "       clockoli attribution calendar")
	fmt.Fprintln(stdout, "       clockoli attribution preview")
	fmt.Fprintln(stdout, "       clockoli attribution usage")
	fmt.Fprintln(stdout, "       clockoli attribution discover --harness codex|hermes --output ABSOLUTE_PRIVATE_JSON")
	fmt.Fprintln(stdout, "       clockoli attribution port-offline --activity-db ABSOLUTE_PRIVATE_SQLITE --manifest ABSOLUTE_PRIVATE_JSON --graph ABSOLUTE_PRIVATE_JSON --output NEW_PRIVATE_DIRECTORY")
	fmt.Fprintln(stdout, "       clockoli attribution port-prepare --source-map ABSOLUTE_PRIVATE_JSON --identity-key ABSOLUTE_PRIVATE_KEY --alias-key ABSOLUTE_PRIVATE_KEY --hermes-state ABSOLUTE_PRIVATE_SQLITE --manifest ABSOLUTE_PRIVATE_JSON --graph ABSOLUTE_PRIVATE_JSON --output NEW_PRIVATE_DIRECTORY")
	fmt.Fprintln(stdout, "       clockoli attribution run --db ABSOLUTE_PATH --directory ABSOLUTE_PATH --source-map ABSOLUTE_PRIVATE_JSON --identity-key ABSOLUTE_PRIVATE_KEY --alias-key ABSOLUTE_PRIVATE_KEY --hermes-state ABSOLUTE_SEALED_SQLITE --graph ABSOLUTE_PRIVATE_JSON --cache-root ABSOLUTE_PRIVATE_DIRECTORY --storage-login LOGIN --destination SCOPE --actor-kind KIND --actor-id ID --cohort-start-utc UTC --cutoff-utc UTC --complete --attest-unfiltered --provider codex --codex-executable ABSOLUTE_PATH --codex-model MODEL --reviewed-sha256 HEX_DIGEST --ack-codex-read-only-risk")
	fmt.Fprintln(stdout, "       clockoli attribution port-infer --prepared PRIVATE_PORT_DIRECTORY --codex-executable ABSOLUTE_PATH --codex-model MODEL --reviewed-sha256 HEX_DIGEST --ack-codex-read-only-risk")
	fmt.Fprintln(stdout, "       clockoli import-chatgpt --source conversations.json|EXPORT_DIRECTORY --account LOCAL_ACCOUNT [--db PATH] [--dry-run]")
	fmt.Fprintln(stdout, "       clockoli match-chatgpt --account LOCAL_ACCOUNT --from YYYY-MM-DD --to EXCLUSIVE_DATE --provider codex --ack-codex-read-only-risk [--db PATH]")
	fmt.Fprintln(stdout, "       clockoli import-chats --source EXPORT_FILE_OR_DIRECTORY --account LOCAL_ACCOUNT --from YYYY-MM-DD --to EXCLUSIVE_DATE --provider codex --ack-codex-read-only-risk [--format chatgpt|claude|gemini] [--db PATH] [--dry-run]")
	fmt.Fprintln(stdout, "       clockoli import-chats --source EXPORT_FILE_OR_DIRECTORY --account LOCAL_ACCOUNT [--format chatgpt|claude|gemini] [--db PATH] [--dry-run]")
	fmt.Fprintln(stdout, "       clockoli match-chats --account LOCAL_ACCOUNT --from YYYY-MM-DD --to EXCLUSIVE_DATE [--format all|chatgpt|claude|gemini] --provider codex --ack-codex-read-only-risk [--db PATH] (compatibility)")
}
