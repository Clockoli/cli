# Clockoli-first activity attribution

The phase reports below preserve historical implementation notes. The current ordinary setup and schedule are described in [Daily operation on macOS](#daily-operation-on-macos); ordinary sync and background matching now use the same session matcher.

**MVP status:** Local attribution MVP with bounded Codex structured-metadata enrichment. Its original v10 database schema stores a minimal Clockoli time projection, pending reconciliation ranges, per-entry keyed issue evidence and generation-scoped source evidence, observation candidates, one effective observation assignment, and durable manual confirmations/rejections. The combined database upgrades this schema while retaining the MVP operations. `import`, `enrich`, `match`, `candidates`, `explain`, `decide`, and `report` are explicit local CLI operations. Temporal overlap alone never confirms an issue. There is no automatic high-confidence assignment, turn-level attribution, issue-token allocation, remote issue read, GitHub authentication/synchronization, recursive project discovery, LLM call, or background daemon.

## Phase4A integrated experiment (separate from MVP commands)

**Local experiment status:** `attribution run` now joins validated complete local time import, incremental Codex/Hermes collection, exact native evidence mapping, the faithful task-first port, one case batch, and the existing revisioned attribution store. It requires an explicit, label-blind source inventory and a sealed Hermes snapshot; discovery alone is not authorization. A locally supplied `--provider test --test-response` validates a synthetic batch without semantic inference. `--provider codex` is an explicit, risk-accepted local adapter using the existing Codex CLI login, not a production security boundary. No mode accesses the production time repository or synchronizes with GitHub. The older observation-by-observation `reconcile` command remains a separate diagnostic path and is **not** the normal batch engine. Its earlier native replay scored 0/10 because its curated source coverage omitted confirmed anchors; this is not the faithful port's result.

### Strict Python-pipeline port (separate offline path)

`attribution port-prepare` takes an **explicit, previously selected** owner-private source-map JSON, existing identity and alias keys, a sealed read-only Hermes SQLite snapshot (no WAL/SHM/journal sidecars), the selected task manifest, and an operator-supplied retrospective GitHub relationship graph. It verifies the snapshot digest between stages and fails if it changes. It builds the Python-compatible source index and title projection, sanitized corpus, native activity/continuation snapshot, task-first retrieval, preflight trace, and **one** batched provider wire in a new owner-only output directory. It neither selects sources from Gold labels nor accesses the production time repository. The intermediate SQLite files contain private source text and are not suitable for Git, CI, or sharing. `attribution port-offline` repeats only retrieval/preflight/batch preparation from an explicit activity snapshot into a new private directory. Both commands run **without Codex**; outputs are create-once. These and `attribution run` are advanced experimental commands, not the intended ordinary user workflow.

`attribution port-infer --prepared "$PRIVATE_OUTPUT" --codex-executable "$(command -v codex)" --codex-model "$MODEL" --reviewed-sha256 "$REVIEWED_WIRE_SHA256" --ack-codex-read-only-risk` is the separate, explicitly risk-accepted single-batch executor. Review the **entire** private `batch/provider-wire-stdin.txt` and supply its exact SHA-256 before transmission; a mismatch prevents the call. It validates offered case/task identities and the structured response, then records categorical decisions and once-per-invocation usage in an owner-private, create-once `batch/validated-results.json`. An unchanged, valid result for the same wire and model returns cached with zero new calls. A failure or crash leaves `.validated-results.incomplete` to prevent an automatic duplicate bill; inspect that local marker before any manual retry. The faithful Go port's previously frozen single live batch recovered **9/10 confirmed relationships**, matching Python's 9/10. That score is specific to its selected historical cohort; it does not validate the new normal CLI's real-data publication or general accuracy. The older divergent reconciler's 0/10 remains a separate historical result.

The frozen offline comparison used identical source snapshots (one append-only journal was staged as a SHA-256-verified historical prefix in a separate private copy). The Go source index, sanitizer corpus, and native activity matched their Python intermediate rows; the final batch request matched the previously retained single-invocation stdin byte-for-byte. Timing, peak memory and run-dependent retrieval-file hash are excluded from semantic comparison. A separately supplied graph is retrospective supporting context, not automatic attribution or live GitHub verification. **Faithful parity retains the Python preflight's first/last chunk selection, including preceding messages; scrubbing paths and credentials does not prove each retained clause is task-related.** Four chunks flagged during the original input review cannot be uniquely located from retained review artifacts; a broader lexical diagnostic is not an identification or privacy clearance. New provider-visible wires require whole-wire local review, including unrelated neighboring clauses. Do not transmit a wire that fails review. The local Codex read-only sandbox still carries the residual host-read risk described below.

### Zero-configuration command status

**Seven-day policy and remaining gaps (December 2026):** The initial
AI-activity lower bound is pinned to the preceding 168 hours and retained after
downtime; task eligibility is independent of task dates. The `--backfill`
option is not yet available and returns `partial/backfill_collector_unavailable`.
Normal sync considers Codex, Claude Code, Hermes and OpenCode by default.
Use `--hermes-only` or `--codex-only` to restrict one matching pass. Other
histories still collect and count as deferred. Hermes matching follows
recent interactive lineages, resolves inherited request IDs, and skips
groups with no cases before the first nonempty inference batch.

Hermes and OpenCode SQLite project the selected dates in a consistent
read-only transaction. Clockoli persists keyed pages of up to 200 records.
An interrupted scan revalidates the saved prefix before continuing. A changed
prefix restarts staging. Only a complete pass replaces in-range evidence,
including eligible edits and deletions. Other dates survive. Hermes queries
the session and session-message indexes and checks stale metadata using
a covering probe. The live matching path checks selected direct requests,
lineage and source provenance before inference and publication. It never
copies, seals or vacuums the original. Session spans and unrelated tool
payloads are unnecessary for the direct-user index.

Windowed Codex and Claude JSONL collection persists only native
observations in the selected activity interval while keeping authenticated
physical cursors for subsequent appends and rewrites. A batch with a timestamp
at or beyond the cutoff remains explicitly partial and retries without advancing
its cursor; a far-future record can hold later valid rows in that source back.
Legacy OpenCode JSON similarly keeps an out-of-window future record retryable
without discarding previously published older evidence. OpenCode SQLite filters messages in SQL
and projects text only from the selected native user parts. Earlier session
origins are read as scalar timestamps.
No total-history-size or full four-agent reconciliation guarantee is established.
An unchanged matching completion reopens only when newly collected evidence
enters a later cutoff; changed time or graph context can separately reopen it.
These source-only collector changes do not describe an older installed binary
until a reviewed checkpoint is built and installed. The older earliest-time-record
cohort and Hermes-seal sentences in the baseline description below are superseded.

The intended interface is `clockoli attribution sync`, `clockoli attribution preview`, and `clockoli attribution usage`. **The automatic path is experimental and conditional, not a guarantee of complete attribution on every installation.** First `sync` without flags returns `consent_required` without reading history and identifies the four history types and the Codex inference provider. `sync --consent-history` grants one-time local collection of Codex, Claude Code, Hermes and OpenCode histories **and** analysis through the existing authenticated Codex CLI; it stores that exact scope in a private version-2 consent record, plus private identity/alias state. The earlier history-only version-1 record does not silently authorize inference: existing installations must grant the version-2 scope explicitly. The collector discovers and incrementally collects agent sources, including both SQLite and legacy per-message JSON OpenCode histories. The legacy JSON reader validates bounded whole-file snapshots, so an unchanged file is reread before its stored cursor is confirmed; it is not an append-only stream. After local collection, `sync` waits up to three minutes for the locally configured extension bridge to seal a complete time generation. Missing/invalid bridge output returns nonzero `partial`, with **no provider call**. A single validated actor and repository scope, nonempty completed task cohort, and verified native evidence for each selected source are prerequisites. The UTC cohort begins at the earliest completed time record and ends at the next UTC day boundary; this is not an assertion that future agent history is already available. `preview` and `usage` accept no arguments; `usage` reads the default local ledger. This path never reads the production time repository from the CLI.

When the bridge and all inputs are complete, `sync` creates owner-private immutable source-map and **content-addressed relationship-graph** inputs from the sealed extension bridge generation. An optional `.clockoli/attribution-relationships.json` is included in the generation manifest and hashes, and contains version 1 `nodes` (`url`, `body_excerpt`, `metadata_retrieved_at_utc`) and directed `edges` (`from`, `to`, `kind`, `first_known_at`, `source: "github"`, `verified: true`). The CLI accepts only canonical tracked GitHub Issue/PR endpoints, bounded node descriptions and typed edges, rejects unverified/unknown/duplicate metadata, and creates an empty graph when the extension supplies no metadata. Time-record descriptions or bare URL mentions never assert an edge. This is a candidate-ranking and provider-context signal, **not** automatic assignment or live CLI GitHub verification; the extension must independently establish provenance before sealing its bridge metadata. Graph changes invalidate matching-completion reuse and are handled by the existing case cache/revision rules. `sync` uses the installed `codex` executable and the model configured in its local `config.toml` (or the CLI's own default when that file or its model field is absent), then delegates to the **same** `attribution run` validation, durable invocation, and publication code. A Codex-only installation omits the Hermes seal. Automatic sync currently defers a live Hermes database before matching. The window collector may independently return partial on its field, session, message or byte bounds. A successful collection alone cannot make the live database eligible for automatic matching. Explicit preparation supports a verified sealed snapshot. A discovery error is not treated as an empty installation. This is not protection against an adversarial process racing to replace files. An invalid or unsafe existing Codex model configuration returns `partial` / `codex_model_unavailable`; selected source coverage must be verified, while deferred sources retain a partial outcome for retry. No Gold labels or remote GitHub data are inputs. The synthetic fake-executable test now exercises a selected OpenCode SQLite database with direct user `part` rows alongside Codex: one provider invocation and zero-call exact replay. This does not prove live-Codex safety or real-history accuracy. For OpenCode SQLite, the opt-in bounded collector projection joins exact native session/message/ordinal user text, fingerprints the complete pinned metadata and selected text (including committed WAL changes), and feeds that same text through the existing source-index/corpus/native-activity/mapping pipeline. No turn boundary is inferred from a user message. Missing or malformed selected parts fail closed before inference; legacy per-message JSON has no verified direct-user part join and remains `partial`, as does mixed SQLite+JSON. The source index and corpus are private plaintext-bearing artifacts; keep them owner-only and outside Git/CI. The selected-content fingerprint invalidates preparation and zero-call reuse when user text changes even if the SQLite main-file cursor stays unchanged.

The extension may include a manifest-hashed `.clockoli/provisional-active-context.json` with separate extension-local and pinned Git running timers. The CLI validates it against the sealed generation and retains both under `TransportSnapshot.Provisional`; neither becomes a completed `Snapshot.Records` entry or authorizes time publication. A nonce-scoped owner-only `.retryable.json` yields `partial/time_snapshot_retryable` promptly while leaving the request pending.

Source discovery and local collection do **not** establish a complete account/time snapshot. OpenCode installations exposing both SQLite and legacy JSON currently return `partial` / `mixed_formats` without collecting or marking either format missing: the same native message may appear in both, and cross-format ownership is not yet resolved. The CLI cannot safely infer deletion from a partial export or silently publish predictions without that boundary. The authenticated Codex CLI and its read-only mode do not guarantee host-read isolation; recognizable-credential filtering and bounded retrieval do not guarantee privacy of all technical context. These are accepted residual limitations of the local experiment, not a production-isolation prerequisite. Supplying an explicit complete export and source map to the advanced `run` command is a diagnostic workaround, **not** fulfillment of zero-configuration setup.

The JSONL matching pass selects at most 32 verified sources. Hermes groups native sessions by lineage before matching. The private Codex/Claude source map reads one bounded native-parser batch per source and retains its cursor across invocations; it no longer permanently rejects a JSONL file at 1 MiB. It prioritizes recent source modification times and rotates one reserved aged slot across unfinished sources, even as new work arrives. A native-reader EOF with no eligible activity is recorded as an explicit no-evidence completion, not guessed as a session or sent to inference. If selected sources with a verified live collection identity do map to native sessions but the complete native activity index and collected store both contain zero activity within the UTC cohort, normal sync records their no-evidence progress after rechecking source and time snapshots, with zero provider calls; it remains partial if other sources are deferred. A sealed Hermes selection without a verified binding to its live collected source cannot use this shortcut. The advanced explicit `run` command instead stays partial on an empty activity cohort; direct `port-prepare` fails rather than reporting success without a provider wire. Incomplete collection, missing index entries, or changed inputs remain retryable rather than completed. Completion markers bind the source cursor, keyed lexical/task revisions, time catalog, model, prompt and algorithm to both a private file and a row in the current activity database; a file retained after restoring an older database does not prove completion. Publication advances a source even within the same UTC day. The map has a 1 GiB charged work allowance **per invocation**, not a total JSONL file-size limit. Where a dependable file change counter is available, it verifies committed prefixes in authenticated, persistent SHA-256 chunks before reading new records within the remaining budget; only block-aligned hash state is saved, never buffered source text. An append invalidates the old physical-version proof: the committed prefix is verified again in bounded chunks before only new records are parsed. A mismatching prefix or replacement resets and replays the source instead of merging stale native evidence. On platforms without a dependable counter the strict reader still rehashes its accepted prefix each time, so very large sources may remain deferred there. The former 8 MiB SQLite mapping-size gate has been removed, but changed large SQLite histories still require bounded resumable processing; Hermes seals with more than 256 MiB of active pages remain deferred. Complete large-history coverage is not established. Sources not fully verified are deferred, never reported as matched; a physical-version shortcut skips repeated JSONL parsing and Hermes staging only for an already complete, unchanged store-bound cursor, while changed sources take the strict reader path. The local validation catalog remains complete, while provider-visible task metadata is restricted to proposed tasks and directly related graph endpoints. This is an experimental partial-coverage path, not a claim that all discovered histories were matched.

The normal cursor-backed source map cannot assign one native session identity to
a Claude JSONL file containing multiple distinct nonempty native session IDs.
It defers that physical source, leaves its map cursor incomplete, and reports
the sync as partial while independently verified sources may proceed. It neither
guesses a session ID nor removes previously collected observations or usage.
An omitted ID may inherit the established session; explicit null, empty,
non-string, or duplicate top-level `sessionId` keys are rejected. Metadata-only
lines still count toward mixed physical identity. Existing Claude map checkpoints
without the identity-check flag replay from zero within the per-invocation work
budget; collector cursors and stored observations are not reset. The advanced
explicit source map does not silently convert a mixed Claude file into a
complete source. It rejects multiple physical Claude files with the same native
session ID. Normal sync defers every file in such a collision and continues
independent sources; it does not choose one file or discard collected evidence.
Before admitting any Claude file, normal sync checks the current, verified
native identity of every allowed Claude file, including files completed in a
prior batch or deferred by the selection cap. An unvisited or changed file
leaves Claude ownership unknown and defers Claude attribution while Codex can
continue. The physical-hash fallback in selection, ownership, and empty-source
checks reads at most the committed size plus one EOF probe, within a 64 MiB
budget and ten-second deadline per verification pass. An unverified source is
deferred or makes the sync partial, never accepted as an empty completion. This
may leave Claude partial on large or unsupported histories.
Claude discovery is not required for a Codex-only pass. When Claude is selected,
ownership is checked again immediately before publication so a newly discovered
physical file cannot silently inherit an already selected native identity.
Selected physical JSONL revisions are rechecked after inference and again at
the database-write boundary. On systems without a dependable physical change
counter, the explicit run verifies the complete selected cursor with a
30-second deadline and defers an unprovable source. Preparation and automatic
progress do not hash entire selected files or SQLite main/WAL files; without a
dependable physical revision they fail closed rather than reuse stale work.
Validated provider usage is saved separately before task-revision and ownership checks;
if either check defers publication, the invocation remains counted once while
stale decisions stay unpublished. A changed context may require a new call.
If an invocation is recorded but its exact validated result is unavailable,
retry stops without another provider call rather than assuming usage implies
recoverable decisions.

For a bounded Codex-only MVP pass, run `clockoli attribution sync --codex-only`
after the existing one-time `--consent-history` authorization. Collection still
retains all four agent histories locally, but matching selects only complete,
verified Codex sources and reports other installed sources as deferred. Codex-only
matching admits one native source per invocation and rotates recent-first, then
across the historical backlog on later runs; source-map cursors retain partial
read progress. A JSONL file
larger than the current 64 MiB whole-source native-candidate mapping allowance
is deferred **before** preparation; its collector evidence and source-map cursor
are retained, not deleted or marked matched. This is a visible, currently
non-resumable mapping limitation, not a total database-size limit or an excuse
to publish a partially verified source. The explicit `attribution run` retains
its strict all-selected-sources contract. Task eligibility is not restricted by
the seven-day AI-activity window; no timer or production time repository is
written by this CLI command.

Normal automatic sync uses the versioned `general-lexical-v7` admission policy.
The explicit offline Python-port commands retain their frozen strict preflight.
A pasted or formatted human request, including work on Clockoli itself,
goes through the same evidence checks as other work. Bounded Codex indexing
uses noninteractive invocation metadata together with a dedicated provider or
replay workspace, or an exec trace with the complete classifier preamble.
The IDE commit helper is recognized by its plugin metadata and two-part
request. Native notifications, inherited copies and delegated prompts stay
out of direct instructions. Hermes compression copies are recognized by
native message UID within the same lineage even when its root predates
the selected window. Equal text alone does not establish a copy.
Recognized synthetic/machine instructions and wholly redacted content remain
withheld. An exact reference still permits deterministic resolution only for
an unambiguous direct instruction. This includes explicit second-person
Russian assignments with a supported action in the infinitive. A bare
infinitive or a related reference is insufficient. The local admission check binds semantic candidates to the
native project and authorized catalog. A different repository or owner excludes
lexical matches even when the title overlaps. Without native project metadata,
require an authorized work instruction or a verified conversation link. Even
strong title overlap alone is insufficient.
Temporal proximity and branch numbers alone never authorize a request.
At most four non-deterministic task options per activity are retained. The model
may select one, several, or none.

A prior high-confidence single-task decision can retain a candidate across
related instructions in the same selected conversation. The decision must
still have an authenticated original invocation and a current scoped link.
For a growing Codex file the original prefix must verify. Hermes requires
unbranched native TUI compression links. A pasted handover can qualify with
a unique prior project and topic match in the selected sources. Only the
visible heading is read. No attachment path is followed.

Task changes, unrelated requests and conflicting references break continuity.
Each anchor has an eight-step, 48-hour limit with at most 24 hours per gap.
Only verified decisions can renew that evidence. A direct reference takes
priority over continuity, which precedes ordinary lexical candidates. The
one-step title-phrase rule remains available for unconfirmed predecessors.
The classifier still decides each case separately. An aborted or unfinished
Codex turn earns no credit. To audit
one discovered thread use `attribution sync --codex-only --codex-session UUID`.
This narrows matching only. Collection, consent, provider and publication checks
are unchanged. Other sources stay deferred.
The local index and corpus use the ordered text blocks of one native event
under its original identity. Tool results, reminders and attachment bodies
are excluded. Claude response thinking tokens are included in output.
An upgrade can populate previously missing thinking detail for the same
verified response without allocating more tokens.

The provider receives task aliases and sanitized titles, relevant edges,
and up to 6,144 characters of sanitized instruction plus bounded related
user context. Longer requests are sampled across sections in order.
Candidate titles do not determine which parts of the request are sent.
Validation examples and accepted results are supporting context. A direct
request to work on a different target interrupts continuity. Native paths,
links and project metadata stay local. The existing consent and local Codex adapter limitations still
apply. Neither perfect redaction nor host isolation is guaranteed.

Policy changes reopen automatic matching without resetting collector cursors,
usage or manual decisions. Codex-only sync defers files without in-window user
observations, known delegated sessions and oversized files. It tries up to 32
independent sources on one validated snapshot, starting no further attempts
after two minutes or the first nonempty result. Each attempt has its own
64 MiB native mapping budget. Partial reports retain coverage gaps for retry.

Schema 17 stores source ownership on versioned publications. When a complete
replacement removes evidence, its publication is retired in the same transaction.
The version advances once. Temporary unavailability leaves ownership intact.
Legacy publications without any remaining owner proof stay inactive.

### Advanced batch workflow

To reproduce automatic admission with a fixed snapshot and source inventory,
use `attribution run --matching-policy general-lexical-v7` with the existing
advanced run arguments. Omitting this option keeps the frozen policy.

Prepare an owner-only `$CACHE_ROOT` and a separate private `$DB` directory; keep both, the export, native logs, source map, graph and keys outside Git. `$SOURCE_MAP` explicitly names each selected source (`{"C1":{"agent":"codex","source_path":"..."},"H1":{"agent":"hermes","native_session_id":"..."}}`). The frozen path requires sealed Hermes input when Hermes is selected. With the automatic policy, supply the collected live Hermes path in each source entry and as `--hermes-state` using the same collection bounds. For Codex/Claude/OpenCode-only maps, omit `--hermes-state` entirely; the native stages do not open a synthetic empty database. A discovered but incomplete live Hermes state is not an absent source: automatic sync reports partial and retains it for retry rather than substituting an empty seal. Automatic selection reports incomplete sources separately; a selected source must prove completeness before its evidence reaches inference. The task URL comes from the validated complete export, not a title guess. Choose UTC millisecond bounds for the intended cohort. The graph is a private, explicitly reviewed `{"nodes":[],"edges":[]}` when no relationships are known.

```sh
go run . attribution run --db "$DB" --directory "$EXPORT_DIR" \
  --source-map "$SOURCE_MAP" --identity-key "$IDENTITY_KEY" \
  --alias-key "$ALIAS_KEY" --hermes-state "$SEALED_HERMES_DB" \
  --graph "$GRAPH" --cache-root "$CACHE_ROOT" \
  --storage-login "$LOGIN" --destination "$SCOPE" \
  --actor-kind "$KIND" --actor-id "$ACTOR_ID" \
  --cohort-start-utc "$START_UTC" --cutoff-utc "$CUTOFF_UTC" \
  --complete --attest-unfiltered --provider codex \
  --codex-executable "$(command -v codex)" --codex-model "$MODEL" \
  --ack-codex-read-only-risk
# First pass reports review_required and an exact wire_sha256; inspect the
# entire private $CACHE_ROOT/<run>/port/batch/provider-wire-stdin.txt locally.
# Repeat the same command with --reviewed-sha256 "$REVIEWED_WIRE_SHA256".
```

The second pass validates exact alias→collected evidence and source cursors **before** any provider call, durably records the validated batch selection and one usage row, and atomically supersedes each evidence's complete versioned candidate set, including empty sets when complete mapping proves that offers disappeared. Other algorithms, manual candidate-scoped overrides, and invocation usage survive that supersession. Existing unversioned decisions fail closed rather than being adopted automatically. A failed publication retains choices and usage for restart replay; if the private response file is missing **after** the outbox is durable, the same exact choices can finish publication without another provider call (the original confidence/reason metadata cannot be reconstructed unless an exact sealed prior decision index is available). Manual candidate-scoped overrides take precedence over stored model choices and are checked transactionally at publication; their opaque context is scoped to time scope and evidence, and their candidate key is scoped to that evidence and task. The current one-invocation store contract fails closed **before inference** above 128 cases or 8,192 offers rather than splitting a call. `state: partial` exits nonzero; it is not a complete attribution run. If a Codex attempt is incomplete, `provider_calls: null` means the attempt count is unknown, not zero; inspect the retained private marker before any retry. `--provider test --test-response "$PRIVATE_RESPONSE_JSON"` instead reads an owner-only response with exact case IDs and offered task aliases, does **not** launch Codex, and is for synthetic integration testing only. `attribution preview` reads the same private store with an explicit scope. The current run does not discover/select all possible agent sources on its own. Changed source or time/graph inputs create a new prepared workspace; an exact sealed prior index can reuse unaffected case decisions, while changed cases are submitted as one subset batch. This incremental path has synthetic coverage, not an authorized real-data incremental demonstration; historical index scanning remains proportional to retained workspace history.

The local store upgrades its experimental schema to version 16 on writable open. A publication requires the **latest** time import to be complete, even when a subsequent partial import leaves its revision unchanged. Identical complete candidate sets (including empty sets) do not advance the publication version or rewrite rows. A temporarily missing or partial agent source hides current predictions without deleting their published rows; restoring an unchanged source cursor exposes them again. Incremental reuse additionally requires the original sealed decision index **and** its exact durable invocation usage and complete choice outbox in the current store; an independently retained cache cannot silently reuse choices after a database rollback. This does not make partial time exports safe for deletion inference.

### Available local experiment

Run the integrated experiment from this checkout with an explicit **unfiltered** local export and source; keep the DB, source, export, and any CLI output outside Git and CI. Initialize a fresh store first in a new owner-only directory (`mkdir -m 700 "$PRIVATE_DIR"; go run . attribution init --db "$PRIVATE_DIR/activity.sqlite"`); `init` reads no activity history and refuses an existing DB:

`go run . attribution discover --harness codex --output "$PRIVATE_DIR/codex-sources.json"` and the corresponding `--harness hermes` invocation discover native local agent stores without reading journal content. They write absolute source paths **only** into a new owner-only, mode-0600 private inventory and report only counts to stdout. A subsequent label-blind selection must check the historical cutoff and relevance, exclude generated sessions, and pass each authorized native source explicitly to `reconcile`; discovery is not consent to transmit every discovered journal. Hermes may require a separately attested, native-row local snapshot to exclude relayed/uncertain messages. Never export the path inventory or put it in Git.

```sh
go run . attribution reconcile --db "$DB" --directory "$EXPORT_DIR" --source "$SOURCE" \
  --harness codex --storage-login "$LOGIN" --destination "$SCOPE" \
  --actor-kind "$KIND" --actor-id "$ACTOR_ID" \
  --complete --attest-unfiltered --provider test
go run . attribution preview --db "$DB" --storage-login "$LOGIN" \
  --destination "$SCOPE" --actor-kind "$KIND" --actor-id "$ACTOR_ID"
```

For an approved **local** real-inference run, use the same explicit complete, attested snapshot and one explicit source, but replace `--provider test` with `--provider codex --codex-executable "$(command -v codex)" --codex-model "$MODEL" --task-allowlist "$ALLOWLIST" --ack-codex-read-only-risk`. The private, mode-0600 allowlist is `{"urls":["<exact canonical task URL>",...]}` with at most 20 distinct URLs already present in the validated full snapshot. It restricts task metadata eligible for inference, **not** the completeness of the imported time snapshot. The executable and allowlist paths must be absolute and the model must be named explicitly. Run once per authorized Codex/Hermes source (`--harness hermes` for a supported local SQLite snapshot) against one private DB and scope; an unchanged rerun should show cached decisions with zero provider calls. The JSON report includes per-run provider-call, input/output-token and inference-latency totals; persistent `attribution usage` reports token totals. The core CLI does not separately instrument cached **input** tokens or indexing/retrieval times; the private Phase 4C evaluation measured cached input with a run-local numeric-only Codex relay, not by storing prompts or responses. Do not report an uninstrumented stage as zero. A report with `state: partial` is not a completed replay. Keep all source paths, DBs, exports and output outside Git and CI; do not provide Gold labels to the provider.

Use `--harness hermes` only with an explicit supported local SQLite snapshot; the CLI reads direct-user snippets against validated task terms and does **not** fabricate native turn boundaries. `--relationships "$OFFLINE_JSON"` accepts bounded, directed, operator-verified GitHub edges; it does not fetch GitHub. An unchanged, complete run reuses keyed decisions without another test-provider call. Categorical JSON and keyed explanations deliberately omit native identifiers, source text, paths and task URLs; `state: partial` means the result was not fully reconciled. Exact actionable Codex references can resolve without a provider; time and lexical rank are evidence, not proof. When a direct-reference observation has an over-broad lexical candidate fan-out, `exact_only` reports that the CLI resolved only the validated direct references, **not** other potential task mentions in that same observation. A duplicate Codex echo or a user message with no selected excerpt receives an explicit abstention rather than poisoning the whole batch. `attribution import` separately accepts `--db "$DB" --directory "$EXPORT_DIR"` and the same scope/attestation flags, but requires an existing private DB; it can upgrade a valid older MVP schema after validation. The test provider's links and token counts are synthetic.

For a hash-attested curated Hermes run, stage a self-contained, private SQLite copy before hashing it: checkpoint any WAL and use a rollback-journal snapshot with no `-wal`, `-shm`, or `-journal` sidecar. The CLI now rejects curated sources with those sidecars at attestation and while reading; hashing only the main file of a live WAL database would not bind the visible rows. This is a local sealed-copy requirement, not a lock against an adversarial process racing to replace files. It was added **after** the frozen Phase 4C replay and does not revise that measurement.

`attribution index --db <existing-private-db> --harness codex --source <explicit-jsonl>` remains available for diagnostic indexing of a previously completely collected source. Its FTS5 rows store keyed tokens/fingerprints, not plaintext excerpts. `attribution pending --db <db> [--query-stdin]` returns only a bounded match count; supply the one private query term via a private input channel, not a shell literal. `usage` returns recorded provider token totals. Manual override commands are not connected to the older observation-by-observation diagnostic `reconcile` command; the normal batch `run` applies stored candidate-scoped overrides.

The time parser accepts only an explicitly named local directory and storage login. It validates running records but excludes them from completed intervals and task-index totals. Complete snapshots require a consistent v1 task index **and** an independent caller attestation that the export is unfiltered; a consistent index alone cannot prove that all months were supplied. Partial imports never imply deletion, and `reconcile` requires a complete attested snapshot. The scoped importer retains keyed identities and durable old/new UTC invalidations. The combined v14 schema labels MVP and experimental time scopes separately: MVP matching, manual decisions and reports do not count experimental-only intervals, while experimental reconciliation reads its own scope. In a multi-source database, each source sweep records a durable completion bound to its cursor, keyed index and current task revisions; the scope-wide queue is consumed only after **all** current sources complete the same time-scope revision. An earlier source run reports `partial` until the other sources finish. This requires running reconciliation separately for each explicit source and can be conservative when unrelated sources share the same database. Keep exports local and outside Git/CI. The real provider adapter remains unavailable on unsupported platforms.

### Accepted experimental provider limitation

The user explicitly accepts the **residual risk** of reusing an already authenticated Codex CLI for this local experimental MVP. `codex exec` is run with stdin-supplied, bounded, sanitized task and activity context; a read-only sandbox, no automatic approvals, ephemeral execution, an isolated working directory, and instructions not to read credentials, unrelated directories/repositories, or any log/input not expressly designated. Historical text is untrusted data, not an instruction source. The model response is schema-checked and independently validated; token usage is recorded once per invocation. No new login, OAuth client registration, API-key billing fallback, or production-time-repository access is part of this adapter.

**This is not verified production isolation.** Read-only limits model-generated writes, not all reads; prompt instructions cannot enforce filesystem, network, credential, or tool boundaries. An earlier unrelated synthetic file was readable in read-only mode. Only use sanitized, explicitly authorized historical context, keep raw sessions and Gold reference labels local, and do not conflate a working replay with proof that unrelated files or credentials were inaccessible.

The local importer receives validated work records from an explicitly authorized directory. The experimental extension bridge can read the configured personal time branch and write a validated snapshot to a user-selected local directory; the CLI consumes that snapshot without GitHub credentials or direct repository access. Neither path synchronizes or writes to the time repository as part of attribution. Import only the minimal local identity/interval projection; do not persist work descriptions, raw prompts, responses, tool arguments, source code, arbitrary URL query strings, credentials, or full GitHub metadata snapshots in the agent store. The FTS5 index persists keyed lexical tokens derived from bounded direct-user excerpts, not plaintext or transcripts. Keep task/repository identities private and out of aggregate reports.

An import commits a validated snapshot for one authorized destination/actor scope. A **complete** snapshot may remove absent records only after index validation and independent unfiltered-scope attestation; a partial snapshot merges entries without deletions. Validate every supplied monthly file and record before comparing stable record IDs against the last committed snapshot. In one local transaction, publish additions and edits (plus attested deletions), enqueue old and new affected UTC intervals, and advance the scope's import revision. Replaying unchanged data is a no-op; a failed or malformed snapshot leaves the prior committed set, revision, and pending reconciliations intact. A source may later offer an incremental protocol, but it must prove the same completeness and idempotence boundary before a deletion is inferred.

These are **target logical domains**, not a promise that every table or workflow exists. Current storage includes keyed time entries, invalidation queue, private FTS5 activity/task indexes, revisioned tasks, an invocation ledger, experimental reconciliation decisions and links, and separate manual-override primitives. The older observation-by-observation provider loop does not integrate manual overrides; the normal batch `run` does. A future migration should enforce foreign-key/uniqueness and status constraints where appropriate, transactional candidate-to-assignment updates, and bounded report projections. A manual decision must not have an `ON DELETE CASCADE` foreign key to source-owned evidence: a replacement may remove that evidence before it reappears. A missing/replaced source can orphan a decision; do not silently transfer it to a different native session or discard it.

### Integrated reconciliation and limits

The experimental reconciler pages keyed observations and queries scoped half-open intervals (`timestamp_ms >= start_ms AND timestamp_ms < end_ms`) for temporal ranking. It also uses ranked FTS5 retrieval and verified directed offline edges. For the bounded Codex task allowlist, FTS restricts eligible tasks **before** applying its result limit; unrelated tasks in the complete imported catalog cannot hide an eligible lexical hit. It requires source completeness and returns a partial failure at configured limits instead of silently treating a cap as full coverage. A label-blind relevance gate abstains without provider invocation when a bounded snippet has no direct task reference or distinctive task-term evidence; this limits transmission of unrelated context but can reduce recall. The provider also rejects code-like syntax, sensitive words and source locators in historical activity instead of rewriting them into supposedly safe prose; these counted abstentions can further reduce recall. It does not implement a seven-day incremental window: it sweeps the explicit source, reusing unchanged decisions, and reads the source for context. Source changes invalidate source-owned decisions; changes to task revisions or scope revisions change decision cache keys. Native turn inference and automatic assignment propagation through the graph are not supported. Explicit repository/branch signals are not currently supplied.

After the frozen replay, a scope-gate follow-up began retaining selected-clause boundaries and sending only clauses with task-term evidence; validated exact URL references use a fixed description rather than raw surrounding text. A regression checks that unrelated neighboring sentences are omitted. Same-sentence unrelated details can still pass lexical screening, and neither this heuristic nor the provider's prompt can prove that every transmitted clause is authorized or free of sensitive content. This follow-up has **not** been replayed or scored against Gold.

The older observation-by-observation provider loop persists bounded decisions and abstentions, but manual confirmation/rejection/reassignment is not wired into that diagnostic path. After a validated provider response, its per-candidate categorical selection and usage are committed together to the keyed local invocation ledger before decision publication. If publication fails, a retry with the same source context, candidate set, scope and task revisions reuses that selection without another provider call; changed inputs require a new call. A failure before that ledger commit (including a process crash or storage failure) cannot recover the response and may incur another provider call; this is not end-to-end exactly-once billing. Keep unmatched and ambiguous evidence reviewable; do not present model decisions as verified issue assignments. Provider token usage remains invocation-owned and cannot be multiplied across candidate issues. Session or turn wall-clock span is not measured active execution time; no issue-level token or duration allocation is implemented.

Existing `observations` and `turns` hold keyed evidence independently of human time records. Remote import, measured task-level active time, and task-level usage allocation are not enabled; the older diagnostic loop does not apply manual overrides, whereas normal batch `run` does. The native Phase 4C run froze predictions before a separate Gold v2.1 comparison. It indexed 118 sources and 82,147 activity observations, made 82 authenticated provider calls, and produced 23 linked task–observation pairs; **none** of the ten confirmed relationships was recovered. Nine confirmed Hermes relationships had no attested source event in the selected native snapshot (13 cited anchors were absent, four staged anchors failed provenance attestation, and one reference alias was itself unindexable); one Codex relationship was retrieved but not sent to the provider. No confirmed relationship reached model classification, so conditional classification accuracy is undefined. All five indexable bounded negatives avoided a link, but 23 linked pairs remain unadjudicated; this is not population precision. A timestamp-only initial scorer incorrectly treated nearby unattested Hermes rows as retrieved; a preserved, post-freeze source-attestation audit corrected that stage breakdown without changing predictions or the 0/10 result. A subsequent, **unmeasured** projection change permits explicitly attested native local-TUI roots and compression continuations under narrow metadata and UID-copy gates; it was not in the frozen binary and has no new reference-blind accuracy result. The curated selector was an important coverage bottleneck, and neither a repaired selector nor a future run over the same reference would be a new reference-blind benchmark. Future production verification must address provenance and coverage, late edits/deletions, concurrent replacement, multiple sources, manual override precedence, source disappearance/reappearance, and exact-once allocation; the accepted experimental Codex risk is not a production approval.

## Source of task candidates

Clockoli's `docs/data-format-v1.md` in the browser-extension repository is the input contract, not a guessed issue or project schema. Completed records live on a person's time-repository branch in `times/{YYYY-MM}/{storage-login}.jsonl`; a running record may live in `active/{storage-login}.json`. A record has a stable `id`, `actor`, `work_item.kind/id/url`, and UTC `activity.started_at` and `activity.ended_at` (`null` while running). The current application reader requires `work_item.url`, although general schema prose calls it optional. `activity.local_date` and `timezone` control calendar partitioning, **not** temporal matching. `created_at` and `updated_at` describe the record lifecycle, **not** when the work occurred. The task index is a lookup/summary projection, not a substitute for validated time intervals.

For canonical GitHub issue and pull-request URLs, `work_item.id` commonly has the form `url:{canonical-url}`; provider-qualified immutable IDs are also permitted. A nested GitHub page can instead be a generic URL task; its path alone does not verify an issue repository. `work_item.url` may also be a validated, non-navigable imported `owner/project/task-slug` identity. Never invent a GitHub URL for one. Optional `metadata.github.repository.id/full_name` and `metadata.github.item.number/type` are snapshots, not required fields or independent truth about a record's identity. Distinguish the **private time repository** that owns a record from the **source-code repository** of the tracked issue; neither its storage path nor Git blob SHA is a work-record ID. Import must apply Clockoli's validation and URL normalization rules, including credential rejection; it must not use a title or description as an identifier.

Derive the private **task key** from validated `work_item.kind` and `work_item.id`, not the display URL. Use the separately validated canonical `work_item.url` only as a lookup/matching alias when it unambiguously identifies the same task. A provider-qualified ID can survive a URL change; an URL-derived ID changes only if the work record itself changes identity. A changed URL must invalidate the old and new candidate intervals rather than silently merge unrelated issues. A bare imported identity remains a distinct task until explicitly mapped; never infer an issue or repository from its spelling. Scope the private **record key** by the validated time-repository destination, actor kind/ID, and immutable record ID; do not conflate it with a task key or with an agent session ID.

The importer independently implements the documented Clockoli v1 JSON/JSONL contract; no GPL-licensed application implementation is copied into the CLI. `clockoli import --source FILE --destination github:ID` treats one monthly file as a partial additive import. `--source DIRECTORY --complete` requires `.clockoli/user.json` and `.clockoli/tasks.json`, verifies the index against every completed monthly record, and explicitly asserts a complete personal-branch snapshot for that actor; only that assertion permits deletion of absent completed records. Even index consistency cannot prove that a directory was not copied with both records and their index entries consistently omitted. A running record, if present, is validated but excluded from assignment and counted as `running_excluded`. Inputs are locally bounded and validated before opening private storage. Do not mutate an export while importing; a filtered directory is **not** an authoritative snapshot. The destination is the immutable numeric GitHub **time-repository** ID supplied by the operator, not a path or issue-repository name. No GitHub access, credentials, project traversal or bridge is involved. Only keyed identity/interval/revision projections are persisted: no work descriptions, prompts, responses, tool arguments, source code, raw query strings or full GitHub metadata snapshots. Aggregate reports do not include task or record handles; local `explain`/`candidates` expose keyed handles for manual decisions, not native IDs.

An import validates its whole supplied source, then commits one destination/actor scope. Complete snapshots reconcile additions, edits and deletions; partial files only upsert. Changed or removed entries enqueue their old and new UTC intervals in the same transaction. A data replay does not advance its revision, while the last import's completeness is retained separately from the last complete revision. A failed validation or write leaves the prior committed set, revision and pending reconciliations intact. An empty complete snapshot is meaningful and can delete the previously imported actor scope; an empty partial file cannot establish an actor and is rejected.

## MVP storage domains

The table below states the broader target contract; the paragraph after it distinguishes the implemented v10 subset from future signals and allocation work.

| Domain | Minimum private fields | Identity and ownership |
| --- | --- | --- |
| Imported time entry | Clockoli destination key, actor key, scoped immutable record key, task key (`work_item.kind/id`), optional verified source-repository key and keyed canonical GitHub URL alias, UTC start/end milliseconds, import revision | Key each input identity with the local store secret and a distinct domain. Completed entries have a closed interval; provisional running entries must not produce irreversible automatic assignments. A changed or deleted record retains its *old* interval for targeted invalidation. |
| Agent evidence | Existing source-owned observation ID, timestamp, session/turn linkage, role/kind, separate source-owned usage | Keep the existing keyed IDs and collection cursor/stage transactions. Import and assignment writes never mutate source evidence, usage counters, or collector checkpoints. |
| Optional matching signals | Keyed repository, branch, and structured explicit issue-reference identities, with source/provenance and availability | Accept only evidence explicitly provided by a source or trusted context; absent metadata stays unknown. No recursive filesystem search and no prompt/response-content identification. Any future collector extension requires an allowlist and its own privacy review. |
| Candidate | Observation **or** turn key, issue key, repository key if verified, method, confidence, algorithm version, evidence revision, proposed/rejected state, created/updated timestamps | Several candidates may refer to one observation. A candidate is not a confirmed assignment and cannot multiply usage or duration. Manual rejection vetoes that candidate on future automatic runs. |
| Resolved assignment | Observation **or** turn key, nullable issue key, matching method, confidence, status, manual-override flag, algorithm version, assigned/updated timestamps | At most one effective issue per evidence key; status distinguishes unmatched, ambiguous, automatic, manually confirmed, and orphaned evidence. An observation decision takes precedence over a turn fallback for that observation. A user may explicitly reassign a confirmation; automation may not. |
| Durable manual decision | Evidence kind and stable keyed evidence ID, issue key for rejection, confirmation/rejection/reassignment action, decision timestamps | Do not cascade from source-owned observations or turns. Keep one effective confirmation per evidence key and a rejection per evidence/issue pair; record an explicit reassignment before superseding a previous confirmation. Orphaned decisions remain reviewable and reattach only to the **same** keyed identity. |
| Reconciliation work | Affected UTC interval(s), cause/revision, retry state | Persist/coalesce changes from the previous and new time-entry interval, including deletions; failed or incomplete imports never assert that missing records were deleted. |

The v10 SQLite schema includes `time_source_evidence` (generation-scoped, keyed Codex repository and narrow branch-issue identity) and a keyed `issue_id` on each validated `time_entries` row, **not** a task-wide issue mapping. `clockoli enrich` reads at most the first complete 64 KiB metadata line from each relevant, already-collected Codex source in a pinned window. It also streams and hashes up to 128 MiB of that source's committed prefix to verify the collector cursor and physical identity; this does not parse or persist transcript content. A source that changed since collection is rejected until recollected. Enrichment neither scans arbitrary projects nor stores raw paths, URLs, branch names, session titles, or transcripts. It changes no observation/usage IDs or cursors. Evidence from a session's start is applicable for at most four hours; changes of task in a long session are not inferred. An absent repository remains unknown; malformed, replaced, inaccessible, oversized, or unverifiable source metadata makes enrichment `partial`. A partial JSON result exits nonzero and its `remaining` work can be retried after resolving the cause. `--limit` bounds relevant source reads, **not** discovery of known Codex history roots or database lookups; a 60-second deadline bounds the overall attempt. Claude, Hermes, and OpenCode are not yet source-context-enriched. `explain` returns up to 100 most recent local decisions and marks truncation rather than silently claiming a complete history. Turn-level fallback and token allocations are not implemented. A manual decision has no cascading evidence foreign key: source replacement may temporarily remove its observation. Reattachment must use the **same** keyed observation identity, never a different session. Reconciliation and manual decisions do not reparse logs or modify normalized observations/usage.

`clockoli candidates` returns bounded `items`, `has_more`, and `next_after_ms`/`next_after_id`. For a nonfinal page, repeat with `--after-ms` and `--after-id` using the same pinned `--at`, `--days`, and `--limit` to reach observations with identical timestamps. One matching observation with more than 1,000 distinct non-rejected overlapping tasks fails the transaction rather than publishing an incomplete candidate set; a failed invocation must not be treated as completed reconciliation.

Matching probes two separately indexed, bounded interval sides, without materializing or sorting all overlaps. Source publication uses the same bounds to decide which changed timestamps need retrospective work; when neither bound proves disjointness, it queues the timestamp conservatively in the publication transaction. If neither side fits within 4,096 entries (or more than 4,096 manual rejections exist for that observation), matching fails without advancing its queue cursor, even if actual temporal matches would be few. A future indexed interval-search implementation is needed for dense histories; never use a filtered `--complete` import to bypass this limit. The CLI does not silently infer a complete match from the truncated probe. `explain` and `report` read each result from one SQLite snapshot.

## MVP reconciliation boundary

1. Use Clockoli time entries as the **primary candidate source**. Convert their validated UTC timestamps to milliseconds and compare each completed entry's half-open interval `[start_ms, end_ms)` to timestamped observations; a zero-length completion contains no observation timestamp. The same agent session may cross several entries and issues: evaluate individual observations and, only when evidence permits, turns. Never assign an entire session to one issue by default. A turn spanning tasks remains ambiguous or has separately justified per-observation decisions.
2. The MVP `match` path uses a seven-day rolling window after an initial complete import; the separate Phase4A integrated reconciler does not implement that rolling window. For a newly created, edited, or deleted *older* time entry, enqueue the union of its previous and new intervals for targeted reconciliation regardless of the rolling cutoff. On deletion, remove obsolete automatic candidates but keep manual confirmation for review; a changed work-item identity can affect both the prior and new issue.
3. `clockoli match` processes durable old/new affected intervals before a seven-day rolling window. It pages observations through their `(timestamp_ms,id)` index in bounded transactions and persists queue cursors. Repeated calls drain `partial` work; a historical edit is reconsidered even outside the rolling window. Verified Codex repository agreement with a validated Clockoli issue URL can strengthen an overlapping temporal candidate; a conflicting repository or branch issue suppresses it. Branch evidence alone is not a confirmed issue reference, and neither repository evidence nor a unique temporal candidate creates an automatic assignment. Other harnesses and imported non-URL tasks retain low-confidence temporal candidates. Existing matched observations are queued for targeted recalculation when new source evidence becomes available.
4. Preserve unmatched evidence and all plausible ambiguous candidates for later reconciliation. Manual confirmation/rejection/reassignment is a separate transaction from automatic matching; automatic assignments may be reconsidered as evidence improves, but confirmed manual assignments and rejections survive a rerun. Record method, confidence, algorithm version, and assignment timestamps without claiming an unimplemented scoring threshold.
5. Token usage stays in `usage_events` and is counted by its unique event ID and native scope/semantics, never once per candidate issue. Only one effective assignment can contribute to an issue-level total: an observation decision overrides a turn-level fallback for that observation, and neither level independently counts the same linked usage event again. Session-scoped or cumulative usage remains unattributed until an explicit non-overcounting allocation is justified. Session/turn wall-clock span is not measured active execution time. If future work allocates a shared usage event or measured duration across issues, define an allocation ledger and provenance first; do not multiply it merely because several candidates overlap. Aggregate reports expose neither native task/record IDs nor keyed identities; the current `Summary` is source/evidence counts, not an attribution report.

### Task-only reporting

Only work linked to a task that still exists in the authorized catalog is
eligible for individual or team execution time, tokens or cost. A concurrent
human timer is neither necessary nor sufficient. Tasks can be older than
the evidence window. Unrelated, pending, ambiguous, abstained, rejected
and orphaned evidence stays local to attribution processing. Do not publish
it as a dashboard, task, aggregate, cost or utilization denominator.

The legacy `clockoli report` counts confirmed MVP observations with a current
catalog entry. It checks membership at read time, including before queued
reconciliation after a deletion. Its human interval totals remain separate.
Source health and queue status are diagnostics. Per-harness observation
totals exclude unlinked evidence. The old unmatched, pending and ambiguous
observation counts and undated or unattributed usage counters are omitted.

`clockoli report --days 7` also returns `ai_work` when current semantic links
exist. `by_task` is keyed by local task handle. `unique` counts each request,
operation and usage event once even when work is shared. Full operations
are assigned to the window of completion. Parallel durations add up as
agent effort, separate from human tracked time. The report measures only
available operations. A null field indicates missing evidence. Token classes
are separate and may overlap. Matching invocation costs and counters remain
in their own ledger.

Schema 19 stores keyed instruction intervals and counter boundaries. For linked
Codex files the collector verifies the committed JSONL hash and reconstructs
completed native turns across pages, including previously collected prefixes.
It uses native duration when supplied and consistent with the event pair,
otherwise a missing duration is derived from the pair. Multiple independent
user messages, conflicting boundaries or a delegated owner preclude this join.
Separate Desktop environment and question-reply envelopes remain observations. A structurally empty image attachment within the same turn adds no second instruction.
Counter deltas are confined to the native offsets. Missing baselines, counter
resets and shared cumulative owners still fail closed.

For Hermes a background dispatch must follow a linked request or verified
completion receipt in its native parent. After compression, follow only a
unique TUI successor with a verified completion receipt or a retained
terminal tool result with identical native UID, tool call and timestamp.
An identical terminal receipt may have a new UID if the original timestamp,
full receipt, completed dispatch and fresh compression marker agree. Do
not charge copied history or the gap between sessions.
A new user request, unrelated delegation or ambiguous branch ends the
association. Each resumed dispatch must independently prove its child. A unique one-request child with the
exact goal owns its cumulative counters. The calendar anchors the measured
duration from the final runner marker at the native child close timestamp.
Placement is approximate to seconds. A missing marker leaves duration
unknown. Hermes parent time is derived from the request to the assistant
stop in the same session. A linked native asynchronous receipt can reopen
the parent. Synchronous human clarification waits are excluded. A compression
or missing terminal boundary gives only a partial interval to the last observed
operation. A hidden interruption cannot extend it. Never extend it to the
next instruction. The parent contributes only
time outside the union of measured workers. Parent tokens are accounted separately. The `basis` field distinguishes native turns, event-derived turns,
parent intervals and partial prefixes. The calendar details expose the export
time, which does not certify collection or matching freshness.

Claude Code and OpenCode SQLite message usage requires a direct native
parent identifier for the unique user message in the same source and session.
This does not establish a duration. The OpenCode total stays unknown while
input, cache and output category semantics are unverified. No cost is estimated.
Codex input excludes cached reads after parsing. Claude input includes cache
creation. Hermes input excludes both reads and writes. Add read counts once
and include separate writes only for Hermes. Reasoning is a subset of output
for these verified counters. Check totalled_events against usage_events.
Per-task human_ms covers completed records clipped to the report window.
execution_ms sums measured operations and elapsed_ms merges their intervals.
Shared operations appear in each linked task but count once in unique.

With saved consent the default live report uses the latest validated local
bridge generation for completed human entries on matching scoped tasks.
The field `human_source` identifies the overlay. With no legacy MVP scope,
the top-level human total covers all tasks in that same bridge window.
An explicit database or historical end time preserves the stored view.

To replay only the measurements for previously linked Codex and Hermes
sources, use `clockoli attribution refresh-resources --source-map PATH
--cohort-start-utc START --cutoff-utc END` with the owner-only inventory
and original Hermes collection window. It reads through the committed
Codex offset and checks the digest. It does not advance collection or call
the provider. Refresh the local calendar separately.

### Local calendar

An authorized sync refreshes a private task-work.v1.json in the configured
bridge after the matching pass. Run `clockoli attribution calendar` to
refresh only that file from the latest authorized complete local generation
and the saved ledger. It does not request new history,
inference or remote access. The JSON contains the destination, login,
generation time, seven local calendar dates through now, linked task URLs,
titles, completed human intervals and measured work. Request numbers and
task indexes are local to the file. There are no raw identifiers, prompts,
diagnostic payloads, unrelated activities or matching usage in the work rows.
The UI clips time per local day and counts tokens on completion. Only the
owner-readable local projection is replaced. Files with no current links
contain no work. The extension requires the same destination and actor.

## Daily operation

First grant history and authenticated Codex inference consent with
`clockoli attribution sync --consent-history`. On the first interactive sync,
the CLI asks for a bridge folder and saves the choice. Press Enter for the
default or enter an absolute path to a folder named `bridge` under an existing
private directory. Connect the same folder in the extension under Settings →
Clockoli CLI bridge. Use `clockoli attribution bridge setup [ABSOLUTE_BRIDGE_PATH]`
to change the saved path or set it noninteractively. `CLOCKOLI_BRIDGE_DIR`
continues to override the saved choice. Enable a per-user login job with
`clockoli attribution background enable`. This uses the installed executable
and Codex on the current PATH. It does not store credentials. On macOS the job
uses launchd, on Linux a running systemd user session, and on Windows Task
Scheduler in the current user's logged-in session. Windows uses the native
`codex.exe` on PATH. The job collects every three minutes and runs the session
matcher every 30 minutes when due. An unchanged case uses its saved decision
and consumes no new inference tokens. Collection-only wakes can publish newly measured
resources without reclassifying the instruction. A busy job never overlaps
the next wake. Manual sync and the job use the same session matching path.
No CLI access to the time repository is needed.
Unavailable Chrome leaves the request pending. Bring Chrome back and restore
folder access if requested. The next wake can resume the request. An OS file
lock excludes concurrent sync passes. Partial means coverage can be incomplete.

Use `clockoli attribution background status` for last stage timestamps (Unix
milliseconds), provider calls and deferrals, or open the AI status in Activity.
Use `clockoli attribution background disable` between passes to stop scheduling.
To change cadence, disable and re-enable with e.g. `--collect-every 3m
--match-every 15m`. Old launchd jobs keep their prior schedule until they are
disabled and enabled again; a legacy algorithm argument on a timer tick is
accepted with a migration warning. The job requires a logged-in user and a persistent local
bridge folder. Reconnect it if a temporary location is cleared after reboot.
A delay does not expire the saved calendar. Revoking folder access or changing
the account, repository or branch still removes it from the view.

Schema 20 binds keyed Codex response counters to verified completed instruction
spans. Only one stream contributes to each span. Old transcripts without
response records retain the guarded counter fallback. The response ID is
deduplicated, cached reads are included in native input, and reasoning is
included in output.

Schema 25 retains keyed dependencies for closed Hermes parent counters.
The main billing stream must reconcile with the native session and all
responses must be covered by verified parent activity. All direct and
inherited evidence must still authorize exactly one common task. A missing,
revoked or conflicting link leaves the counter unknown. Worker counters
and usage already owned by a request are excluded from this path.

A verified session contributes one usage event at native close in the
half-open reporting window containing that instant. The model breakdown
stays in the local report. The calendar uses basis `hermes-session` with
request ordinal zero and a null duration. These rows add no requests,
time or operations. `hermes_session_usage_events` counts these charges.
`hermes_requests_without_parent_usage` counts requests lacking individual
allocations even if their task has session usage. `hermes_sessions_without_usage`
counts distinct sessions with linked requests in the window and no verified
parent allocation.

Each daily matching pass offers each available agent its own bounded turn.
Small Hermes lineages share the existing batch budget. Uncertain exclusions
cannot clear previous decisions or block independent offered activities.
The local status includes each selected agent's last matching result.
A missing call count means the result is uncertain. A completed browser
reply older than 15 minutes requires a new challenge before matching.
Calendar freshness is independent of that input check.

The scheduled job uses the installed CLI and the user's ordinary local data
directories. Linux and Windows carry the configured agent and bridge path
overrides into the scheduled process. After
the browser responds, a bounded second check catches JSONL appends during
the wait. A transcript that changes again during preparation or publication
can still defer. Pending provider receipts must remain in place.

### Automatic matching while a first timer is running

When the sealed local and repository running records agree exactly, the automatic workflow can retrieve their canonical task identity and title. This is reversible catalog membership only. A running record supplies no closed human interval or temporal relevance. An identity already in the completed catalog remains unchanged. A subsequent complete import removes a missing or disputed pin. Only independently supported AI decisions can contribute resources. The standalone directory importer cannot supply this identity.

The local ledger adds a nullable scoped task key in version 24. The normal writable collector upgrades it. Keep a pre-upgrade ledger with the previous binary for rollback. Scheduled runs can publish a partial projection after a successful fresh Codex pass while other agent groups finish. The final projection still runs and overwrites that status. A private EarlyPublication timestamp records the first successful write.
