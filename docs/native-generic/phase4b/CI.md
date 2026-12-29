# Native runner investigation

The comparison used the same workflow, unmodified native matrix and
test timeout. The separate [format-only baseline](https://github.com/Clockoli/cli/actions/runs/49875138794)
used [d5bad78](https://github.com/Clockoli/cli/commit/d5bad78d9589e87fd19f558c8b9842926f7f5e04)
over [1249c2c](https://github.com/Clockoli/cli/commit/1249c2c06ec1d71701cc36554a17d65d57786257).
No baseline ref was rewritten. The original
[Phase 4A run](https://github.com/Clockoli/cli/actions/runs/49870088356)
tested [d279669](https://github.com/Clockoli/cli/commit/d27966992f265c9b327683d17fc86a011969ae92).

| Top-level failures | MVP + gofmt | Phase 4A | [First fix, 52d3c74](https://github.com/Clockoli/cli/actions/runs/49878289101) |
|---|---:|---:|---:|
| macOS | 0 | 0 | 0 |
| Linux | 4 | 4 | 0 |
| Windows | 137 | 139 | 32 |

These are sets of test names, excluding nested subtests. All 137 Windows
MVP failures recur in Phase 4A. The two added tests encounter the
inherited permissions problem. All three comparisons above used the same deadlines. No OS was
removed and no existing failure was converted into a skip.

## Linux

All four failures predate generic integration.

| Test | Fault and fix |
|---|---|
| `TestReconcileCodexSubprocessCacheAndUsage` | Runtime compatibility. The old non-Darwin adapter unconditionally rejected the explicitly authorized executable. Linux now uses the Unix process group, sanitized environment, private empty workspace and ephemeral read-only CLI arguments. The test uses a synthetic subprocess. |
| `TestAutomaticMapDefersOversizedCodexWithoutBlockingIndependentSource` | Scheduling and filesystem granularity. A timestamp tie could spend the single-source pass on the large file first. Prefer the smaller file on this tie and exercise an explicit tie. Existing cursor rotation remains. |
| `TestOpenCodeLegacyFilesAlongsideSQLite` | Runtime identity. Inode reuse on recreation could make a missing file look unchanged. A previously missing source starts a new generation. |
| `TestTransportRejectsReplacementDuringDecode` | Runtime race. Reopening by path after closing the last descriptor allowed immediate inode reuse. Hold the original through the identity comparison. |

## Windows

[All 139 test names](windows.csv) are grouped by primary failure
family. A failed workspace setup can mask a later defect. The follow-up
column records the next failure family where the first fixes exposed
more code. These groups are diagnostic classifications, not 139
independent bug claims.

| First failure family | Count | Classification and remedy |
|---|---:|---|
| private-root | 65 | Inherited native storage and CLI compatibility, plus Unix test assumptions. Validate actual Windows owners and DACLs, including inherited entries back to a protected anchor. Require private creation for stores and keys. Exercise actual insecure ACLs. |
| generic-private-root | 2 | New tests `TestGenericExplicitCLI` and `TestGenericInterruptedTransaction` hit the same inherited setup defect. Test private state and child-process recovery on native storage. |
| file-version | 46 | Inherited cursor and mapping compatibility. Bind the open volume/file index, size, write and change clocks, prefix digest and path recheck. Never turn unavailable evidence into success. Verify JSONL, sparse files, restored mtimes, compaction and WAL changes. |
| handles | 6 | Inherited Windows sharing restrictions and replacement fixtures. Pin share-delete source handles, release SQLite after commit before final comparison and close fixture writers. Windows tests detach the open original and put new bytes at its path. |
| bridge | 6 | Inherited directory and file-mode assumptions. Use private ACL checks for request lifecycle, bridge and calendar, including marker identity. |
| consent | 8 | Inherited Windows rejection and shared test profile. Use validated private parents, explicit grant and isolated profile directories. |
| sqlite-snapshot | 3 | Inherited file URI and flush assumptions. Place the drive inside an absolute URI path, keep WAL visible, verify the physical file and flush the temporary output from a writable descriptor. |
| absolute-path | 2 | Unix-only path assumptions in test inputs. Use native absolute executable paths. |
| plist | 1 | Test of a macOS artifact generated on Windows. Use slash-based launchd paths independent of the build host. |

The first fix left 31 of those names failing and exposed one additional
opening-window test. For `TestOpenCodeSQLiteRejectsOpeningWindowReplacement`,
SQLite itself can deny moving the second file while it is open.
The test must still reject its handle, publish no rows and restore the
original only after release. The independent driver tests cover physical
identity, substitution and cross-process WAL. Runtime paths use
write-through replacement where supported. Windows directory sync
validates the directory and relies on flushed data and write-through
moves. It cannot promise POSIX directory fsync semantics.

The [second native run](https://github.com/Clockoli/cli/actions/runs/49881974818)
tested [45382eb](https://github.com/Clockoli/cli/commit/45382eb43b73854b7651220b064ae21210e4032f).
It includes drive-qualified SQLite URI fixes for preparation, scheduling,
progress, ledger and replay, real ACL fixtures, independent roaming
profiles, and restored authenticated progress on Linux and Windows.
Windows process execution is restricted to explicit native executables.
A suspended child joins a kill-on-close job before it can start tools.
Timeout and output guards terminate the job. Tests exercise synthetic
executables only. CLI sandbox options do not guarantee host isolation.
No production inference or authentication was tested.

On this second run Linux and macOS passed. Windows passed the native
WAL probe and every other tested package, including the parser tests.
The CLI reported one assertion before its cumulative ten-minute test
deadline. The seal check compared a Windows relative path to a slash
literal before normalization, so a valid runtime receipt was counted
as a new immutable input. Normalize first, after checking regular file
type and permissions. All other artifacts remain sealed.

The [Windows stack](https://github.com/Clockoli/cli/actions/runs/49881974818/job/153719728138)
shows a five-second-old generic replay inside SQLite's
`FlushFileBuffers` during an individual FTS insert. The corpus writer
had been autocommitting every segment, chunk and prior-context update.
For N one-chunk requests these alone required 3N separate commits.
Build the private output in a single transaction with rollback on
failure. The independent read-only source snapshot, durability settings,
package timeout and native checks were unchanged for the next run. See the [additional measurements](PERFORMANCE.md#atomic-corpus-replay) after this change.

A separate local run under `umask 077` exposed a Unix fixture
assumption in `TestExistingDBParentPermissionsUnchanged`. A request
to create the caller's directory as 0755 yielded 0700 before the
store ever opened. The test now explicitly sets the shared directory
mode before opening the store and still requires 0755 afterward.
The targeted tests passed with masks 022 and 077. The full local Go
suite passed with mask 077. No application permission rule changed.

## Change timestamps and native test cost

The [third run at 478c1ac](https://github.com/Clockoli/cli/actions/runs/49885648185)
passed Linux and macOS. The [Windows log](https://github.com/Clockoli/cli/actions/runs/49885648185/job/153732742679)
exposed an intermittent genuine integrity defect. The Claude session seed
test accepted a proof after an immediate in-place edit with restored mtime.
File identity and size can stay fixed. ChangeTime can also repeat within
a system clock tick. The original test stays unchanged. The Windows
version check now refuses to issue a reusable stamp while the sampled
change time can still be issued in the current tick. Unavailable change
clocks still fail closed. Where a file change journal supplies an update
sequence number, the stamp binds it too. The code never creates or
changes a journal. Old Windows versions require revalidation. A new
native test immediately rewrites already checkpointed SHA blocks and
restores mtime twelve times without a delay in the test.

The CLI again exhausted the package budget, with no preceding assertion
failures. This time the active test was one second into
`TestDailyCatchUpAfterBrowserWait`. Its stack shows `FlushFileBuffers`
during an independent committed collection in `Store.apply`. The previous
run timed out at an entirely different SQLite flush after 595 seconds
of other tests. The two independent Windows activitystore and parser
packages took 248 and 391 seconds on this runner. Both passed the same
package deadline in earlier runs. The CLI suite exercises hundreds of
private, durable, on-disk workflows. These are cumulative package
deadlines across many tests. Weakening durable writes to speed up a
runner would invalidate the recovery checks.

A [fourth run at a6eaa59](https://github.com/Clockoli/cli/actions/runs/49886629366)
exhausted the same budget with zero assertion failures during a third
test, this time preparing the holdout. These stacks locate where the
deadline interrupted the suite. They do not measure where most of the
preceding time went.

## Identifying and eliminating the six-minute wait

A diagnostic Windows run enabled verbose timing and a temporary 17-minute
package budget to obtain complete measurements. The [bef19f0 log](https://github.com/Clockoli/cli/actions/runs/49889286492/job/153745602540)
shows a 644.649-second CLI package and 360.35 seconds in one test,
`TestAttributionSyncConsentInitializesPrivateDefaultsAndReusesKeys`.
The two sync calls reached the default local browser challenge and
waited three minutes each without an extension. This explains the
dominant delay. Subtracting the fixture leaves about 284 seconds
including all disk waits. Both the original stale Claude seed test
and the new rapid-write regression passed. This run failed a later
workflow contract assertion because options had been inserted between
`go test` and its package list. [f3d7feb](https://github.com/Clockoli/cli/actions/runs/49890757692)
places options after the entire package list. All nine contract tests
remain intact.

The final fixture uses a canonical private profile and a 100 ms
test-only bridge wait on both passes. It still runs both real CLI
sync paths, checks the exact missing-snapshot reason and persisted
challenge, verifies permissions and validates consent and key reuse.
The independent production wait assertion remains. The product still
allows three minutes. The CI package timeout is back to Go's ten-minute
default on all platforms. Windows retains per-test timing. No job,
WAL check, native target, durability setting or test has been removed.
