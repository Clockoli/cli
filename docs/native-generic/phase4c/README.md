# Private 30-day replay protocol

This directory contains no corpus. The two local Go tests run only with an explicit build tag and private inputs. Real data must stay off CI. The existing synthetic suite and its published results are unchanged.

## Scope and reproducibility

The comparison pins production source to `1249c2c06ec1d71701cc36554a17d65d57786257` and `dc65da5a388741184a75485c26ab7f2ef1f82f46`. It exercises the ordinary four-agent path. It cannot establish accuracy for other parsers. There was no OpenCode history. These results describe one consenting user's retrospective inventory and one independent, machine-assisted adjudication. They are not out-of-sample population estimates.

1. Fix a half-open UTC window and the local timezone. In an owner-only temporary directory, stage one sealed, complete, single-actor transport under `in/bridge` and agent homes under `in/{codex,claude,hermes,opencode}`. Never point the test at live data. Preserve required prefixes, remove later whole records, and use a read-only indexed transaction for a time-bounded SQLite projection. Preserve IDs, timestamps, direct text, relationships, terminal events and primary model counters. Omit secrets, tools' result bodies and unrelated configuration. This run retained limited assistant evidence and no issue bodies beyond the available catalog. Verify file digests, versions, cohort bounds and transport identity locally. A terminal catalog is retrospective and may differ from the catalog available at event time.
2. Before opening any prediction files, enumerate all time identities with intervals and all native instructions including negative controls. Review native work objects, changes, follow-ups, branch, repository, request/response sequence, compression and dispatch evidence. Neither timing nor shared folders establish ownership. Reserve whole tasks including URL variants for holdout. Freeze decisions, rationale, evidence digests, native response counters and intervals. Keep plausible, ambiguous and insufficient labels separate. Store fixes in a separate audit log. Do not provide any of these files to the replay.
3. Export each pinned tree to a separate disposable directory. Copy only `internal/clockoli/cli_real_eval_test.go` and `internal/attributionparity/frozen_admission_test.go` from the evaluation branch into the corresponding packages. Run from each tree with a distinct output sibling of the staged input. Require cached Go dependencies, canonical absolute paths without symlinks, and a private parent. Example with local environment variables already set

```sh
export GOPROXY=off
export FROZEN_INPUT="$PRIVATE/in" FROZEN_OUTPUT="$PRIVATE/$CHECKPOINT"
export FROZEN_FROM FROZEN_TO FROZEN_MODEL
go test -tags clockoli_real_eval -count=1 -timeout 60m -run '^TestFrozenAttribution$' ./internal/clockoli
FROZEN_EXPLAIN="$FROZEN_OUTPUT" go test -tags clockoli_real_eval -count=1 -run '^TestExplainFrozenPairs$' ./internal/attributionparity
```

4. The driver uses fresh storage, collection passes, automatic cursors and native session maps, production lexical policy, sealed catalog, graph, per-lineage Hermes batches and one file per JSONL batch. It drains the fixed window in path order for files, with no wall-clock scheduler, bridge polling or inference. It checks for progress after each native map page. A first attempt repeatedly polled an empty native identity at EOF. Using a single page at a time avoids that wait without altering eligibility. The harness targets the staged formats present in this run. Check every error, cursor, inventory and omitted ID. Test exit alone is not proof of coverage.
5. Validate the production wire. Mirror the normal translation preview with empty selections for pending cases. Save **only explicit decisions**, after source validation. No synthetic decisions, usage, provider cache entries or real abstentions are persisted. Collect linked operations and compare scoped work samples to rolling calendar projections, counting each operation once. This isolates the deterministic component of mixed batches. It does not simulate downstream context from future semantic decisions. No browser or installed system is exercised.
6. After both runs, use `join.join(output, gold, tasks, lineage, inputs)` on private paths. Each task contains its catalog URL. Gold rows contain agent, physical sid, timestamp in seconds, follow pairs, src relative to inputs, task, status, ms and total. Lineage maps native session IDs to verified compression roots, never unrelated workers. Join by agent, native session/lineage and unique user timestamp within 30 ms, allowing for paired native events. Audit collisions, unmatched rows, controls and compression copies independently. The diagnostic test rechecks base admission from frozen evidence. Actual offers supersede this diagnostic. A missing base pair without lexical support cannot establish a privacy denial. Candidate ranks invert the production top-200-per-task results by score descending, task-side rank ascending and alias. They are diagnostic. The actual offer is the final trace, including continuity, with at most four semantic options.
7. Use `score.strategies` on joined rows and a separate historical link map, then `score.oracle` and `score.metrics` for each population. Only confirmed positives, explicit negatives and unrelated controls enter precision. Unresolved extra task links are review disagreements. Deduplicate steering by execution and message copies by verified lineage. A task or session hit means at least one request. Pools consist of ids and usage rows with uncached input, cache read, cache write and inclusive output in positions 3–6. Credit an exclusive session pool only when all owners are recovered. Missing measurements are unknown. Measure undercounts per task independently of excess. Destroy staging data once reconciliation finishes.

## Results

There were 53 time records, 14 time identities in five repositories and 178.274 tracked hours. Ranking used the complete 789-identity catalog. The independent set included 424 Codex, 1,601 Hermes and one Claude Code physical sources, including workers. A post-freeze native audit found 21 automatic task-list restorations, eight in the initial 305 positive rows. All 21 had a direct physical predecessor with the same classification. They contribute resources to the original instruction, never extra human requests. No prediction was used to pick a replacement task. The corrected positives cover 297 requests, 90 direct physical sessions and nine tasks. Both versions produced identical aggregate scores and deterministic resources. All positives were discovered, extracted and indexed.

| Agent | Confirmed | Top 1 | Top 3 | Top 5 | Top 10 | Final offer | Explicit |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Hermes | 243 | 139 | 183 | 189 | 204 | 55 | 2 |
| Codex | 49 | 17 | 22 | 24 | 26 | 2 | 1 |
| Claude Code | 5 | 1 | 3 | 3 | 4 | 1 | 1 |
| Total | 297 | 157 | 208 | 216 | 234 | 58 | 4 |
| Reserved tasks only | 44 | 23 | 40 | 40 | 43 | 5 | 3 |

| Strategy | Correct | Conflicting links | Recall | Gold effort recovered | Gold tokens recovered |
| --- | ---: | ---: | ---: | ---: | ---: |
| Explicit | 4 | 0 | 1.3% | 0.18% | 0.11% |
| First raw candidate on first ranked event | 155 | 1,935 | 52.2% | 18.7% | 10.1% |
| Sole final option | 10 | 5 | 3.4% | 1.8% | 1.1% |
| Unique offered repository hint with ≥3 terms | 7 | 5 | 2.4% | 2.9% | 0.60% |
| Explicit plus unique verified continuity | 4 | 0 | 1.3% | 0.18% | 0.11% |
| Prior linked outcomes, separate mixed history | 67 | 1 disputed | 22.6% | 50.0% | 55.4% |
| Perfect selection from frozen offers | 58 | 0 | 19.5% | 52.6% | 44.0% |

The first-candidate control includes personal negatives. It must never authorize transmission. Of 239 unoffered positives, 230 lacked sufficient independent lexical or contextual support under the base rules, six failed work admission, two had aborted turns and one lost substantive content to redaction. A correct option was available for 54 additional requests. The oracle is conditional on these cold offers. It cannot measure actual semantic lift or bound a dynamic run that learns prior context.

Gold effort was 127.886 hours, with 107.615 elapsed hours and 3,483,670,025 native tokens. Count concurrent workers separately, subtract their union from Hermes parent spans, and report global elapsed union separately. Derived Hermes windows exclude unsupported gaps longer than 15 minutes. Native counters take precedence over deltas. No reasoning or cache subsets are added twice. The four correct requests represent 850,598 ms and 3,853,228 tokens in the reference. The production calendar actually returned 808,980 ms and 2,747,457 tokens. One child and an unclosed parent explain the difference, with ±1 ms rounding on two rows. No duplicate projected operation or false explicit link was observed.

## Inference demand

Zero external calls. Five frozen drafts contained 91 cases, 15 single-option and 76 multiple-option, totaling 293,670 wire bytes. Two copied pairs share content and options. One background notice also reached preflight. A separate local review excluded it. A model cannot cure absent options. Of twelve single-option positive events, six lacked the correct task.

Twenty retained operational calls over two active dates imply an approximate input fit of 14,003 + 0.20682 × bytes per call and 49.59 output tokens per case. This small sample estimates overhead rather than proving a constant. Estimated incremental cost over the same 30 days ranges from 369,116 tokens with one fresh batch per active date to 1,346,643 with three-minute buckets per source group at request timestamps. A one-time five-batch replay estimates 135,267. Daily cumulative rescans without reuse estimate 1,332,792. These are static scenarios. Actual completion times, reopened work and catalog correction sequences could change batch boundaries. An unchanged scan with complete reusable decisions needs no new calls. Money and genuine model accuracy are unmeasured.

The separate macOS test `TestReviewedPlan` validates minimized work-only manifests and exact wire hashes without calling a provider by default. Never set transmission consent without separate review and authorization. Independent pilots comprise 9, 66 and 83 cases respectively. The latter adds plausible work with uncertain task ownership. The private plan and split stay local. Budgets stop subsequent batches and cannot cap a running model response.
