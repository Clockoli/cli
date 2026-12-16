# Phase 4D · Contextual candidate recovery

**Offline only.** The selected historical pass offered the right identity on **109 of 297** confirmed requests, up from 58. All 58 previous hits survived. The additional 51 are possible semantic decisions. The only actual assignments are the same four literal references. No inference ran. The results do not establish model precision or approval for automatic deployment.

[Strategy and cohort metrics](metrics.csv) · [Failure taxonomy](taxonomy.csv) · [Catalog competition](catalog.csv) · [Methods and safety](methods.md) · [Unsent plans and resources](plans.md)

## What changed

The offline `clockoli attribution port-prepare` command accepts `--experimental-context=past` or `--experimental-context=historical` with its existing explicit private inputs. Omit the flag for the old behavior. The former looks backward through messages, the latter may also use a later related turn. Both use frozen task retrieval. Neither enables scheduler changes, automatic semantic assignment, or a new provider. The strictly timestamp-limited diagnostic below is a separate test.

The test and CLI share the same expansion function. Every suggestion retains its own task options, individual activity identity and local evidence origin. A native workspace change, an actual transition of subject or a private interruption cuts the segment. Verified project scope remains mandatory for expansion. A session's length is never added to execution.

## Results on complete task groups

| Population | Positive requests | Original hits | Historical hits | Time covered | Tokens covered | Time-ordered hits |
|---|---:|---:|---:|---:|---:|---:|
| Development | 242 | 49 | 92 | 69.70% | 65.60% | 80 |
| Original reservation | 44 | 5 | 6 | 10.38% | 18.29% | 2 |
| Additional reservation | 11 | 4 | 11 | 100% | 100% | 7 |
| Codex | 49 | 2 | 14 | 23.44% | 25.78% | 9 |
| Hermes | 243 | 55 | 94 | 76.98% | 77.72% | 79 |
| Claude Code | 5 | 1 | 1 | 34.66% | 33.05% | 1 |
| **All** | **297** | **58** | **109** | **68.09%** | **65.28%** | **89** |

Rows by agent overlap the split rows. Time and token percentages above assume perfect semantic selections within the historical offers. The original reservation is particularly weak. The small new reservation has only 547,198 ms of work and two task groups. It cannot validate generalization on its own. No fourth agent had an eligible native sample.

| Measure | Phase 4C reproduced | Historical experiment |
|---|---:|---:|
| Correct semantic options | 54 | 105 |
| Explicit assignments, correct / wrong | 4 / 0 | 4 / 0 |
| Missing correct option | 239 | 188 |
| Awaiting a correct decision | 293 | 293 |
| Extra task pairs on confirmed requests | 147 | 203 |
| Negative controls offered, out of 28 | 4 | 8 |
| Personal controls offered, out of 1,769 | 0 | 0 |
| Oracle execution of 460,389,067 ms | 242,333,715 | 313,463,031 |
| Oracle tokens of 3,483,670,025 | 1,533,983,007 | 2,274,246,074 |

The 80% request and 90% resource targets remain open. Among the original 230 weak-evidence misses, 104 lacked even a target repository hint, 99 lacked another baseline hit in the conversation, and 194 had no native title. These overlap. Of the remaining 188 misses, 179 still lack admissible context, six hit privacy restrictions, two are unfinished and one has no usable sanitized text. Verifiable project bindings for external workspaces, trustworthy handoffs and independent scoped task evidence are needed. Treating every recent repository task as work would increase false exposure.

## Strategy comparison

The baseline ranks the inverted retrieval pool. Other rows promote their proposed candidates before filling the diagnostic ranking. A correct option includes explicit bypasses. Estimates use hypothetical batching on joined cases. The separately minimized reviewed plans have different costs.

| Strategy | Top 1 / 3 / 5 / 10 | Hits | Time % | Token % | Negative | Cases | Calls | Estimated tokens |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| A | 157 / 208 / 216 / 234 | 58 | 52.64 | 44.03 | 4 | 90 | 7 | 139,275 |
| B1 | 184 / 224 / 229 / 239 | 58 | 52.64 | 44.03 | 4 | 90 | 7 | 139,275 |
| B3 | 184 / 235 / 240 / 250 | 58 | 52.64 | 44.03 | 4 | 90 | 8 | 153,746 |
| B5 | 184 / 235 / 240 / 250 | 58 | 52.64 | 44.03 | 4 | 90 | 8 | 154,292 |
| B10 | 184 / 235 / 240 / 250 | 58 | 52.64 | 44.03 | 4 | 90 | 8 | 154,401 |
| Bauto | 184 / 235 / 240 / 250 | 58 | 52.64 | 44.03 | 4 | 90 | 8 | 154,019 |
| C1 | 158 / 212 / 220 / 238 | 73 | 55.3 | 47.25 | 5 | 117 | 9 | 174,887 |
| C3 | 156 / 212 / 220 / 238 | 87 | 57.6 | 49.74 | 7 | 144 | 10 | 195,972 |
| C8 | 153 / 212 / 220 / 238 | 111 | 59.0 | 51.72 | 9 | 176 | 11 | 218,139 |
| D | 159 / 212 / 220 / 238 | 73 | 55.92 | 48.16 | 5 | 116 | 9 | 175,924 |
| E | 157 / 208 / 216 / 234 | 58 | 52.64 | 44.03 | 4 | 90 | 7 | 139,275 |
| F0 | 159 / 213 / 221 / 239 | 75 | 56.75 | 49.44 | 5 | 120 | 9 | 176,879 |
| F | 167 / 223 / 231 / 248 | 96 | 64.84 | 60.02 | 7 | 147 | 11 | 212,413 |
| back | 168 / 222 / 231 / 247 | 94 | 63.92 | 59.62 | 5 | 143 | 10 | 196,795 |
| both | 171 / 225 / 234 / 250 | 109 | 68.09 | 65.28 | 8 | 162 | 11 | 212,981 |
| chronA | 183 / 203 / 206 / 224 | 28 | 21.96 | 17.69 | 3 | 43 | 3 | 57,779 |
| chronF | 221 / 240 / 243 / 250 | 89 | 63.14 | 59.09 | 0 | 104 | 7 | 138,898 |
| chronWarm | 221 / 240 / 243 / 250 | 89 | 63.14 | 59.09 | 0 | 104 | 7 | 135,870 |

The development selection favored segment boundaries and resource coverage. Unsegmented C8 ultimately offered two more correct identities overall, but captured only 59.00% of time and 51.72% of tokens and admitted nine negative controls. Historical clarification contributes 13 hits beyond the forward pass. Chronological F retained 89 with 63.14% execution and 59.09% token coverage. Its frozen title assumption and absence of real provider decisions limit online claims.

## Verification

The before and after runs used fresh private stores. All 297 confirmed instruction digests matched native messages. The no-flag run reproduced the original rank counts, all baseline option sets and four resource projections. The flagged output matched the offline option multiset per request, including empty options and identical compression copies. Two duplicate pairs traded physical tie order across clean alias keys. Scoring, resource ownership and planning use distinct human requests. Raw per-copy identities are unsuitable as independent billing keys.

Full Go tests, the race detector, vet, formatting, staged replay, Python guard tests and the historical MVP checks ran locally. The MVP check preserved 68 original links, 71 after recovery, 49 in the report, 41 in the calendar, 3,028 native responses, 260 spans and the exact reference report. The platform workflow builds and tests public fixtures only. Private evidence, identities and wire files stay local.
