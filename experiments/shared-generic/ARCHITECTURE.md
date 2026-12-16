# Phase 3B • Can a generic parser support a Clockoli task?

**Recommendation.** Keep the four specialized collectors. For generic
formats expose one optional Go observer in the shared decoder, preserve
native provenance and use reviewed typed profiles. Keep authorization
outside discovery. Leave the whole generic path disabled until real
origin, source ownership, incremental safety and accounting are proven.

The [matrix](CAPABILITIES.md) separates seven measures of coverage. The
[native evidence report](FORMATS.md) gives sources, assumptions and
expected totals. [Reproduction](README.md) needs no agent installation,
clock data or inference access.

## What changed

The [profile engine](profile_engine.go.txt) accepts Go literals. A source
selects a file name, suffix or table. The parser already handles the
outer container. A rule matches exact kind and role, reads dotted keys
or ordered aliases, and selects only declared text, model, identity,
clock and counter fields. Typed switches cover directory/header/container
sessions, lead vs worker, summaries, ordered text blocks, query wrappers,
one embedded JSON object, seconds, milliseconds and RFC3339. Usage defines
its unit and category layout explicitly. No expressions, provider-specific
callbacks, new library or provider names in the common engine.

The observer retains path, table, row key, offset or element index,
native IDs and per-field evidence locally. Derived totals and duration
stay separate from recorded values. A trial event refuses JSON marshaling.
It guards against accidental export. Isolation still requires a sandbox. Tool results, service
roles, blocked wrappers and known child inputs do not establish human
authorship. Even eligible text is only a candidate. Activity, session,
direct origin, request ID, tokens, model, timing and attribution each have
a flag. A position can identify a stored observation without setting the
native request-ID flag. Only a separate channel proof can attest the human
flag. Task ownership is checked downstream against persisted decisions.

## Marginal cost

The [original seven](profile_catalog.go.txt) share the same engine.
Counts use physical gofmt lines, including braces. One constructor line
per entry counts as registration. The rest is profile data. Formatting
can compress multiple fields onto a line. These figures exclude upstream
parsers, common code, integration and testing. Effort is qualitative,
based on likely contract maintenance, with no person-hour extrapolation.

| Original profile | Registration | Data at freeze | Data now | Custom executable lines | Maintenance risk |
|---|---:|---:|---:|---:|---|
| Kimi | 1 | 7 | 8 | 0 | Medium, event order and interrupted steps |
| Cursor Agent | 1 | 5 | 5 | 0 | High, file and SQL ownership |
| KiloCode | 1 | 6 | 6 | 0 | High, legacy UI mutation and delegation |
| Droid | 1 | 6 | 6 | 0 | Medium, optional IDs and provider layouts |
| Cline CLI | 1 | 5 | 5 | 0 | High, fallback metrics and backend conventions |
| Forge | 1 | 5 | 5 | 0 | Medium, versioned SQL context |
| Mistral Vibe | 1 | 5 | 5 | 0 | High, cumulative session ownership |

The [freeze](https://github.com/Clockoli/cli/commit/9ae20c61cf511ad791d4df5af3b1428fa6b9d510)
has 447 engine lines, 15 watch additions and 178 semantic test lines.
The [next commit](https://github.com/Clockoli/cli/commit/203682df3996cff4529ff8ed64b9f32a56a96471)
adds **only** holdout data and tests. These three had routing controls in
3A and no previous semantic profiles. The first-pass Crush test captures
the missing text. It was a partial result.

| New format | Registration | First data → final | New engine first → follow-up | Custom executable lines | Onboarding test lines | Maintenance |
|---|---:|---:|---|---:|---:|---|
| Codebuff array | 1 | 4 → 4 | 0 → 0 | 0 | 7 | Low for dated text, more evidence needed for billing |
| OMP JSONL tree | 1 | 6 → 6 | 0 → 0 | 0 | 13 | Medium, branches, compaction and native totals |
| Crush SQLite | 1 | 5 → 6 | 0 → +42/−1 | 0 | 21 | High, typed blocks and relational lineage |

The [onboarding file](profile_holdout.go.txt) includes a shared init
wrapper. [Its tests](profile_holdout_test.go.txt) also have nine common
lines. Codebuff extracted a dated message with ID and chat directory.
OMP extracted dated session/message IDs, user text, response model and
four usage fields. It did not establish branch ownership. Crush initially
extracted time, IDs, role and model. The existing text walker stopped at
`parts[].data.text`. Reading the parts alone would also admit child work.
The [follow-up](https://github.com/Clockoli/cli/commit/a83b1e1981aa46f6fcc1359b64b670f10ee15e76)
adds a narrow reusable block selector, summary suppression and session
parent tracking. The revised test now asserts text and child exclusion. No third-party parser required a patch.

The [integration revision](https://github.com/Clockoli/cli/commit/6be88005f96c4352e2b92dd3ba5d0e202ce6d653)
adds a Kimi interruption rule, common provenance checks and separate
accounting, persistence and integration tests. The final engine is 491
lines, plus a 50-line cursor adapter. There are 179 semantic, 50 holdout,
217 resource and 830 integration harness lines. These costs matter.
Small profile size predicts effort only after source semantics are known.
The store trial still contains an explicit Kimi wire adapter and test SQL
branches. Counting these as zero-cost production support would be wrong.

## End-to-end experiment

[TestProfileCalendar](harness/trial_pipeline_test.go.txt) uses three
synthetic tracked hours on 2026-05-05 UTC. The task manifest has two
issues in one repository and a third in another. Producers are in
separate temporary homes. The synthetic channel supplies project and
interactive origin independently of the expected task. No expected
task map enters the pipeline. A companion test withholds origin and
obtains no independent request.

1. Parse Kimi JSONL, Codebuff JSON, Crush SQLite/WAL with nested JSON,
   and KiloCode UI JSON with embedded telemetry. Derive local source,
   session, turn and observation identities through the MVP store.
2. Adapt normalized message and parent evidence to the existing
   `activitysegment.Hermes` classifier. Apply the store batch and read
   back evidence by ID and cursor. Only explicit closed turns with
   identified usage can own response counters in this trial.
3. Import a scoped time snapshot and build the normal task revisions
   and manifest. Run the real corpus redaction, chunking and typed
   references. The test writes the expected temporary cohort/FTS5
   schema directly because the native importer only supports the MVP.
   It also calls `ReplaceIndexedActivities`. No semantic graph edges
   or prior decisions are seeded.
4. Run `attributionparity.Run` with `GeneralLexicalPolicy`. Verify
   retrieval ranks and preflight offers separately. Check the private
   marker and API body never reach the draft. The only semantic double
   always abstains. External calls and inference tokens are both zero.
5. Use `TranslatePortDecisions` and batch validation. Publish the same
   candidate sets twice. Check version 1 replay owners and reopen the
   ledger. All eight sets remain reusable, including the abstention.
   A changed context misses the decision cache.
6. Compare `TimeReport` and `calendarProjection` at task level. These
   exercise the existing work accounting and calendar structures.
   No browser, CLI installation, scheduler or live export was involved.

| Fixture in producer order | Expected | Actual |
|---|---|---|
| Kimi explicit issue, switch in same repo, identical first instruction again | alpha 301, 302, 301 | All three linked |
| Kimi personal text during tracked time with work keywords | No offer | Excluded |
| Kimi lexical description without URL | alpha 302 | Ranked and offered, abstained |
| Kimi after the human window, no usage | alpha 301 | Linked with duration only |
| Codebuff concurrent with Kimi | alpha 301 | Linked |
| Codebuff short continuation | Insufficient evidence | Unlinked |
| Crush concurrent second repository | beta 401 | Linked |
| KiloCode feedback | alpha 302 | Linked |
| Additional Crush child, API payload and unattested channel | No independent instruction | Excluded before scoring |

**Scoring.** Ten scored instructions, eight positives. Retrieval included
the correct candidate for 8/8, and offers included it for 8/8. This measures
candidate recall. Rank precision was not evaluated. Seven deterministic
true positives, zero false positives and one unresolved false negative
give precision 7/7 and recall 7/8 (87.5%). Three instructions are unlinked
including the two intentional controls. The sample is small and explicit
URLs dominate. It measures offline plumbing and deterministic behavior.
It supplies no estimate of live semantic accuracy.

| Task | Human | Requests | Known execution | Unknown durations | Known tokens |
|---|---:|---:|---:|---:|---:|
| alpha 301 | 1 h | 4 | 15 s | 1 | 50 |
| alpha 302 | 1 h | 2 | 5 s | 1 | 25 |
| beta 401 | 1 h | 1 | – | 1 | – |
| Aggregate | 3 h | 7 | 20 s | 3 | 75 |

Four disjoint wire turns of 5 s give 20 s of both execution and active
wall time in this fixture. One is outside every human interval. Only
three have chargeable steps. Other input 45, cache read 12, creation 3
and output 15 sum to 75. Reasoning is unknown. Three successive complete
test runs produced identical results.

## Persistent collection proof

The [bridge](harness/trial_store_test.go.txt) uses `Store.SourceID`,
`ScopedID`, `Cursor`, `VerifiedSourceVersion`, `Apply` and
`RecordVerifiedSourceVersion` in a disposable store. A keyed marker
binds the source, physical identity, content fingerprint, generation
and offset. Observations, sessions, turns, usage and the new cursor
share the store transaction. Replacements check the prior cursor.
Only a closed validated prefix gets a reusable marker. Marker loss
causes revalidation. The marker is outside the transaction and cannot
advance the cursor itself.

| Source | Implementation or design | Limitation |
|---|---|---|
| Kimi append-only JSONL | Authenticate prior state, revalidate physical identity and the entire prefix with `ReadClockoliJSONLSource`, pass only complete new records through the shared decoder. Keep generation on append. | Prefix verification still reads old bytes. Open turns, conflicting IDs or rewritten prefixes require replay or rejection. |
| Rewritten JSON | Parse a complete validated image, atomically replace the generation, rebuild dependent indexes by native ID and content. | Initial JSON import tested. Restart and long-term revision policy for rewritten documents remain design work. |
| Crush mutable SQLite with WAL | Fingerprint DB and WAL with physical identity before and after the scan. Reuse an unchanged verified version. Replay changed rows via the upstream reader with fresh scratch state and replace the generation. | Changed databases are rescanned in full. Row-id high water alone would miss edits and deletions. Large, busy DBs need consistent snapshots and bounded reconciliation. |
| Multiple sources | Use explicit ownership per resource stream. Test equal OMP copies, Vibe aggregate vs message and Cursor conversation overlap. | Durable cross-file ownership, branching, removals and alias migration need separate validation. |

[TestProfileDurability](harness/trial_durable_test.go.txt) starts new OS
processes for collection. An injected probe exits with code 74 after
the store writes and immediately before COMMIT. Both formats retained
the exact previous cursor and counts, then collected successfully on a
new process. The test checks counts in observation / usage order.

| State | Kimi | Crush |
|---|---:|---:|
| First, unchanged, and failed second commit | 3 / 1 | 3 / 0 |
| Retried second commit and unchanged restart | 6 / 2 | 4 / 0 |
| Concurrent mutation before final validation, rejected | 6 / 2 | 4 / 0 |
| Successful recovery and same-size historical edit with mtime restored | 9 / 3 | 5 / 0 |
| Truncated history or SQL row deletion | 3 / 1 | 3 / 0 |
| Physical replacement then unavailable path | 3 / 1 | 3 / 0 |
| Explicitly confirmed deletion | 0 / 0 | 0 / 0 |

Crush includes two session observations. An incomplete JSONL tail also
fails without advancing. Missing files alone do not produce tombstones.
A scan yielding no verified rows is insufficient for destructive
replacement. An independent writer is interleaved at one specific
point. This does not prove resistance to arbitrary racing edits, ABA
changes, power loss or crash consistency of a separate search index.
Indexing, matching and export are downstream operations requiring
idempotent recovery. Full fingerprints, a 10 MiB guard per file including
each WAL, JSONL limits (10,000 records and 32 MiB per read) and upstream
selection bounds constrain this experiment. Do not enable on live homes.

## Production integration options

The [generator](overlay.py) still uses the Phase 3A observation points.
One logical observer receives events at two decode sites, before fallback
timestamps, estimated token counts or heartbeat aggregation. Source guards,
a pre-inheritance container snapshot and SQL row coordinates preserve origin.
The disabled observer returns the upstream decoder result unchanged.

| Shared upstream file | Added | Removed | Responsibility |
|---|---:|---:|---|
| `pkg/ai/generic_json.go` | 9 | 5 | Context, file, container and event |
| `pkg/ai/generic_sqlite.go` | 3 | 2 | Database entry and container propagation |
| `pkg/ai/sqlite_cursor.go` | 3 | 2 | Row identity, container and event |
| Total | 15 | 9 | 15 checked replacements across 3 files, zero individual parser changes |

The counts are the direct diff of the generated files before reformatting.
They exclude new observer code. Phase 3B added zero parser hooks. The
offline integration separately overlays two store files (`store.go` +2/−1,
`native_work.go` +4/−4), synthetic harness identifiers, a crash probe, a
typed-reference wrapper, test templates and seven upstream test taps.
These are additional test dependencies. The observer alone does not
remove the need for product-specific authorization or accounting.

| Approach | Assessment |
|---|---|
| Python plus Go overlay | Useful for repeatable isolation. Exact anchor counts fail on source drift. Requires Python and matching source text at build time. |
| Small explicit Go edits | Preferred. Materialized the three shared edits and Go observer/templates in a disposable source archive. Collector tests and CLI build passed with ordinary Go and no overlay. No runtime generator needed. |
| Build-time Go generator | Could check syntax and signatures, but introduces generation and review machinery. No speed or maintenance advantage measured. |
| Existing extension points | Public `Parser.Parse` yields heartbeats after rich evidence is lost. Custom SQLite callbacks do not cover the file path and can bypass standard decoding, as ZCode does. |

For upgrades pin the upstream revision, diff constructor inventory, review
shared entry signatures and alternate SQL mappers, compare unobserved
heartbeats, then rerun fixture, origin, crash and accounting tests. New
parsers should remain unapproved by default. Real channel verification,
version-specific field ownership, authorized source selection, bounded
large-source collection, durable multi-source reconciliation and native
examples of retries and compaction remain release blockers.

## Regression and boundaries

On macOS arm64 with Go 1.27.3 the ordinary and overlaid suites passed
in 14 packages with tests. The privacy package has no standalone tests.
Both inventory checks passed. The selected race run passed in five
packages, as did overlaid vet and template formatting checks. Linux and
Windows amd64 CLI builds passed with and without the overlay. The two
overlay test binaries compiled on each cross target. No cross binaries
were executed. Use a conventional 022 umask inside the private temporary
root. A restrictive 077 masked the permissions exercised by two baseline
fixtures before the successful rerun.

No tracked changes outside this experiment. No production registration,
permission grant, threshold change, external model request, installation,
agent history, browser change or scheduler change was needed.

| Retained checkpoint | Commit |
|---|---|
| MVP | `1249c2c06ec1d71701cc36554a17d65d57786257` |
| Phase 1 | `85df60f15a1ba137dd55d3226e3383f162f60a8c` |
| Phase 2A | `5b4ca2db379bcde35c2aa511ae5a6c92be09ffac` |
| Phase 2B | `97f84063d46dacea9875dc18606eb8932fede98c` |
| Phase 3A | `d26cc491ec5c1dcd70451c05364744c4d9799c04` |
