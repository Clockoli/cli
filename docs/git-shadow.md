# Direct Git shadow diagnostics

Run `clockoli init` once to validate the existing storage branch and save the Git connection. Each background tick runs the existing bridge workflow first. A configured Git connection is checked independently at most once every 15 minutes, between the 3-minute collection and 30-minute matching intervals. This check is bounded to 80 seconds. `clockoli attribution background status` includes the Git diagnostic state. To pause or resume retrieval, use `clockoli attribution background git-shadow disable` or `enable`. These settings are separate from the tracking scheduler.

`clockoli attribution background git-shadow refresh` runs only the diagnostic path. For a historical comparison, provide `--sealed-bridge /absolute/path/to/bridge/<nonce>`. This explicitly reads an existing validated generation, including one older than the live bridge freshness window. The regular bridge freshness and authorization checks are unchanged.

## Field mapping

| Bridge input | Direct Git source and behavior |
| --- | --- |
| Repository scope | Existing SSH remote, default-branch `.clockoli/config.json`, and personal-branch `.clockoli/user.json`. Git transport supplies ref and object IDs. The browser separately attests to a numeric GitHub repository ID through its authenticated API. Git does not infer that ID from the URL. |
| Completed human activity | The personal branch's `times/YYYY-MM/<storageLogin>.jsonl` files provide the same record IDs, actor, start and completion, stored local date and timezone, task kind, ID, canonical URL, title, and descriptions. Both readers use the same CLI normalization. The original per-record metadata, producer fields and timezone remain in Git. The comparison uses normalized UTC intervals. |
| Task discovery and task index | `.clockoli/tasks.json` is checked against the complete current monthly history, including membership, IDs, title source, and totals. Production Strategy D uses historical records and their availability timestamps to build a shared catalog for the preceding seven days. A repository association is known from a canonical GitHub task URL when present. Text and bare imported identities do not imply a GitHub repository. |
| Active timer | `active/<storageLogin>.json` is the last published running record. The bridge can also attest to the browser-local timer and its agreement with the remote timer. Both observations are diagnostic context. Running time is excluded from completed human totals. |
| Pending edits and browser-local state | The bridge verifies its auth/configuration generation, pending-write queue and tracking revision. Git cannot see unpushed starts, stops or edits. It cannot establish the browser-local confirmation required for a pinned active task. |
| Verified issue/PR relationships | The extension can acquire a separate, sealed GitHub API relationship graph. That graph and its observation timestamps are not in either Clockoli storage branch. Git shadow does not reconstruct relationships from descriptions, URLs in prose, or repository proximity. |
| Freshness and history | The browser seals a complete commit with a local observation timestamp. Git checks the configured SSH identity and current branch tips. The 30-day report uses the same half-open window on both sides and clips overlapping intervals. Historical replay anchors the window at the sealed bridge observation. The candidate diagnostic uses its seven-day window and the existing Strategy D catalog preparation. It reports observed collection rows separately from classification eligibility. |

## Incremental behavior

The managed bare clone fetches shallow ref tips only when needed. A pinned tree identifies relevant blobs, and the partial clone requests missing objects only. A private, bounded cache retains normalized records by path and blob ID. Unchanged revisions skip record parsing, file fetches and unchanged comparisons. Edits, deletions and merges rebuild the validated view from the selected tree. A failed read preserves the last valid data and reports staleness. An observed identity or ownership conflict suspends comparison. A per-connection lock prevents concurrent cache writes.

The status reports local Git pack growth, excluding network framing and Git traffic outside the pack. An unchanged check still authenticates SSH and observes refs. Record differences include bounded samples of stable IDs and field categories. Same-commit discrepancies warrant investigation. With different revisions, a discrepancy may reflect elapsed time or browser synchronization. Matching branch names and logins alone do not verify the browser's numeric repository ID. Candidate counts measure shared catalog availability. They do not claim semantic model agreement.

Storage references

- [Clockoli time repositories](https://github.com/Clockoli/clockoli/blob/main/docs/time-data-repository.md)
- [Clockoli data format v1](https://github.com/Clockoli/clockoli/blob/main/docs/data-format-v1.md)
- [Personal branch ownership](https://github.com/Clockoli/clockoli/blob/main/src/services/user-storage-branch.js)

## Explicit Git attribution

The default input is `bridge`. To use the same Strategy D ledger scope with Git, obtain a complete sealed generation from the existing repository and verify its owner and repository in Clockoli Settings. The first command binds its validated numeric repository ID and actor to the configured Git branch. It checks that the generation's commit is an ancestor of the observed personal branch head. The explicit repository confirmation matters when forks share commit history.

```sh
clockoli attribution input bind --confirm-repository OWNER/REPO /absolute/path/to/bridge/GENERATION
clockoli attribution input status
clockoli attribution input git
clockoli attribution sync
clockoli attribution input bridge
```

An installation with a previously published and still verified ledger can bind without a bridge generation using `clockoli attribution input bind --confirm-repository OWNER/REPO --from-ledger`. The local background status supplies the previous numeric scope. A complete imported ledger scope and matching stable record, task and time fields prove continuity with Git. This path has no relationship metadata supplied by a sealed generation.

Once bound, Git matching opens the managed clone and private cached input without requesting a browser snapshot. Input selection is fixed for each cycle. An unreachable or stale repository, mismatched actor, or unverifiable history leaves native collection intact and skips matching. The ancestry check fetches at most 64 commits of metadata on the selected personal branch when the shallow clone cannot otherwise prove continuity. The source, last used revision and input freshness appear in background status. The shadow diagnostic toggle applies only to diagnostics.

A synchronized running timer remains separate from completed work. Git has no browser-local attestation and cannot independently pin a new active-only task. Previously verified relationship metadata retains its original verification timestamps and is limited to tasks still present. The candidate catalog continues to use timed completed records. The implementation uses the same account scope, task aliases, native source identities, case keys, decisions, and resource code for either input.

Calendar output keeps the existing browser format. Git matching saves the ledger first. It uses a current sealed generation only to authorize the optional output directory for the same repository and actor. The Git snapshot supplies the calendar projection. An absent browser leaves output pending while accepted decisions remain available in the ledger.
