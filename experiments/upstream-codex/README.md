# Codex parser observation experiment

This directory is an isolated test harness for the WakaTime Codex parser at
`7ab26b5db6fe233fd7ead543bf70ffae2dd7c188`. It accepts the exact upstream
file and this fork's import-normalized version. There is no CLI registration.
The generator writes Go build overlays to a new directory. Neither the generator
nor the observer opens a transcript independently of the existing parser.

## Reproduce locally

Use a private disposable snapshot with complete records in
`.codex/sessions` and optionally `.codex/archived_sessions`, a compatible Go
toolchain and locally cached dependencies. Run from the CLI checkout. Never
point the test at a live home directory. Keep all generated files private,
including the checkpoint, which contains native names and paths. Hashes of
text and identifiers are linkable and may be guessable. Do not publish them.

```sh
set -eu
umask 077
export GOPROXY=off
: "${SNAP:?set SNAP to the absolute path of the disposable snapshot home}"
test -d "$SNAP/.codex/sessions"
tmp="$(mktemp -d)"
tmp="$(cd "$tmp" && pwd -P)"
go test ./experiments/upstream-codex
go run ./experiments/upstream-codex "$tmp/build"
for variant in control probe
do
  go test -c -overlay="$tmp/build/$variant.json" -o "$tmp/$variant" ./pkg/ai
  for stage in cold repeat
  do
    out="$tmp/$variant-$stage"
    mkdir -m 700 "$out"
    previous=''
    if test "$stage" = repeat
    then
      previous="$tmp/$variant-cold/checkpoint.json"
    fi
    env -i PATH=/usr/bin:/bin LANG=C TZ=UTC TMPDIR="$tmp" \
      HOME="$SNAP" CODEX_HOME="$SNAP/.codex" POC_DIR="$out" \
      POC_PREVIOUS="$previous" "$tmp/$variant" -test.run '^TestUpstreamCodexProbe$'
  done
done
for stage in cold repeat
do
  cmp "$tmp/control-$stage/checkpoint.json" "$tmp/probe-$stage/checkpoint.json"
done
```

For the exact upstream control, use a separate checkout of the pinned tree.
Run the same generation and compilation commands from that root, replacing
the generator command with `go run /absolute/path/to/this/directory/generate.go "$tmp/build"`
and skipping this fork's generator unit test. Use a new temporary directory.
For append testing, advance only the disposable snapshot to a later verified
prefix extension, keeping the same paths. Use each variant's preceding
checkpoint and a new output directory. Compare with a clean scan too.

Compare `parsed`, `filtered`, both ordered heartbeat hashes and `sources`
in the two summary files. The test calls `Codex.Parse` then the checkpoint
filter. It stops before outbound processing. The control includes the same
driver and the unmodified parser. The probe meters reads, observes session
headers and observes typed lines immediately after `trackUserMessage`. This
keeps upstream state and pre-fork filtering, before heartbeat suppression.
Additional fields capture lifecycle, response ownership and usage, including
the compaction fallback. Upstream's existing unmarshal decodes these fields.
The parser file digest and AST anchors guard against source drift. Changes
to helper files still require a pinned tree and paired replay.

## Observation contract and boundaries

`headers.json` records path-keyed session and parent fingerprints plus
internal and native-ID flags. `events.jsonl` contains arrays in this order

* path fingerprint, byte offset, UTC milliseconds, kind, role
* session, turn and response fingerprints
* optional usage array (inclusive input, cached input, cache write, inclusive
  output, reasoning, total), explicit model fingerprint, optional duration in ms
* usage owner, parent, user text, parser model and working directory fingerprints

Fingerprints use the first 128 bits of SHA-256 on nonempty strings. Text for a
user response item joins the input text blocks in order with a space. Text
equality can be checked without persisting a second copy of the prompt.
Turn starts and terminal events provide the edges for a separate association
check. An event is neither a canonical instruction nor a billable resource.
Only count a response once within its verified owner and native identity.
Never add snapshots, reasoning or cache subsets to a response total.

The test is single-process and serial. It assumes a frozen input. Oversized
records, malformed lines, unterminated input or a header count mismatch flag
a partial scan. Inspect rejected owners and reconcile discovery independently.
A later empty scan does not repair previous gaps. Upstream may suppress
internal sessions, inherited data and invalid records. Checkpoints here are
diagnostic. The overlap can replay old offsets with less model context.
This experiment implements no durable evidence store, replacement protection,
privacy admission, matching, accounting or production cursor migration.
