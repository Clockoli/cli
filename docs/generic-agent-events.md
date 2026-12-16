# Local preview of generic agent events

Use this branch to check what a WakaTime parser can supply to Clockoli before the conversion to heartbeats. The preview runs on demand and does not change the four-agent background inventory, existing matching permissions, or calendar.

## Try it from this checkout

```sh
go run . scan-generic --list
go run . scan-generic --harness droid --since 2026-12-15T00:00:00Z
```

Choose a name from the list. An explicit `--harness all` reads all registered providers in the current OS profile, including paths specified by their environment variables. Use it only when the whole profile is in scope. Listing names does no discovery. There is no install step.

The command returns a JSON array of per-agent counters. A source is a discovered file or database. One event can carry both a user instruction and usage, so the counters overlap. Zero sources means no eligible source was found under the selected discovery rules. It cannot establish that the application is absent. With a cutoff, undated events are counted in `undated` and omitted from the other counts. Without a cutoff they are included. A container update time can select its children, but cannot establish execution time.

An incomplete read sets `partial` and exits 1 after reporting other agents. Invalid options exit 2. Counts from incomplete sources are diagnostic. No transcript, path, model, ID or token total is printed. The command does not start WakaTime sync, send diagnostics, contact an inference provider, or write the Clockoli ledger or WakaTime cursor files.

## Integration boundary

1. `pkg/ai/clockoli_generic.go` lists the allowed parser constructors. Each original `Parse` discovers its configured locations and supplies its own extensions, containers, SQLite filters, projections and counter conventions.
2. One opt-in branch at `parseGenericAIProvider` passes the provider to the local snapshot reader. Without the private per-call context value, WakaTime processing continues as before. ZCode enters this function directly. The other 21 parsers enter through `parseGenericProvider`.
3. Clockoli uses the shared path discovery, JSON helpers, generic event decoding and read-only SQLite helpers. It reads the decoded role and message blocks while they are still available. It does not use arbitrary `title`, `request` or API prompt values as proof of a user instruction. The ZCode projection retains its native parent checks.
4. `ai.ScanGeneric(ctx, name, since, visit)` exposes ephemeral `GenericEvent` values to a local visitor. A nil visitor enables counts only. The event fields are excluded from JSON. The visitor must not log, persist or forward raw evidence. A user role is only source evidence. Work relevance, scope, privacy and attribution remain separate checks. A visitor error stops the scan. Discard incomplete snapshots.

## Evidence limits

- Source, table, position and part identify an observation within a snapshot. Positions are byte offsets for JSONL, ordinals for JSON or text, and row IDs, primary keys or ordered row positions for SQLite. They are not a durable cross-revision identity. A filename hint stays separate from a native session ID.
- JSONL is streamed from the beginning. Malformed and oversized lines mark the result incomplete without blocking later records. Single JSON and plain text documents are bounded by the shared transcript record size. SQLite reads use read-only mode, an explicit snapshot and the shared byte and time limits. This is a fresh snapshot per invocation. There is no persistent progress or automatic replay.
- The adapter retains separate usage observations, provider counter mode and cache inclusion where declared. Some upstream decoders combine or approximate counters. Session totals and nested messages can overlap. Do not add them together or use them as task metrics. No lifetime, heartbeat gap or modification time becomes an execution duration.
- Support here means that the provider can route evidence through the preview. Native schema versions, actual prompt coverage, parent ownership, timing, authorization, resource deduplication and real-data accuracy require separate verification before allowing a provider into automatic reporting.

## Updating the WakaTime sources

Keep the individual upstream parsers unchanged. Preserve the small local branch in `pkg/ai/generic_json.go` and review changes to the provider structure, generic decoders, query callbacks and token semantics. The registration list is deliberately explicit. Review a new parser before adding its constructor and a routing fixture. If an existing provider bypasses the shared entry point, the preview reports a failure.

```sh
go test ./pkg/ai ./internal/clockoli -run '^TestGenericClockoli' -count=1
go test ./...
```

The tests use temporary profiles, with a routing fixture for each of the 22 providers. They check the shared formats and representative native cases. They do not establish live support for every provider.
