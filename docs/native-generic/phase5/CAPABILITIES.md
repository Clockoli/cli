# Parser inventory and capability boundaries

The [pinned registry](https://github.com/wakatime/wakatime-cli/blob/7ab26b5db6fe233fd7ead543bf70ffae2dd7c188/pkg/ai/ai.go) has 46 constructors. See [individual file comparisons](inventory.tsv) and the [complete delta for upstream Go files](upstream.diff). All 46 individual implementations match, including companion files and build-tag stubs. The comparison normalizes the module prefix in Go imports only. Import reordering remains visible.

## Shared observer

All 22 rows reach the observer from the original parser. All require an explicit grant. Every row has a typed profile. No row requires a new executable transcript adapter. Only the first two can submit corroborated requests and report task resources. A text field means a local candidate. A timestamp alone never provides execution time.

The evidence column distinguishes **U** for a pinned provider fixture, **D** for a documented shape and **S** for synthetic compatibility only. A U row can also contain fields exercised only by a synthetic test. These are format tests, with no claim of a live installation. S profiles have `FixtureOnly` in `generic list`. Their fields are conditional on exactly the illustrated schema, including cache conventions. No synthetic-only result enters work metrics.

| Grant | Evidence | File or table | Session evidence | Instruction | Model | Token unit | Paired execution | Attribution |
|---|---|---|---|---|---|---|---|---|
| kimi | U + D | wire.jsonl | directory | TurnBegin plus matching shell history | — | identified step | closed, uninterrupted turn | conditional |
| kilocode | U + D | ui_messages.json | task folder | feedback to explicit resume | — | latest API image | — | conditional |
| crush | D | crush.db | id and parent | visible user parts | yes | — | — | local only |
| cline-cli | D | .messages.json | envelope | lead user | yes | assistant metrics | — | local only |
| codebuff | D | chat-messages.json | directory | user variant | — | — | — | local only |
| codewhale | S | .json | envelope | user message | yes | cumulative | — | local only |
| cursor-agent | U | .jsonl or ai-code-tracking.db | conversation | JSONL only | SQL only | — | — | local only |
| devin | S | .json | envelope | user step | — | — | — | local only |
| droid | U | .jsonl | header or session field | user message | yes | response | — | local only |
| forge | U | .forge.db | conversation | nested user text | yes | actual response | — | local only |
| ibm-bob | S | ui_messages.json | directory | UI candidate | — | API image | — | local only |
| kimi-code | S | wire.jsonl | directory | TurnBegin | — | step | paired in fixture | local only |
| lingtai-tui | S | token_ledger.jsonl | session_id | — | yes | ledger record | — | local only |
| mistral-vibe | U + D | messages.jsonl or meta.json | directory or metadata | message stream | metadata | session snapshot | — | local only |
| mux | S | chat.jsonl | session_id | user role | — | — | — | local only |
| omp | D | .jsonl | header | user message | yes | response | — | local only |
| open-design | S | events.jsonl | session_id | user role | — | — | — | local only |
| quickdesk | S | .jsonl or messages.db | session_id | user role | — | — | — | local only |
| warp | S | warp.sqlite | session_id | messages table | — | — | — | local only |
| zcode | U | db.sqlite | session_id | visible part | yes | assistant message | — | local only |
| zed | S | threads.db | session_id | messages table | — | — | — | local only |
| zerostack | U | .json | envelope id | user message | yes | cumulative | — | local only |

`—` means unavailable in the supported path. Model-only fields are observable locally. Durable usage rows carry the model where present. The ledger keeps opaque candidate identities. Only corroborated inputs enter the request index. A cumulative counter remains a snapshot. A step without a request owner is never apportioned to tasks. Kimi and KiloCode additionally require a matching project, authorized catalog, safe content and unambiguous evidence. See [origin constraints and references](../CAPABILITIES.md). The KiloCode route is for legacy editor history, including the private state export. It does not cover arbitrary newer Kilo databases.

Additional contracts include the [Cline CLI envelope](https://github.com/cline/cline/blob/353e68ab17fc0ef39b2921fa30707c00c5e52990/sdk/packages/core/docs/messages-contract-v1.md), [Codebuff history](https://github.com/CodebuffAI/codebuff/blob/c1a77e7390c5763d3d78d95faeb0856161bf8b39/cli/src/utils/__tests__/chat-history.test.ts#L19) and [OMP session records](https://github.com/can1357/oh-my-pi/blob/c94a106bd29bdacaab03c7b7b76c84c250f0e2aa/docs/session.md).

ZCode uses the parser's own message and part projections and transformation. The observer consumes its transformed prompt or token event, skipping file-change telemetry. Its normalized input excludes cached reads, so the separate read count is added once. Output already includes reasoning. The synthetic SQLite fixture covers 15 inclusive input, 5 cached, 4 output and 19 total.

## Specialized implementations

The following 24 files are unchanged. None is a generic observer profile. The first four keep the existing Clockoli collectors, with no further profile required. Other rows list upstream signals for inventory purposes only. They have no Clockoli collection, indexing, attribution or resource reporting. Each would require a reviewed source grant and mapping. Whether a custom reader is necessary remains unproven. Heartbeat-only point events cannot establish an execution interval.

| Upstream type | Clockoli support | Prompt signal | Session signal | Usage signal | Execution boundary |
|---|---|---|---|---|---|
| Claude | existing specialized | user blocks | sessionId | response, cache, thinking | measured or derived when supported |
| Codex | existing specialized | user message | session_meta | response or counter fallback | turn |
| Hermes | existing specialized | direct user | native session and lineage | worker, verified exclusive parent | instruction or worker |
| OpenCode | existing specialized | user parts | session ID | response and cache | message bounds |
| OpenClaude | none | Claude content | session or path | Claude counters | — |
| GrokBot | none | prompt | composite account and agent | — | — |
| DeepSeek | none | prompt | session.id | input, cache, output | — |
| CodeBuddyCode | none | filtered prompt | id or path | input, cache, output | — |
| GrokBuild | none | prompt index | sessionId | generation usage | — |
| Amp | none | unverified | thread | unverified | — |
| Continue | none | prompt | sessionId | prompt and generated | — |
| Cody | none | chat | chat | tokenUsage | — |
| RooCode | none | user text | task directory | input, output, cache | — |
| Copilot | none | request | chat or CLI | partial | — |
| Cursor | none | bubble | composer | partial | — |
| Windsurf | none | prompt | conversation | partial | — |
| Qoder | none | prompt | sessionId | prompt, completion, cache | — |
| Kiro | none | prompt | session | unverified | — |
| Cline | none | user text | task directory | input, output, cache | — |
| Gemini | none | chat | session | cache and usage | — |
| QwenCode | none | prompt | sessionId | count and cache | — |
| Pi | none | message | path or id | usage and cache | — |
| Goose | none | last prompt or title fallback | row | session summary | — |
| OpenClaw | none | unverified | generic or path | unverified | — |

Hermes uses shared SQLite internals upstream. Its custom native projection, indexed session reads, lineage, usage semantics and separate Clockoli collector put it in the specialized group. A second grant for that parser is rejected.
