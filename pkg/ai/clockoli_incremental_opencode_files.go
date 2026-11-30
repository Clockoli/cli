package ai

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// LocalOpenCodeFileSources discovers legacy message files after validating
// bounded session metadata, without retaining titles, paths, or parts.
// SQLite OpenCode installations are not covered.
func LocalOpenCodeFileSources(ctx context.Context) ([]LocalActivitySource, error) {
	roots, err := openCodeDataRoots(ctx)
	if err != nil {
		return nil, errors.New("OpenCode root discovery failed")
	}
	return localOpenCodeFileSources(ctx, roots)
}

func localOpenCodeFileSources(ctx context.Context, roots []string) ([]LocalActivitySource, error) {
	var sources []LocalActivitySource
	seen := make(map[string]bool)
	for _, root := range roots {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		sessions := filepath.Join(root, "storage", "session")
		info, err := os.Stat(sessions)
		if errors.Is(err, os.ErrNotExist) && aiDiscoveryPathAbsent(sessions) {
			continue
		}
		if err != nil || !info.IsDir() {
			return nil, errors.New("OpenCode session discovery failed")
		}
		err = filepath.WalkDir(sessions, func(path string, entry os.DirEntry, walkErr error) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if walkErr != nil {
				return errors.New("OpenCode session discovery failed")
			}
			if filepath.Ext(entry.Name()) != ".json" {
				return nil
			}
			if entry.IsDir() {
				return errors.New("invalid OpenCode session metadata")
			}
			sessionID := strings.TrimSuffix(entry.Name(), ".json")
			if !localOpenCodeID(sessionID, "ses_") {
				return errors.New("invalid OpenCode session filename")
			}
			if err := localOpenCodeSessionIdentity(path, sessionID); err != nil {
				return errors.New("invalid OpenCode session metadata")
			}
			dir := filepath.Join(root, "storage", "message", sessionID)
			messages, err := os.ReadDir(dir)
			if errors.Is(err, os.ErrNotExist) && aiDiscoveryPathAbsent(dir) {
				return nil
			} // a session may not yet have messages
			if err != nil {
				return errors.New("OpenCode message discovery failed")
			}
			for _, message := range messages {
				if message.IsDir() || filepath.Ext(message.Name()) != ".json" {
					continue
				}
				id := strings.TrimSuffix(message.Name(), ".json")
				if !localOpenCodeID(id, "msg_") {
					return errors.New("invalid OpenCode message filename")
				}
				file := filepath.Join(dir, message.Name())
				if !seen[file] {
					sources = append(sources, LocalActivitySource{Harness: "opencode", Type: "json", Path: file})
					seen[file] = true
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return sources, nil
}

// Read only allowlisted metadata, bounding the read even if no messages exist.
func localOpenCodeSessionIdentity(path, expected string) error {
	fh, err := os.Open(path)
	if err != nil {
		return errors.New("open session failed")
	}
	defer fh.Close() //nolint:errcheck,gosec
	info, err := fh.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxTranscriptLineSize {
		return errors.New("invalid session size")
	}
	data, err := io.ReadAll(io.LimitReader(fh, int64(maxTranscriptLineSize)+1))
	if err != nil || int64(len(data)) != info.Size() {
		return errors.New("read session failed")
	}
	var session struct {
		ID      string          `json:"id"`
		Version json.RawMessage `json:"version"`
	}
	if json.Unmarshal(data, &session) != nil || session.ID != expected {
		return errors.New("invalid session identity")
	}
	return nil
}

func localOpenCodeID(id, prefix string) bool {
	if !strings.HasPrefix(id, prefix) || len(id) <= len(prefix) || len(id) > 256 {
		return false
	}
	for _, r := range id[len(prefix):] {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

type localOpenCodeMessage struct {
	ID        string `json:"id"`
	SessionID string `json:"sessionID"`
	Role      string `json:"role"`
	Time      struct {
		Created int64 `json:"created"`
	} `json:"time"`
	Tokens *struct {
		Input     *int64 `json:"input"`
		Output    *int64 `json:"output"`
		Reasoning *int64 `json:"reasoning"`
		Cache     struct {
			Read  *int64 `json:"read"`
			Write *int64 `json:"write"`
		} `json:"cache"`
	} `json:"tokens"`
}

// ReadLocalOpenCodeFile returns one complete per-message snapshot, never an
// inferred turn. The native IDs are transient coordinator keys, not public
// report fields. A changed file requires replacement by source identity, not
// additive token accounting. Failures retain the prior cursor and observations.
func ReadLocalOpenCodeFile(ctx context.Context, source LocalActivitySource, previous ClockoliJSONLCursor) (LocalActivityRead, error) {
	return readLocalOpenCodeFile(ctx, source, previous, clockoliJSONLFileID)
}

func readLocalOpenCodeFile(ctx context.Context, source LocalActivitySource, previous ClockoliJSONLCursor, fileID func(*os.File, os.FileInfo) (string, error)) (LocalActivityRead, error) {
	fail := func(err error) (LocalActivityRead, error) {
		return LocalActivityRead{Cursor: previous, Partial: true}, err
	}
	if source.Harness != "opencode" || source.Type != "json" || source.Path == "" || previous.Offset < 0 || previous.SourceSize < 0 || previous.Offset > previous.SourceSize {
		return fail(errors.New("invalid OpenCode source arguments"))
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	fh, err := os.Open(source.Path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fail(os.ErrNotExist)
		}
		return fail(errors.New("open OpenCode message failed"))
	}
	defer fh.Close() //nolint:errcheck,gosec
	info, err := fh.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return fail(errors.New("stat OpenCode message failed"))
	}
	if info.Size() > maxTranscriptLineSize {
		return fail(errors.New("OpenCode message exceeds size limit"))
	}
	identity, err := fileID(fh, info)
	if err != nil || identity == "" {
		return fail(errors.New("identify OpenCode message failed"))
	}
	digest := sha256.Sum256([]byte(identity))
	sourceID := hex.EncodeToString(digest[:])
	bytes, err := io.ReadAll(io.LimitReader(fh, int64(maxTranscriptLineSize)+1))
	if err != nil || int64(len(bytes)) != info.Size() {
		return fail(errors.New("read OpenCode message failed"))
	}
	hash := sha256.Sum256(bytes)
	cursor := ClockoliJSONLCursor{Offset: info.Size(), SourceSize: info.Size(), PrefixSHA256: hex.EncodeToString(hash[:]), SourceID: sourceID}
	changed := previous.Offset != cursor.Offset || previous.SourceSize != cursor.SourceSize || previous.PrefixSHA256 != cursor.PrefixSHA256 || previous.SourceID != cursor.SourceID
	var record LocalActivityRecord
	if changed {
		var msg localOpenCodeMessage
		if len(bytes) == 0 || json.Unmarshal(bytes, &msg) != nil {
			return fail(errors.New("invalid OpenCode message"))
		}
		pathID := strings.TrimSuffix(filepath.Base(source.Path), ".json")
		if !localOpenCodeID(pathID, "msg_") || msg.ID != pathID || !localOpenCodeID(msg.SessionID, "ses_") {
			return fail(errors.New("invalid OpenCode message identity"))
		}
		parent := filepath.Base(filepath.Dir(source.Path))
		if strings.HasPrefix(parent, "ses_") && parent != msg.SessionID {
			return fail(errors.New("OpenCode session identity mismatch"))
		}
		if msg.Time.Created <= 0 || (msg.Role != "user" && msg.Role != "assistant") {
			return fail(errors.New("invalid OpenCode message metadata"))
		}
		record = LocalActivityRecord{Offset: 0, SessionID: msg.SessionID, NativeKey: msg.ID, Kind: "message", Role: msg.Role, Timestamp: time.UnixMilli(msg.Time.Created)}
		if msg.Tokens != nil {
			c := msg.Tokens
			for _, n := range []*int64{c.Input, c.Output, c.Reasoning, c.Cache.Read, c.Cache.Write} {
				if n != nil && *n < 0 {
					return fail(errors.New("invalid OpenCode usage"))
				}
			}
			if msg.Role == "assistant" {
				// OpenCode versions differ in whether output includes reasoning and
				// whether input includes cache writes. Preserve native counters;
				// downstream stats cannot infer a universal total.
				usage := &LocalActivityUsage{Semantics: "delta", Input: c.Input, CachedInput: c.Cache.Read, CacheWrite: c.Cache.Write, Output: c.Output, Reasoning: c.Reasoning}
				record.Usage = usage
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	end, statErr := fh.Stat()
	atPath, pathErr := os.Stat(source.Path)
	if statErr != nil || pathErr != nil || !os.SameFile(info, end) || !os.SameFile(end, atPath) || info.Size() != end.Size() || info.Size() != atPath.Size() || !info.ModTime().Equal(end.ModTime()) || !info.ModTime().Equal(atPath.ModTime()) {
		return fail(errors.New("OpenCode message changed during read"))
	}
	if _, err := fh.Seek(0, io.SeekStart); err != nil {
		return fail(errors.New("recheck OpenCode message failed"))
	}
	check, err := io.ReadAll(io.LimitReader(fh, int64(maxTranscriptLineSize)+1))
	if err != nil || int64(len(check)) != info.Size() || sha256.Sum256(check) != hash {
		return fail(errors.New("OpenCode message changed during read"))
	}
	end, statErr = fh.Stat()
	atPath, pathErr = os.Stat(source.Path)
	if statErr != nil || pathErr != nil || !os.SameFile(info, end) || !os.SameFile(end, atPath) || info.Size() != end.Size() || info.Size() != atPath.Size() || !info.ModTime().Equal(end.ModTime()) || !info.ModTime().Equal(atPath.ModTime()) {
		return fail(errors.New("OpenCode message changed during read"))
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	out := LocalActivityRead{Cursor: cursor, Reset: changed && previous.SourceID != ""}
	if changed {
		out.Records = []LocalActivityRecord{record}
	}
	return out, nil
}
