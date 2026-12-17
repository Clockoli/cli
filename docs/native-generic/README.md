# Native generic collectors

See [Phase 5 parser reuse and automatic collection](phase5/README.md) for current support,
[Phase 4B](phase4b/README.md) for the earlier stabilization work. The following is the original Phase 4A reference.

**Independent review build. Disabled by default.** The four default collectors remain
Codex, Claude Code, Hermes and OpenCode. No scheduler configuration, browser
publication, WakaTime sync, model execution or remote API is part of this command.

- [Profiles, native evidence and limitations](CAPABILITIES.md)
- [Benchmark and MVP comparison](VALIDATION.md)
- [Scale results](PERFORMANCE.md) and [measurements](scale.csv)
- [Exact shared upstream patch](upstream.diff)

The branch starts at [MVP 1249c2c](https://github.com/Clockoli/cli/commit/1249c2c06ec1d71701cc36554a17d65d57786257).
The design and typed field rules came from [Phase 3B](https://github.com/Clockoli/cli/commit/d05285b9181b4262b425b38922b6ed3860cb9a76).
The experiment tree is unnecessary. The implementation and tests through
`4e83cd4` are regular Go sources. No Python, generator, AST rewriting,
provider-specific reflection or build overlay is needed.

## Running safely

Use a private directory with a canonical absolute path. Normal builds require only
the Go toolchain and module dependencies. From the repository root run

```sh
umask 077
D=$(mktemp -d)
D=$(cd "$D" && pwd -P)
go build -trimpath -o "$D/clockoli" .
"$D/clockoli" generic list
go test -count=1 -v ./internal/clockoli -run '^TestGeneric(Pipeline|ExplicitCLI|ProbableOnly|ForkAndMutableResources)$'
```

For a separate authorized offline review, provide a private JSON array in
`$D/grants.json`. Each row authorizes exactly one provider root and project.
For example, a placeholder single grant has this form.

```json
[{"provider":"kimi","root":"/private/example/kimi","project":"/private/example/repo"}]
```

Replace examples with private absolute paths. Never commit this file. Use the
**complete** grant set for that workspace on every invocation. A successful
scan treats omitted providers and missing sources as withdrawn. Use a fresh
workspace for a different grant set or account. A failed invocation is
incomplete. Previously committed sources may be reused on retry.

```sh
"$D/clockoli" generic collect --grants "$D/grants.json" --state "$D/review"
"$D/clockoli" generic collect --grants "$D/grants.json" --state "$D/review"
"$D/clockoli" generic review --grants "$D/grants.json" --state "$D/review" \
  --bridge "$SEALED_BRIDGE_COPY" --nonce "$SNAPSHOT_NONCE" --as-of "$UTC_END"
```

`review` requires an existing **copy** of a complete, authorized Clockoli
transport directory with its matching manifest, completion marker and nonce.
`--as-of` takes RFC 3339 and defaults to now. It selects the current UTC day
and six preceding UTC dates. No export is requested from a browser.
The CLI refuses arbitrary existing state directories, takes a workspace lock,
and opens the normal `store/activity.sqlite` under a private, marked directory.
The marker guards against accidental selection. It cannot defend against
an adversary controlling the account. Keep the private state local.
The local index contains searchable text. Diagnostics contain only aggregate
counts, measured resources or null, and support flags. The process never prints
a local path, task, native ID or body on this path. The offline draft is private
and temporary. Cleanup follows normal return. An abrupt exit can leave private
scratch files until the workspace is discarded.

## How data moves

1. [Registration](../../pkg/ai/clockoli_providers.go) selects a reviewed parser
   and [typed rules](../../pkg/ai/clockoli_profiles.go). Discovery of a parser
   alone permits no read. [Discovery](../../pkg/ai/clockoli_generic_origin.go)
   validates the explicit grant, Git origin and native workspace evidence.
2. [The reader](../../pkg/ai/clockoli_generic_reader.go) calls the upstream
   parser with a private, invocation-scoped observer. It reuses the existing
   authenticated JSONL reader, streams the mutable array one element at a
   time, or uses the upstream SQLite opener, raw row decoder and event path
   under a read transaction. It projects facts before timestamp fallback,
   session deltas or heartbeat generation. No ambient home scan is performed.
3. [Collection](../../internal/activitycollect/generic.go) uses the existing
   keyed identities, source/version proofs, session and turn records, `Apply`,
   reconciliation and usage events. Wire positions are byte offsets. UI keys
   use event kind and millisecond timestamp. Database keys use table, session
   and native ID. A source is keyed by harness, format and canonical path.
   Parent references and body checks are keyed locally. Only a complete
   generation is swapped. A failed proof write after commit forces verification
   or replacement on retry. **No schema or database-version change** was needed.
   Three harness names extend validation. Existing work SQL also accepts
   verified wire turns and owned UI usage. No alternate ledger or FTS schema.
4. [Offline review](../../internal/clockoli/cli_generic_review.go) verifies
   each request against its committed cursor and keyed body. It rebuilds the
   index using the supported store API and passes dated segments to the existing
   source, corpus, native activity, FTS5, general lexical retrieval, privacy,
   preflight and decision translation paths. Source repository membership,
   personal and sensitive content checks, ambiguous reuse and origin checks
   precede semantic preparation. The snapshot supplies tasks and verified
   relationships. Normal thresholds apply. Only explicit links are published
   to this ledger. Other cases remain unresolved. The existing publication
   version and decision identity protect replay. Scope, evidence, source
   fingerprint and offered tasks bind the decision. An empty eligible set
   skips retrieval and still permits stale decisions to be superseded.
5. Calendar projection reads live work in the authenticated snapshot scope,
   including work outside human intervals. Operations appear once with their
   task memberships. The review returns aggregate diagnostics only. Its
   calendar exists in memory. An isolated review is not an extension update.

## Upstream maintenance

The [WakaTime pin](../../UPSTREAM.txt) is `7ab26b5db6fe233fd7ead543bf70ffae2dd7c188`.
The diff is relative to the verified MVP, which already incorporates local
changes. No individual provider file changed. The shared edits add 23 lines
and remove 5. In `generic_json.go` a private context selects an authorized
scan and a decoder forwards typed values (+11/−3). In `generic_sqlite.go`
a wrapper carries the table name through decoding (+7). In
`sqlite_cursor.go` the row path observes decoded values and returns before
heartbeat inference when requested (+5/−2). Existing unobserved paths use
the original event decoder. The compatibility test compares ordered
heartbeat structs to the original direct projection and checks observation
does not mutate events. The upstream parser suite runs separately.

```sh
base=1249c2c06ec1d71701cc36554a17d65d57786257
git diff --no-color --abbrev=7 --unified=0 "$base" HEAD -- \
  pkg/ai/generic_json.go pkg/ai/generic_sqlite.go pkg/ai/sqlite_cursor.go \
  | cmp - docs/native-generic/upstream.diff
go test -count=1 ./pkg/ai
```

## Onboarding a provider

1. Identify the upstream parser, registration, container, lifecycle, data
   version and local root. Keep parser discovery separate from selectable
   capabilities. Never add an unrestricted fallback for absent evidence.
2. Declare fixed fields, typed nested blocks, timestamps and counter semantics
   in a profile. Mark unsupported categories unknown. Cover role collisions,
   missing fields, ID reuse, retries and cumulative resets with tests.
3. Verify workspace, interactive channel, worker hierarchy and automation
   sources independently. Document evidence and ambiguity. Add explicit grant
   validation and canonical paths. Never infer authorization from discovery.
4. Use bounded cursor validation or transactional replacement, authoritative
   invalidation and restart tests. Exercise the crash and concurrent-writer
   cases. Require independently labelled privacy, task and resource checks.
5. Review compatibility, limits and measured performance before adding an
   explicit selectable registration. A selectable provider remains absent
   from the automatic scheduler. Live activation requires separate review.
