# Shared generic parser experiment

## Phase 3B review

* [Capability matrix for all 22 targets](CAPABILITIES.md)
* [Architecture, costs, attribution and persistence results](ARCHITECTURE.md)
* [Native source references and accounting expectations](FORMATS.md)
* [First seven profiles](profile_catalog.go.txt) and [three holdouts](profile_holdout.go.txt)

This opt-in experiment targets the Clockoli MVP tree at `1249c2c`. A normal
Go build ignores the templates. It adds no CLI command, source registration,
service, production storage or inference. The integration tests use a temporary
ledger. No live homes or production data are needed.
Use a disposable machine or sandbox with cached Go dependencies. Run from
the checkout root with Python 3 and the Go toolchain specified by the module.

```sh
set -eu
umask 022
export GOPROXY=off PYTHONDONTWRITEBYTECODE=1
exp=experiments/shared-generic
python3 "$exp/overlay.py" list .
python3 "$exp/test_inventory.py"
work=$(mktemp -d)
python3 "$exp/overlay.py" build "$work/trial"
ov="$work/trial/overlay.json"
go test -count=1 -overlay="$ov" -v ./pkg/ai ./internal/clockoli \
  -run 'Test(Shared|Trial|Profile|CursorAgent|Kimi|Droid|KiloCode|Forge|MistralVibe)'
go test -count=3 -overlay="$ov" -v ./internal/clockoli -run '^TestProfile'
# Optional Phase 3A routing measurements
go test -c -overlay="$work/trial/overlay.json" -o "$work/probe" ./pkg/ai
python3 "$exp/measure.py" "$work/probe" 20
```

The inventory command accepts another source tree as its last argument.
It scans the registry and direct Parse methods as text. New wrappers, syntax
and indirect dispatch deserve review. No inventory result authorizes a read.
The overlay requires the fork's shared functions and Clockoli types. It checks
each insertion anchor in three shared parser files, plus the store and
upstream fixture hooks used for the offline proof. Individual parser
implementations are unchanged. No AST generation is involved.

### Regression checks

Use the same shell and temporary directory. The race run requires a native
race-capable toolchain. Cross checks only compile the binaries.

```sh
set -- ./pkg/ai ./internal/clockoli ./internal/activitystore ./internal/activitycollect ./internal/activitysegment ./internal/attribution... ./internal/clockolitime
go test -count=1 "$@"
go test -count=1 -overlay="$ov" "$@"
go vet -overlay="$ov" "$@"
test -z "$(gofmt -l "$exp"/*.go.txt "$exp"/harness/*.go.txt)"
go test -count=1 -race -overlay="$ov" \
  -run 'Shared|Trial|Profile|Generic|Droid|Kimi|Forge|CursorAgent|MistralVibe|KiloCode|Codex|Claude|Hermes|OpenCode' \
  ./pkg/ai ./internal/clockoli ./internal/activitystore ./internal/activitycollect ./internal/activitysegment
for target in linux windows
do
  (
    export CGO_ENABLED=0 GOOS="$target" GOARCH=amd64
    go build -o "$work/$target-baseline" .
    go build -overlay="$ov" -o "$work/$target-cli" .
    go test -c -overlay="$ov" -o "$work/$target-ai" ./pkg/ai
    go test -c -overlay="$ov" -o "$work/$target-clockoli" ./internal/clockoli
  )
done
```

To check the observer in ordinary Go files, materialize **only** the
collector layer in a disposable archive of the pinned CLI. This excludes
the ledger overlay and all temporary alterations of upstream tests.

```sh
mkdir "$work/plain"
git archive d26cc491ec5c1dcd70451c05364744c4d9799c04 | tar -x -C "$work/plain"
cp "$work/trial/generic_json.go" "$work/trial/generic_sqlite.go" \
  "$work/trial/sqlite_cursor.go" "$work/trial"/profile_*.go \
  "$work/trial"/shared_*.go "$work/plain/pkg/ai/"
(
  cd "$work/plain"
  go test -count=1 -run '^Test(Trial|Shared)' ./pkg/ai
  go build -o "$work/plain-cli" .
)
```

Discard the disposable build directory after review.

## Phase 3A routing controls and scope

* The fixture list invokes real parsers against isolated, temporary homes.
  Existing root discovery, filters, JSON, JSONL, container expansion, SQLite
  row processing, event decoding and heartbeat construction all run.
* One callback around the two standard event decode sites captures selected
  evidence before fallback and aggregation. Container snapshots distinguish
  inherited fields. SQL row keys and file positions retain local provenance.
  Custom SQL event mappers and plain text are rejected by the observer.
* Evidence wraps existing local record and usage types. Missing proof means
  unavailable. Ambiguous fields cannot authorize accounting. A message role
  alone does not prove authorship. Raw counters are observations only. Never
  sum snapshots, cache subsets, reasoning subsets or heartbeat estimates.
* The fixture coordinator reuses identical source images within a process.
  It hashes complete bounded files, checks JSONL offsets using the existing
  cursor helper and replays a changed source with disposable upstream state.
  A conflicting duplicate or detected incomplete scan discards the attempt.
  Changed scans can emit repeated upstream heartbeats. Consumers would need
  atomic reconciliation and stable source ownership before any live use.
* Limitations include full fingerprint reads, a per-file size cap, JSONL
  validation budgets, upstream selection limits, no durable resume and no
  guarantee that arbitrary native schemas or concurrent edits are safe.
  This harness is for immutable fixtures only.

## Reading the Phase 3A tests

`shared_protocol_test` exercises synthetic mutations and compares changed
parses with the unobserved path. `shared_shapes_test` and `shared_holdouts_test`
use reduced structural examples. The last three trial entries were added
after freezing the observer. `shared_routes_test` checks reachability for
other providers, a negative custom mapper case and a session snapshot.
Route tests say nothing about real user instructions or measured work.

Measurements use tiny synthetic inputs. Time includes the observed scan.
Guard bytes include fingerprints, document validation and SQL header checks.
File bytes are logical file sizes. SQL bytes use the decoder's payload budget.
These counters exclude additional cursor validation and SQLite pager reads.
Peak RSS covers a whole test process including fixtures and control runs.
No measured value estimates real agent workloads or authorizes deployment.
