# Generic parser capabilities • Phase 3B

The inventory is the 22 targets selected from 46 registered parsers at the
[upstream pin](https://github.com/wakatime/wakatime-cli/blob/7ab26b5db6fe233fd7ead543bf70ffae2dd7c188/pkg/ai/ai.go).
Of the 23 generic upstream registrations, Hermes stays with its MVP collector.
No production provider was added. See [profiles](profile_catalog.go.txt),
[additional profiles](profile_holdout.go.txt) and [native evidence](FORMATS.md).

| Evidence | Meaning |
|---|---|
| R | Verified on real local agent history. No R claims in this phase. |
| F | Verified on a source file created by an original WakaTime test, with its own records intact. |
| S | Synthetic only, including reduced examples based on published native schemas. |
| I | Implemented, lacks a representative check. |
| X | Unavailable in the inspected projection. Other versions or unrelated data stores may differ. |
| + | Requires additional implementation or proof. |
| ? | No adequate sample. |
| S* | A routing control only. No semantic claim. |

**Reading the columns.** Detect means an activity record was observed.
Text means an instruction candidate. Human means independent proof of direct
input. S in Human requires the synthetic producer's separate attestation.
Request means a stable user-message ID or an identified request boundary.
`pos` is a source-local coordinate, weaker than a native ID. Usage means raw
categories. Total means the profile can derive a complete numeric total for
the indicated unit. Time requires explicit lifecycle evidence. Task means a
successful deterministic task link through the actual offline pipeline.
An F for one channel does not cover every format shipped by a product.

| Agent | Detect | Session | Text | Human | Request | Usage | Total | Model | Time | Task | Limit |
|---|---|---|---|---|---|---|---|---|---|---|---|
| Cline CLI | S | S | S | + | S | S | + | S | + | + | v1 lead messages, user time can be missing, reasoning omission |
| Codebuff | S | S | S | S | S | ? | ? | ? | ? | S | Chat export only |
| CodeWhale | S* | ? | ? | ? | ? | + | ? | ? | ? | + | Upstream cumulative flag only |
| Crush | S | S | S | S | S | X | X | S | + | S | Context estimates excluded, child session input blocked |
| Cursor Agent | F | F | F | + | pos | X | X | F | X | + | SQL file events own the model, no charge or duration transfer |
| Devin | S* | ? | ? | ? | ? | ? | ? | ? | ? | + | Steps routing only |
| Droid | F | F | F | + | pos | F | F | F | + | + | Header and role available, per-message ownership unresolved |
| Forge | F | F | F | + | pos | F | F | F | X | + | Row update time cannot date messages |
| IBM Bob | S* | ? | ? | ? | ? | ? | ? | ? | ? | + | UI document routing only |
| KiloCode | F | F | S | S | pos | F | F | ? | X | S | Legacy UI only, no ownership via API text |
| Kimi | F | F | F | S | S pos | F | F | X | S | S | Directory session, step ID, wire turn boundaries |
| Kimi Code | S* | ? | ? | ? | ? | ? | ? | ? | ? | + | No assumption of wire equivalence |
| LingTai TUI | S* | ? | ? | ? | ? | ? | ? | ? | ? | + | Ledger routing only |
| Mistral Vibe | F | F | S | + | S | F | F | F | X | + | Session totals only, active model is session context |
| Mux | S* | ? | ? | ? | ? | ? | ? | ? | ? | + | JSONL routing only |
| OMP | S | S | S | + | S | S | S | S | + | + | Tree ancestry and branch accounting unresolved |
| Open Design | S* | ? | ? | ? | ? | ? | ? | ? | ? | + | Event stream routing only |
| Quick Desktop | S* | ? | ? | ? | ? | ? | ? | ? | ? | + | JSONL route, SQL semantics unverified |
| Warp | S* | ? | ? | ? | ? | ? | ? | ? | ? | + | Test table only |
| ZCode | + | + | + | + | + | + | + | + | ? | + | Custom SQLite mapper bypasses the shared decode loop |
| Zed | S* | ? | ? | ? | ? | ? | ? | ? | ? | + | Test table only |
| Zerostack | S | + | + | + | ? | S | + | S | X | + | Phase 3A snapshot example only, no profile or allocation |

## Independent counts

1. **Discovered** 46 registrations, 22 targets.
2. **Routed** 21 of 22 on at least one route. ZCode remains excluded.
3. **Instruction candidates** 10 profiled formats. Four have direct observations in WakaTime fixtures (Cursor Agent, Droid, Forge, Kimi). Six have synthetic text checks. No format establishes human authorship universally.
4. **Resource accounting** seven tested category mappings and six numeric totals, including one session-only total. Only Kimi currently allocates measured usage to a work request in the ledger trial. A 3A Zerostack field observation is outside those counts.
5. **Execution** one synthetic wire lifecycle using native event boundaries. No other duration is claimed.
6. **Meaningful task matching** four providers demonstrated deterministic matches with independently attested synthetic input. Three more (Cursor Agent, Droid, OMP) supplied dated, session-bound text in a test, with no task-link claim.
7. **End to end** four providers through storage, retrieval and calendar projection. Only one has the full combination of matching, time and usage. Zero live-agent or production validations.

The capability flags in `TrialCapabilities` describe one observation.
Authorization, attribution and work eligibility remain separate. The
calendar test reads the live result of the privacy/offer stage and checks
persisted task links. No test upgrades an entire parser based on a role.
