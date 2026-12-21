package clockoli

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/clockolitime"
	"github.com/Clockoli/cli/pkg/ai"
)

// Local mapping has no catalog dependency. Use otherwise idle bridge time
// for large changed inputs. Join before selection so normal publication
// still verifies each file, checks authorization and owns its map exclusively.
func awaitWithLocalMapping(ctx context.Context, root string) (clockolitime.TransportSnapshot, error) {
	local, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	done := make(chan int, 1)
	go func() {
		select {
		case <-local.Done():
			done <- 0
		case <-time.After(time.Second):
			done <- advanceLargeMaps(local, root)
		}
	}()
	snapshot, err := clockolitime.AwaitBridgeTransport(ctx)
	// A retryable local-write marker can arrive immediately. It blocks
	// inference, not the current bounded page of local preparation.
	if err == nil {
		cancel()
	}
	n := <-done
	if operation != nil {
		operation.Prepared = n
	}
	return snapshot, err
}

func advanceLargeMaps(ctx context.Context, root string) int {
	sources, e := ai.LocalCodexSources(ctx)
	if e != nil {
		return 0
	}
	store, e := activitystore.OpenExisting(ctx, activitystore.Options{DBPath: filepath.Join(root, "activity.sqlite"), ConfigDir: root})
	if e != nil {
		return 0
	}
	defer store.Close()
	dir := filepath.Join(root, "matching-progress")
	type pending struct {
		src  ai.LocalActivitySource
		info os.FileInfo
	}
	var files []pending
	for _, src := range sources {
		if ctx.Err() != nil {
			return 0
		}
		info, e := os.Lstat(src.Path)
		if e != nil || !info.Mode().IsRegular() || info.Size() <= 32<<20 || time.Since(info.ModTime()) > 24*time.Hour {
			continue
		}
		id, e := store.SourceID(src.Harness, src.Type, src.Path)
		if e != nil {
			continue
		}
		cursor, found, e := store.Cursor(ctx, id)
		if e != nil || !found || cursor.Status != "complete" || cursor.Offset != info.Size() {
			continue
		}
		var saved automaticMapCheckpoint
		if automaticMapLoad(automaticMapStatePath(dir, src.Harness+"\x00"+src.Path), &saved) != nil {
			continue
		}
		// This shortcut skips speculative work only. It never admits a source.
		if saved.Index != nil && saved.Cursor.Offset == cursor.Offset && saved.Cursor.PrefixSHA256 == cursor.Fingerprint && saved.Cursor.SourceID == cursor.SourceIdentity {
			continue
		}
		files = append(files, pending{src, info})
	}
	sort.SliceStable(files, func(i, j int) bool { return files[i].info.ModTime().After(files[j].info.ModTime()) })
	remaining := automaticSourceMapWorkLimit
	prepared := 0
	for _, file := range files {
		if remaining <= 0 || ctx.Err() != nil {
			break
		}
		meta, e := ai.ReadLocalCodexContext(ctx, file.src)
		if e != nil || meta.Delegated {
			continue
		}
		for ctx.Err() == nil && remaining > 0 {
			before := remaining
			_, partial, e := automaticMapReadIncrement(ctx, dir, file.src, file.info, &remaining)
			if e != nil || remaining >= before {
				break
			}
			if !partial {
				prepared++
				break
			}
		}
	}
	return prepared
}
