# Reviewed offline alternatives

**Zero external requests, zero measured inference tokens and no model results.** No plan has been approved for execution. All reviewed bytes, case mappings and digests stay local. The previous consent gate still requires a plan-specific, digest-bound authorization and matching model and executable. Validation ran with sending disabled.

## Three independent choices

| Plan | Correct semantic candidates | Confirmed task groups | Decisions / distinct requests | Expected calls | Input | Output | Total | Proposed ceiling |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| Earlier A | 8 | 6 | 9 | 1 | 16,752 | 446 | 17,198 | 30,000 |
| Revised A | 12 | 6 | 13 | 1 | 17,313 | 645 | 17,958 | 30,000 |
| Earlier B | 54 | 6 | 66 | 5 | 88,589 | 3,273 | 91,862 | 140,000 |
| Revised B | 105 | 6 | 111 | 6 | 110,147 | 5,505 | 115,652 | 175,000 |
| Earlier C | 54 | 6 | 83 | 5 | 93,361 | 4,116 | 97,477 | 150,000 |
| Revised C | 105 | 6 | 151 | 8 | 146,783 | 7,488 | 154,271 | 235,000 |

A preserves the original pilot and adds four newly eligible cases by agent and content digest. It is a pilot, not a prevalence estimate. B covers all confirmed requests with semantic options, including six without the correct identity. C adds 40 authorized probable or ambiguous work cases. No semantic cases were available for Claude Code. Literal bypasses are outside these plans.

The selected form uses sanitized individual cases. Up to 210 characters of preceding work evidence are added to 2, 35 and 55 cases respectively. The plans exclude machine notifications, unresolved controls, known negatives and all personal activity. Historical approvals do not transfer to the new files. A plan retains candidate choices without expected answers. Private identifiers, paths, user handles and potentially sensitive clauses are withheld. Changing any reviewed byte requires a new digest.

For A, eligible oracle resources are 10,453,654 ms and 46,269,267 tokens. For B and C, the corresponding confirmed semantic subset is 312,612,433 ms and 2,270,392,846 tokens. Adding the four bypasses yields the historical ceiling reported in the main table. Shared parent pools are evaluated once and only with complete ownership.

## Segment payloads

| Form on the same 151 requests | Wire bytes | Expected calls | Input | Output | Total |
|---|---:|---:|---:|---:|---:|
| Direct evidence alone | 153,429 | 8 | 143,759 | 7,488 | 151,247 |
| Individual with preceding context | 168,051 | 8 | 146,783 | 7,488 | 154,271 |
| Shared segment references | 162,197 | 8 | 145,572 | 7,488 | 153,060 |
| Shared short cases and individual exceptions | 164,430 | 8 | 146,034 | 7,488 | 153,522 |

All four shapes passed the existing wire validator. Segment references point only to an earlier member of the same batch. Shared and hybrid forms reuse 92 and 35 preceding members respectively. No member loses its ID, candidate set or independent abstention. The four shapes have identical option ceilings. The experiment does not establish a model's ability to interpret a compressed reference.

There are 55 segment groups, including 36 multi-member groups. Of those, 29 have different option sets. No mixed confirmed label occurred inside this selected sample of segments, but many members lack definitive labels. One blanket answer per segment could suppress valid choices. Even on identical option sets, member-level abstention and later revalidation remain necessary. The small estimated savings do not justify collapsing identities. Unchanged complete per-case cache entries could avoid all 151 decisions on exact replay. There were no new real semantic decisions to cache. Changes to shared context would invalidate dependent case inputs as well.

Cost calibration uses 20 historical calls on two dates. The estimated input is 14,003.326 per call plus 0.206821 per wire byte, with 49.59 output tokens per decision. Historical mean absolute input error was about 591 per call. These are planning estimates. Proposed ceilings round a 50% margin up to 5,000 tokens. The fixed term is empirical and can change.

## Resource discrepancy

The four explicit decisions have 850,598 ms and 3,853,228 tokens in the frozen reference. The private calendar projection remains at 808,980 ms and 2,747,457 tokens. The original benchmark and ledger are unchanged.

- Ten of 16 native child responses link to one parent turn by root identity. The native thread is a guardian review under the automatic approval model. Its 41,618 ms and 231,454 tokens are real operational overhead. The review runs within the 285,554 ms parent interval and adds no active wall time. Both the upstream reader and native mapper deliberately exclude this internal role. Counting it as an ordinary delegated development worker would change product semantics.
- One Hermes session has no closure timestamp. The durable reader deliberately withholds parent billing. A single direct request has 15 tool responses and a terminal stop, all 16 calls reconciling with the main native billing stream. The 92,576 input, 775,552 cache reads and 6,189 output sum to 874,317. The 1,725 reasoning tokens are included in output. Title, approval and background billing are separate.
- [The separate historical correction](resources.py) requires a sealed bounded snapshot, unique start and end, one owner, terminal stop, no child, no compression or rewind, complete model counters and no existing usage. It yields the additional 874,317 as provisional snapshot-only usage. The resulting comparable development figure is 3,621,774 tokens. The live session can still change. No close time or durable allocation was invented. [Guard tests](test_resources.py) reject collisions, later turns, unresolved lifecycle, counter differences and stale evidence.
- Another selected Hermes request is only one member of a 21-request pool. Its 9,437,096 tokens remain unallocated in this projection. That pool is outside the discrepancy above.
