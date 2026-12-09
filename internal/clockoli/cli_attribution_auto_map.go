package clockoli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/Clockoli/cli/internal/attributionopencode"
	"github.com/Clockoli/cli/internal/attributionsource"
	"github.com/Clockoli/cli/pkg/ai"
)

const (
	automaticSourceMapLimit           = 2048
	automaticSourceMapDeadline        = 30 * time.Second
	automaticSourceMapWorkLimit int64 = 1024 * 1024 * 1024
)

var errAutomaticSourceMap = errors.New("automatic source map incomplete")

// automaticAttributionSourceMap selects only native discovered Codex/Claude
// transcripts. An optional already sealed Hermes snapshot supplies session IDs.
// The map is private input to preparation, never a public source report.
// Legacy JSON fallback cannot prove a direct-user native part join.
func automaticAttributionSourceMap(ctx context.Context, hermesState string) (map[string]attributionsource.Entry, error) {
	ctx, cancel := context.WithTimeout(ctx, automaticSourceMapDeadline)
	defer cancel()
	return automaticAttributionSourceMapWithBudget(ctx, hermesState, automaticSourceMapWorkLimit)
}

// Charge a conservative multiple of source size before each read: resumed
// reads re-scan prefixes. The budget argument is a deterministic test seam.
func automaticAttributionSourceMapWithBudget(ctx context.Context, hermesState string, remaining int64) (map[string]attributionsource.Entry, error) {
	if remaining <= 0 || ctx.Err() != nil {
		return nil, errAutomaticSourceMap
	}
	codex, err := ai.LocalCodexSources(ctx)
	if err != nil {
		return nil, errAutomaticSourceMap
	}
	claude, err := ai.LocalClaudeSources(ctx)
	if err != nil {
		return nil, errAutomaticSourceMap
	}
	if ctx.Err() != nil {
		return nil, errAutomaticSourceMap
	}
	sources := append(codex, claude...)
	if len(sources) > automaticSourceMapLimit {
		return nil, errAutomaticSourceMap
	}
	sort.Slice(sources, func(i, j int) bool {
		if sources[i].Harness != sources[j].Harness {
			return sources[i].Harness < sources[j].Harness
		}
		return sources[i].Path < sources[j].Path
	})
	out := make(map[string]attributionsource.Entry, len(sources))
	unique := make([]os.FileInfo, 0, len(sources))
	for _, source := range sources {
		if ctx.Err() != nil || (source.Harness != "codex" && source.Harness != "claude") || source.Type != "jsonl" || !filepath.IsAbs(source.Path) {
			return nil, errAutomaticSourceMap
		}
		info, err := os.Stat(source.Path)
		if err != nil || !info.Mode().IsRegular() {
			return nil, errAutomaticSourceMap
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
		var cursor ai.ClockoliJSONLCursor
		native := ""
		for {
			// A read can reconstruct and hash its prefix, read the body,
			// and recheck metadata. Charge all four passes before opening.
			if ctx.Err() != nil || info.Size() < 0 || info.Size() > remaining/4 {
				return nil, errAutomaticSourceMap
			}
			remaining -= 4 * info.Size()
			var read ai.LocalActivityRead
			if source.Harness == "codex" {
				read, err = ai.ReadLocalCodexSource(ctx, source, cursor)
			} else {
				read, err = ai.ReadLocalClaudeSource(ctx, source, cursor)
			}
			if err != nil && !errors.Is(err, ai.ErrClockoliJSONLBudget) {
				return nil, errAutomaticSourceMap
			}
			if read.Reset || (!read.Partial && err != nil) {
				return nil, errAutomaticSourceMap
			}
			for _, r := range read.Records {
				if r.SessionID == "" || (native != "" && r.SessionID != native) {
					return nil, errAutomaticSourceMap
				}
				native = r.SessionID
			}
			if !read.Partial {
				break
			}
			if read.Cursor.Offset <= cursor.Offset {
				return nil, errAutomaticSourceMap
			}
			cursor = read.Cursor
		}
		// A metadata-only file has no collector-backed native identity. Do not
		// guess it from the filename or fabricate a session identifier.
		if native == "" {
			return nil, errAutomaticSourceMap
		}
		alias := automaticSourceAlias(source.Harness, source.Path)
		if _, exists := out[alias]; exists {
			return nil, errAutomaticSourceMap
		}
		out[alias] = attributionsource.Entry{Agent: source.Harness, SourcePath: source.Path, NativeSessionID: native}
	}
	legacy, err := ai.LocalOpenCodeFileSources(ctx)
	if err != nil || len(legacy) != 0 {
		return nil, errAutomaticSourceMap
	}
	openCode, err := ai.LocalOpenCodeSQLiteSources(ctx)
	if err != nil || len(openCode) > automaticSourceMapLimit {
		return nil, errAutomaticSourceMap
	}
	for _, source := range openCode {
		if source.Harness != "opencode" || source.Type != "sqlite" || !filepath.IsAbs(source.Path) || ctx.Err() != nil {
			return nil, errAutomaticSourceMap
		}
		info, statErr := os.Stat(source.Path)
		if statErr != nil || !info.Mode().IsRegular() || info.Size() < 0 || info.Size() > remaining/4 {
			return nil, errAutomaticSourceMap
		}
		remaining -= 4 * info.Size()
		snapshot, readErr := attributionopencode.Read(ctx, source.Path)
		if readErr != nil {
			return nil, errAutomaticSourceMap
		}
		ids := make([]string, 0, len(snapshot.Sessions))
		for id := range snapshot.Sessions {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			if len(out) >= automaticSourceMapLimit || id == "" || len(id) > 256 {
				return nil, errAutomaticSourceMap
			}
			alias := automaticSourceAlias("opencode", source.Path+"\x00"+id)
			if _, exists := out[alias]; exists {
				return nil, errAutomaticSourceMap
			}
			out[alias] = attributionsource.Entry{Agent: "opencode", SourcePath: source.Path, NativeSessionID: id}
		}
	}
	if hermesState != "" {
		if !filepath.IsAbs(hermesState) || ai.CheckHermesSourceSealed(hermesState) != nil {
			return nil, errAutomaticSourceMap
		}
		info, statErr := os.Stat(hermesState)
		if statErr != nil || !info.Mode().IsRegular() || info.Size() < 0 || info.Size() > remaining/4 || ctx.Err() != nil {
			return nil, errAutomaticSourceMap
		}
		remaining -= 4 * info.Size()
		err = ai.StreamLocalHermesSnapshot(ctx, hermesState, nil, func(page []ai.LocalHermesSessionRow) error {
			for _, r := range page {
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
			return nil, errAutomaticSourceMap
		}
	}
	if ctx.Err() != nil {
		return nil, errAutomaticSourceMap
	}
	return out, nil
}

func automaticSourceAlias(agent, identity string) string {
	sum := sha256.Sum256([]byte(agent + "\x00" + identity))
	return "S" + hex.EncodeToString(sum[:16])
}
