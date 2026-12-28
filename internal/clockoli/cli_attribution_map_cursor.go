package clockoli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/Clockoli/cli/internal/privatefs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Clockoli/cli/internal/attributionsource"
	"github.com/Clockoli/cli/pkg/ai"
)

type automaticMapCheckpoint struct {
	Index           *ai.CodexIndex               `json:"index,omitempty"`
	Cursor          ai.ClockoliJSONLCursor       `json:"cursor"`
	Native          string                       `json:"native"`
	SessionSeed     string                       `json:"session_seed,omitempty"`
	SeedKnown       bool                         `json:"seed_known,omitempty"`
	IdentityChecked bool                         `json:"identity_checked,omitempty"`
	Verification    ai.ClockoliJSONLVerification `json:"verification,omitempty"`
}

// A physical Claude JSONL source has no single native identity when it
// contains records from multiple sessions. This category carries no IDs.
type automaticUnsupportedNativeLayoutError struct{}

func (automaticUnsupportedNativeLayoutError) Error() string {
	return "unsupported native source layout"
}

var errAutomaticUnsupportedNativeLayout error = automaticUnsupportedNativeLayoutError{}

func automaticMapStatePath(root, key string) string {
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(root, "map-"+hex.EncodeToString(sum[:])+".json")
}

func automaticMapRoot(root string) error {
	if !filepath.IsAbs(root) {
		return errAutomaticSourceMap
	}
	if err := privatefs.Mkdir(root, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return errAutomaticSourceMap
	}
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || privatefs.Perm(root, info) != 0700 {
		return errAutomaticSourceMap
	}
	return nil
}

func mapStateLimit(v any) int64 {
	switch v.(type) {
	case automaticMapCheckpoint, *automaticMapCheckpoint:
		// Locations only. The raw transcript and prompts never enter this file.
		return 8 << 20
	case strategyBacklogCooldown, *strategyBacklogCooldown:
		return 1 << 20
	}
	return 4096
}
func automaticMapLoad(path string, target any) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !info.Mode().IsRegular() || privatefs.Perm(path, info) != 0600 || info.Size() > mapStateLimit(target) {
		return errAutomaticSourceMap
	}
	raw, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(raw, target) != nil {
		return errAutomaticSourceMap
	}
	return nil
}

func automaticMapSave(root, path string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil || int64(len(raw)) > mapStateLimit(value) {
		return errAutomaticSourceMap
	}
	if info, e := os.Lstat(path); e == nil {
		if !info.Mode().IsRegular() || privatefs.Perm(path, info) != 0600 {
			return errAutomaticSourceMap
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return errAutomaticSourceMap
	}
	f, err := os.CreateTemp(root, ".map-*")
	if err != nil {
		return errAutomaticSourceMap
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(raw); err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil || privatefs.Replace(f.Name(), path) != nil {
		return errAutomaticSourceMap
	}
	dir, err := os.Open(root)
	if err != nil {
		return errAutomaticSourceMap
	}
	defer dir.Close()
	if privatefs.SyncDirectory(dir) != nil {
		return errAutomaticSourceMap
	}
	return nil
}

type automaticAgedPosition struct {
	Last     string `json:"last"`
	CutoffNS int64  `json:"cutoff_ns"`
}

type automaticCodexPosition struct {
	Last          string `json:"last"`
	LastModTimeNS int64  `json:"last_mod_time_ns"`
}

// Rotate a single Codex source through the already recent-first ordered
// inventory. The position advances before mapping so an unsupported source
// cannot pin every later file; no partial candidate map is ever published.
func automaticMapSingleCodexRotation(root string, sources []ai.LocalActivitySource) ([]ai.LocalActivitySource, error) {
	if err := automaticMapRoot(root); err != nil {
		return nil, err
	}
	if len(sources) < 2 {
		return sources, nil
	}
	path := automaticMapStatePath(root, "codex-single-rotation")
	var position automaticCodexPosition
	if err := automaticMapLoad(path, &position); err != nil {
		return nil, err
	}
	if (position.Last == "") != (position.LastModTimeNS == 0) {
		return nil, errAutomaticSourceMap
	}
	index := 0
	found := false
	for i, source := range sources {
		if source.Harness+"\x00"+source.Path == position.Last {
			index = (i + 1) % len(sources)
			found = true
			break
		}
	}
	if !found && position.Last != "" {
		// A successfully completed source was filtered before rotation. Use
		// its saved age as the boundary instead of restarting at the newest
		// source, which could starve older files under steady arrivals.
		for i, source := range sources {
			info, err := os.Stat(source.Path)
			if err != nil || !info.Mode().IsRegular() {
				return nil, errAutomaticSourceMap
			}
			mtime := info.ModTime().UnixNano()
			if mtime < position.LastModTimeNS || mtime == position.LastModTimeNS && source.Harness+"\x00"+source.Path > position.Last {
				index = i
				break
			}
		}
	}
	chosen := sources[index]
	info, err := os.Stat(chosen.Path)
	if err != nil || !info.Mode().IsRegular() || info.ModTime().UnixNano() <= 0 {
		return nil, errAutomaticSourceMap
	}
	position.Last = chosen.Harness + "\x00" + chosen.Path
	position.LastModTimeNS = info.ModTime().UnixNano()
	if err := automaticMapSave(root, path, position); err != nil {
		return nil, err
	}
	result := []ai.LocalActivitySource{chosen}
	result = append(result, sources[:index]...)
	return append(result, sources[index+1:]...), nil
}

// Rotate the reserved aged slot within a fixed age cohort by path, not
// index. Sources arriving during a cycle are handled by recent slots and
// cannot endlessly leap ahead of an older unfinished source.
func automaticMapAgedRotation(root string, sources []ai.LocalActivitySource) ([]ai.LocalActivitySource, error) {
	if err := automaticMapRoot(root); err != nil {
		return nil, err
	}
	if len(sources) < 2 {
		return sources, nil
	}
	path := automaticMapStatePath(root, "aged-rotation")
	var position automaticAgedPosition
	if err := automaticMapLoad(path, &position); err != nil {
		return nil, err
	}
	if position.CutoffNS <= 0 {
		position.CutoffNS = time.Now().UTC().UnixNano()
	}
	aged := make([]ai.LocalActivitySource, 0, len(sources))
	for _, source := range sources {
		info, err := os.Stat(source.Path)
		if err != nil {
			return nil, errAutomaticSourceMap
		}
		if info.ModTime().UnixNano() <= position.CutoffNS {
			aged = append(aged, source)
		}
	}
	if len(aged) == 0 {
		position.CutoffNS = time.Now().UTC().UnixNano()
		aged = append(aged, sources...)
	}
	sortSourcesByPath(aged)
	index := 0
	for i, source := range aged {
		if source.Harness+"\x00"+source.Path > position.Last {
			index = i
			break
		}
		if i == len(aged)-1 {
			index = 0
			position.CutoffNS = time.Now().UTC().UnixNano()
		}
	}
	chosen := aged[index]
	position.Last = chosen.Harness + "\x00" + chosen.Path
	if err := automaticMapSave(root, path, position); err != nil {
		return nil, err
	}
	result := []ai.LocalActivitySource{chosen}
	for _, source := range sources {
		if source.Harness != chosen.Harness || source.Path != chosen.Path {
			result = append(result, source)
		}
	}
	return result, nil
}

func sortSourcesByPath(s []ai.LocalActivitySource) {
	sort.Slice(s, func(i, j int) bool {
		return s[i].Harness+"\x00"+s[i].Path < s[j].Harness+"\x00"+s[j].Path
	})
}

func automaticMapCheckpointValid(harness string, checkpoint automaticMapCheckpoint) bool {
	cursor := checkpoint.Cursor
	if cursor.Offset < 0 || cursor.SourceSize < 0 || cursor.Offset > cursor.SourceSize ||
		(cursor.Offset > 0 && len(cursor.PrefixSHA256) != 64) {
		return false
	}
	if len(checkpoint.Native) > 256 || strings.ContainsRune(checkpoint.Native, 0) ||
		len(checkpoint.SessionSeed) > 256 || strings.ContainsRune(checkpoint.SessionSeed, 0) {
		return false
	}
	if (!checkpoint.SeedKnown && checkpoint.SessionSeed != "") || (cursor.Offset == 0 && checkpoint.SeedKnown) {
		return false
	}
	if harness == "claude" && checkpoint.IdentityChecked && cursor.Offset > 0 && !checkpoint.SeedKnown {
		return false
	}
	return harness != "claude" || checkpoint.Native == "" || !checkpoint.SeedKnown || checkpoint.SessionSeed == checkpoint.Native
}

// One native reader batch per source per invocation. No prefix is ever
// published to the provider: only a stable, complete reader return can map.
func automaticMapReadIncrement(ctx context.Context, root string, source ai.LocalActivitySource, info os.FileInfo, remaining *int64) (attributionsource.Entry, bool, error) {
	var empty attributionsource.Entry
	if err := automaticMapRoot(root); err != nil {
		return empty, false, err
	}
	path := automaticMapStatePath(root, source.Harness+"\x00"+source.Path)
	var checkpoint automaticMapCheckpoint
	if err := automaticMapLoad(path, &checkpoint); err != nil {
		return empty, false, err
	}
	cursor := checkpoint.Cursor
	if !automaticMapCheckpointValid(source.Harness, checkpoint) {
		return empty, false, errAutomaticSourceMap
	}
	// Old map checkpoints authenticated bytes, but never checked physical
	// mixed IDs. Rebuild only this map's Claude identity from zero.
	if source.Harness == "claude" && cursor.Offset > 0 && !checkpoint.IdentityChecked {
		checkpoint = automaticMapCheckpoint{}
		cursor = ai.ClockoliJSONLCursor{}
		if err := automaticMapSave(root, path, checkpoint); err != nil {
			return empty, false, err
		}
	}
	// The same owner-private key creation/check used by attribution sync is
	// stable across process restarts. Never persist its bytes in the map JSON.
	keyPath := filepath.Join(root, "verification.key")
	if err := attributionPrivateKey(keyPath); err != nil {
		return empty, false, errAutomaticSourceMap
	}
	key, err := os.ReadFile(keyPath)
	if err != nil || len(key) != 32 {
		return empty, false, errAutomaticSourceMap
	}
	if source.Harness == "codex" && cursor.Offset > 0 && !checkpoint.Index.Valid(source.Path, checkpoint.Native, cursor, key) {
		// Upgrade pre-index checkpoints once. Never trust unsealed offsets.
		checkpoint = automaticMapCheckpoint{}
		cursor = ai.ClockoliJSONLCursor{}
	}
	proof := checkpoint.Verification
	verified := false
	// A shorter physical source cannot contain the committed prefix. This is
	// definitive truncation, unlike a transient proof read failure.
	if info.Size() < cursor.Offset {
		cursor = ai.ClockoliJSONLCursor{}
		proof = ai.ClockoliJSONLVerification{}
		checkpoint = automaticMapCheckpoint{}
		if err := automaticMapSave(root, path, checkpoint); err != nil {
			return empty, false, err
		}
	}
	// A changed version, bad MAC or changed digest invalidates the entire
	// generation (including its native identity), never just the hash state.
	// On unsupported platforms the strict reader remains the only fallback.
	if *remaining > 0 {
		chunk := *remaining / 2
		if chunk > 32<<20 {
			chunk = 32 << 20
		}
		if chunk > 0 {
			next, done, verifyErr := ai.VerifyClockoliJSONLPrefixChunk(ctx, source.Path, cursor, proof, key, chunk)
			if errors.Is(verifyErr, ai.ErrClockoliJSONLVerificationStale) {
				// An append changes the physical version but need not change
				// the committed prefix. Reverify that exact old cursor in
				// bounded chunks before parsing only the appended records.
				proof = ai.ClockoliJSONLVerification{}
				next, done, verifyErr = ai.VerifyClockoliJSONLPrefixChunk(ctx, source.Path, cursor, proof, key, chunk)
			}
			if verifyErr == nil {
				cost := next.Offset - proof.Offset
				if cost < 0 {
					return empty, false, errAutomaticSourceMap
				}
				*remaining -= 2 * cost
				proof = next
				verified = done
				if !done {
					checkpoint.Verification = proof
					if err := automaticMapSave(root, path, checkpoint); err != nil {
						return empty, false, err
					}
					return empty, true, nil
				}
			} else if errors.Is(verifyErr, ai.ErrClockoliJSONLVerificationUnavailable) {
				// Unsupported change clocks cannot use a physical proof;
				// preserve the cursor for the strict reader's full prefix
				// validation rather than restarting it on every call.
				proof = ai.ClockoliJSONLVerification{}
			} else if errors.Is(verifyErr, ai.ErrClockoliJSONLVerificationInvalid) || errors.Is(verifyErr, ai.ErrClockoliJSONLPrefixMismatch) {
				// Invalid authentication or a rewritten prefix is definitive:
				// replay from zero, never inherit the old lineage.
				cursor = ai.ClockoliJSONLCursor{}
				proof = ai.ClockoliJSONLVerification{}
				checkpoint = automaticMapCheckpoint{}
				if err := automaticMapSave(root, path, checkpoint); err != nil {
					return empty, false, err
				}
			} else if errors.Is(verifyErr, context.DeadlineExceeded) {
				return empty, false, verifyErr
			} else {
				// Transient I/O or cancellation does not invalidate the
				// committed generation, and must not publish an old identity.
				return empty, false, errAutomaticSourceMap
			}
		}
	}
	// Reader validates a full prefix and rechecks its accepted bytes. Respect
	// the bounded per-invocation work allowance, rather than charging 4*size
	// for each resumed batch. A prefix beyond this allowance is deferred.
	prefix := cursor.Offset
	pending := info.Size() - cursor.Offset
	if pending < 0 {
		prefix, pending = 0, info.Size() // truncation: reader will reset
	}
	if pending > 32<<20 {
		pending = 32 << 20
	}
	if pending == 0 {
		// An unchanged complete source still needs one EOF-confirming reader
		// call before its native identity can enter a new source map.
		pending = 1
	}
	seededClaude := source.Harness == "claude" && cursor.Offset > 0 && checkpoint.SeedKnown
	if verified && (source.Harness == "codex" || seededClaude || cursor.Offset == 0) {
		prefix = 0
		// The verified adapters accept a caller-sized new-byte allowance.
		// Reserve the same conservative fourfold charge, but do not let a
		// fixed 32 MiB reader batch prevent a fresh source from starting.
		if capacity := (*remaining - 2*prefix) / 4; pending > capacity {
			pending = capacity
		}
	}
	if prefix > *remaining/2 || pending <= 0 || pending > (*remaining-2*prefix)/4 {
		if proof != checkpoint.Verification {
			checkpoint.Verification = proof
			if err := automaticMapSave(root, path, checkpoint); err != nil {
				return empty, false, err
			}
		}
		return empty, true, nil
	}
	*remaining -= 2*prefix + 4*pending
	var read ai.LocalActivityRead
	index := checkpoint.Index
	if source.Harness == "codex" {
		if index == nil || cursor.Offset == 0 {
			index = &ai.CodexIndex{}
		}
		ctx = ai.CaptureCodexIndex(ctx, index)
	}
	err = nil
	if source.Harness == "codex" {
		if verified {
			read, err = ai.ReadLocalCodexSourceVerifiedWithBudget(ctx, source, cursor, proof, key, pending)
		} else {
			read, err = ai.ReadLocalCodexSource(ctx, source, cursor)
		}
	} else {
		if verified {
			read, err = ai.ReadLocalClaudeSourceVerifiedWithKnownSessionSeedAndBudget(ctx, source, cursor, proof, key, checkpoint.SessionSeed, checkpoint.SeedKnown, pending)
		} else {
			read, err = ai.ReadLocalClaudeSource(ctx, source, cursor)
		}
	}
	if err != nil && !errors.Is(err, ai.ErrClockoliJSONLBudget) {
		if errors.Is(err, context.DeadlineExceeded) {
			return empty, false, err
		}
		return empty, false, errAutomaticSourceMap
	}
	if ctx.Err() != nil {
		return empty, false, ctx.Err()
	}
	if err != nil && !read.Partial {
		return empty, false, errAutomaticSourceMap
	}
	native := checkpoint.Native
	seed, seedKnown := checkpoint.SessionSeed, checkpoint.SeedKnown
	if read.Reset {
		native, seed, seedKnown = "", "", false
	}
	if source.Harness == "claude" {
		if read.Cursor.Offset > 0 && !read.SessionSeedKnown {
			return empty, false, errAutomaticSourceMap
		}
		if read.MixedNativeIDs {
			return empty, false, errAutomaticUnsupportedNativeLayout
		}
		seed, seedKnown = read.SessionSeed, read.SessionSeedKnown
		if len(seed) > 256 || strings.ContainsRune(seed, 0) {
			return empty, false, errAutomaticSourceMap
		}
	}
	for _, record := range read.Records {
		if record.SessionID == "" || len(record.SessionID) > 256 || strings.ContainsRune(record.SessionID, 0) {
			return empty, false, errAutomaticSourceMap
		}
		if native != "" && record.SessionID != native {
			if source.Harness == "claude" {
				return empty, false, errAutomaticUnsupportedNativeLayout
			}
			return empty, false, errAutomaticSourceMap
		}
		native = record.SessionID
	}
	if source.Harness == "claude" && native != "" && seed != "" && seed != native {
		return empty, false, errAutomaticUnsupportedNativeLayout
	}
	if read.Cursor.Offset < 0 || (read.Partial && read.Cursor.Offset <= cursor.Offset && !read.Reset) {
		return empty, false, errAutomaticSourceMap
	}
	if read.Reset && read.Partial && read.Cursor.Offset == 0 {
		return empty, false, errAutomaticSourceMap
	}
	if index != nil {
		index.Seal(source.Path, native, read.Cursor, key)
	}
	if read.Cursor.PrefixSHA256 != "" && (read.Cursor != cursor || native != checkpoint.Native || seed != checkpoint.SessionSeed || seedKnown != checkpoint.SeedKnown || proof != checkpoint.Verification || (source.Harness == "claude" && !checkpoint.IdentityChecked)) {
		newProof := read.Verification
		if newProof == (ai.ClockoliJSONLVerification{}) && read.Cursor == cursor {
			newProof = proof
		}
		if err := automaticMapSave(root, path, automaticMapCheckpoint{Index: index, Cursor: read.Cursor, Native: native, SessionSeed: seed, SeedKnown: seedKnown, Verification: newProof, IdentityChecked: source.Harness == "claude"}); err != nil {
			return empty, false, err
		}
	}
	if read.Partial || native == "" {
		return empty, true, nil
	}
	if strings.ContainsRune(native, 0) {
		return empty, false, errAutomaticSourceMap
	}
	if index != nil {
		v := read.Verification
		if v.Version == "" && read.Cursor == cursor {
			v = proof
		}
		index.Activate(source.Path, native, read.Cursor, v, key)
	}
	return attributionsource.Entry{Agent: source.Harness, SourcePath: source.Path, NativeSessionID: native}, false, nil
}
