# Phase 5 · Upstream parser reuse

[Capability table](CAPABILITIES.md) · [Inventory by file](inventory.tsv) · [Exact normalized upstream diff](upstream.diff)

Start at `dc65da5a`, a descendant of `1249c2c0`. No later attribution experiments are included. The original four collectors still run by default. The 22 generic parsers can be explicitly enrolled for local collection. Only Kimi and the legacy KiloCode resume flow have origin checks sufficient to enter task attribution. Ten schema examples are fixture-only. The other 20 specialized upstream parsers remain available to WakaTime but have no Clockoli collector.

## What runs

The normal `collect` and automatic sync call the same optional discovery step. Restricted agent runs, custom databases and diagnostic workspaces are isolated. Missing grants on a fresh install cause no native reads. The normal scheduler can collect before Chrome responds. Activity and physical cursors use the original store. JSONL verifies the prefix and decodes an append, recovering a session header where needed. Mutable JSON and SQLite use image comparison, including the WAL, and rebuild only changed sources. A completed discovery retires missing paths. An unavailable directory, failed query or failed identity check does not prove deletion.

Each original parser enters the shared observer via a private Go context. Only grant-selected paths are read. Existing JSON event conversion, SQL row decoding, container handling and ZCode's transformed projection are reused. No WakaTime plugin, heartbeat payload, agent server or inference endpoint changes. No upstream binaries or source generators run at build time.

The generic scheduler group uses the current actor and complete bridge catalog. It reconstructs authenticated evidence for indexing and passes through the same source, corpus, activity, lexical preflight, provider projection, decision cache, publication and resource code. The mapping binds opaque source and observation IDs to the committed cursor. A grant, dependency or source change at dispatch or publication fails closed. Cache files use the ordinary validated result and incomplete marker conventions in a private namespace. No provider invocation for probable-only input. Owner-only local collection is also available without semantic permission. No grant broadens the four-agent consent.

The original diagnostics `generic list`, `generic collect` and `generic review` remain separate. Offline review continues to leave semantic cases pending. Its optional adjacent-input context is limited to granted generic requests in diagnostics. Automatic processing does not enable that experiment. The original ranking, admission thresholds, prompt, batch format, case keys, cost semantics and calendar are unchanged.

## Browser compatibility

The existing extension at `b6ad4f9` rejects the entire v1 document on an unknown agent, and rejects unlinked task entries. The full internal calendar projection and task ledger contain generic assignments. The final v1 writer exposes only supported agents, remaps task ordinals and marks the daily run partial if it omits generic work. Specialist-only documents pass through unchanged. The browser cannot display Kimi or KiloCode until its agent allowlist, counter checks, timing validation and labels support them. No agent is relabeled. This branch does not change the extension.

## Explicit enrollment

No file is created by installation. In a private test profile initialize Clockoli normally, with its existing history consent. For additional reads, create `generic-grants.json` alongside `activity.sqlite` in the user config directory under `clockoli/activity`. Use an owner-only directory and file (0700 and 0600 on Unix, equivalent owner ACL on Windows). Example local-only enrollment for a fictional account follows.

```json
{
  "destination": "github:12345:clockoli/users/100",
  "login": "example",
  "actor_kind": "human",
  "actor_id": "github:100",
  "inference_provider": "none",
  "sources": [
    {"provider":"kimi","root":"/absolute/kimi","project":"/absolute/src/example"},
    {"provider":"zcode","root":"/absolute/zcode/cli/db","project":"/absolute/src/example","files":["db.sqlite"]}
  ]
}
```

Use the time repository's numeric ID and branch and the exact bridge actor. `inference_provider` accepts `none` or an explicit `codex`. The latter also requires current MVP consent, the normal provider configuration and an exact authorized scope. Only authorize paths containing data the user intends Clockoli to read. An authorized project must have a canonical local `.git/config` with one recognized GitHub origin. No credential in the URL. Do not grant a shared or unrelated history directory.

Kimi discovers project-bound session folders using native workspace metadata. KiloCode requires the legacy `globalState.json` task history and task-relative UI files. Crush requires the project's `.crush` directory. The 19 additional profiles require `files` listing individual root-relative paths inside a canonical directory. These grants track changes to listed files without scanning the home directory. A new filename requires a new grant. See the [supported shapes](CAPABILITIES.md). No absolute paths in `files`, symlinks, hard links, duplicate grants for a file, arbitrary SQL, automatic activation of newly registered providers or fallback to titles. Empty `sources` or removal of the grant file retires enrolled generic sources on the next complete unrestricted collection. Revoke the grants before switching accounts.

Limits include 32 grants, 512 sources, 192 MiB per source image, 200,000 records, 20,000 observations per read and 8 MiB of normalized text. The ordinary provider batch bound still applies. Mutable images can require full bounded reads. A failed generic group may delay other generic work. Specialist groups continue independently. This branch neither installs nor restarts the scheduler.

## Updating upstream

1. Run the baseline commands at the repository root. The comparison reads a Git archive, parses the registry text and compares all upstream-owned Go files under `pkg/ai`, including tests, companion files and stubs. It only rewrites the import module prefix. An unknown registry shape stops the audit. Generated output is a review artifact. Never automatically apply a future diff.
2. Fetch a candidate and review new constructors, removed names, changed parser files and shared hook signatures. Keep the upstream lock until the comparison and fixtures have been reviewed. Bring over the approved upstream source changes, preserving license, module prefix and shared hooks. Update the lock, audit pin and expected test counts together.
3. Register the original Go type and capability declaration in `pkg/ai/clockoli_providers.go`. Add source and field rules in `clockoli_profiles.go`, a fixed SQL projection in `clockoli_routes.go` only for a DB, and an opaque harness name in `internal/activitystore/store.go` if missing. Leave weak or unconfirmed evidence local. A new origin proof requires independent review before enabling request indexing or assignment.
4. Add an upstream-shaped fixture and negative tests in `internal/activitycollect/generic_profiles_test.go`. Recheck the declaration against the native contract. Update the table, reproducible inventory and diff. Run the tests below. Registration never authorizes a user's files.

```sh
go run ./tools/parser-audit > /tmp/clockoli-upstream.diff 2> /tmp/clockoli-inventory.tsv
cmp /tmp/clockoli-upstream.diff docs/native-generic/phase5/upstream.diff
cmp /tmp/clockoli-inventory.tsv docs/native-generic/phase5/inventory.tsv
git fetch --no-tags https://github.com/wakatime/wakatime-cli.git HEAD
go run ./tools/parser-audit -revision "$(git rev-parse FETCH_HEAD)" > /tmp/clockoli-candidate.diff 2> /tmp/clockoli-candidate.tsv
diff -u docs/native-generic/phase5/inventory.tsv /tmp/clockoli-candidate.tsv
go test -count=1 ./tools/parser-audit ./pkg/ai ./internal/activitycollect ./internal/clockoli
go test ./...
go test -race ./...
go vet ./...
git diff --check
```

The test for the original heartbeat projection covers all generic registrations. The route tests exercise restart, unchanged replay, append or mutable update, same-byte replacement and deletion. `TestGenericAuthorizedAutomaticGroup` uses normal collection in a private home, a transport fixture and the existing test provider. Corroborated deterministic cases reach calendar projection. The synthetic provider abstains on semantic cases. An invalid second response tests receipt reuse. File removal tests revocation. These tests do not establish live agent support or exercise a real model.

## Maintenance budget

Counts are physical Go lines including comments and blanks. The scope is the generic source/collection modules, including the fields and wrappers inherited from Phase 4B. Existing MVP files with small call-site edits are excluded from the module totals.

| Area | Count |
|---|---:|
| Upstream-owned Go files scanned | 131 |
| Changed upstream implementation files | 8 shared, 0 individual |
| Upstream test files with differences, including import ordering | 7 |
| Generic implementation and diagnostic modules | 2,691 lines |
| Of those, isolated diagnostic command | 156 |
| Typed provider profiles, registrations and database plans | 141 |
| Existing provider-specific discovery, protocol and origin blocks | 157 |
| Remaining shared integration, normalization and review | 2,237 |
| Isolated specialized scan and platform wrappers | 328 |
| Additional per-provider executable transcript readers for the 22 | 0 |

The 2,691 lines cover `pkg/ai/clockoli_{observer,profile,profiles,providers,routes,generic_origin,generic_reader,generic_links_unix,generic_links_windows}.go`, both `internal/{activitycollect,activitystore}/generic.go` and `internal/clockoli/cli_generic{,_auto,_review}.go`. The configuration count uses the full 102-line profile module, the 24-line registry and 15-line SQL plan section. Provider-specific blocks count origin lines 121–224, 253–260, 267–274 and 285–290, plus reader lines 213–237 and 244–249. This includes guard scaffolding. Shared code still contains format gates. For example, Mux added one registration, one profile reusing the chat shape, one harness literal, one fixture row and no executable reader. It remains fixture-only until its real schema and human channel are verified.

The eight upstream files are `ai.go`, `generic_json.go`, `generic_provider.go`, `generic_sqlite.go`, `generic_sqlite_stub.go`, `sqlite.go`, `sqlite_cursor.go` and `sync_lock.go`. Most changes predate this phase. The original MVP had individual changes to `claude.go`, `hermes.go` and `opencode_stub.go`. Clockoli now owns the full local Claude scan, oversized-line warning and token fallback, the bounded Hermes query, and unsupported-target OpenCode stubs. The four specialist collectors remain separate. Phase 4A/B also supplied private filesystem and SQLite identity portability, a narrow collection tie-break for a single Codex slot, generic corpus and resource joins, an offline-only deterministic translation mode and a guard against unsafe generic context. No post-4B experimental matching code was imported.
