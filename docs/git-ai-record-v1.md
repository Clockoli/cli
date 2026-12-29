# Clockoli Git AI Record v1

The verified personal storage branch contains the current AI analytics under `agents/YYYY-MM/DD.jsonl`. Each line is one logical request with a confirmed Clockoli task relationship. Sort records by `source_key` within each file, and sort measurements by `key`. Write UTF-8, terminate every line with LF, and use the ordinary non-executable Git blob mode. An empty day has no file. Human records and the human task index remain in their existing paths.

## Record and identities

| Field | Contract |
| --- | --- |
| `schema_version` | Integer `1`. An unsupported version invalidates the affected read. |
| `id` | Immutable canonical uppercase ULID. A new CLI-generated ID uses the timestamp of the native user observation and 80 bits from the scoped opaque request key. The CLI preserves the existing ID on upsert. A later re-confirmation can reconstruct the same CLI-generated ID after deletion. |
| `source_key` | `ar1_` followed by 64 lowercase hex characters. The CLI applies its private ledger HMAC to the versioned domain, verified time scope, normalized native session and stable observation identity. No raw provider IDs or local paths are included. A caller treats the result as opaque. Reinstalling or recreating the Git clone leaves IDs unchanged as long as the existing ledger identity key and normalized history remain available. An unrelated fresh ledger with a new identity key can read the existing Git records, but cannot recreate their local matching handles. |
| `agent` | Lowercase native harness name. New valid harness names can be read generically. |
| `primary_model` | Optional exact addressed model from verified native context or from a single directly owned operation with consistent main-agent response receipts. The request can contribute a human turn even without measurements. |
| `parent_usage_pending` | Optional boolean. The ledger observed native parent usage whose task ownership or coverage is unresolved. This carries no usage values and does not suppress separately verified worker measurements. |
| `tasks` | Nonempty sorted distinct list of confirmed `{kind,id,url?}` references. Join to human records by exact `kind` and `id`. GitHub task URLs are canonical issue or PR routes. Validated legacy URL task identifiers are preserved. Other supported IDs must use a registered opaque shape. Never navigate a legacy relative task identifier as a URL. |
| `observed_ms` | Native logical request start observation in UTC Unix milliseconds. Also the immutable partitioning timestamp. |
| `date`, `timezone` | Calendar date of `observed_ms` and the IANA timezone selected at first enablement. A request can span midnight; its operations stay in this single file. Changing the timezone for future records does not refile existing records. |
| `start_ms`, `end_ms` | Optional earliest and latest confirmed timestamped execution boundaries for the request. They are bounds for browsing, not a continuous interval or a claim about unobserved work. |
| `created_ms`, `updated_ms` | Logical request creation and last logical record change in UTC Unix milliseconds. Existing values of `id`, `source_key`, and `created_ms` survive updates. |
| `measurements` | Optional ascending list described below. An attributed request can have no confirmed measures yet. |

The CLI publishes no titles, descriptions, user instructions, model outputs, internal evidence, candidates, local paths, or semantic invocation costs. Existing policy on the visibility of personal-branch history applies. Removing an attribution deletes its current entry. Its previous Git revisions can still contain that entry.

## Measurements and analytics

`key` uses a separate opaque scope-qualified domain with the measurement kind and the ledger's physical operation or usage identity. Deduplicate it globally. Each measurement appears on just one record. A `requests` array lists all related source keys when shared. When omitted, the enclosing request is the only member. For task-only `session_usage`, these keys are the proof dependencies, not token allocations. An optional `tasks` array scopes the measurement to a subset of assigned tasks. Omission inherits the enclosing request's tasks. References must resolve within the same snapshot and agent.

| Field | Contract |
| --- | --- |
| `kind` | `operation`, `usage`, or `session_usage`. |
| `at_ms` | Native operation completion or ledger observation point for reporting membership, including snapshots of counters. |
| `start_ms` | For timestamped operations only. The actual interval is half-open `[start_ms, at_ms)`. For aggregate-only execution the duration metric can exist without a start. With no duration metric the operation duration is unknown. Usage records and session counters have no interval. |
| `basis` | Optional proof label, such as `native-turn`, `event-turn`, `derived-prefix`, `derived-worker`, `derived-parent`, `shared-turn`, `hermes-session`, `hermes-session-snapshot`, `native-response`, or `native-counter`. Derived operation intervals are the ones already accepted by local resource accounting. |
| `model` | Optional validated native identity of the model that consumed the measurement. Preserve provider prefixes where the native identifier includes one. Missing model information remains unknown. |
| `metrics` | Namespaced Clockoli Data Format v1 entries, each with `value`, `unit`, `aggregation`, and `source`. Values are nonnegative exact base-ten signed-64-bit integers encoded as JSON strings. Use an integer parser such as JavaScript `BigInt`, with overflow checks on sums. Current entries use `aggregation: "sum"` and `source: "native"`. |

`ai.execution` has unit `millisecond`. Token metrics have unit `token`: `ai.tokens_input` (uncached where defined by the existing ledger adapter), `ai.tokens_cached_input`, `ai.tokens_cache_write`, `ai.tokens_output`, and `ai.tokens_total`. Missing categories are omitted. Claude input can include cache writes. Count reasoning inside normalized output and keep any separate native reasoning counters local. Sum `ai.tokens_total` directly when present; do not derive it by summing those categories. Session-only usage contributes to the confirmed task total without allocating tokens to requests or workers.

Agent execution covers active agent lifecycles, including verified resumptions after a tool result. The publisher removes historical `background-tool` rows because detached process lifetime is not agent execution. The reader accepts older snapshots during cutover and ignores those rows. Independently executing agents can overlap. A verified parent contributes only the portion outside the union of its known nested workers.

For elapsed time, take the union of all verified timestamped intervals after deduplication, clipping to the required visualization window. Sum `ai.execution` for cumulative execution using the local report's completion-time membership rule. Show aggregate-only duration separately from interval visualizations. Per-task totals include each measurement that names the task once. Global totals count it once even when shared. For a human entry, intersect intervals for the same task with the entry and count their union. Do not use the request's partition date to exclude later measurements. A request's interval, completion, or session usage can reach a subsequent date or month.

### Sanitized example

```json
{
  "schema_version": 1,
  "id": "01ARZ3NDEKTSV4RRFFQ69G5FAV",
  "source_key": "ar1_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
  "agent": "codex",
  "primary_model": "openai/gpt-5",
  "date": "2026-01-31",
  "timezone": "UTC",
  "observed_ms": 1769857200000,
  "start_ms": 1769857201000,
  "end_ms": 1769857261000,
  "tasks": [{"kind":"github_issue","id":"url:https://github.com/example/widget/issues/12","url":"https://github.com/example/widget/issues/12"}],
  "measurements": [
    {"key":"ar1_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","kind":"operation","basis":"native-turn","at_ms":1769857261000,"start_ms":1769857201000,"metrics":{"ai.execution":{"value":"60000","unit":"millisecond","aggregation":"sum","source":"native"}}},
    {"key":"ar1_cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc","kind":"usage","basis":"native-response","at_ms":1769857261000,"model":"gpt-5","metrics":{"ai.tokens_total":{"value":"100","unit":"token","aggregation":"sum","source":"native"}}}
  ],
  "created_ms": 1769857200000,
  "updated_ms": 1769857400000
}
```

## Corrections, concurrency and operation

The writer reads the verified remote ref before planning an update. It uses a private index and creates an ordinary commit changing only validated AI daily files. A concurrent human commit causes a bounded retry on the new parent; an unexpected AI tree change stops the publisher. Git output is opt-in and assumes one publisher per personal branch. Branch verification and local ledger ingestion remain independent of Git output and calendar publication.

The publisher upserts verified corrections even when a counter decreases. Missing categories, incomplete collection, and absent native logs preserve previous confirmed fields. Explicit unrelated results or manual vetoes remove current relationships. A complete authoritative Git task catalogue can retire a task. For a physically changed operation handle, a verified replacement parent span supersedes overlapping old parent evidence for the same requests. Separate worker identities remain independent. A verified native Codex response supersedes the older fallback counter for the same request and operation completion. Without replacement proof, absence is not a deletion signal.

A private status file stores the last verified AI blob manifest and pending commit and tree identities before push. The first batch is checked internally against the currently eligible local ledger, including token categories, intervals and per-task totals. A successful push whose response was lost is recognized by its remote commit ancestry and expected AI tree. The publisher reads back the validated remote commit before recording success. Recreating the managed clone leaves publication state and Git records available. If bookkeeping is lost, byte-equivalent remote AI records may be adopted when independently reconstructed from confirmed local work. Divergent files require restoring the trusted publication state before writing.

`clockoli start` starts Git ingestion, attribution, and publication together. `clockoli stop` preserves pending work and Git history. The first verified publication confirms the previously preliminary remote write-access status. Developer diagnostics can use `clockoli attribution git-output plan --timezone Europe/Podgorica` for a local preview and `clockoli attribution git-output verify` for read-back without the ledger.
