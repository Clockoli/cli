package ai

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"strings"
	"time"
)

// CodexContext contains only bounded, structured attribution evidence. It
// deliberately has no path, working directory, raw URL, branch, or transcript.
type CodexContext struct {
	SessionID   string
	StartedMS   int64
	Repository  string
	BranchIssue string
	Delegated   bool
}

const (
	codexContextLineLimit         = 64 * 1024
	codexContextVerificationLimit = 128 * 1024 * 1024
)

var (
	codexContextOwner   = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,37}[A-Za-z0-9])?$`)
	codexContextRepo    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)
	codexContextSession = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,127}$`)
	codexContextIssue   = regexp.MustCompile(`^(?:issue/|issue-)?([1-9][0-9]*)(?:-([a-z][a-z0-9-]*))?$`)
)

// ReadLocalCodexContext peeks only at a complete, bounded first metadata line.
// Invalid optional Git coordinates produce no repository/issue evidence. An
// unstable, incomplete or malformed source returns no context at all.
func ReadLocalCodexContext(ctx context.Context, source LocalActivitySource) (CodexContext, error) {
	return readLocalCodexContextWithPeekHook(ctx, source, nil)
}

// VerifyLocalCodexContextSource checks the already-committed JSONL prefix and
// physical file identity without decoding records or returning source bytes.
// Verification is bounded by 128 MiB; callers must not enrich on failure.
func VerifyLocalCodexContextSource(ctx context.Context, source LocalActivitySource, committed ClockoliJSONLCursor) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	invalid := errors.New("Codex context source unverified")
	if source.Harness != "codex" || source.Type != "jsonl" || source.Path == "" ||
		committed.Offset <= 0 || committed.Offset > committed.SourceSize || committed.SourceSize > codexContextVerificationLimit ||
		len(committed.PrefixSHA256) != 64 || len(committed.SourceID) != 64 {
		return invalid
	}
	if _, err := hex.DecodeString(committed.PrefixSHA256); err != nil {
		return invalid
	}
	if _, err := hex.DecodeString(committed.SourceID); err != nil {
		return invalid
	}
	fh, err := openClockoliSource(source.Path)
	if err != nil {
		return invalid
	}
	defer fh.Close() //nolint:errcheck,gosec
	before, err := fh.Stat()
	if err != nil || !before.Mode().IsRegular() || before.Size() < committed.SourceSize || before.Size() > codexContextVerificationLimit {
		return invalid
	}
	identity, err := clockoliJSONLFileID(fh, before)
	if err != nil || identity == "" {
		return invalid
	}
	id := sha256.Sum256([]byte(identity))
	if hex.EncodeToString(id[:]) != committed.SourceID {
		return invalid
	}
	var last [1]byte
	if _, err := fh.ReadAt(last[:], committed.Offset-1); err != nil || last[0] != '\n' {
		return invalid
	}
	// Stream at most the committed prefix, once; no transcript is parsed.
	h := sha256.New()
	if err := clockoliJSONLHashPrefix(ctx, fh, h, committed.Offset); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return invalid
	}
	if hex.EncodeToString(h.Sum(nil)) != committed.PrefixSHA256 {
		return invalid
	}
	end, statErr := fh.Stat()
	atPath, pathErr := os.Stat(source.Path)
	if statErr != nil || pathErr != nil || !os.SameFile(before, end) || !os.SameFile(end, atPath) ||
		end.Size() != before.Size() || atPath.Size() != before.Size() ||
		!end.ModTime().Equal(before.ModTime()) || !atPath.ModTime().Equal(before.ModTime()) {
		return invalid
	}
	return ctx.Err()
}

// The hook exists solely for deterministic tests of the peek/verification race.
func readLocalCodexContextWithPeekHook(ctx context.Context, source LocalActivitySource, afterPeek func()) (CodexContext, error) {
	var empty CodexContext
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	if source.Harness != "codex" || source.Type != "jsonl" || source.Path == "" {
		return empty, errors.New("invalid Codex source")
	}
	fh, err := openClockoliSource(source.Path)
	if err != nil {
		return empty, errors.New("open Codex context failed")
	}
	defer fh.Close() //nolint:errcheck,gosec
	before, err := fh.Stat()
	if err != nil || !before.Mode().IsRegular() {
		return empty, errors.New("invalid Codex context source")
	}
	first, err := codexContextFirstLine(ctx, fh)
	if err != nil {
		return empty, err
	}
	if afterPeek != nil {
		afterPeek()
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	if _, err := fh.Seek(0, io.SeekStart); err != nil {
		return empty, errors.New("Codex context source changed")
	}
	again, err := codexContextFirstLine(ctx, fh)
	if err != nil {
		return empty, errors.New("Codex context source changed")
	}
	end, statErr := fh.Stat()
	atPath, pathErr := os.Stat(source.Path)
	if statErr != nil || pathErr != nil || !os.SameFile(before, end) || !os.SameFile(end, atPath) ||
		end.Size() != before.Size() || atPath.Size() != before.Size() ||
		!end.ModTime().Equal(before.ModTime()) || !atPath.ModTime().Equal(before.ModTime()) || !bytes.Equal(first, again) {
		return empty, errors.New("Codex context source changed")
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	var meta struct {
		Type      string    `json:"type"`
		Timestamp time.Time `json:"timestamp"`
		Payload   *struct {
			ID  string `json:"id"`
			Git *struct {
				RepositoryURL string `json:"repository_url"`
				Branch        string `json:"branch"`
			} `json:"git"`
		} `json:"payload"`
	}
	if json.Unmarshal(first, &meta) != nil || meta.Type != "session_meta" || meta.Payload == nil ||
		!codexContextSession.MatchString(meta.Payload.ID) || meta.Timestamp.IsZero() || meta.Timestamp.UnixMilli() <= 0 {
		return empty, errors.New("invalid Codex context metadata")
	}
	var origin codexSessionMeta
	if json.Unmarshal(first, &origin) != nil {
		return empty, errors.New("invalid Codex context origin")
	}
	var session codexSessionState
	(Codex{}).updateSessionInfo(&session, &origin)
	out := CodexContext{SessionID: meta.Payload.ID, StartedMS: meta.Timestamp.UnixMilli(), Delegated: session.internal || session.parentID != ""}
	if meta.Payload.Git != nil {
		out.Repository = codexContextRepository(meta.Payload.Git.RepositoryURL)
		if out.Repository != "" {
			out.BranchIssue = codexContextBranchIssue(meta.Payload.Git.Branch)
		}
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	return out, nil
}

func codexContextFirstLine(ctx context.Context, fh *os.File) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	line := make([]byte, 0, 512)
	var one [1]byte
	for len(line) <= codexContextLineLimit {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// Read one byte at a time: a buffered read may ingest transcript
		// content after the first newline, which this API must never inspect.
		n, err := fh.Read(one[:])
		if n > 0 {
			line = append(line, one[0])
			if len(line) > codexContextLineLimit {
				return nil, errors.New("Codex context line too long")
			}
			if one[0] == '\n' {
				return line, nil
			}
		}
		if err != nil {
			return nil, errors.New("incomplete Codex context line")
		}
		if n == 0 {
			return nil, errors.New("incomplete Codex context line")
		}
	}
	return nil, errors.New("Codex context line too long")
}

func codexContextRepository(raw string) string {
	var path string
	switch {
	case strings.HasPrefix(raw, "https://github.com/"):
		path = strings.TrimPrefix(raw, "https://github.com/")
	case strings.HasPrefix(raw, "git@github.com:"):
		path = strings.TrimPrefix(raw, "git@github.com:")
	default:
		return ""
	}
	if strings.HasSuffix(path, ".git") {
		path = strings.TrimSuffix(path, ".git")
	}
	parts := strings.Split(path, "/")
	if len(parts) != 2 || !codexContextOwner.MatchString(parts[0]) || !codexContextRepo.MatchString(parts[1]) ||
		strings.HasSuffix(parts[1], ".git") || strings.HasSuffix(parts[1], ".") || strings.Contains(parts[1], "..") {
		return ""
	}
	return strings.ToLower(parts[0] + "/" + parts[1])
}

func codexContextBranchIssue(branch string) string {
	match := codexContextIssue.FindStringSubmatch(branch)
	if match == nil {
		return ""
	}
	// A second numeric token could itself be an issue number; do not guess.
	if match[2] != "" {
		for _, token := range strings.Split(match[2], "-") {
			if token == "" {
				return ""
			}
			numeric := true
			for _, c := range token {
				if c < '0' || c > '9' {
					numeric = false
					break
				}
			}
			if numeric {
				return ""
			}
		}
	}
	return match[1]
}
