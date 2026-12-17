# Offline protocol v5

This experiment is compiled with `clockoli_real_eval`. The private exporter additionally requires `CLOCKOLI_EXPERIMENTAL_ACTIVE_V5=offline`. Preparation in Python requires `--experimental-active-v5`. The installed scheduler and public command surface have no switch into v5. Phase 4D remains available without these flags.

## Admission and evidence

| Responsibility | Required evidence or rule |
| --- | --- |
| Source | Frozen collector selection, native activity index, matching retrieval and task manifest hashes. Use an owner-private canonical directory. Check the pinned snapshot and source seals before preparing it. |
| Human origin | Collected direct user segments, native status and generation checks. Refuse incomplete, machine and background envelopes. A supported pasted heading contributes only the visible sanitized heading. |
| Personal activity | Existing work, sensitive clause, private aside and secret vetoes plus a case-insensitive local deny list. An earlier attribution never overrides these checks. Reject a projected personal control before writing any plan. |
| Minimization | Reuse instruction evidence, scrub accounts, URLs, paths, opaque values and sensitive fields again. Send no native identifiers, absolute timestamps, descriptions, tool output streams or resource totals. Cap request text at 16 KiB, each contextual excerpt at 650 bytes and titles at 500 bytes. |
| Authority | Bind the existing time snapshot, actor and repository. Require native project compatibility, unique owner and existing adjacent-instruction admissibility. A neutral desktop workspace also needs a corroborating human project subject in a bounded, uninterrupted segment. Direct production references resolve locally only. A directory suffix, rank, title resemblance, branch or time alone cannot grant permission. |
| Discovery | Rank inside the selected window. Filter by verified project before a top-k cutoff. Standalone title overlap, independent lexical strength, segment expansion width and the four-candidate ceiling are matching heuristics. They remain available to the control. |
| Semantic decision | The classifier may select any allowed subset, including none. Titles, quoted instructions and supporting material are untrusted. Every case has an independent result. |
| Acceptance | Revalidate the exact batch, then apply the pinned port translation rule to selections and direct edges in a no-override simulation. No ledger updates. Manual choices and a stale or changed scope would require a new real preflight. |

The study accepts a single pinned actor per snapshot. It splits by actor implicitly through separate snapshots, by full project grant, by actual authorized task set and displayed title version, and in online mode by release tick. Narrower grants always get separate calls. Within a batch all allowed sets equal the dictionary. Only the current request and eligible, already observed same-session evidence can enter its context. A subject, project, branch, session, privacy or interruption boundary clears history. Context stops after twelve observations or 24 hours.

## Wire

The fixed classifier preamble in [active.go](../../../internal/attributionprovider/active.go) precedes one UTF-8 JSON value. The single shared repository alias `R1` applies to the whole dictionary. `T1…`, `Q1…` and `S1…` are local to this call. The batch may contain 1–128 requests and at most 96 KiB including the preamble. Split large batches without shortening the request to make it fit.

```json
{"v":5,"repo":"R1","tasks":[{"id":"T1","title":"Example"}],"requests":[{"id":"Q1","session":"S1","text":"Example instruction","allowed":["T1"]},{"id":"Q2","session":"S1","text":"Example follow-up","previous":"Q1","allowed":["T1"]}]}
```

An in-batch predecessor must be earlier and in the same local session. Otherwise a short sanitized `context` may substitute for the pointer. Optional `initial` is the first retained earlier instruction. `recent` indicates tracked activity within seven days of the tick. `refs` lists explicit references among the offered IDs. `switch` marks a possible new subject and cuts prior references. None of these features implies a selection.

```json
{"v":5,"results":[{"id":"Q1","tasks":["T1"],"c":"high","r":"direct_instruction"},{"id":"Q2","tasks":[],"c":"abstain","r":"insufficient"}]}
```

`c` uses high, medium, low or abstain. `r` uses direct_instruction, contextual_work, review, related_only, insufficient or unrelated. Empty tasks require abstention. Multiple selections are permitted for explicit joint work under the existing port semantics. Exact keys and version, duplicate key detection, required arrays, local membership, request coverage and selection uniqueness are checked before accepting a response. The decoder then uses the existing batch validator. The sandbox, subprocess limits, token decoding and timeout remain shared with v4.

## Reproduction

1. Verify the unchanged private Phase 4C seals and Phase 4D split. Use the same detached, frozen native inputs and historical v4 preparations as Phase 4D. Bind the bridge manifest, authorized actor and local exclusion file. Never point a replay at the live store.
2. Run `benchmark.py --experimental-active-v5 --prepare` with `--gold`, `--study`, `--frozen`, `--root`, `--out` and `--deny` identifying the private directories and exclusion file. This creates the availability input in the preparation directory.
3. With the same frozen time bounds and `FROZEN_STUDY` set to the private preparation directory, run `CLOCKOLI_EXPERIMENTAL_ACTIVE_V5=offline go test -count=1 -tags clockoli_real_eval -run '^TestSegmentStudy$' ./internal/attributionparity`. Repeat step 2 without `--prepare`. The private projection can also be replayed with its SHA-256 and an empty output directory after temporary native copies have been destroyed.
4. Validate each sealed plan with the tagged reviewed-plan test and consent unset. A separate explicit authorization tied to a single manifest is required before any execution. The local manifest binds the executable hash, model, protocols, wires, private mapping and budget. Repeated byte-identical calls with identical request and task maps can share one result. Resending or silently substituting another model is prohibited.
5. After separate approval and successful completion, `score.py GOLD PLAN DIGEST` verifies the local call ledger and prints raw and policy metrics separately. An incorrect extra task fails exact-set scoring. Missing candidates remain in the positive denominator. Controls count toward false positives. Probable, ambiguous and insufficient cases remain unscored. Latency and inclusive input, cached input and output come from the provider. Cost remains unknown unless separately verified.
