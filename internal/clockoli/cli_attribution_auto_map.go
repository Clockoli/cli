package clockoli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Clockoli/cli/internal/attributionopencode"
	"github.com/Clockoli/cli/internal/attributionsource"
	"github.com/Clockoli/cli/pkg/ai"
)

const (
	automaticSourceMapLimit           = 2048
	automaticSourceMapDeadline        = 30 * time.Second
	automaticSourceMapWorkLimit int64 = 1024 * 1024 * 1024
	// Native candidate mapping currently verifies one whole JSONL source
	// within 64 MiB. Defer a larger file before it enters a frozen batch;
	// retain its collector cursor and retry when the mapper can page it.
	automaticNativeMappingSourceLimit int64 = 64 << 20
)

var errAutomaticSourceMap = errors.New("automatic source map incomplete")

// One Claude native session can appear in several physical files. The port
// requires unique session ownership, so defer every colliding file rather than
// choosing a winner or silently dropping evidence from another file.
func automaticDeferDuplicateClaudeNative(out map[string]attributionsource.Entry, validated map[string]os.FileInfo) int {
	counts := map[string]int{}
	for _, entry := range out {
		if entry.Agent == "claude" {
			counts[entry.NativeSessionID]++
		}
	}
	deferred := 0
	for alias, entry := range out {
		if entry.Agent == "claude" && counts[entry.NativeSessionID] > 1 {
			delete(out, alias)
			delete(validated, alias)
			deferred++
		}
	}
	return deferred
}

// automaticAttributionSourceMap selects only native discovered Codex/Claude
// transcripts. An optional already sealed Hermes snapshot supplies session IDs.
// The map is private input to preparation, never a public source report.
// Legacy JSON fallback cannot prove a direct-user native part join.
func automaticAttributionSourceMap(ctx context.Context, hermesState string) (map[string]attributionsource.Entry, error) {
	ctx, cancel := context.WithTimeout(ctx, automaticSourceMapDeadline)
	defer cancel()
	return automaticAttributionSourceMapWithBudget(ctx, hermesState, automaticSourceMapWorkLimit)
}

// JSONL reads charge a conservative multiple of source size: resumed reads
// re-scan prefixes. SQLite readers bound projected native rows independently
// of physical file size. The budget argument is a deterministic test seam.
func automaticAttributionSourceMapWithBudget(ctx context.Context, hermesState string, remaining int64) (map[string]attributionsource.Entry, error) {
	out, _, err := automaticSelectedSourceMap(ctx, hermesState, remaining, nil, 0)
	return out, err
}

// A selected sync admits a deterministic prefix of complete harnesses. Budget
// deferrals are not deletions; the strict map above still rejects exhaustion.
func automaticSelectedSourceMap(ctx context.Context, hermesState string, remaining int64, selected map[string]bool, limit int) (map[string]attributionsource.Entry, int, error) {
	return automaticSelectedSourceMapPaths(ctx, hermesState, remaining, selected, limit, nil, 0)
}

func automaticSelectedSourceMapPaths(ctx context.Context, hermesState string, remaining int64, selected map[string]bool, limit int, allowed map[string]bool, shift int) (map[string]attributionsource.Entry, int, error) {
	return automaticSelectedSourceMapProgress(ctx, hermesState, remaining, selected, limit, allowed, shift, nil)
}

func automaticSelectedSourceMapProgress(ctx context.Context, hermesState string, remaining int64, selected map[string]bool, limit int, allowed map[string]bool, shift int, done func(attributionsource.Entry) (bool, error)) (map[string]attributionsource.Entry, int, error) {
	return automaticSelectedSourceMapCursorProgress(ctx, hermesState, remaining, selected, limit, allowed, shift, done, "")
}

// root is an owner-private matching-progress directory. The legacy entry
// point above has no private root and cannot persist partial source reads.
func automaticSelectedSourceMapCursorProgress(ctx context.Context, hermesState string, remaining int64, selected map[string]bool, limit int, allowed map[string]bool, shift int, done func(attributionsource.Entry) (bool, error), root string, bounds ...string) (map[string]attributionsource.Entry, int, error) {
	deferred := 0
	if remaining <= 0 || ctx.Err() != nil {
		return nil, 0, errAutomaticSourceMap
	}
	var codex, claude []ai.LocalActivitySource
	var err error
	if selected == nil || selected["codex"] {
		codex, err = ai.LocalCodexSources(ctx)
		if err != nil {
			return nil, 0, errAutomaticSourceMap
		}
	}
	if selected == nil || selected["claude"] {
		claude, err = ai.LocalClaudeSources(ctx)
		if err != nil {
			return nil, 0, errAutomaticSourceMap
		}
	}
	if ctx.Err() != nil {
		return nil, 0, errAutomaticSourceMap
	}
	sources := append(codex, claude...)
	if selected != nil {
		filtered := sources[:0]
		for _, source := range sources {
			if selected[source.Harness] {
				filtered = append(filtered, source)
			}
		}
		sources = filtered
	}
	if len(sources) > automaticSourceMapLimit {
		return nil, 0, errAutomaticSourceMap
	}
	sort.Slice(sources, func(i, j int) bool {
		if sources[i].Harness != sources[j].Harness {
			return sources[i].Harness < sources[j].Harness
		}
		return sources[i].Path < sources[j].Path
	})
	if done != nil {
		if root != "" && limit > 0 {
			unfinished := sources[:0]
			for _, source := range sources {
				if allowed != nil && !allowed[source.Harness+"\x00"+source.Path] {
					continue
				}
				finished, e := done(attributionsource.Entry{Agent: source.Harness, SourcePath: source.Path})
				if e != nil {
					return nil, 0, errAutomaticSourceMap
				}
				if !finished {
					unfinished = append(unfinished, source)
				}
			}
			sources = unfinished
		}
		// Reserve the first slot for the oldest unfinished source; give the
		// remaining slots to recent work. Finished sources are filtered after
		// their native identity is validated below.
		sort.SliceStable(sources, func(i, j int) bool {
			a, ea := os.Stat(sources[i].Path)
			b, eb := os.Stat(sources[j].Path)
			if ea != nil || eb != nil {
				return sources[i].Path < sources[j].Path
			}
			if a.ModTime().Equal(b.ModTime()) {
				return sources[i].Path < sources[j].Path
			}
			return a.ModTime().After(b.ModTime())
		})
		if root != "" && limit > 0 {
			var e error
			if limit == 1 && len(selected) == 1 && selected["codex"] {
				// Each selected file is mapped alone. Move to the next current
				// source even when the previous one remains unsupported; the
				// existing completion markers remove successfully finished files.
				sources, e = automaticMapSingleCodexRotation(root, sources)
			} else {
				sources, e = automaticMapAgedRotation(root, sources)
			}
			if e != nil {
				return nil, 0, errAutomaticSourceMap
			}
		} else if len(sources) > 1 {
			oldest := sources[len(sources)-1]
			sources = append([]ai.LocalActivitySource{oldest}, sources[:len(sources)-1]...)
		}
	} else if limit > 0 && len(sources) > 0 {
		start := shift % len(sources)
		if start < 0 {
			return nil, 0, errAutomaticSourceMap
		}
		sources = append(sources[start:], sources[:start]...)
	}
	out := make(map[string]attributionsource.Entry, len(sources))
	validated := make(map[string]os.FileInfo)
	remainingSources := len(sources)
	// Only cursor-backed normal syncs may retain a verified EOF on deadline.
	// The rest of the inventory is deferred, never claimed complete.
	deadlineSelection := func() (map[string]attributionsource.Entry, int, error) {
		if root == "" || limit <= 0 || allowed == nil || !errors.Is(ctx.Err(), context.DeadlineExceeded) || len(out) == 0 {
			return nil, 0, errAutomaticSourceMap
		}
		for alias, entry := range out {
			original, ok := validated[alias]
			if !ok {
				return nil, 0, errAutomaticSourceMap
			}
			current, e := os.Stat(entry.SourcePath)
			if e != nil || !current.Mode().IsRegular() || !os.SameFile(original, current) || current.Size() != original.Size() || !current.ModTime().Equal(original.ModTime()) {
				return nil, 0, errAutomaticSourceMap
			}
		}
		pending := deferred + remainingSources + automaticDeferDuplicateClaudeNative(out, validated)
		for key := range allowed {
			if (selected["opencode"] && strings.HasPrefix(key, "opencode\x00")) || (selected["hermes"] && strings.HasPrefix(key, "hermes\x00")) {
				// A SQLite source can contain zero or many unfinished sessions.
				// Deadline precludes counting them; never claim an exact total.
				return out, -1, nil
			}
		}
		if pending == 0 {
			// All discovered JSONL entries were visited, but the deadline
			// cannot certify the remaining native discovery as exhaustive.
			return out, -1, nil
		}
		return out, pending, nil
	}
	unique := make([]os.FileInfo, 0, len(sources))
	attemptedSingleCodex := 0
	for i, source := range sources {
		remainingSources = 0
		for _, candidate := range sources[i:] {
			if allowed == nil || allowed[candidate.Harness+"\x00"+candidate.Path] {
				remainingSources++
			}
		}
		if allowed != nil && !allowed[source.Harness+"\x00"+source.Path] {
			continue
		}
		if done != nil {
			finished, e := done(attributionsource.Entry{Agent: source.Harness, SourcePath: source.Path})
			if e != nil {
				return nil, 0, errAutomaticSourceMap
			}
			if finished {
				continue
			}
		}
		if limit > 0 && (len(out) >= limit || root != "" && limit == 1 && len(selected) == 1 && selected["codex"] && attemptedSingleCodex != 0) {
			deferred++
			continue
		}
		if limit > 0 {
			info, e := os.Stat(source.Path)
			if e != nil || !info.Mode().IsRegular() {
				return nil, 0, errAutomaticSourceMap
			}
			if root == "" && (info.Size() > remaining/4 || info.Size() > 1<<20) {
				deferred++
				continue
			}
		}
		if (source.Harness != "codex" && source.Harness != "claude") || source.Type != "jsonl" || !filepath.IsAbs(source.Path) {
			return nil, 0, errAutomaticSourceMap
		}
		if ctx.Err() != nil {
			return deadlineSelection()
		}
		info, err := os.Stat(source.Path)
		if err != nil || !info.Mode().IsRegular() {
			return nil, 0, errAutomaticSourceMap
		}
		if root != "" && limit > 0 && info.Size() > automaticNativeMappingSourceLimit {
			deferred++
			continue
		}
		duplicate := false
		for _, other := range unique {
			if os.SameFile(info, other) {
				duplicate = true
				break
			}
		}
		if duplicate {
			continue
		}
		unique = append(unique, info)
		if root != "" && limit > 0 {
			if limit == 1 && len(selected) == 1 && selected["codex"] {
				attemptedSingleCodex++
			}
			entry, partial, e := automaticMapReadIncrement(ctx, root, source, info, &remaining)
			// A single isolated Codex file can need a second 32 MiB page
			// and an extra proof page. Stay inside the original byte/deadline
			// budgets, and only admit a verified complete EOF.
			if len(allowed) == 1 && source.Harness == "codex" && limit == 1 && len(bounds) == 2 && remaining > 32<<20 {
				for page := 1; page < 4 && partial && e == nil && remaining > 0 && ctx.Err() == nil; page++ {
					before := remaining
					entry, partial, e = automaticMapReadIncrement(ctx, root, source, info, &remaining)
					if remaining >= before {
						break
					}
				}
			}
			if e != nil {
				if errors.Is(e, context.DeadlineExceeded) {
					return deadlineSelection()
				}
				if source.Harness == "claude" && errors.Is(e, errAutomaticUnsupportedNativeLayout) {
					deferred++
					continue
				}
				return nil, 0, errAutomaticSourceMap
			}
			if partial {
				deferred++
				continue
			}
			alias := automaticSourceAlias(source.Harness, source.Path)
			if _, exists := out[alias]; exists {
				return nil, 0, errAutomaticSourceMap
			}
			out[alias] = entry
			validated[alias] = info
			continue
		}
		var cursor ai.ClockoliJSONLCursor
		native := ""
		for {
			// A read can reconstruct and hash its prefix, read the body,
			// and recheck metadata. Charge all four passes before opening.
			if ctx.Err() != nil || info.Size() < 0 || info.Size() > remaining/4 {
				return nil, 0, errAutomaticSourceMap
			}
			remaining -= 4 * info.Size()
			var read ai.LocalActivityRead
			if source.Harness == "codex" {
				read, err = ai.ReadLocalCodexSource(ctx, source, cursor)
			} else {
				read, err = ai.ReadLocalClaudeSource(ctx, source, cursor)
			}
			if err != nil && !errors.Is(err, ai.ErrClockoliJSONLBudget) {
				return nil, 0, errAutomaticSourceMap
			}
			if read.Reset || (!read.Partial && err != nil) {
				return nil, 0, errAutomaticSourceMap
			}
			if source.Harness == "claude" && read.MixedNativeIDs {
				return nil, 0, errAutomaticSourceMap
			}
			for _, r := range read.Records {
				if r.SessionID == "" || (native != "" && r.SessionID != native) {
					return nil, 0, errAutomaticSourceMap
				}
				native = r.SessionID
			}
			if !read.Partial {
				break
			}
			if read.Cursor.Offset <= cursor.Offset {
				return nil, 0, errAutomaticSourceMap
			}
			cursor = read.Cursor
		}
		// A metadata-only file has no collector-backed native identity. Do not
		// guess it from the filename or fabricate a session identifier.
		if native == "" {
			if limit > 0 {
				deferred++
				continue
			}
			return nil, 0, errAutomaticSourceMap
		}
		alias := automaticSourceAlias(source.Harness, source.Path)
		if _, exists := out[alias]; exists {
			return nil, 0, errAutomaticSourceMap
		}
		out[alias] = attributionsource.Entry{Agent: source.Harness, SourcePath: source.Path, NativeSessionID: native}
	}
	remainingSources = 0
	if duplicates := automaticDeferDuplicateClaudeNative(out, validated); duplicates != 0 {
		if root == "" || limit <= 0 {
			return nil, 0, errAutomaticSourceMap
		}
		deferred += duplicates
	}
	if ctx.Err() != nil {
		return deadlineSelection()
	}
	if selected == nil || selected["opencode"] {
		legacy, err := ai.LocalOpenCodeFileSources(ctx)
		if err != nil || len(legacy) != 0 {
			return nil, 0, errAutomaticSourceMap
		}
		openCode, err := ai.LocalOpenCodeSQLiteSources(ctx)
		if err != nil || len(openCode) > automaticSourceMapLimit {
			return nil, 0, errAutomaticSourceMap
		}
		sort.Slice(openCode, func(i, j int) bool { return openCode[i].Path < openCode[j].Path })
		for _, source := range openCode {
			if allowed != nil && !allowed[source.Harness+"\x00"+source.Path] {
				continue
			}
			if limit > 0 && len(out) >= limit {
				deferred++
				continue
			}
			if limit > 0 {
				info, e := os.Stat(source.Path)
				if e != nil || !info.Mode().IsRegular() {
					return nil, 0, errAutomaticSourceMap
				}
			}
			if source.Harness != "opencode" || source.Type != "sqlite" || !filepath.IsAbs(source.Path) || ctx.Err() != nil {
				return nil, 0, errAutomaticSourceMap
			}
			info, statErr := os.Stat(source.Path)
			if statErr != nil || !info.Mode().IsRegular() || info.Size() < 0 {
				return nil, 0, errAutomaticSourceMap
			}
			// The pinned native reader bounds projected metadata and selected text.
			// SQLite's main file can contain unrelated pages, so charging its entire
			// physical size permanently defers otherwise readable observations.
			var from, to string
			if len(bounds) == 2 {
				from, to = bounds[0], bounds[1]
			}
			snapshot, readErr := attributionopencode.ReadWindow(ctx, source.Path, from, to)
			if readErr != nil {
				return nil, 0, errAutomaticSourceMap
			}
			ids := make([]string, 0, len(snapshot.Sessions))
			for id := range snapshot.Sessions {
				ids = append(ids, id)
			}
			sort.Strings(ids)
			for _, id := range ids {
				entry := attributionsource.Entry{Agent: "opencode", SourcePath: source.Path, NativeSessionID: id}
				if done != nil {
					finished, e := done(entry)
					if e != nil {
						return nil, 0, errAutomaticSourceMap
					}
					if finished {
						continue
					}
				}
				if limit > 0 && len(out) >= limit {
					deferred++
					continue
				}
				if len(out) >= automaticSourceMapLimit || id == "" || len(id) > 256 {
					return nil, 0, errAutomaticSourceMap
				}
				alias := automaticSourceAlias("opencode", source.Path+"\x00"+id)
				if _, exists := out[alias]; exists {
					return nil, 0, errAutomaticSourceMap
				}
				out[alias] = attributionsource.Entry{Agent: "opencode", SourcePath: source.Path, NativeSessionID: id}
			}
		}
	}
	if hermesState != "" && (selected == nil || selected["hermes"]) {
		if !filepath.IsAbs(hermesState) || ai.CheckHermesSourceSealed(hermesState) != nil {
			return nil, 0, errAutomaticSourceMap
		}
		info, statErr := os.Stat(hermesState)
		if statErr != nil || !info.Mode().IsRegular() || info.Size() < 0 || ctx.Err() != nil {
			return nil, 0, errAutomaticSourceMap
		}
		if selected != nil && limit > 0 && len(out) >= limit {
			return out, deferred + 1, nil
		}
		// StreamLocalHermesSnapshot projects bounded native pages. A byte cap on
		// the sealed file would exclude unrelated SQLite pages indefinitely.
		err = ai.StreamLocalHermesSnapshot(ctx, hermesState, nil, func(page []ai.LocalHermesSessionRow) error {
			for _, r := range page {
				entry := attributionsource.Entry{Agent: "hermes", NativeSessionID: r.ID}
				if done != nil {
					finished, e := done(entry)
					if e != nil {
						return errAutomaticSourceMap
					}
					if finished {
						continue
					}
				}
				if limit > 0 && len(out) >= limit {
					deferred++
					continue
				}
				if len(out) >= automaticSourceMapLimit || r.ID == "" || len(r.ID) > 256 {
					return errAutomaticSourceMap
				}
				alias := automaticSourceAlias("hermes", r.ID)
				if _, exists := out[alias]; exists {
					return errAutomaticSourceMap
				}
				out[alias] = attributionsource.Entry{Agent: "hermes", NativeSessionID: r.ID}
			}
			return nil
		})
		if err != nil {
			return nil, 0, errAutomaticSourceMap
		}
	}
	if ctx.Err() != nil {
		return nil, 0, errAutomaticSourceMap
	}
	return out, deferred, nil
}

func automaticSourceAlias(agent, identity string) string {
	sum := sha256.Sum256([]byte(agent + "\x00" + identity))
	return "S" + hex.EncodeToString(sum[:16])
}
