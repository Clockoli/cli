# Phase 4B review

Generic collectors remain disabled by default. The installed MVP,
scheduler, extension and working time data are outside this change.
There is no new provider, migration, background activation or live model
evaluation. Synthetic results do not certify real agent installations.

- [CI comparison and root causes](CI.md) and [Windows failure inventory](windows.csv)
- [Historical link audit, disabled path and same-scope replay](HISTORY.md)
- [Upstream evidence for Kimi and Crush](ORIGIN.md)
- [Development, reference and holdout scoring](ACCURACY.md) and [every expected positive](positive-trace.csv)
- [Offline semantic evaluation and proposed approval scope](EVALUATION.md)
- [Dense performance methodology and results](PERFORMANCE.md)

## Reproduction

Use an isolated checkout. Ordinary tests never require the user's ledger.
For the optional private replay follow the [original instructions](../VALIDATION.md)
with a separately authorized frozen copy of the matching calendar in
`calendar.json` and add `TestGenericSameFrozenScope` to the selected tests.
Keep all private material outside the checkout. The reference benchmark
uses the Phase 4A policy. The CLI and `TestSyntheticStudy` use the new
adjacent-instruction policy. Look at the actual offer column before
interpreting diagnostic ranks.

```sh
go test -count=1 ./...
go test -race -count=1 ./...
go vet ./...
go test modernc.org/sqlite -count=1 -run '^Test(OpeningWindowABA|SameBytesDifferentInode|OSIdentityEquivalence|RejectMemoryDatabase|CrossProcessWAL|RejectNonLockingDefaultVFS)$'
go test -count=1 -v -run '^Test(Generic|NativeGeneric|Profile|ExplicitProfile|ClockoliHeartbeat|SelectiveReplay|CrushAfter|HistoryCannot|SyntheticStudy)' ./pkg/ai ./internal/activitycollect ./internal/activitystore ./internal/clockoli ./internal/attributionparity
```

The generic producer registry, WakaTime parsers, bridge scope and
authorization gates remain in place. No additional patch to the shared
upstream parser is needed. The [upstream diff](../upstream.diff) remains
the Phase 4A reference. Platform-specific changes live in Clockoli files.
The [existing limits](../CAPABILITIES.md) still apply.
