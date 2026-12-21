# Local performance measurements

Go 1.27.3 on macOS arm64. All processes used temporary local directories.
Single-host timings include process startup, validation, storage and close.
Performance varies by host and cache state. Some suites ran concurrently.
The measurements cover collection. No remote calls, inference tokens or
network costs are involved.

## Generic-disabled comparison

Two clean CLI builds processed the same 192,729,425 bytes of frozen native
history at identical paths with the same isolated identity key. The first
window deferred one file spanning the upper bound. The fourth pass finished
all other work. Nine further passes retried that boundary. Moving the upper
bound forward allowed the two remaining processing batches to finish.
Every invocation restarted the process.

| Stage | Runs | MVP wall / CPU s | Integrated wall / CPU s | MVP / integrated max RSS bytes |
|---|---:|---:|---:|---:|
| Initial plus bounded continuation | 4 | 2.52 / 2.62 | 2.25 / 2.46 | 48119808 / 46923776 |
| Still blocked by cutoff | 9 | 1.35 / 1.53 | 1.44 / 1.62 | 32882688 / 33849344 |
| Advance cutoff | 2 | 0.77 / 0.76 | 0.63 / 0.69 | 38912000 / 39632896 |
| Fully unchanged | 5 | 0.05 / 0.05 | 0.05 / 0.05 | 26738688 / 26492928 |

Wall and CPU are sums of Darwin `/usr/bin/time -l` output rounded to
hundredths per invocation. The nine retries averaged 10 ms more in the
second run. No additional time was measurable on the fully unchanged
path at this precision. The results do not establish a speedup.
The final databases occupied 10,706,944 and 10,702,848 bytes respectively.
The one-page difference did not change any logical row. Both wrote 6,938
observations and 5,590 usage events over 20 runs. The final five wrote
zero new observations or usage events. Source sizes are logical sizes.
Physical I/O, cached OS reads, SQLite pager traffic and exact device writes
were not instrumented.

## Opt-in collectors

[All 45 measurements](scale.csv) include CPU, RSS, bytes hashed, decoded
rows, observation and usage writes, and main database size. Each size
uses one small representative session with additional 64 KiB records.
Kimi uses tool results. KiloCode uses tool messages. Crush uses an unrelated
large blob table to test file validation separately from message reads.
The SQLite case has 15 selected rows initially. It is not a test of millions
of messages. The WAL writer remains open. An append or insert is followed
by a same-size payload edit or an update to an existing row.

| 128 MiB fixture | Cold ms | Restart ms | Unchanged ms | Append ms | Historical edit ms | Max RSS bytes |
|---|---:|---:|---:|---:|---:|---:|
| Kimi | 390 | 132 | 133 | 135 | 431 | 32391168 |
| KiloCode | 460 | 74 | 73 | 446 | 444 | 30785536 |
| Crush | 155 | 74 | 74 | 138 | 138 | 25100288 |

Cold 10/100 MiB runs took 377/328 ms for Kimi, 72/369 ms for KiloCode
and 45/129 ms for Crush. The first process included substantial startup
time. No run was discarded. Three concurrent small provider scans in
independent ledgers took 50 ms through collection and indexing (79 records
and 20 indexed requests). A single review with all grants uses serialized
source commits. A second CLI writer to that workspace is refused.

Unchanged collection decoded zero rows and wrote zero observation or
usage records in all 18 restart and unchanged runs. The ledgers stayed at
532,480 bytes for Kimi and 512,000 bytes for the other two. Small edits fit
in existing pages. Logical writes count committed observation and usage
rows, excluding metadata, deletes, FTS, filesystem journaling and temporary
WAL bytes. `hashed_bytes` counts logical source bytes fed to image and
prefix hashes, including the second pass and rejected prefixes. It excludes
manifests, the separate mutable JSON decode pass and SQLite query reads.

- Kimi decoded one suffix record on append. It still validates the entire
  prefix twice. A changed shell-history dependency or rejected prefix
  requires a full replay. The 128 MiB historical edit hashed 403,168,332 bytes.
- KiloCode redecoded 2,081 elements on each changed image and retained a
  single current generation. Crush reread 16 rows and hashed both images
  including WAL. Full image verification dominates these small SQL queries.
- Offline `review` rehydrates verified content even on unchanged inputs and
  refreshes local search. In the six-source benchmark it decoded 159 records
  again, with zero new observations or usage. Collection-only fast paths do
  not imply zero retrieval work. Optimizing this would need a privacy and
  integrity review. Neither mode calls a provider.

## Reproduction

```sh
umask 077
D=$(mktemp -d)
D=$(cd "$D" && pwd -P)
go build -trimpath -o "$D/clockoli" .
CLOCKOLI_SCALE_BINARY="$D/clockoli" go test -count=1 -v ./internal/clockoli \
  -run '^TestGeneric(Scale|ConcurrentProviders)$' | tee "$D/scale.log"
```

RSS is sampled with Darwin time. The harness prints zero as a diagnostic
sentinel on platforms without that tool. Treat that field as unavailable
there. The [frozen comparison procedure](VALIDATION.md) describes the
baseline inputs and command order.
