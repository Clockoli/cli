# Reconciling the MVP

## Which 49?

The earlier 68 count is a set of distinct (authorized scope, native user
observation, task) links. It spans the full retained ledger. One Hermes
request owned two tasks, so those links describe 67 requests. Counting raw
decision rows double counts work across algorithm versions.

The reference CLI report ends at 2026-12-16 12:40 UTC and starts at
December 9 12:40 UTC. The calendar starts at December 10 00:00 UTC.
Both intervals are half open. A request can enter on its instruction
timestamp **or** through an eligible operation finishing in the interval.
The reporting cutoff is independent of when the database was captured.

| Frozen input on December 16 | Codex sources | Claude sources | Hermes sources | Publication links before deduplication | Distinct relationships | Rolling requests |
|---|---:|---:|---:|---:|---:|---:|
| Before recovery, 11:26 UTC | 930 | 36 | 1 | 106 | 68 | 46 surviving in the reference |
| Post-recovery copy, 12:44 UTC | 937 | 36 | 1 | 109 | 71 | 49 |
| Later read-only checkpoint, same cutoff | 954 | 36 | 1 | 112 | 74 | 52 |

All three have one identical repository and actor scope. Inventory
includes incomplete sources. Only active authorized links qualify.
The audit joined links to the exact decision, current non-retired
publication, source identity, generation, current cursor or verified
append proof, observation, catalog revision and authorized task. Manual
rejections and conflicting confirmations were excluded. It used
`currentWorkLinks` and the actual `taskWorkQuery` for membership.
The scope and source IDs, evidence, task, agent and timestamp were compared
individually, including preservation of each original invocation reference.

| Disposition of the original 68 | Links |
|---|---:|
| In the rolling report and calendar | 38 |
| In the rolling report only, instruction in the earlier part of December 9 | 7 |
| In the rolling report only, earlier instruction with a worker finishing inside | 1 |
| Retained outside both windows | 22 |
| Superseded, invalidated, unverifiable or missing | 0 |

The older Hermes links comprise 5 on December 4 (including the shared
request), 2 on December 6, 10 on December 7, 5 on December 8 and
9 on December 9. The first four days explain all 22 outside links.
All 21 original Codex, 46 Hermes and one Claude relationship survived.
All 3,028 original Codex response rows and 260 instruction spans were
present byte-for-field in both later snapshots.

Recovery added three distinct Codex requests. Thus 46 + 3 = 49 in the
CLI and 38 + 3 = 41 in this calendar window. The two previously disputed
requests contributed 2,621,792 and 561,468 ms, 237 and 53 responses,
33,985,364 and 7,629,183 tokens respectively. Their combined 3,183,260 ms
and 41,614,547 tokens exclude any extra charge for reasoning included in
output. All five historical reuse cases were Hermes. An independent
read-only receipt check validated the signed index, original wire hash,
case key, scope, evidence, native request and policy/model identity
across five window changes, with zero mismatches. No new model decisions
were generated.

The later checkpoint already contained three more eligible requests
under the same report cutoff. Only one supplied additional completed
resources in that interval, adding 342,720 ms and 2,913,671 tokens.
The result was 52 requests, 143,879,904 execution ms, 122,862,372
elapsed ms and 895,636,125 measured tokens. The other two had no
additional finished span inside the cutoff. This demonstrates why
fixing only the report time does not freeze the underlying ledger.

## Regression check

Using the [sealed replay procedure](../VALIDATION.md), the unformatted
original MVP and integration CLI produced identical report bytes on the
post-recovery copy. Both returned 49 requests, 143,537,184 execution ms,
122,519,652 elapsed ms and 892,722,454 native tokens. Normalized ranking,
preflight, draft (30 pending cases) and the digest of human time, work,
harnesses and all 328 calendar inputs agreed. The independent retrieval
cohort covers December 4 through December 12 exclusive. It tests the
preparation path and does not recreate every historical provider decision.

`TestGenericSameFrozenScope` also needs a private `calendar.json` from
the same frozen export. It uses the existing scope directly, without
importing a partial catalog over the original. The fixture selects an
existing scoped catalog task by verified revision and overlap, then
builds a synthetic native wire/history pair in a disposable directory.
It passes through collection, segmentation, FTS, retrieval, deterministic
translation, publication and calendar projection. No decision is injected.
The test never uses an online bridge or inference. This covers the sealed
catalog subset available in the export, not transport authentication.

Two passes preserved all specialized publications, decisions, links,
invocation references, native responses, operations, spans, catalog,
human rows and 289 projected work entries (after removing redundant
request placeholders). One nested interval added 5,000 execution ms,
zero union ms and 25 tokens on the original task. Replay reused one
decision and added nothing further. Separate mixed fixtures reuse
native session names across providers and repositories. The CLI
rejects a specialized grant. The generic review cannot withdraw a
specialized publication. Per-link changes to pre-existing work were zero.

The local regression reference uses keyed comparisons, frozen input
seals and expected aggregates. It stays outside Git along with the
copies, secrets, signed receipts and private replay outputs.
