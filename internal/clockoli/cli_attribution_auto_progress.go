package clockoli

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/Clockoli/cli/internal/privatefs"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributionopencode"
	"github.com/Clockoli/cli/internal/attributionsource"
)

// Completion files are immutable and create-once. Their names bind the time
// snapshot, provider configuration, source cursor, and native session; a failed
// run cannot claim completion, even when it offered no model cases.
const automaticMatchingProgressVersion = "matching-progress-v3-activity-validation"

type automaticProgress struct {
	root, context string
	fingerprints  map[string]string
	sourceInputs  map[string]string
	store         *activitystore.Store
}

func newAutomaticProgress(ctx context.Context, root string, scope any, allowed map[string]bool, hermesState string, cutoffUTC ...string) (*automaticProgress, error) {
	return automaticInventory(ctx, root, scope, allowed, hermesState, nil, cutoffUTC...)
}

// Only the initial queue may remove an unstable independent Codex file.
// Once a batch is frozen, even a single changed input rejects that batch.
func automaticInventory(ctx context.Context, root string, scope any, allowed map[string]bool, hermesState string, skip func(string), cutoffUTC ...string) (*automaticProgress, error) {
	raw, err := json.Marshal(scope)
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(raw)
	p := &automaticProgress{root: filepath.Join(root, "matching-progress"), context: hex.EncodeToString(digest[:]), fingerprints: map[string]string{}, sourceInputs: map[string]string{}}
	store, err := activitystore.OpenExisting(ctx, activitystore.Options{DBPath: filepath.Join(root, "activity.sqlite"), ConfigDir: root})
	if err != nil {
		return nil, err
	}
	keep := false
	defer func() {
		if !keep {
			store.Close()
		}
	}()
	var evidence *sql.DB
	var cutoffMS int64
	if len(cutoffUTC) != 0 {
		cutoff, e := time.Parse(time.RFC3339Nano, cutoffUTC[0])
		if e != nil || cutoff.Location() != time.UTC {
			return nil, errors.New("invalid matching cutoff")
		}
		cutoffMS = cutoff.UnixMilli()
		uri := (&url.URL{Scheme: "file", Path: sqliteURIPath(filepath.Join(root, "activity.sqlite")), RawQuery: "mode=ro"}).String()
		evidence, e = sql.Open("sqlite", uri)
		if e != nil {
			return nil, e
		}
		defer evidence.Close()
	}
	openVersion := runSQLiteInputVersion
	if len(cutoffUTC) > 1 {
		openVersion = func(path string) (string, error) {
			v, e := attributionopencode.ReadWindow(ctx, path, cutoffUTC[1], cutoffUTC[0])
			return v.Fingerprint, e
		}
	}
	sourceCursors := map[string]activitystore.CursorState{}
	physicalInputs := map[string]string{}
	for key := range allowed {
		sep := -1
		for i := range key {
			if key[i] == 0 {
				sep = i
				break
			}
		}
		if sep < 1 {
			return nil, errors.New("invalid source identity")
		}
		harness, path := key[:sep], key[sep+1:]
		typ := "jsonl"
		if harness == "hermes" || harness == "opencode" {
			typ = "sqlite"
		}
		id, e := store.SourceID(harness, typ, path)
		if e != nil {
			return nil, e
		}
		cursor, ok, e := store.Cursor(ctx, id)
		if e != nil || !ok || cursor.Status != "complete" {
			return nil, errors.New("source cursor changed")
		}
		sourceCursors[key] = cursor
		fingerprint, e := store.SourceMatchingFingerprint(ctx, id, cursor)
		if e != nil {
			return nil, e
		}
		input, e := json.Marshal(cursor)
		if e != nil {
			return nil, e
		}
		if harness == "codex" || harness == "claude" {
			// Selection already verified the complete cursor against the
			// source (using its authenticated marker or a bounded hash).
			// This version keeps the completion key tied to that physical
			// revision even when date-range collection has no marker.
			physical, e := runPhysicalInputVersion(path)
			if skip != nil && harness == "codex" {
				current, statErr := os.Stat(path)
				if e != nil || statErr != nil || !current.Mode().IsRegular() || current.Size() != cursor.SourceSize {
					delete(allowed, key)
					skip(id)
					continue
				}
			}
			if e != nil {
				return nil, e
			}
			physicalInputs[key] = physical
			input = append(input, physical...)
		}
		if harness == "opencode" {
			physical, e := openVersion(path)
			if e != nil {
				return nil, e
			}
			physicalInputs[key] = physical
			input = append(input, physical...)
		}
		inputHash := sha256.Sum256(input)
		p.sourceInputs[key] = hex.EncodeToString(inputHash[:])
		body := []byte(fingerprint + p.sourceInputs[key])
		if evidence != nil {
			// A rolling cutoff changes completion only when this source has
			// newly eligible collected observations, not on every calendar day.
			var eligible int64
			if e := evidence.QueryRowContext(ctx, `SELECT count(*) FROM observations WHERE source_id=? AND timestamp_ms<?`, id, cutoffMS).Scan(&eligible); e != nil {
				return nil, e
			}
			body = strconv.AppendInt(body, eligible, 10)
			// Only conversations with a previous link can gain candidates
			// from the new continuity rules. Leave unrelated markers intact.
			if harness == "codex" || harness == "hermes" {
				var linked bool
				if e := evidence.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM reconciliation_decisions d JOIN reconciliation_links l ON l.decision_id=d.id WHERE d.source_id=?)`, id).Scan(&linked); e != nil {
					return nil, e
				}
				if linked && harness == "codex" {
					body = append(body, "verified-conversation-v3"...)
				} else if linked {
					body = append(body, "verified-conversation-v1"...)
				}
			}
		}
		h := sha256.Sum256(body)
		p.fingerprints[key] = hex.EncodeToString(h[:])
	}
	// Never publish a pre-rewrite cursor with a post-rewrite physical revision.
	for key := range allowed {
		sep := -1
		for i := range key {
			if key[i] == 0 {
				sep = i
				break
			}
		}
		if sep < 0 {
			return nil, errors.New("invalid source identity")
		}
		harness, path := key[:sep], key[sep+1:]
		typ := "jsonl"
		read := runPhysicalInputVersion
		if harness == "opencode" || harness == "hermes" {
			typ = "sqlite"
			read = openVersion
		}
		id, e := store.SourceID(harness, typ, path)
		if e != nil {
			return nil, e
		}
		cursor, ok, e := store.Cursor(ctx, id)
		if e != nil || !ok || cursor != sourceCursors[key] {
			return nil, errors.New("source cursor changed")
		}
		if harness != "hermes" {
			if current, e := read(path); e != nil || current != physicalInputs[key] {
				if skip != nil && harness == "codex" {
					delete(allowed, key)
					delete(p.fingerprints, key)
					delete(p.sourceInputs, key)
					skip(id)
					continue
				}
				return nil, errors.New("selected physical input changed")
			}
		}
	}
	// Live SQLite completion binds to the collected date projection and
	// selected native evidence. Unrelated WAL appends are not input changes.
	p.store = store
	keep = true
	return p, nil
}

func (p *automaticProgress) close() {
	if p != nil && p.store != nil {
		p.store.Close()
	}
}

func (p *automaticProgress) name(e attributionsource.Entry) (string, error) {
	fingerprint, ok := p.fingerprints[e.Agent+"\x00"+e.SourcePath]
	if !ok {
		return "", errors.New("source absent from completed cursor inventory")
	}
	native := e.NativeSessionID
	if e.Agent == "codex" || e.Agent == "claude" {
		native = ""
	} // verified complete source cursor binds the single native session
	identity := []string{p.context, e.Agent, e.SourcePath, native, fingerprint}
	// Only scheduled passes can verify run links. A manual/no-lookup
	// completion cannot consume the scheduled opportunity.
	if e.Agent == "codex" && operation != nil {
		identity = append(identity, "actions-context-v1")
	}
	if e.Agent == "claude" {
		identity = append(identity, "claude-ordered-blocks-v3")
	}
	body, err := json.Marshal(identity)
	if err != nil {
		return "", err
	}
	h := sha256.Sum256(body)
	return filepath.Join(p.root, hex.EncodeToString(h[:])+".done"), nil
}

func (p *automaticProgress) done(e attributionsource.Entry) (bool, error) {
	if dir, err := os.Lstat(p.root); err == nil {
		if !dir.IsDir() || privatefs.Perm(p.root, dir) != 0700 {
			return false, errors.New("unsafe completion directory")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	name, err := p.name(e)
	if err != nil {
		return false, err
	}
	info, err := os.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil || !info.Mode().IsRegular() || privatefs.Perm(name, info) != 0600 || info.Size() != 1 {
		return false, errors.New("unsafe completion marker")
	}
	body, err := os.ReadFile(name)
	if err != nil || string(body) != "1" {
		return false, errors.New("invalid completion marker")
	}
	store := p.store
	if store == nil {
		store, err = activitystore.OpenExisting(context.Background(), activitystore.Options{DBPath: filepath.Join(filepath.Dir(p.root), "activity.sqlite"), ConfigDir: filepath.Dir(p.root)})
		if err != nil {
			return false, err
		}
		defer store.Close()
	}
	return store.AutomaticCompletion(context.Background(), filepath.Base(name[:len(name)-len(".done")]))
}

func (p *automaticProgress) commit(entries map[string]attributionsource.Entry) error {
	if err := privatefs.Mkdir(p.root, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(p.root)
	if err != nil || !info.IsDir() || privatefs.Perm(p.root, info) != 0700 {
		return errors.New("unsafe completion directory")
	}
	for _, e := range entries {
		name, err := p.name(e)
		if err != nil {
			return err
		}
		if done, err := p.done(e); err != nil {
			return err
		} else if done {
			continue
		}
		root := filepath.Dir(p.root)
		store, err := activitystore.OpenExistingWritable(context.Background(), activitystore.Options{DBPath: filepath.Join(root, "activity.sqlite"), ConfigDir: root})
		if err != nil {
			return err
		}
		marker := filepath.Base(name[:len(name)-len(".done")])
		err = store.CommitAutomaticCompletion(context.Background(), marker)
		if closeErr := store.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
		// A restored DB can have an older valid file; after committing the DB
		// marker it is once again complete, without replacing the file.
		if done, err := p.done(e); err != nil {
			return err
		} else if done {
			continue
		}
		f, err := os.CreateTemp(p.root, ".completion-*")
		if err != nil {
			return err
		}
		tmp := f.Name()
		_, err = f.Write([]byte("1"))
		if err == nil {
			err = f.Sync()
		}
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		if err == nil {
			err = os.Link(tmp, name)
		}
		removeErr := os.Remove(tmp)
		if errors.Is(err, os.ErrExist) {
			if done, checkErr := p.done(e); checkErr != nil || !done {
				return errors.New("completion marker conflict")
			}
			err = nil
		}
		if err != nil {
			return err
		}
		if removeErr != nil {
			return removeErr
		}
	}
	dir, err := os.Open(p.root)
	if err != nil {
		return err
	}
	defer dir.Close()
	return privatefs.SyncDirectory(dir)
}

// The drive belongs to the absolute path. file://C:/ would turn it into
// a URI authority. Leave escaping of reserved characters to net/url.
func sqliteURIPath(p string) string {
	slash := filepath.ToSlash(p)
	if vol := filepath.VolumeName(p); len(vol) == 2 && vol[1] == ':' {
		slash = "/" + slash
	}
	return slash
}
