# Dense native replay

Go 1.27.3, macOS arm64. Each row below is one process, one local run
per condition, with warm filesystem caches possible. Concurrent validation
also used this machine. These are observations, not service guarantees.
The original byte-density test remains unchanged.

```sh
CLOCKOLI_DENSE=synthetic go test -count=1 -v -timeout 20m -run '^TestDense(Native|FingerprintCost)$' ./internal/clockoli
```

The fixtures contain 100 independent Kimi wire files and a WAL-mode
Crush database with a parent and a worker. The total includes metadata
and session rows. Nested content parts, tool IDs, unique step counters,
repeated prompts, assistant models, child messages, ten small appends
after a single append, a same-size old usage correction, a model update
and a SQLite deletion exercise both append and replacement paths.
Every stage reopens the ledger in a fresh test process, including the
last restart with no further writes. Collection and full review have
separate ledgers. The full path includes collection, ownership checks,
segmentation, both indexes, 12-task retrieval, offer preparation,
deterministic publication and calendar projection. No model is invoked.

| Native rows | Path | Cold ms | Unchanged ms | One append ms | Ten appends ms | Old edit + DB mutation ms | Restart ms |
|---:|---|---:|---:|---:|---:|---:|---:|
| 10000 | collect | 943 | 18 | 22 | 42 | 154 | 19 |
| 10000 | full | 1256 | 355 | 300 | 308 | 455 | 266 |
| 100000 | collect | 5467 | 31 | 37 | 63 | 305 | 33 |
| 100000 | full | 6312 | 851 | 836 | 892 | 1110 | 839 |
| 500000 | collect | 27991 | 110 | 76 | 115 | 478 | 69 |
| 500000 | full | 29399 | 2986 | 3583 | 3188 | 3657 | 3305 |

The [measurements](dense.csv) and [initial measurements](dense-before.csv)
give wall and CPU milliseconds, peak process RSS in bytes, source
bytes hashed, decoded records, inserted observations, index, segment,
retrieval, publication and calendar times, SQLite main-file size after
close, eligibility and decision reuse. CPU and RSS include process
startup. Wall begins at opening the ledger and ends after close. Ledger
FTS is part of collection. Segmentation includes source and corpus build.
The native index includes FTS5. Preparation subtracts the retrieval
timer and includes artifact serialization and deterministic publication.
No physical disk byte counter was available. Hash traffic includes
revalidation and excludes database pager traffic and metadata reads.

- Three direct, unchanged fingerprint checks over each inventory,
  excluding discovery, store and indexing, took a median of 8.448,
  18.061 and 60.725 ms. They hashed 2,327,984, 24,325,736 and
  122,456,884 bytes respectively and decoded no records.
- At 500k the cold full path used 31.398 CPU seconds and 82,739,200
  bytes peak RSS. The SQLite ledger grew from empty to 36,569,088 bytes
  cold and 36,708,352 bytes after the mutations. Selective replay
  does not reduce cold parsing. Cold full time varied from 26.179 to
  29.399 seconds. The 500k cold collection persisted 18,300 observations.
- Unchanged full review initially decoded all 500,000 records and took
  21.943 seconds. After verifying the collected cursor, the second wire
  pass now uses the active profile's literal selectors. It decodes every
  potentially relevant record, including escapes, while hashing and
  rechecking every byte. The test changes an unselected byte and requires
  rejection. New bytes always use the ordinary parser. Full replay decoded
  18,400 records, used 3.218 CPU seconds and took 2.986 seconds, around
  7.3 times faster. The same comparison at 10k and 100k was 583 to
  355 ms and 4,528 to 851 ms.
- Review still pays for the complete integrity pass, reconstructing
  evidence in memory and rebuilding the ephemeral corpus. At 500k
  unchanged it hashed 245,078,576 bytes, spent 1,459 ms on source and
  corpus preparation, 28 ms on native indexing, 56 ms on retrieval,
  114 ms on remaining preparation and 33 ms on calendar projection.
  1,100 eligible requests produced 100 deterministic requests and 200
  pending cases. All 100 links were reused on restart. Review does not
  retain raw prompt bodies as a speed optimization.
- The one-append collection decoded two records. Historical mutation
  revalidated the changed wire file and the bounded SQLite snapshot.
  Mutable JSON and SQLite still require a complete bounded image on
  change. This benchmark is dense in native events, with at most 1,100
  eligible requests. It does not measure a half-million human prompts
  or a half-million-row mutable database.

A separate stopped-writer regression exercises initial read-only opening
of a WAL-mode database when no sidecar exists. SQLite can materialize
an empty WAL. The first mismatched snapshot is discarded. One retry is
allowed only for that transition after rechecking the unchanged main
file. The new snapshot must match the full observed fingerprint.

## Atomic corpus replay

The Windows stack led to a second change. [478c1ac](https://github.com/Clockoli/cli/commit/478c1acda62fce467305d7fde477e516cc5b62c9)
also commits the new searchable corpus in one transaction.
[All 36 new observations](dense-atomic.csv) follow the same protocol.
The rows above remain available to isolate the earlier change.

| Native rows | Path | Cold ms | Unchanged ms | One append ms | Ten appends ms | Old edit + DB mutation ms | Restart ms |
|---:|---|---:|---:|---:|---:|---:|---:|
| 10000 | collect | 780 | 15 | 18 | 39 | 143 | 15 |
| 10000 | full | 949 | 178 | 181 | 216 | 274 | 179 |
| 100000 | collect | 5288 | 31 | 42 | 64 | 250 | 30 |
| 100000 | full | 5370 | 445 | 449 | 488 | 601 | 467 |
| 500000 | collect | 23508 | 62 | 67 | 100 | 442 | 61 |
| 500000 | full | 24427 | 1759 | 1479 | 1563 | 2018 | 1535 |

At 500k, the unchanged segmentation and corpus stage took 198 ms,
down from 1,459 ms. Full replay used 1.829 CPU seconds and 85,917,696
bytes peak RSS. It hashed 245,078,576 bytes, decoded 18,400 records
and reused all 100 links. The isolated fingerprint medians were 5.545,
14.799 and 51.243 ms. Cold collection also varied across these trials
even though it never invokes the corpus writer. Host load and caches
affect comparisons.
