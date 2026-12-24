# Extraction, offers and decision quality

The Phase 4A scripts, labels and assertions are unchanged. Commit
[70d681a](https://github.com/Clockoli/cli/commit/70d681af5ae528ec1d3db55401c83ab05c749bb9)
froze another 180 human instructions across four repositories, 24 tasks
and 12 concurrent producer sessions spanning four days. The synthetic
writers exercise English, Russian, short repeats, changes of subject,
similar tasks, explicit links, unnumbered work, personal lookalikes and
ambiguous requests. Each repository has six additional controls, including
a flow, automated feedback, hidden, worker, report and channel records.
The fourth repository's three complete sessions (45 instructions) were
withheld during development. The shared catalog includes its task titles.
Each positive has one expected task. The scoring join uses agent and
native timestamp only **after** serialization. This is an authored
synthetic evaluation with reused scenarios, not an independent human
annotation study.

## What reached each stage

| Set | Human | Raw text TP + other | Corroborated / indexed | Eligible inputs | Positives | Eligible positives | Deterministic | Semantic cases | Unresolved positives |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| Reference | 60 | 60 + 4 | 40 | 34 | 48 | 30 | 6 | 23 | 42 |
| Development | 135 | 135 + 6 | 90 | 84 | 117 | 78 | 8 | 53 | 109 |
| Holdout | 45 | 45 + 2 | 30 | 28 | 39 | 26 | 2 | 17 | 37 |

Counting every candidate text as a human extraction gives precision
93.8%, 95.7% and 95.7% respectively, recall 100% for all three.
The extra texts are probable-only automated feedback and uncorroborated
turns. The origin gate has 100% measured precision and 66.7% recall
in each set, prior to copy checks. The eligible denominator includes
every positive reaching the downstream corpus, even when no option
survives. All personal controls failed local admission. There were zero
private or service controls in the projected wires, zero incorrect
deterministic assignments and zero extra calendar requests. Deterministic
precision was 100% on each set. Pending cases count as unresolved.
The model was never run. Escalation as a share of all eligible requests
was 23/34, 53/84 and 17/28. No provider abstentions can be inferred from
a missing offer.

## Expected task recall

Each cell gives count (percent of all positives / percent of eligible
positives). Top-k transposes the task-centric ranking by score with
deterministic ID ties. Four is the production semantic option cap.
A diagnostic hit alone does not establish an offer.

| Set | Top 1 | Top 3 | Top 4 | Top 5 | Old offers | New offers | Deterministic |
|---|---:|---:|---:|---:|---:|---:|---:|
| Reference | 25 (52.1 / 83.3) | 26 (54.2 / 86.7) | 27 (56.3 / 90.0) | 29 (60.4 / 96.7) | 25 (52.1 / 83.3) | 29 (60.4 / 96.7) | 6 (12.5 / 20.0) |
| Development | 55 (47.0 / 70.5) | 67 (57.3 / 85.9) | 74 (63.2 / 94.9) | 75 (64.1 / 96.2) | 46 (39.3 / 59.0) | 60 (51.3 / 76.9) | 8 (6.8 / 10.3) |
| Holdout | 19 (48.7 / 73.1) | 25 (64.1 / 96.2) | 25 (64.1 / 96.2) | 25 (64.1 / 96.2) | 16 (41.0 / 61.5) | 19 (48.7 / 73.1) | 2 (5.1 / 7.7) |

The [204 positive traces](positive-trace.csv) use one-based script
positions and zero-based catalog indexes. Every row was extracted.
`origin` stopped before human segmentation and indexing. `shared-witness`
was locally indexed but withheld from the downstream corpus. Other
rows passed the initial privacy and identity checks. Rank zero means
absent. The two rank columns show request-centric position and the
production rank of the request under that task. Escalation can concern
a different option from the expected one.

## Why the original five eligible positives were lost

All five had the correct repository and zero direct query term overlap
with the expected task. They survived task-centric retrieval (rank 5–16
within the per-task budget of 200). The relevance gate rejected them
before the four-choice cap. Increasing the cap alone would recover zero.
No short input was truncated. Generic inputs previously could not use
the specialized continuation path.

| Reference example | Expected task ordinal | Diagnostic rank | Rank within task | Outcome |
|---|---:|---:|---:|---|
| KiloCode 04 | 1 | 5 | 11 | Adjacent anchor offered |
| KiloCode 06 | 2 | 4 | 16 | Adjacent anchor offered |
| KiloCode 16 | 9 | 3 | 14 | Still withheld. No qualifying backward reference or lexical anchor in the current instruction |
| Kimi 14 | 7 | 5 | 11 | Adjacent anchor offered |
| Kimi 03 | 0 | 6 | 5 | Previously only a competing task. Now both are offered |

The same final count of 29 for Top 5 and for actual offers describes
different sets. The other 18 original losses comprise 16 Crush positives
and Kimi 16 and 18 sharing one history witness. In development 39 are
origin-limited and 18 have no eligible expected offer. In holdout those
counts are 13 and 7.

## Bounded change

The CLI's explicit generic review supplies immediate source-order
predecessors to general preflight. The native index must agree on
predecessor, producer, lineage, repository and order. Unverified or
filtered intervening requests break continuity. A short backward-pointing
instruction within one hour may receive a single independently supported
preceding task and up to 320 characters of sanitized prior evidence.
The previous instruction must have an explicit deterministic candidate
or at least three overlapping terms with a single qualified option.
Activity title overlap measures a different field from instruction term
overlap and was ineffective as a lexical anchor. A new target, subject
switch, competing strong evidence, private input or ambiguous anchor
prevents propagation. New offers never seed other new offers, change
a deterministic decision or bypass the four-option cap. Specialized
inputs never enable this path. No persisted carry across disconnected
reviews is implied.

| Projection | Reference bytes | Development bytes | Holdout bytes |
|---|---:|---:|---:|
| Original policy | 11,681 | 21,205 | 8,423 |
| Exploratory metadata-title anchor | 11,681 | 23,143 | Withheld |
| Final instruction anchor | 13,420 | 28,241 | 9,931 |

The exploratory anchor gained zero and four expected offers at +0 and
+1,938 bytes (roughly 0 and 485 tokens). The adopted change adds 1,739,
7,036 and 1,508 bytes over the original (about 435, 1,759 and 377 tokens
using four bytes per token). No change to ranking, diversification or
global candidate limits was deployed. The holdout comparison was run
only after freezing the policy. The result measures a chance to choose
the correct task. See [semantic evaluation](EVALUATION.md) for the
separate provider test.
