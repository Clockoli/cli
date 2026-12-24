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

const (
	openCodeFileDiscoveryRootLimit   = 16
	openCodeFileDiscoveryEntryLimit  = 4096
	openCodeFileDiscoveryDepthLimit  = 16
	openCodeFileDiscoverySourceLimit = 2048
)

func localOpenCodeFileSources(ctx context.Context, roots []string) ([]LocalActivitySource, error) {
	return localOpenCodeFileSourcesWithStat(ctx, roots, os.Stat)
}

// The stat boundary also makes changes during a later root's scan testable.
func localOpenCodeFileSourcesWithStat(ctx context.Context, roots []string, stat func(string) (os.FileInfo, error)) ([]LocalActivitySource, error) {
	failed := errors.New("OpenCode file discovery failed")
	if len(roots) > openCodeFileDiscoveryRootLimit || stat == nil {
		return nil, failed
	}
	type directory struct {
		alias, canonical string
		info             os.FileInfo // nil means genuinely absent
		entries          map[string]os.FileMode
	}
	type candidate struct {
		alias, canonical string
		info             os.FileInfo
		sessionID        string // nonempty for session metadata
	}
	var dirs []directory
	var candidates []candidate
	var sources []LocalActivitySource
	var physical []os.FileInfo
	count := 0
	// Scan every directory through a handle in bounded chunks. Retain the full
	// name/type set even for nonmatching entries; missing entries are inventory.
	scan := func(alias string, original *directory, budget *int) (directory, []os.DirEntry, error) {
		d := directory{alias: alias}
		if ctx.Err() != nil {
			return d, nil, failed
		}
		_, err := os.Lstat(alias)
		if errors.Is(err, os.ErrNotExist) && aiDiscoveryPathAbsent(alias) {
			if original != nil && original.info != nil {
				return d, nil, failed
			}
			return d, nil, nil
		}
		if err != nil || (original != nil && original.info == nil) {
			return d, nil, failed
		}
		d.canonical, err = filepath.EvalSymlinks(alias)
		if err != nil {
			return d, nil, failed
		}
		d.info, err = stat(alias)
		if err != nil || d.info == nil || !d.info.IsDir() {
			return d, nil, failed
		}
		fh, err := os.Open(d.canonical)
		if err != nil {
			return d, nil, failed
		}
		defer fh.Close()
		opened, err := fh.Stat()
		if err != nil || !sameOpenCodeFileMetadata(d.info, opened) {
			return d, nil, failed
		}
		d.entries = make(map[string]os.FileMode)
		var all []os.DirEntry
		for {
			if ctx.Err() != nil {
				return d, nil, failed
			}
			chunk, readErr := fh.ReadDir(256)
			for _, entry := range chunk {
				*budget++
				if *budget > openCodeFileDiscoveryEntryLimit {
					return d, nil, failed
				}
				d.entries[entry.Name()] = entry.Type()
				all = append(all, entry)
			}
			if readErr == io.EOF {
				break
			}
			if readErr != nil {
				return d, nil, failed
			}
		}
		end, endErr := fh.Stat()
		atPath, pathErr := stat(alias)
		resolved, resolveErr := filepath.EvalSymlinks(alias)
		if endErr != nil || pathErr != nil || resolveErr != nil || resolved != d.canonical || !sameOpenCodeFileMetadata(opened, end) || !sameOpenCodeFileMetadata(opened, atPath) {
			return d, nil, failed
		}
		if original != nil {
			if d.canonical != original.canonical || !sameOpenCodeFileMetadata(original.info, d.info) || len(d.entries) != len(original.entries) {
				return d, nil, failed
			}
			for name, kind := range d.entries {
				previous, ok := original.entries[name]
				if !ok || previous != kind {
					return d, nil, failed
				}
			}
		}
		return d, all, nil
	}
	for _, root := range roots {
		if ctx.Err() != nil {
			return nil, failed
		}
		sessions := filepath.Join(root, "storage", "session")
		// walkSession binds the message root to this configured root.
		var walkSession func(string, int) error
		walkSession = func(alias string, depth int) error {
			if depth > openCodeFileDiscoveryDepthLimit {
				return failed
			}
			d, entries, err := scan(alias, nil, &count)
			if err != nil {
				return err
			}
			dirs = append(dirs, d)
			if d.info == nil {
				return nil
			}
			for _, entry := range entries {
				if ctx.Err() != nil {
					return failed
				}
				path := filepath.Join(alias, entry.Name())
				if entry.IsDir() {
					if filepath.Ext(entry.Name()) == ".json" {
						return failed
					}
					if err := walkSession(path, depth+1); err != nil {
						return err
					}
					continue
				}
				if filepath.Ext(entry.Name()) != ".json" {
					continue
				}
				id := strings.TrimSuffix(entry.Name(), ".json")
				if !localOpenCodeID(id, "ses_") || localOpenCodeSessionIdentity(path, id) != nil {
					return failed
				}
				info, err := stat(path)
				if err != nil || info == nil || !info.Mode().IsRegular() {
					return failed
				}
				canonical, err := filepath.EvalSymlinks(path)
				if err != nil {
					return failed
				}
				candidates = append(candidates, candidate{path, canonical, info, id})
				messageDir := filepath.Join(root, "storage", "message", id)
				md, messages, err := scan(messageDir, nil, &count)
				if err != nil {
					return err
				}
				dirs = append(dirs, md)
				for _, message := range messages {
					if message.IsDir() || filepath.Ext(message.Name()) != ".json" {
						continue
					}
					mid := strings.TrimSuffix(message.Name(), ".json")
					if !localOpenCodeID(mid, "msg_") {
						return failed
					}
					file := filepath.Join(messageDir, message.Name())
					canonical, err := filepath.EvalSymlinks(file)
					if err != nil {
						return failed
					}
					opened, err := stat(file)
					resolved, resolvedErr := stat(canonical)
					if err != nil || resolvedErr != nil || opened == nil || resolved == nil || !opened.Mode().IsRegular() || !os.SameFile(opened, resolved) {
						return failed
					}
					candidates = append(candidates, candidate{file, canonical, opened, ""})
					duplicate := false
					for _, prior := range physical {
						if os.SameFile(prior, opened) {
							duplicate = true
							break
						}
					}
					if !duplicate {
						if len(sources) >= openCodeFileDiscoverySourceLimit {
							return failed
						}
						physical = append(physical, opened)
						sources = append(sources, LocalActivitySource{Harness: "opencode", Type: "json", Path: canonical})
					}
				}
			}
			return nil
		}
		if err := walkSession(sessions, 0); err != nil {
			return nil, failed
		}
	}
	finalCount := 0
	for i := range dirs {
		if _, _, err := scan(dirs[i].alias, &dirs[i], &finalCount); err != nil {
			return nil, failed
		}
	}
	for _, c := range candidates {
		if ctx.Err() != nil {
			return nil, failed
		}
		info, err := stat(c.alias)
		resolved, resolveErr := filepath.EvalSymlinks(c.alias)
		target, targetErr := stat(c.canonical)
		if err != nil || resolveErr != nil || targetErr != nil || resolved != c.canonical || !sameOpenCodeFileMetadata(c.info, info) || !sameOpenCodeFileMetadata(c.info, target) {
			return nil, failed
		}
		if c.sessionID != "" && localOpenCodeSessionIdentity(c.alias, c.sessionID) != nil {
			return nil, failed
		}
	}
	if ctx.Err() != nil {
		return nil, failed
	}
	return sources, nil
}

func sameOpenCodeFileMetadata(a, b os.FileInfo) bool {
	return a != nil && b != nil && os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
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
	Requested struct {
		Model optionalModel `json:"modelID"`
	} `json:"model"`
	Model     optionalModel `json:"modelID"`
	Finish    string        `json:"finish"`
	Parent    string        `json:"parentID"`
	ID        string        `json:"id"`
	SessionID string        `json:"sessionID"`
	Role      string        `json:"role"`
	Time      struct {
		Created   int64 `json:"created"`
		Completed int64 `json:"completed"`
	} `json:"time"`
	Tokens *struct {
		Input     *int64 `json:"input"`
		Output    *int64 `json:"output"`
		Reasoning *int64 `json:"reasoning"`
		Total     *int64 `json:"total"`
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
		if msg.Role == "user" {
			record.Model = string(msg.Requested.Model)
		}

		if msg.Role == "assistant" && len(msg.Parent) <= 256 {
			record.TurnID = msg.Parent
			record.Model = string(msg.Model)
			if msg.Finish == "stop" && msg.Time.Completed >= msg.Time.Created && msg.Time.Completed <= 253402300799999 {
				record.CompletedMS = msg.Time.Completed
			}
		}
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
				if c.Total != nil && *c.Total >= 0 {
					record.NativeTotal = c.Total
				}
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
