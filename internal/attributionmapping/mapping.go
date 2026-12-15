// Package attributionmapping binds sealed native activity aliases to already
// collected, source-owned evidence. It never guesses an observation by time.
package attributionmapping

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributioncorpus"
	"github.com/Clockoli/cli/internal/attributionopencode"
	"github.com/Clockoli/cli/internal/attributionsource"
	"github.com/Clockoli/cli/pkg/ai"
	_ "modernc.org/sqlite"
)

var ErrUnsupported = errors.New("attributionmapping: exact source mapping unsupported")
var ErrMismatch = errors.New("attributionmapping: exact identity or evidence mismatch")

const maxNativeCandidates = 10000
const nativeCandidateByteBudget int64 = 64 << 20

type candidateLimits struct {
	paged bool
	bytes int64
	count int
}
type candidateLimitsKey struct{}

func candidateLimitsFor(ctx context.Context) *candidateLimits {
	if v, ok := ctx.Value(candidateLimitsKey{}).(*candidateLimits); ok {
		return v
	}
	return &candidateLimits{bytes: nativeCandidateByteBudget}
}

// ReadSlice keeps allocations bounded even when an untrusted line has no newline.
func readNativeLine(ctx context.Context, r *bufio.Reader, lineLimit int, remaining int64) ([]byte, int64, error) {
	return readCandidateLine(ctx, r, lineLimit, remaining, nil)
}
func readCandidateLine(ctx context.Context, r *bufio.Reader, lineLimit int, remaining int64, projection *codexCandidateProjection) ([]byte, int64, error) {
	var raw []byte
	var consumed int64
	projecting := false
	for {
		if err := ctx.Err(); err != nil {
			return nil, consumed, err
		}
		chunk, err := r.ReadSlice('\n')
		consumed += int64(len(chunk))
		if consumed > remaining || (projection == nil && consumed > int64(lineLimit)) {
			return nil, consumed, ErrUnsupported
		}
		if projection != nil && consumed > int64(lineLimit) {
			if !projecting {
				if e := projection.feed(raw); e != nil {
					return nil, consumed, ErrUnsupported
				}
				raw = nil
				projecting = true
			}
			if e := projection.feed(chunk); e != nil {
				return nil, consumed, ErrUnsupported
			}
		}
		if !projecting {
			raw = append(raw, chunk...)
		}
		if err == nil {
			return raw, consumed, nil
		}
		if err != bufio.ErrBufferFull {
			return raw, consumed, err
		}
	}
}

// For oversized Codex compactions, retain JSON structure and bounded scalar
// metadata, but not the historical message strings or replacement history.
type codexCandidateProjection struct {
	out                          []byte
	stack                        []byte
	inString, escaped, key, keep bool
	unicodeDigits                int
	lastKey                      []byte
	previous                     byte
}

func (p *codexCandidateProjection) feed(chunk []byte) error {
	for _, b := range chunk {
		if p.inString {
			if p.unicodeDigits > 0 {
				if !((b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')) {
					return ErrUnsupported
				}
				p.unicodeDigits--
			} else if p.escaped {
				if b == 'u' {
					p.unicodeDigits = 4
				} else if b != '"' && b != '\\' && b != '/' && b != 'b' && b != 'f' && b != 'n' && b != 'r' && b != 't' {
					return ErrUnsupported
				}
				p.escaped = false
			} else if b == '\\' {
				p.escaped = true
			} else if b == '"' {
				p.inString = false
				if p.key {
					start := len(p.out) - 1
					for start > 0 && p.out[start-1] != '"' {
						start--
					}
					p.lastKey = append(p.lastKey[:0], p.out[start:len(p.out)]...)
				}
				p.out = append(p.out, '"')
				p.previous = '"'
				continue
			} else if b < 0x20 {
				return ErrUnsupported
			}
			if p.keep {
				p.out = append(p.out, b)
			}
			if len(p.out) > 1<<20 {
				return ErrUnsupported
			}
			continue
		}
		if b == '"' {
			p.inString = true
			p.key = len(p.stack) > 0 && p.stack[len(p.stack)-1] == '{' && (p.previous == '{' || p.previous == ',')
			p.keep = p.key || string(p.lastKey) == "type" || string(p.lastKey) == "timestamp" || string(p.lastKey) == "role" || string(p.lastKey) == "turn_id"
			p.out = append(p.out, '"')
			continue
		}
		if b == '{' || b == '[' {
			if len(p.stack) >= 64 {
				return ErrUnsupported
			}
			p.stack = append(p.stack, b)
		}
		if b == '}' || b == ']' {
			if len(p.stack) == 0 {
				return ErrUnsupported
			}
			p.stack = p.stack[:len(p.stack)-1]
		}
		p.out = append(p.out, b)
		if len(p.out) > 1<<20 {
			return ErrUnsupported
		}
		if b != ' ' && b != '\t' && b != '\r' && b != '\n' {
			p.previous = b
		}
	}
	return nil
}

type Source struct {
	Agent           string
	SourcePath      string // Explicit sealed native source; never returned or logged.
	NativeSessionID string // Required for Hermes and Claude source-map entries.
	SHA256          string // JSONL: exact complete collector cursor fingerprint; SQLite: sealed file digest.
}
type Config struct {
	LiveHermes                *attributionsource.HermesInputs
	ActivityDB                string            // Immutable, sidecar-free native activity SQLite.
	ActivitySHA256            string            // Digest of the immutable activity snapshot.
	Sources                   map[string]Source // Native source_id -> explicit source-map entry.
	IdentityKey, AliasKey     []byte
	Store                     *activitystore.Store // Existing read-only store handle.
	CohortStartUTC, CutoffUTC string               // Optional normal-sync native activity interval.
}
type Mapping struct {
	ActivityAlias   string                    `json:"-"`
	EventAlias      string                    `json:"-"`
	EvidenceID      string                    `json:"-"`
	SourceID        string                    `json:"-"` // Collected source identity, not port source alias.
	NativeSourceID  string                    `json:"-"`
	LogicalAlias    string                    `json:"-"`
	NativeTurnAlias string                    `json:"-"` // Port metadata only; never synthesized as collector turn.
	Cursor          activitystore.CursorState `json:"-"`
}
type activity struct{ alias, event, agent, logical, utc, turn, source string }

type nativeCandidate struct{ evidence, turn, logical string }

func nativeAlias(key []byte, prefix, domain string, parts ...string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(domain))
	for _, part := range parts {
		mac.Write([]byte{0})
		mac.Write([]byte(part))
	}
	return prefix + hex.EncodeToString(mac.Sum(nil))[:24]
}

func sealed(path, expected string, sqlite bool) error {
	if path == "" || len(expected) != 64 {
		return ErrUnsupported
	}
	if sqlite {
		if err := ai.CheckHermesSourceSealed(path); err != nil {
			return ErrUnsupported
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return ErrUnsupported
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return ErrUnsupported
	}
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return ErrUnsupported
	}
	if hex.EncodeToString(h.Sum(nil)) != expected {
		return ErrMismatch
	}
	return nil
}

// For the automatic mapper, the deadline bounds streaming verification.
// A diagnostic caller may still request a smaller explicit byte allowance.
func verifyMappingExtent(ctx context.Context, store *activitystore.Store, s Source, cursor activitystore.CursorState) error {
	if cursor.SourceSize < 0 || cursor.SourceSize > math.MaxInt64/3 {
		return ErrUnsupported
	}
	budget := cursor.SourceSize * 3
	return verifyMappingJSONL(ctx, store, s, cursor, &budget)
}

func verifyMappingJSONL(ctx context.Context, store *activitystore.Store, s Source, cursor activitystore.CursorState, remaining *int64) error {
	if ctx.Err() != nil || remaining == nil || s.SourcePath == "" ||
		cursor.Status != "complete" || cursor.Offset < 0 || cursor.Offset != cursor.SourceSize ||
		cursor.SourceIdentity == "" || len(cursor.Fingerprint) != 64 || s.SHA256 != cursor.Fingerprint {
		return ErrUnsupported
	}
	source := ai.LocalActivitySource{Harness: s.Agent, Type: "jsonl", Path: s.SourcePath}
	verified, err := activitycollect.VerifiedJSONLSource(ctx, store, source, cursor)
	if err != nil {
		return ErrUnsupported
	}
	if verified {
		return nil
	}
	// Charge before opening: no unsupported-platform source can evade the
	// cumulative cap by presenting a huge file or a changed EOF.
	// The strict cursor reader hashes the committed prefix twice as well as
	// this independent file check; charge all three physical passes.
	if cursor.SourceSize > *remaining/3 || cursor.SourceSize < 0 {
		return ErrUnsupported
	}
	*remaining -= 3 * cursor.SourceSize
	f, err := os.Open(s.SourcePath)
	if err != nil {
		return ErrUnsupported
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil || !before.Mode().IsRegular() || before.Size() != cursor.SourceSize {
		return ErrMismatch
	}
	h := sha256.New()
	buf := make([]byte, 64*1024)
	for left := cursor.SourceSize; left > 0; {
		if ctx.Err() != nil {
			return ErrUnsupported
		}
		n := int64(len(buf))
		if left < n {
			n = left
		}
		read, e := io.ReadFull(f, buf[:int(n)])
		if e != nil {
			return ErrMismatch
		}
		h.Write(buf[:read])
		left -= int64(read)
	}
	end, e := f.Stat()
	atPath, pathErr := os.Stat(s.SourcePath)
	if e != nil || pathErr != nil || !os.SameFile(before, end) || !os.SameFile(end, atPath) ||
		before.Size() != end.Size() || end.Size() != atPath.Size() ||
		!before.ModTime().Equal(end.ModTime()) || !end.ModTime().Equal(atPath.ModTime()) {
		return ErrMismatch
	}
	if hex.EncodeToString(h.Sum(nil)) != cursor.Fingerprint {
		return ErrMismatch
	}
	read, err := ai.ReadClockoliJSONLSource(ctx, s.SourcePath, ai.ClockoliJSONLCursor{
		Offset: cursor.Offset, SourceSize: cursor.SourceSize,
		PrefixSHA256: cursor.Fingerprint, SourceID: cursor.SourceIdentity,
	}, func(int64, bool, []byte) error { return ErrMismatch })
	if err != nil || read.Partial || read.Reset || read.Cursor.Offset != cursor.Offset ||
		read.Cursor.SourceSize != cursor.SourceSize || read.Cursor.PrefixSHA256 != cursor.Fingerprint ||
		read.Cursor.SourceID != cursor.SourceIdentity {
		return ErrMismatch
	}
	return nil
}
func strictClaudePhysicalRead(read ai.LocalActivityRead, cursor activitystore.CursorState) bool {
	return !read.MixedNativeIDs && !read.Partial && !read.Reset &&
		read.Cursor.SourceID == cursor.SourceIdentity && read.Cursor.Offset == cursor.Offset
}
func openImmutable(path string) (*sql.DB, error) {
	if err := ai.CheckHermesSourceSealed(path); err != nil {
		return nil, ErrUnsupported
	}
	if path == "" {
		return nil, ErrUnsupported
	}
	u := "file:" + filepath.ToSlash(path) + "?mode=ro&immutable=1"
	db, err := sql.Open("sqlite", u)
	if err != nil {
		return nil, ErrUnsupported
	}
	db.SetMaxOpenConns(1)
	if _, err = db.Exec("pragma query_only=on"); err != nil {
		db.Close()
		return nil, ErrUnsupported
	}
	return db, nil
}

// Build returns no partial mapping: every activity must have an exact native
// locator and one matching live observation from a complete collected source.
// ErrUnsupported means the supplied source or current API cannot prove this.
func Build(ctx context.Context, c Config) (map[string]Mapping, error) {
	if c.Store == nil || c.ActivityDB == "" || len(c.IdentityKey) == 0 || len(c.AliasKey) == 0 || len(c.Sources) == 0 {
		return nil, ErrUnsupported
	}
	if err := sealed(c.ActivityDB, c.ActivitySHA256, true); err != nil {
		return nil, err
	}
	db, err := openImmutable(c.ActivityDB)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `select activity_alias,event_alias,agent,logical_alias,utc,coalesce(native_turn_alias,''),source_id from activities order by source_id,event_alias limit ?`, maxNativeCandidates+1)
	if err != nil {
		return nil, ErrUnsupported
	}
	activities := map[string][]activity{}
	used := map[string]bool{}
	for rows.Next() {
		var v activity
		if err = rows.Scan(&v.alias, &v.event, &v.agent, &v.logical, &v.utc, &v.turn, &v.source); err != nil {
			break
		}
		if v.alias == "" || v.event == "" || v.source == "" || used[v.alias] || v.alias != nativeAlias(c.AliasKey, "A", "activity", v.event) {
			err = ErrMismatch
			break
		}
		if len(used) >= maxNativeCandidates {
			err = ErrUnsupported
			break
		}
		used[v.alias] = true
		activities[v.source] = append(activities[v.source], v)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		if errors.Is(err, ErrUnsupported) {
			return nil, ErrUnsupported
		}
		return nil, ErrMismatch
	}
	result := map[string]Mapping{}
	matched := map[string]bool{}

	// A timeout bounds fallback work even on slow filesystems.
	verificationCtx, cancelVerification := context.WithTimeout(ctx, 30*time.Second)
	defer cancelVerification()
	verificationCtx = context.WithValue(verificationCtx, candidateLimitsKey{}, &candidateLimits{bytes: nativeCandidateByteBudget})
	for native, group := range activities {
		s, ok := c.Sources[native]
		if !ok || s.Agent != group[0].agent || s.SourcePath == "" {
			return nil, fmt.Errorf("%w: source_inventory", ErrUnsupported)
		}
		for _, v := range group {
			if v.agent != s.Agent {
				return nil, ErrMismatch
			}
		}
		if s.Agent != "codex" && s.Agent != "hermes" && s.Agent != "claude" && s.Agent != "opencode" {
			return nil, ErrUnsupported
		}
		if s.Agent == "claude" && s.NativeSessionID == "" {
			return nil, ErrUnsupported
		}
		var openCodeSnapshot attributionopencode.Snapshot
		if s.Agent == "opencode" {
			if s.NativeSessionID == "" {
				return nil, ErrUnsupported
			}
			openCodeSnapshot, err = attributionopencode.ReadWindow(ctx, s.SourcePath, c.CohortStartUTC, c.CutoffUTC)
			if err != nil || attributionopencode.Verify(s.SHA256, openCodeSnapshot) != nil || !openCodeSnapshot.Sessions[s.NativeSessionID] {
				return nil, ErrMismatch
			}
		} else if s.Agent == "hermes" && c.LiveHermes == nil {
			if err = sealed(s.SourcePath, s.SHA256, true); err != nil {
				return nil, fmt.Errorf("%w: source_seal", err)
			}
		}
		typ := "jsonl"
		if s.Agent == "hermes" || s.Agent == "opencode" {
			typ = "sqlite"
		}
		sourceID, e := c.Store.SourceID(s.Agent, typ, s.SourcePath)
		if e != nil {
			return nil, fmt.Errorf("%w: source_id", ErrUnsupported)
		}
		cursor, found, e := c.Store.Cursor(ctx, sourceID)
		if e != nil || !found || cursor.Status != "complete" || cursor.Generation < 1 {
			return nil, fmt.Errorf("%w: source_cursor", ErrUnsupported)
		}
		if s.Agent == "opencode" {
			records := openCodeSnapshot.Records
			if c.CohortStartUTC != "" || c.CutoffUTC != "" {
				start, startErr := time.Parse(time.RFC3339Nano, c.CohortStartUTC)
				end, endErr := time.Parse(time.RFC3339Nano, c.CutoffUTC)
				if startErr != nil || endErr != nil || start.Location() != time.UTC || end.Location() != time.UTC || !start.Before(end) {
					return nil, ErrUnsupported
				}
				fingerprint, e := activitycollect.OpenCodeWindowFingerprint(c.Store, sourceID, records)
				if e != nil || fingerprint != cursor.Fingerprint || cursor.SourceSize != int64(len(records)) || cursor.Offset != cursor.SourceSize || cursor.SourceIdentity != activitycollect.SQLiteWindowIdentity(c.Store, "opencode", sourceID, start, end) {
					return nil, ErrMismatch
				}
			} else {
				fingerprint, fingerprintErr := activitycollect.OpenCodeMetadataFingerprint(c.Store, sourceID, records)
				if fingerprintErr != nil || fingerprint != cursor.Fingerprint || cursor.Offset != 0 || cursor.SourceSize != openCodeSnapshot.Cursor.SourceSize || cursor.SourceIdentity != c.Store.ScopedID("opencode-physical-main-file", openCodeSnapshot.Cursor.SourceID) {
					return nil, ErrMismatch
				}
			}
		} else if s.Agent == "hermes" && c.LiveHermes != nil {
			start, e1 := time.Parse(time.RFC3339Nano, c.CohortStartUTC)
			end, e2 := time.Parse(time.RFC3339Nano, c.CutoffUTC)
			if e1 != nil || e2 != nil || !start.Before(end) || cursor.Offset != cursor.SourceSize || s.SHA256 != c.LiveHermes.Digest || cursor.SourceIdentity != activitycollect.SQLiteWindowIdentity(c.Store, "hermes", sourceID, start, end) {
				return nil, ErrMismatch
			}
		} else {
			info, e := os.Stat(s.SourcePath)
			if e != nil || cursor.Offset != info.Size() || cursor.SourceSize != info.Size() {
				return nil, fmt.Errorf("%w: source_eof", ErrUnsupported)
			}
		}
		if s.Agent == "codex" || s.Agent == "claude" {
			if err := verifyMappingExtent(verificationCtx, c.Store, s, cursor); err != nil {
				return nil, fmt.Errorf("%w: jsonl_source", err)
			}
		}
		if s.Agent == "hermes" && c.LiveHermes == nil {
			if cursor.SourceIdentity == "" {
				return nil, fmt.Errorf("%w: hermes_identity", ErrUnsupported)
			}
			var physical string
			e := ai.StreamLocalHermesSnapshotWithInfo(ctx, s.SourcePath, func(info ai.LocalHermesSnapshotInfo) error {
				physical = c.Store.ScopedID("hermes-file", info.SourceIdentity)
				if info.SourceSize != cursor.SourceSize || physical != cursor.SourceIdentity {
					return ErrMismatch
				}
				return nil
			}, func([]ai.LocalHermesRow) error { return nil }, func([]ai.LocalHermesSessionRow) error { return nil })
			if e != nil {
				if errors.Is(e, ErrMismatch) {
					return nil, ErrMismatch
				}
				return nil, fmt.Errorf("%w: hermes_snapshot", ErrUnsupported)
			}
			if physical != cursor.SourceIdentity {
				return nil, ErrMismatch
			}
		}
		candidates := map[string]nativeCandidate{}
		if s.Agent == "codex" {
			candidates, err = codexCandidates(verificationCtx, s, c.IdentityKey, c.AliasKey, native, sourceID, c.Store)
		} else if s.Agent == "hermes" {
			if c.LiveHermes != nil {
				for _, r := range c.LiveHermes.Sessions[s.NativeSessionID] {
					event := attributioncorpus.IdentityEvent(c.IdentityKey, "hermes", native, "row:"+strconv.FormatInt(r.Row, 10))
					alias := attributioncorpus.DigestAlias(c.AliasKey, "E", event)
					obs := c.Store.ScopedID("observation", sourceID, s.NativeSessionID, "id:"+strconv.FormatInt(r.Row, 10))
					if r.UID != "" {
						obs = c.Store.ScopedID("observation", sourceID, "uid:"+r.UID, "user", strconv.FormatInt(r.Millis, 10))
					}
					candidates[alias] = nativeCandidate{evidence: obs}
				}
			} else {
				candidates, err = hermesCandidates(ctx, s, c.IdentityKey, c.AliasKey, native, sourceID, c.Store)
			}
		} else if s.Agent == "opencode" {
			candidates, err = openCodeCandidates(openCodeSnapshot, s, c.IdentityKey, c.AliasKey, native, sourceID, c.Store)
		} else {
			candidates, err = claudeCandidates(verificationCtx, s, c.IdentityKey, c.AliasKey, native, sourceID, c.Store)
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %s_native_candidate", err, s.Agent)
		}
		// Only the exact event alias from the sealed source may identify a row.
		for _, v := range group {
			candidate, ok := candidates[v.event]
			id := candidate.evidence
			if !ok || id == "" || matched[id] || v.turn != candidate.turn || candidate.logical != "" && v.logical != candidate.logical {
				return nil, ErrMismatch
			}
			matched[id] = true
			stamp, e := time.Parse("2006-01-02T15:04:05.000Z", v.utc)
			if e != nil {
				return nil, ErrMismatch
			}
			expected := stamp.UnixMilli()
			o, found, e := c.Store.ReconciliationObservationByID(ctx, id)
			if e != nil {
				return nil, ErrUnsupported
			}
			if !found || o.SourceID != sourceID || o.TimestampMS != expected || o.Kind != "message" || o.Role != "user" || o.SourceCursor != cursor {
				return nil, ErrMismatch
			}
			result[v.alias] = Mapping{ActivityAlias: v.alias, EventAlias: v.event, EvidenceID: id, SourceID: sourceID, NativeSourceID: native, LogicalAlias: v.logical, NativeTurnAlias: v.turn, Cursor: cursor}
		}
		if s.Agent == "opencode" {
			after, afterErr := attributionopencode.ReadWindow(ctx, s.SourcePath, c.CohortStartUTC, c.CutoffUTC)
			if afterErr != nil || attributionopencode.Verify(s.SHA256, after) != nil {
				return nil, ErrMismatch
			}
		} else if s.Agent == "hermes" && c.LiveHermes == nil {
			if err = sealed(s.SourcePath, s.SHA256, true); err != nil {
				return nil, err
			}
		} else if s.Agent != "hermes" {
			if err = verifyMappingExtent(verificationCtx, c.Store, s, cursor); err != nil {
				return nil, err
			}
		}
		current, ok, e := c.Store.Cursor(ctx, sourceID)
		if e != nil || !ok || current != cursor {
			return nil, ErrMismatch
		}
	}
	if err := sealed(c.ActivityDB, c.ActivitySHA256, true); err != nil {
		return nil, err
	}
	return result, nil
}
func openCodeCandidates(snapshot attributionopencode.Snapshot, s Source, idKey, aliasKey []byte, native, sourceID string, store *activitystore.Store) (map[string]nativeCandidate, error) {
	result := make(map[string]nativeCandidate)
	for _, user := range snapshot.Users {
		if user.SessionID != s.NativeSessionID {
			continue
		}
		locator := "message:" + user.MessageID + ":" + strconv.FormatInt(user.Ordinal, 10)
		event := attributioncorpus.IdentityEvent(idKey, "opencode", native, locator)
		alias := attributioncorpus.DigestAlias(aliasKey, "E", event)
		message := store.ScopedID("opencode-message", sourceID, user.SessionID, user.MessageID)
		evidence := store.ScopedID("observation", sourceID, message)
		if result[alias].evidence != "" {
			return nil, ErrMismatch
		}
		result[alias] = nativeCandidate{evidence: evidence}
	}
	return result, nil
}

func codexCandidates(ctx context.Context, s Source, idKey, aliasKey []byte, native, sourceID string, store *activitystore.Store) (map[string]nativeCandidate, error) {
	f, e := os.Open(s.SourcePath)
	if e != nil {
		return nil, ErrUnsupported
	}
	defer f.Close()
	r := bufio.NewReader(f)
	idx := ai.IndexedCodex(f, false)
	limits := candidateLimitsFor(ctx)
	result := map[string]nativeCandidate{}
	var offset int64
	line := 0
	session := ""
	delegated := false
	active := ""
	for {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var raw []byte
		var consumed int64
		var err error
		projection := &codexCandidateProjection{}
		if idx != nil {
			line, offset, raw, err = idx.Next()
			consumed = int64(len(raw))
		} else {
			line++
			if limits.bytes == nativeCandidateByteBudget {
				limits.paged = true
			}
			if limits.paged && limits.bytes < 10<<20 {
				limits.bytes = nativeCandidateByteBudget
			}
			if limits.bytes <= 0 {
				if _, e := r.Peek(1); e == io.EOF {
					break
				}
				return nil, ErrUnsupported
			}
			raw, consumed, err = readCandidateLine(ctx, r, 10<<20, limits.bytes, projection)
			limits.bytes -= consumed
		}
		if len(raw) == 0 && err == io.EOF {
			break
		}
		if err != nil && err != io.EOF {
			return nil, ErrUnsupported
		}
		if consumed > 10<<20 {
			if !json.Valid(projection.out) {
				return nil, ErrUnsupported
			}
			if !ai.CodexProjectedRecord(projection.out) {
				return nil, ErrUnsupported
			}
			raw = projection.out
		}
		if len(raw) == 0 || raw[len(raw)-1] != '\n' {
			return nil, ErrUnsupported
		}
		var rec struct {
			Type      string `json:"type"`
			Timestamp string `json:"timestamp"`
			Payload   struct {
				ID             string          `json:"id"`
				Type           string          `json:"type"`
				Role           string          `json:"role"`
				ParentThreadID string          `json:"parent_thread_id"`
				ForkedFromID   string          `json:"forked_from_id"`
				ThreadSource   string          `json:"thread_source"`
				Source         json.RawMessage `json:"source"`
				TurnID         string          `json:"turn_id"`
			} `json:"payload"`
		}
		if json.Unmarshal(raw, &rec) != nil {
			return nil, ErrUnsupported
		}
		if rec.Type == "session_meta" {
			if rec.Payload.ID != "" {
				session = rec.Payload.ID
			}
			var origin map[string]json.RawMessage
			_ = json.Unmarshal(rec.Payload.Source, &origin)
			if rec.Payload.ParentThreadID != "" || rec.Payload.ForkedFromID != "" || rec.Payload.ThreadSource == "guardian_review" || len(origin["subagent"]) > 0 || len(origin["internal"]) > 0 {
				delegated = true
			}
		}
		if rec.Type == "event_msg" && rec.Payload.TurnID != "" {
			switch rec.Payload.Type {
			case "task_started":
				active = rec.Payload.TurnID
			case "task_complete", "turn_aborted":
				if active == rec.Payload.TurnID {
					active = ""
				}
			}
		}
		if rec.Type == "response_item" && rec.Payload.Type == "message" && rec.Payload.Role == "user" {
			if limits.count >= maxNativeCandidates {
				return nil, ErrUnsupported
			}
			if session == "" || delegated {
				return nil, ErrUnsupported
			}
			if _, e := time.Parse(time.RFC3339Nano, rec.Timestamp); e != nil {
				return nil, ErrUnsupported
			}
			event := attributioncorpus.IdentityEvent(idKey, "codex", native, "line:"+strconv.Itoa(line))
			alias := attributioncorpus.DigestAlias(aliasKey, "E", event)
			// Codex projector uses the byte position at the beginning of the line.
			candidate := nativeCandidate{evidence: store.ScopedID("observation", sourceID, strconv.FormatInt(offset, 10), "message", "user"), logical: nativeAlias(aliasKey, "S", "native_codex_session", session)}
			if active != "" {
				candidate.turn = nativeAlias(aliasKey, "T", "native_codex_turn", session, active)
			}
			if _, exists := result[alias]; exists {
				return nil, ErrMismatch
			}
			result[alias] = candidate
			limits.count++
		}
		offset += consumed
	}
	if delegated {
		return nil, ErrUnsupported
	}
	return result, nil
}
func hermesCandidates(ctx context.Context, s Source, idKey, aliasKey []byte, native, sourceID string, store *activitystore.Store) (map[string]nativeCandidate, error) {
	if s.NativeSessionID == "" {
		return nil, ErrUnsupported
	}
	db, e := openImmutable(s.SourcePath)
	if e != nil {
		return nil, e
	}
	defer db.Close()
	// The collector owns a copied UID at its earliest physical row, even when
	// that row belongs to another compression session. Scan the sealed source
	// in the same order rather than treating a child's copy as new evidence.
	rows, e := db.QueryContext(ctx, `select id,session_id,timestamp,message_uid,role from messages order by id`)
	if e != nil {
		return nil, ErrUnsupported
	}
	defer rows.Close()
	result := map[string]nativeCandidate{}
	seen := map[string]bool{}
	for rows.Next() {
		var id int64
		var sid, role string
		var stamp float64
		var uid sql.NullString
		if rows.Scan(&id, &sid, &stamp, &uid, &role) != nil {
			return nil, ErrUnsupported
		}
		if id <= 0 || role != "user" {
			continue
		}
		if stamp <= 0 || stamp > 253402300799 || math.IsNaN(stamp) || math.IsInf(stamp, 0) {
			return nil, ErrUnsupported
		}
		whole, fraction := math.Modf(stamp)
		ms := time.Unix(int64(whole), int64(fraction*1e9)).UnixMilli()
		event := attributioncorpus.IdentityEvent(idKey, "hermes", native, "row:"+strconv.FormatInt(id, 10))
		alias := attributioncorpus.DigestAlias(aliasKey, "E", event)
		var obs string
		if uid.String != "" {
			obs = store.ScopedID("observation", sourceID, "uid:"+uid.String, "user", strconv.FormatInt(ms, 10))
		} else {
			obs = store.ScopedID("observation", sourceID, sid, "id:"+strconv.FormatInt(id, 10))
		}
		if uid.String != "" {
			if seen[obs] {
				continue
			}
			seen[obs] = true
		}
		if sid != s.NativeSessionID {
			continue
		}
		if prev := result[alias].evidence; prev != "" && prev != obs {
			return nil, ErrMismatch
		}
		result[alias] = nativeCandidate{evidence: obs}
	}
	if rows.Err() != nil {
		return nil, ErrUnsupported
	}
	return result, nil
}
