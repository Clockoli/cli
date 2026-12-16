# Shared generic parser experiment

This opt-in experiment targets the Clockoli MVP tree at `1249c2c`. A normal
Go build ignores the templates. It adds no CLI command, source registration,
service, new storage or inference. No live homes or production data are needed.
Use a disposable machine or sandbox with cached Go dependencies. Run from
the checkout root with Python 3 and the Go toolchain specified by the module.

```sh
export GOPROXY=off PYTHONDONTWRITEBYTECODE=1
exp=experiments/shared-generic
python3 "$exp/overlay.py" list .
python3 "$exp/test_inventory.py"
work=$(mktemp -d)
python3 "$exp/overlay.py" build "$work/trial"
go test -count=1 -overlay="$work/trial/overlay.json" ./pkg/ai -run '^TestShared'
go test -c -overlay="$work/trial/overlay.json" -o "$work/probe" ./pkg/ai
python3 "$exp/measure.py" "$work/probe" 20
```

The inventory command accepts another source tree as its last argument.
It scans the registry and direct Parse methods as text. New wrappers, syntax
and indirect dispatch deserve review. No inventory result authorizes a read.
The overlay requires the fork's shared functions and Clockoli types. It checks
each insertion anchor in three shared files. Individual parsers are unchanged.
No AST generation is involved. Discard the temporary directory after testing.

## Path and scope

* The fixture list invokes real parsers against isolated, temporary homes.
  Existing root discovery, filters, JSON, JSONL, container expansion, SQLite
  row processing, event decoding and heartbeat construction all run.
* One callback around the two standard event decode sites captures selected
  evidence before fallback and aggregation. Container snapshots distinguish
  inherited fields. SQL row keys and file positions retain local provenance.
  Custom SQL event mappers and plain text are rejected by the observer.
* Evidence wraps existing local record and usage types. Missing proof means
  unavailable. Ambiguous fields cannot authorize accounting. A message role
  alone does not prove authorship. Raw counters are observations only. Never
  sum snapshots, cache subsets, reasoning subsets or heartbeat estimates.
* The fixture coordinator reuses identical source images within a process.
  It hashes complete bounded files, checks JSONL offsets using the existing
  cursor helper and replays a changed source with disposable upstream state.
  A conflicting duplicate or detected incomplete scan discards the attempt.
  Changed scans can emit repeated upstream heartbeats. Consumers would need
  atomic reconciliation and stable source ownership before any live use.
* Limitations include full fingerprint reads, a per-file size cap, JSONL
  validation budgets, upstream selection limits, no durable resume and no
  guarantee that arbitrary native schemas or concurrent edits are safe.
  This harness is for immutable fixtures only.

## Reading the tests

`shared_protocol_test` exercises synthetic mutations and compares changed
parses with the unobserved path. `shared_shapes_test` and `shared_holdouts_test`
use reduced structural examples. The last three trial entries were added
after freezing the observer. `shared_routes_test` checks reachability for
other providers, a negative custom mapper case and a session snapshot.
Route tests say nothing about real user instructions or measured work.

Measurements use tiny synthetic inputs. Time includes the observed scan.
Guard bytes include fingerprints, document validation and SQL header checks.
File bytes are logical file sizes. SQL bytes use the decoder's payload budget.
These counters exclude additional cursor validation and SQLite pager reads.
Peak RSS covers a whole test process including fixtures and control runs.
No measured value estimates real agent workloads or authorizes deployment.
