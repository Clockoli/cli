# Semantic evaluation, synthetic only

The Go test binary has a separate `clockoli_synthetic_eval` build tag.
Input is fixed to the three synthetic suites. It cannot load user-supplied
tasks, transcripts, prior decisions or ambient agent history. Each suite
creates a new private store. Local aliases can differ between runs. The
scorer joins labels after production projection and serialization and
checks results against the actual offered IDs. No predictions are written
to the normal decision cache. The generic CLI does not call a provider.

Run the dry plan and inspect synthetic payloads from the repository root.

```sh
go test -count=1 -v -tags clockoli_synthetic_eval -run '^TestSyntheticEvaluation$' ./internal/clockoli -args -evaluation=dry -inspect-synthetic
```

Exercise the batch interface locally.

```sh
go test -count=1 -v -tags clockoli_synthetic_eval -run '^TestSyntheticEvaluation$' ./internal/clockoli -args -evaluation=double -evaluation-calls=3 -evaluation-tokens=80000
```

The double alternates the first offered choice and abstention. The
production validator checks structure and option membership. It scored
10/12, 23/27 and 7/9 selections against 23, 53 and 17 escalations,
with 11, 26 and 8 abstentions. These are harness checks only. No model
accuracy, monetary cost or external latency was measured. The reported
precision and recall refer to escalated cases. Retrieval omissions must
be reported separately when interpreting end-to-end recall.

## Proposed command requiring separate authorization

Do not execute without explicit review of the synthetic wires, provider,
login, model and budget. Set `APPROVED_CODEX` to the absolute native
executable and `APPROVED_MODEL` to the authorized slug. Leave the
frozen ledger environment unset. Approval of this phase excludes this run.

```sh
go test -count=1 -v -tags clockoli_synthetic_eval -run '^TestSyntheticEvaluation$' ./internal/clockoli -args -evaluation=codex -evaluation-executable="${APPROVED_CODEX:?}" -evaluation-model="${APPROVED_MODEL:?}" -evaluation-calls=3 -evaluation-tokens=80000 -approve-synthetic-inference
```

Expected calls are **three**, one per split, with 93 total cases.
The planner reserves 14,000 input tokens per call for possible CLI
overhead, one token per three bytes rounded up per wire and 4,096
output tokens per batch. The 51,592 wire bytes give a 71,487 token
planning estimate. The 80,000 allowance is a preflight and between-call
stop. The adapter cannot enforce a hard billing cap within a running
model call. Use external budget controls if a hard limit is required.
Reported input includes any cached subset. Output is added once.
Actual input, cached input if available, output and latency come from
the adapter. Currency cost is unavailable. No retries are performed. A malformed response or budget breach terminates the evaluation.
