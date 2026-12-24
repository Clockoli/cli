package ai

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestVerifiedSourceReadersCallerByteBudgetProgression(t *testing.T) {
	const budget = int64(1 << 20)
	padding := strings.Repeat("x", 350<<10)
	cases := []struct {
		name   string
		source LocalActivitySource
		kind   string
	}{
		{"codex", localCodexFixture(t,
			`{"type":"session_meta","timestamp":"2026-01-01T00:00:00Z","payload":{"id":"session"}}`,
			`{"type":"event_msg","timestamp":"2026-01-01T00:00:01Z","payload":{"type":"task_started","turn_id":"a"},"ignored":"`+padding+`"}`,
			`{"type":"event_msg","timestamp":"2026-01-01T00:00:02Z","payload":{"type":"task_started","turn_id":"b"},"ignored":"`+padding+`"}`,
			`{"type":"event_msg","timestamp":"2026-01-01T00:00:03Z","payload":{"type":"task_started","turn_id":"c"},"ignored":"`+padding+`"}`,
			`{"type":"event_msg","timestamp":"2026-01-01T00:00:04Z","payload":{"type":"task_started","turn_id":"d"},"ignored":"`+padding+`"}`,
		), "task_started"},
		{"claude", localClaudeFixture(t,
			`{"type":"user","timestamp":"2026-01-01T00:00:00Z","sessionId":"session","message":{"role":"user"}}`+"\n"+
				`{"type":"user","timestamp":"2026-01-01T00:00:01Z","message":{"role":"user"},"ignored":"`+padding+`"}`+"\n"+
				`{"type":"user","timestamp":"2026-01-01T00:00:02Z","message":{"role":"user"},"ignored":"`+padding+`"}`+"\n"+
				`{"type":"user","timestamp":"2026-01-01T00:00:03Z","message":{"role":"user"},"ignored":"`+padding+`"}`+"\n"+
				`{"type":"user","timestamp":"2026-01-01T00:00:04Z","message":{"role":"user"},"ignored":"`+padding+`"}`+"\n"), "message"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			info, err := os.Stat(tc.source.Path)
			if err != nil {
				t.Fatal(err)
			}
			if info.Size() <= budget {
				t.Fatal("fixture must exceed budget")
			}
			var cursor ClockoliJSONLCursor
			var proof ClockoliJSONLVerification
			var offsets []int64
			var emitted int
			for round := 0; round < 4 && cursor.Offset < info.Size(); round++ {
				proof = verifiedPrefix(t, tc.source.Path, cursor, 1<<20)
				if round > 0 {
					forged := proof
					forged.MAC = "forged"
					var rejected LocalActivityRead
					var rejectErr error
					if tc.name == "codex" {
						rejected, rejectErr = ReadLocalCodexSourceVerifiedWithBudget(context.Background(), tc.source, cursor, forged, verificationKey(), budget)
					} else {
						rejected, rejectErr = ReadLocalClaudeSourceVerifiedWithSessionSeedAndBudget(context.Background(), tc.source, cursor, forged, verificationKey(), "session", budget)
					}
					if rejectErr == nil || !rejected.Partial || rejected.Cursor.Offset != 0 || len(rejected.Records) != 0 {
						t.Fatalf("forged proof trusted: cursor=%d records=%d err=%v", rejected.Cursor.Offset, len(rejected.Records), rejectErr)
					}
				}
				var got LocalActivityRead
				if tc.name == "codex" {
					got, err = ReadLocalCodexSourceVerifiedWithBudget(context.Background(), tc.source, cursor, proof, verificationKey(), budget)
				} else {
					seed := ""
					if round > 0 {
						seed = "session"
					}
					got, err = ReadLocalClaudeSourceVerifiedWithSessionSeedAndBudget(context.Background(), tc.source, cursor, proof, verificationKey(), seed, budget)
				}
				if round == 0 && (!errors.Is(err, ErrClockoliJSONLBudget) || !got.Partial) {
					t.Fatalf("round %d: partial budget expected: cursor=%d err=%v", round, got.Cursor.Offset, err)
				}
				if round > 0 && (err != nil || got.Partial) {
					t.Fatalf("round %d: partial=%v err=%v", round, got.Partial, err)
				}
				if got.Cursor.Offset <= cursor.Offset || got.Cursor.Offset-cursor.Offset > budget || got.Verification.Offset != got.Cursor.Offset {
					t.Fatalf("round %d: cursor/proof: %+v", round, got)
				}
				for _, record := range got.Records {
					if record.Kind != tc.kind || record.SessionID != "session" {
						t.Fatalf("unexpected projection: %+v", record)
					}
					if len(offsets) != 0 && record.Offset <= offsets[len(offsets)-1] {
						t.Fatal("duplicate or backward record")
					}
					offsets = append(offsets, record.Offset)
					emitted++
				}
				cursor = got.Cursor
			}
			wantRecords := 4
			if tc.name == "claude" {
				wantRecords++
			}
			if cursor.Offset != info.Size() || emitted != wantRecords {
				t.Fatalf("incomplete progress: offset=%d size=%d count=%d", cursor.Offset, info.Size(), emitted)
			}
		})
	}
}

// A tiny positive budget is a retryable stop, not permission to parse the
// next complete line or to accept a session seed without a matching proof.
func TestVerifiedSourceReadersTinyBudgetDoesNotCrossLineOrTrustSeed(t *testing.T) {
	codex := localCodexFixture(t,
		`{"type":"session_meta","timestamp":"2026-01-01T00:00:00Z","payload":{"id":"session"}}`,
		`{"type":"event_msg","timestamp":"2026-01-01T00:00:01Z","payload":{"type":"task_started","turn_id":"a"}}`,
	)
	claude := localClaudeFixture(t,
		`{"type":"user","timestamp":"2026-01-01T00:00:00Z","sessionId":"session","message":{"role":"user"}}`+"\n"+
			`{"type":"assistant","timestamp":"2026-01-01T00:00:01Z","message":{"role":"assistant"}}`+"\n",
	)
	for _, source := range []LocalActivitySource{codex, claude} {
		t.Run(source.Harness, func(t *testing.T) {
			proof := verifiedPrefix(t, source.Path, ClockoliJSONLCursor{}, 1024)
			var got LocalActivityRead
			var err error
			if source.Harness == "codex" {
				got, err = ReadLocalCodexSourceVerifiedWithBudget(context.Background(), source, ClockoliJSONLCursor{}, proof, verificationKey(), 1)
			} else {
				got, err = ReadLocalClaudeSourceVerifiedWithSessionSeedAndBudget(context.Background(), source, ClockoliJSONLCursor{}, proof, verificationKey(), "", 1)
			}
			if !errors.Is(err, ErrClockoliJSONLBudget) || !got.Partial || got.Cursor.Offset != 0 || len(got.Records) != 0 {
				t.Fatalf("tiny budget crossed first line: %+v %v", got, err)
			}
			if source.Harness == "claude" {
				got, err = ReadLocalClaudeSourceVerifiedWithSessionSeedAndBudget(context.Background(), source, ClockoliJSONLCursor{}, proof, verificationKey(), "unproven", 1<<20)
				if err == nil || len(got.Records) != 0 || got.Cursor.Offset != 0 {
					t.Fatalf("unproven seed accepted: %+v %v", got, err)
				}
			}
		})
	}
}

func TestVerifiedSourceReadersKeepRecordCapWithLargeByteBudget(t *testing.T) {
	const recordCap = 10000
	codexLines := []string{`{"type":"session_meta","timestamp":"2026-01-01T00:00:00Z","payload":{"id":"session"}}`}
	claudeLines := []string{`{"type":"user","timestamp":"2026-01-01T00:00:00Z","sessionId":"session","message":{"role":"user"}}`}
	for i := 0; i < recordCap+1; i++ {
		codexLines = append(codexLines, `{"type":"event_msg","timestamp":"2026-01-01T00:00:01Z","payload":{"type":"task_started","turn_id":"a"}}`)
		claudeLines = append(claudeLines, `{"type":"user","timestamp":"2026-01-01T00:00:01Z","message":{"role":"user"}}`)
	}
	for _, source := range []LocalActivitySource{
		localCodexFixture(t, codexLines...),
		localClaudeFixture(t, strings.Join(claudeLines, "\n")+"\n"),
	} {
		t.Run(source.Harness, func(t *testing.T) {
			var cursor ClockoliJSONLCursor
			var total int
			for round := 0; round < 2; round++ {
				proof := verifiedPrefix(t, source.Path, cursor, 1<<20)
				var read LocalActivityRead
				var err error
				if source.Harness == "codex" {
					read, err = ReadLocalCodexSourceVerifiedWithBudget(context.Background(), source, cursor, proof, verificationKey(), 32<<20)
				} else {
					seed := ""
					if round > 0 {
						seed = "session"
					}
					read, err = ReadLocalClaudeSourceVerifiedWithSessionSeedAndBudget(context.Background(), source, cursor, proof, verificationKey(), seed, 32<<20)
				}
				wantFirst, wantLast := recordCap, 2
				if source.Harness == "codex" {
					wantFirst = recordCap - 1 // session metadata consumes one JSONL line
				}
				if round == 0 && (!errors.Is(err, ErrClockoliJSONLBudget) || !read.Partial || len(read.Records) != wantFirst) {
					t.Fatalf("record cap not applied: records=%d partial=%v err=%v", len(read.Records), read.Partial, err)
				}
				if round == 1 && (err != nil || read.Partial || len(read.Records) != wantLast) {
					t.Fatalf("record cap retry failed: records=%d partial=%v err=%v", len(read.Records), read.Partial, err)
				}
				if read.Cursor.Offset <= cursor.Offset || read.Verification.Offset != read.Cursor.Offset {
					t.Fatal("record-cap cursor did not advance")
				}
				total += len(read.Records)
				cursor = read.Cursor
			}
			wantTotal := recordCap + 1
			if source.Harness == "claude" {
				wantTotal++ // the session-bearing first line is itself a user record
			}
			if total != wantTotal || cursor.Offset != cursor.SourceSize {
				t.Fatalf("record-cap completeness: total=%d offset=%d size=%d", total, cursor.Offset, cursor.SourceSize)
			}
		})
	}
}

func TestVerifiedSourceReadersRejectOutOfRangeBudget(t *testing.T) {
	for _, bytes := range []int64{0, -1, 32<<20 + 1} {
		t.Run(fmt.Sprintf("bytes_%d", bytes), func(t *testing.T) {
			codex := localCodexFixture(t, `{"type":"session_meta","payload":{"id":"s"}}`)
			claude := localClaudeFixture(t, `{"type":"user","sessionId":"s","timestamp":"2026-01-01T00:00:00Z"}`+"\n")
			for _, read := range []func() (LocalActivityRead, error){
				func() (LocalActivityRead, error) {
					return ReadLocalCodexSourceVerifiedWithBudget(context.Background(), codex, ClockoliJSONLCursor{}, ClockoliJSONLVerification{}, verificationKey(), bytes)
				},
				func() (LocalActivityRead, error) {
					return ReadLocalClaudeSourceVerifiedWithSessionSeedAndBudget(context.Background(), claude, ClockoliJSONLCursor{}, ClockoliJSONLVerification{}, verificationKey(), "", bytes)
				},
			} {
				got, err := read()
				if err == nil || len(got.Records) != 0 || got.Cursor.Offset != 0 {
					t.Fatalf("invalid budget accepted: %+v %v", got, err)
				}
			}
		})
	}
}
