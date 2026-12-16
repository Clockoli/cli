# Codex collector overlay

This experiment changes the decoder inside the verified Codex reader at build
time. Running the generator has no effect on an installed CLI. It registers
no command, scheduler, provider, bridge, or background process.

## Build and test

Start from the CLI checkout root, with the required Go toolchain and
dependencies already cached. Use a disposable output directory. Do not commit
generated overlays. The Go build manifest contains absolute filesystem paths.

```sh
set -eu
export GOPROXY=off
work="$(mktemp -d)"
go test ./experiments/upstream-codex/paired
go run ./experiments/upstream-codex/paired "$work/overlay"
overlay="$work/overlay/paired.json"
set -- ./pkg/ai ./internal/activitycollect ./internal/activitystore \
  ./internal/activitysegment ./internal/clockoli ./internal/attribution... \
  ./internal/clockolitime
go test -count=1 -overlay="$overlay" "$@"
go vet -overlay="$overlay" "$@"
go test -race -overlay="$overlay" -run 'Paired|Codex|JSONL|Rollback|Incremental' "$@"
go build -o "$work/control" .
go build -overlay="$overlay" -o "$work/experiment" .
```

For an offline collector comparison use only a frozen disposable input tree.
Set `HOME` to that tree and `CODEX_HOME` to its `.codex` child in both
processes. Use independent private state directories with the same disposable
identity and alias keys. Use identical UTC bounds for each `collect --harness
codex --db ... --activity-start-utc ... --activity-end-utc ...` invocation.
Run each side until it reports completion. Compare rows in both directions
including source identities, observations, offsets, turns and usage. Repeat
against unchanged files, then append identical complete records. Compare the
result against fresh databases from the final snapshot. Never publish activity,
keys, databases, per-record hashes, or local test outputs. Attribution replay
requires separately authorized, equivalent recorded inputs and responses.
The generator cannot supply those inputs or attest to downstream equivalence.

## Boundary

The verified MVP reader keeps discovery, metadata checks, large-record
projection, cursor validation, parent identity and commit rules. Its collector
callback calls WakaTime's private `handleTranscriptLine`. The capture target
embeds the upstream types, extends them with native resource fields, and
reuses parsed content blocks. The capture branch exits before heartbeat
construction. Ordinary heartbeat calls use the original decode target and
control flow. The Phase 2A heartbeat observer is a separate experiment.

The opt-in page trace in the tests accepts only committed points. Keep one
timeline per physical source. Carry the last observed model over a contiguous
page boundary and clear it on reset. This diagnostic value never populates a
missing native response model. Cumulative compaction snapshots are independent
from response deltas. Do not add the two streams.

## Upgrade discipline

The generator pins both inputs byte for byte and requires six upstream and
four reader edits. A changed file requires review even for a compatible
edit. When comparing a clean upstream parser, first normalize only its Go
module import prefix in a temporary tree. Review unrecognized fields and
control flow, run the pinned drift tests, compare the generated diff, and
check ordinary parser and collector parity before accepting a new pin.

A malformed record, missing capture, unrecognized event or response subtype,
or an unknown family with recognized payload data fails the page. Empty
padding is harmless. An opaque family without known payload signals produces
a content-free warning once per process. A newly added field in an existing
format can still require a new semantic test. The line projection remains
bounded. Native counters embedded from upstream use Go `int`. This experiment
does not establish compatibility with 32-bit targets or arbitrary future
formats. It is not an independent replacement for the verified reader.
