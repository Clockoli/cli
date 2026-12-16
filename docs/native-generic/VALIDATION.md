# Phase 4A validation

Implementation and reproducible tests through `4e83cd4`. MVP baseline
`1249c2c06ec1d71701cc36554a17d65d57786257`. All generic evidence was
synthetic. Historical MVP comparisons used sealed local inputs. No agent
installation, live store, browser refresh, provider, scheduler or timer
participated. No private fixture, user prompt, key, identifier or database
is included here.

## End to end

[TestGenericPipeline](../../internal/clockoli/cli_generic_benchmark_test.go)
declares expected relationships separately from source records and the
synthetic time catalog. Only the scorer looks up expected labels. The
inputs are three provider formats, two repositories, twelve tasks, six
sessions and 60 independently labelled human instructions. Of 48 positives,
42 (87.5%) lack an explicit issue URL or number. The rest of the cohort
contains six personal and six ambiguous instructions. Additional controls
cover automation, hidden input, workers, tool payloads and auto-answer
feedback. Cases include same-repository switches, similar titles, overlapping
agents, repeated instructions, short continuations, resume prompts, missing
usage, personal requests during tracked hours and requests outside tracked time.

| Measurement | Result |
|---|---|
| Native text and session identification on labelled human records | 60/60 exact text, 60/60 correct session |
| Channel-backed human classification | 40 true, 0 false, 20 unconfirmed. Precision 100%, recall 66.7% |
| Ready user requests before privacy and cross-source checks | 40 unique, 0 false. Precision 100%, recall 66.7% |
| Eligible for retrieval | 34. Four personal requests and two repeated Kimi witnesses excluded after segmentation |
| Retrieval recall at 1 / 3 / 4 / 5 | 25 / 26 / 27 / 29 out of 48 (52.1 / 54.2 / 56.3 / 60.4%) |
| Expected target in the actual bounded offer set | 25/48 (52.1%), configured semantic limit 4 |
| Deterministic precision / recall | 6/6 (100%) and 6/48 (12.5%) |
| Semantic preflight | 20/34 eligible (58.8%), 20/60 labelled (33.3%) |
| Unresolved | 42 positives, 12 negatives unlinked, 54 total. Zero false assignments |
| Personal requests reaching preflight | 0/6. No control payload markers in the draft |
| External calls / semantic test-double decisions | 0 / 0. No semantic accuracy estimate |
| Work / calendar discrepancies | 0 measured milliseconds, 0 measured tokens, 0 extra requests |

The raw decoder also retained four uncorroborated text controls locally
(60/64 precision if *all* candidate text were counted as human). The
origin step excluded them. All 20 Crush human samples were probable-only.
The two identical Kimi instructions have just one undated history witness.
Both are withheld during review. This explains the difference between
extracted and admitted requests. Candidate recall includes all positives,
including those withheld. For the diagnostic ranks, transpose the production
task-centric `ranked_all` lists by activity, sort by descending score and
break ties by task alias. This diagnostic does not feed production. Actual
offers are counted separately from the preflight trace. Deterministic
selection never substitutes for the pending semantic cases.

The first pass decoded 159 rows, committed 135 observations and 39 usage
records and indexed 40 requests. Three linked Kimi turns contributed
15,000 ms and 75 tokens (three times 15 other input + 4 read + 1 write
+ 5 output). Three KiloCode requests contributed 78 tokens (three times
20 inclusive input + 6 output). All three KiloCode durations and separate
reasoning counts remain unknown. The ledger and projected calendar both
contained six requests and 153 known tokens. The second pass reopened the
ledger, reused six decisions, wrote zero new observations or usage and
returned identical totals. The draft was prepared again without submission.

Additional tests cover a duplicate transcript appearing and disappearing,
late telemetry correction (76 → 79 tokens, stable at 79 on replay),
truncation, atomic replacement, unsupported headers, interrupted writes,
reopened turns, deletion, a WAL writer with an uncommitted relationship
change, changes to committed parents, hard-link rejection, concurrent
workspaces, lock contention and a probable-only review with no eligible
items. A child process exits inside a replacement transaction. Reopening
observes the complete old generation and retry publishes exactly one new
generation. The process exit trigger is test-only. Counter tests cover
repeated, decreasing, inconsistent and incomplete images. No session
snapshot is distributed across unrelated requests. Synthetic coverage
cannot establish real-world precision, availability or semantic quality.

## Historical MVP comparison

| Frozen input or invariant | Baseline vs integration |
|---|---|
| 40 Codex sources, one Claude Code source | All 20 process reports matched byte for byte |
| Final collected data | 41 complete sources, 9 sessions, 246 turns, 6,938 observations, 5,590 usage rows in each |
| Semantic contents | Two-way SQL set differences empty across non-FTS application tables, including keyed identities, cursors and usage |
| Original stored ledger | 937 Codex, 36 Claude and 1 Hermes source. Isolated copies opened without a schema upgrade |
| Fixed-time original CLI report | Byte-identical, 49 matched requests, 143,537,184 cumulative execution ms, 122,519,652 elapsed ms, 892,722,454 measured tokens |
| Recovered pair within the ledger | Two current links to one task, 3,183,260 ms, 290 distinct native response rows, 41,614,547 tokens |
| Calendar inputs | 328 original scoped work samples, same complete content before and after both mixed passes |
| Archived Hermes retrieval | 47 activities. Same normalized rankings, privacy trace and 30-case prepared draft. No provider execution |
| Additional generic sources | Six links in a separate synthetic scope, all six reused. Existing task totals and original scope samples unchanged |

The recovered pair was located by elapsed duration for audit only, then
checked against the store's current-work ownership, publication, source,
catalog and override predicates. The two durations were 2,621,792 and
561,468 ms (53m 03.260s combined). Response counts were 237 and 53.
The respective token totals were 33,985,364 and 7,629,183. Combined,
400,040 uncached input + 41,120,969 cached input + 93,538 output includes
16,144 reasoning tokens within output. Neither duration nor expected
relationship was supplied to a matcher.

The original fixed cutoff deferred one 46,561,215-byte Codex source with
4,233 records at or beyond the cutoff. The existing collector conservatively
retries that batch. Both versions consumed the remaining 2,418 observations
when the cutoff advanced, followed by five unchanged passes. Hermes and
OpenCode showed unavailable in this isolated raw-source replay. The overall
CLI state can therefore be unavailable even with both present harnesses
complete. The stored ledger and frozen retrieval replay separately cover
Hermes. No raw Hermes database copy or fabricated OpenCode history was used.

Comparison of the entire mixed report initially changed because the
global source groups increased from six to nine. Compare work, human time,
confirmed counts and every scoped operation separately from inventory.
The calendar projection itself was tested end to end on synthetic snapshots.
The original historical bridge transport was unavailable, so only its
persisted work inputs could be compared. A full historical UI render, live
decision-cache hit rate, original continuation map, exact previous full
benchmark and original provider responses could not be reproduced.
Existing decision replay and privacy regression tests ran in both suites.
Historical provider drafts were compared across builds under the same
offline inputs, without a live resubmission.

## Reproduce the public validation

Use the Go version specified by the module with dependencies available.
These checks were run on macOS arm64. Linux and Windows were cross-builds.

```sh
umask 022
base=1249c2c06ec1d71701cc36554a17d65d57786257
git diff --check "$base"
git diff --name-only "$base" HEAD -- '*.go' | xargs gofmt -l
go vet ./...
go test -count=1 ./...
go test -race -count=1 ./...
go test modernc.org/sqlite -run '^Test(OpeningWindowABA|SameBytesDifferentInode|OSIdentityEquivalence|RejectMemoryDatabase|CrossProcessWAL|RejectNonLockingDefaultVFS)$' -count=1 -timeout 120s
go test -count=1 -v -run '^Test(Generic|NativeGeneric|Profile|ExplicitProfile|ClockoliHeartbeat)' ./pkg/ai ./internal/activitycollect ./internal/activitystore ./internal/clockoli
D=$(mktemp -d)
go build -trimpath -o "$D/integration" .
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -o "$D/linux" .
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -o "$D/windows.exe" .
```

The original and integrated full suites each passed 61 tested packages.
The complete race suite passed 61 tested packages. The final admission
and empty-cohort refinements were also tested with targeted races in all
four changed package groups. Vet, formatting, SQLite identity/WAL tests and
the existing nine notice-tool tests passed. The latter use Python only for
the repository's pre-existing packaging checks. The isolated `d5bad78`
commit fixes the CI gofmt check on four pre-existing tests in the CLI,
time bridge and provider packages. No runtime logic changed in that commit.

## Reproduce with authorized private inputs

Use fresh private directories. Keep them outside the repo and away from
live state. The ordinary synthetic suite needs no private input. The
following comparison requires an existing sealed directory `F` containing
`activity.sqlite` and its matching `identity.key`, with no uncheckpointed
WAL, plus the separate frozen native activity index `retrieval.sqlite`,
`manifest.json` and `graph.json`. The ledger used here had one scope.
The comparison harness is copied unchanged into the disposable baseline
checkout **after** building the original executable.

```sh
umask 077
base=1249c2c06ec1d71701cc36554a17d65d57786257
D=$(mktemp -d)
D=$(cd "$D" && pwd -P)
mkdir "$D/base" "$D/a" "$D/b"
git archive "$base" | tar -x -C "$D/base"
(cd "$D/base" && go build -trimpath -o "$D/mvp" .)
go build -trimpath -o "$D/integration" .
cp internal/clockoli/cli_offline_regression_test.go "$D/base/internal/clockoli/"
export CLOCKOLI_FROZEN_REPLAY="${F:?private frozen replay directory}"
export CLOCKOLI_REPORT_END=2026-12-16T12:40:00Z
export CLOCKOLI_COHORT_START=2026-12-04T00:00:00.000Z
export CLOCKOLI_COHORT_END=2026-12-12T00:00:00.000Z
(cd "$D/base" && go test -count=1 -v -run '^TestFrozenOfflineReplay$' ./internal/clockoli) >"$D/old.log"
go test -count=1 -v -run '^Test(FrozenOfflineReplay|GenericBesideFrozenLedger)$' ./internal/clockoli >"$D/new.log"
grep -E ' [0-9a-f]{64}$' "$D/old.log" >"$D/old.hashes"
grep -E ' [0-9a-f]{64}$' "$D/new.log" >"$D/new.hashes"
cmp "$D/old.hashes" "$D/new.hashes"
for side in a b; do
  cp "$F/activity.sqlite" "$F/identity.key" "$D/$side/"
  chmod 600 "$D/$side/"*
done
"$D/mvp" report --db "$D/a/activity.sqlite" --at "$CLOCKOLI_REPORT_END" >"$D/a.report"
"$D/integration" report --db "$D/b/activity.sqlite" --at "$CLOCKOLI_REPORT_END" >"$D/b.report"
cmp "$D/a.report" "$D/b.report"
```

The test copies the ledger and key again before opening them. It compares
canonical JSON digests, excluding elapsed build seconds, peak RSS and the
checksum of the artifact containing those two varying fields. Retrieval
itself is separately compared. No private digest is published.

For raw re-collection supply a second private directory `HISTORY` containing
only the frozen `.codex/sessions` and `.claude/projects` subtrees. The
measured cohort used 39 dated Codex files, the immutable 112,822,396-byte
prefix identified by the snapshot and one Claude file. Use the same absolute
input root and shared fresh key for both processes. Run after the preceding
build commands in a subshell.

```sh
(
  set -eu
  export HOME="${HISTORY:?frozen home only}"
  export CODEX_HOME="$HOME/.codex" CLAUDE_CONFIG_DIR="$HOME/.claude"
  export HERMES_HOME="$HOME/.hermes" XDG_DATA_HOME="$HOME/.local/share"
  mkdir "$D/raw-a" "$D/raw-b"
  head -c 32 /dev/urandom >"$D/raw-a/identity.key"
  cp "$D/raw-a/identity.key" "$D/raw-b/"
  for k in $(seq 1 20); do
    end=2026-12-16T14:24:24Z
    if [ "$k" -ge 14 ]; then end=2026-12-16T18:01:00Z; fi
    for side in a b; do
      bin=mvp
      if [ "$side" = b ]; then bin=integration; fi
      /usr/bin/time -l "$D/$bin" collect --db "$D/raw-$side/activity.sqlite" \
        --activity-start-utc 2026-12-09T00:00:00Z --activity-end-utc "$end" \
        >"$D/$side-$k.json" 2>"$D/$side-$k.time"
    done
    cmp "$D/a-$k.json" "$D/b-$k.json"
  done
  for tbl in sources sessions turns source_sessions source_turns observations scan_outcomes usage_events reconciliation_cursors; do
    sqlite3 -readonly "$D/raw-a/activity.sqlite" "ATTACH 'file:$D/raw-b/activity.sqlite?mode=ro' AS other; SELECT count(*) FROM (SELECT * FROM main.$tbl EXCEPT SELECT * FROM other.$tbl); SELECT count(*) FROM (SELECT * FROM other.$tbl EXCEPT SELECT * FROM main.$tbl);"
  done
)
```

Each SQL count should be zero. These runs measure the ordinary default
collectors in isolated processes. See [performance](PERFORMANCE.md) for
the independent synthetic scale procedure.
