package clockoligit

import (
	"context"
	"encoding/gob"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Clockoli/cli/internal/clockolitime"
	"github.com/Clockoli/cli/internal/privatefs"
	"github.com/gofrs/flock"
)

const (
	shadowInterval = 15 * time.Minute
	shadowTimeout  = 80 * time.Second
	shadowCache    = "shadow-snapshot.gob"
	shadowReport   = "shadow-status.json"
	shadowDisabled = "shadow-disabled"
)

type ShadowStatus struct {
	State          string      `json:"state"`
	Reason         string      `json:"reason,omitempty"`
	Attempted      *time.Time  `json:"last_attempt,omitempty"`
	Verified       *time.Time  `json:"last_success,omitempty"`
	ObservedHead   string      `json:"observed_revision,omitempty"`
	DefaultHead    string      `json:"validated_default_revision,omitempty"`
	Head           string      `json:"validated_revision,omitempty"`
	Freshness      string      `json:"freshness"`
	Records        int         `json:"completed_records"`
	Tasks          int         `json:"tasks"`
	Running        bool        `json:"running_timer"`
	Fetches        int         `json:"fetches"`
	ParsedFiles    int         `json:"parsed_files"`
	ReusedFiles    int         `json:"reused_files"`
	PayloadBytes   int64       `json:"parsed_bytes"`
	PackBytesAdded int64       `json:"net_local_pack_bytes"`
	RetrievalMS    int64       `json:"retrieval_ms"`
	ProcessingMS   int64       `json:"processing_ms"`
	ComparisonMS   int64       `json:"comparison_ms"`
	Comparison     *Comparison `json:"comparison,omitempty"`
}

type cachedFile struct {
	OID     string
	Bytes   int64
	Records []clockolitime.Record
	Active  *clockolitime.Record
	Index   map[string]clockolitime.GitTaskSummary
}

type cachedTree struct {
	Version       int
	Config        configuration
	Default, Head string
	PersonalHeads []string
	Files         map[string]cachedFile
}

// ShadowSnapshot is local diagnostic input. The running record is independent
// of the completed history and must never accrue tracked time.
type ShadowSnapshot struct {
	Records       []clockolitime.Record
	Active        *clockolitime.Record
	TaskCount     int
	Branch, Login string
	Head          string
	PersonalHeads []string
}

func (c cachedTree) snapshot() ShadowSnapshot {
	s := ShadowSnapshot{Branch: c.Config.PersonalBranch, Login: c.Config.StorageLogin, Head: c.Head, PersonalHeads: c.PersonalHeads}
	for _, f := range c.Files {
		s.Records = append(s.Records, f.Records...)
		if f.Active != nil {
			s.Active = f.Active
		}
		if f.Index != nil {
			s.TaskCount = len(f.Index)
		}
	}
	sort.Slice(s.Records, func(i, j int) bool { return s.Records[i].ID < s.Records[j].ID })
	return s
}

func connectionPath() (string, error) {
	root, err := os.UserConfigDir()
	return filepath.Join(root, "clockoli", connectionDir), err
}

func readPrivate(path string, max int64, visit func(io.Reader) error) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || privatefs.Perm(path, info) != 0600 || info.Size() > max {
		return errors.New("invalid private Git shadow file")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if current, err := f.Stat(); err != nil || !os.SameFile(current, info) {
		return errors.New("Git shadow file changed")
	}
	return visit(io.LimitReader(f, max+1))
}

func writePrivate(dir, name string, write func(io.Writer) error) error {
	file, err := os.CreateTemp(dir, ".shadow-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	err = write(file)
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return privatefs.Replace(file.Name(), filepath.Join(dir, name))
}

func readConnection(dir string) (configuration, reference, error) {
	var cfg configuration
	var ref reference
	info, err := os.Lstat(dir)
	if err != nil {
		return cfg, ref, err
	}
	if !info.IsDir() || privatefs.Perm(dir, info) != 0700 {
		return cfg, ref, errors.New("invalid Git connection directory")
	}
	err = readPrivate(filepath.Join(dir, configFile), 16<<10, func(r io.Reader) error {
		decoder := json.NewDecoder(r)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&cfg); err != nil {
			return err
		}
		if decoder.Decode(new(any)) != io.EOF {
			return errors.New("trailing connection configuration")
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			err = errors.New("missing configuration in the existing connection directory")
		}
		return cfg, ref, err
	}
	ref, err = parseReference(cfg.Remote)
	id, valid := personalID(cfg.PersonalBranch)
	if err != nil || cfg.Version != 1 || ref.coordinates != cfg.Repository || ref.remote != cfg.Remote ||
		cfg.LocalRepository != filepath.Join(dir, "repository") || !valid || id != cfg.GitHubUserID ||
		!loginPattern.MatchString(cfg.StorageLogin) || !strings.EqualFold(cfg.GitHubLogin, cfg.StorageLogin) ||
		cfg.Ownership != "verified" || cfg.ReadAccess != "verified" {
		return cfg, ref, errors.New("invalid initialized Git connection")
	}
	if info, err := os.Lstat(cfg.LocalRepository); err != nil || !info.IsDir() || privatefs.Perm(cfg.LocalRepository, info) != 0700 {
		return cfg, ref, errors.New("managed Git repository unavailable")
	}
	ref.branch = cfg.PersonalBranch
	return cfg, ref, nil
}

// ShadowHealth never contacts the remote or requests a new browser snapshot.
func ShadowHealth(now time.Time) ShadowStatus {
	dir, err := connectionPath()
	if err != nil {
		return ShadowStatus{State: "configuration_unavailable", Freshness: "unavailable"}
	}
	return shadowHealth(dir, now)
}

func shadowHealth(dir string, now time.Time) ShadowStatus {
	return readShadowHealth(dir, now, true)
}

func readShadowHealth(dir string, now time.Time, honorDisabled bool) ShadowStatus {
	if _, _, err := readConnection(dir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ShadowStatus{State: "not_configured", Freshness: "unavailable"}
		}
		return ShadowStatus{State: "invalid_configuration", Freshness: "unavailable"}
	}
	s := ShadowStatus{State: "ready", Freshness: "unavailable"}
	err := readPrivate(filepath.Join(dir, shadowReport), 256<<10, func(r io.Reader) error {
		return json.NewDecoder(r).Decode(&s)
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		s = ShadowStatus{State: "status_unavailable", Freshness: "unavailable"}
	}
	_, disabled := os.Lstat(filepath.Join(dir, shadowDisabled))
	if honorDisabled && !errors.Is(disabled, os.ErrNotExist) {
		s.State = "disabled"
	}
	if s.Verified != nil {
		if s.Freshness == "authorization_unverified" && s.State != "disabled" {
			return s
		}
		if s.State == "failed" || s.State == "disabled" || ageExceeded(now, *s.Verified) {
			s.Freshness = "stale"
		} else {
			s.Freshness = "fresh"
		}
	}
	return s
}

func ageExceeded(now, verified time.Time) bool {
	age := now.Sub(verified)
	return age < 0 || age > 2*shadowInterval
}

func lockShadow(dir string) (*flock.Flock, error) {
	lock := flock.New(filepath.Join(dir, "shadow.lock"), flock.SetPermissions(0600))
	ok, err := lock.TryLock()
	if err != nil || !ok {
		lock.Close()
		return nil, errors.New("Git shadow is busy or its lock is unavailable")
	}
	return lock, nil
}

// SetShadow enables or disables the independent retrieval on subsequent ticks.
func SetShadow(enabled bool) error {
	dir, err := connectionPath()
	if err != nil {
		return err
	}
	if _, _, err := readConnection(dir); err != nil {
		return err
	}
	lock, err := lockShadow(dir)
	if err != nil {
		return err
	}
	defer lock.Close()
	if enabled {
		if err := os.Remove(filepath.Join(dir, shadowDisabled)); !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	return writePrivate(dir, shadowDisabled, func(io.Writer) error { return nil })
}

type CompareShadow func(context.Context, ShadowSnapshot, time.Time, *Comparison) *Comparison

// RefreshShadow is called after the production tick returns. Failures affect
// only this diagnostic state and never invoke matching, collection or a push.
func RefreshShadow(ctx context.Context, now time.Time, force bool, compare CompareShadow) ShadowStatus {
	dir, err := connectionPath()
	if err != nil {
		return ShadowStatus{State: "configuration_unavailable", Freshness: "unavailable"}
	}
	return refreshShadow(ctx, dir, now, force, compare, runCommand)
}

func refreshShadow(ctx context.Context, dir string, now time.Time, force bool, compare CompareShadow, runner commandRunner) ShadowStatus {
	return refreshGitInput(ctx, dir, now, force, compare, runner, true)
}

func refreshGitInput(ctx context.Context, dir string, now time.Time, force bool, compare CompareShadow, runner commandRunner, honorDisabled bool) ShadowStatus {
	status := readShadowHealth(dir, now, honorDisabled)
	if status.State == "disabled" || status.State == "not_configured" || status.State == "invalid_configuration" ||
		(!force && status.Attempted != nil && now.Sub(*status.Attempted) >= 0 && now.Sub(*status.Attempted) < shadowInterval) {
		return status
	}
	lock, err := lockShadow(dir)
	if err != nil {
		return status
	}
	defer lock.Close()
	status = readShadowHealth(dir, now, honorDisabled)
	if status.State == "disabled" || (!force && status.Attempted != nil && now.Sub(*status.Attempted) >= 0 && now.Sub(*status.Attempted) < shadowInterval) {
		return status
	}
	cfg, ref, err := readConnection(dir)
	if err != nil {
		return ShadowStatus{State: "invalid_configuration", Freshness: "unavailable"}
	}
	ctx, cancel := context.WithTimeout(ctx, shadowTimeout)
	defer cancel()
	now = now.UTC()
	status.Attempted = &now
	status.Reason, status.ObservedHead = "", ""
	status.Fetches, status.ParsedFiles, status.ReusedFiles, status.PayloadBytes = 0, 0, 0, 0
	status.RetrievalMS, status.ProcessingMS, status.PackBytesAdded, status.ComparisonMS = 0, 0, 0, 0
	start := time.Now()
	client := gitClient{dir: cfg.LocalRepository, env: gitEnvironment(), run: runner}
	heads, reason := client.shadowHeads(ctx, ref, cfg)
	status.ObservedHead = heads.personal
	status.RetrievalMS = time.Since(start).Milliseconds()
	cachePath := filepath.Join(dir, shadowCache)
	if reason == "" {
		info, err := os.Lstat(cachePath)
		cachePresent := err == nil && info.Mode().IsRegular() && privatefs.Perm(cachePath, info) == 0600
		if heads.personal != status.Head || heads.shared != status.DefaultHead || !cachePresent || status.Verified == nil ||
			status.Comparison != nil && status.Comparison.State == "cached_snapshot_unavailable" {
			old, _ := readShadowTree(cachePath, cfg)
			tree, code := client.readShadowTree(ctx, cfg, heads, old, &status)
			reason = code
			if reason == "" {
				err := writePrivate(dir, shadowCache, func(w io.Writer) error { return gob.NewEncoder(w).Encode(tree) })
				if err != nil {
					reason = "snapshot_save_failed"
				} else {
					snapshot := tree.snapshot()
					status.Head, status.DefaultHead = tree.Head, tree.Default
					status.Records, status.Tasks, status.Running = len(snapshot.Records), snapshot.TaskCount, snapshot.Active != nil
					status.Comparison = nil
				}
			}
		}
	}
	if reason != "" {
		status.State, status.Reason = "failed", reason
		if status.Verified != nil {
			status.Freshness = "stale"
		}
	} else {
		finished := now.Add(time.Since(start))
		status.State, status.Freshness, status.Verified = "ready", "fresh", &finished
	}
	blocked := reason == "ssh_identity_changed" || reason == "branch_ownership_changed" || reason == "remote_configuration_changed"
	if blocked {
		status.Comparison = nil
		status.Freshness = "authorization_unverified"
	}
	if compare != nil && status.Verified != nil && !blocked {
		comparisonStarted := time.Now()
		if compared := compare(ctx, ShadowSnapshot{Head: status.Head}, *status.Verified, status.Comparison); compared != nil {
			if compared.State == "needs_snapshot" {
				tree, err := readShadowTree(cachePath, cfg)
				if err == nil && tree.Head == status.Head {
					compared = compare(ctx, tree.snapshot(), *status.Verified, status.Comparison)
				} else {
					compared = &Comparison{State: "cached_snapshot_unavailable"}
				}
			}
			status.Comparison = compared
		}
		status.ComparisonMS = time.Since(comparisonStarted).Milliseconds()
	}
	if err := writePrivate(dir, shadowReport, func(w io.Writer) error { return json.NewEncoder(w).Encode(status) }); err != nil {
		status.State, status.Reason = "failed", "status_save_failed"
	}
	return status
}

func readShadowTree(path string, cfg configuration) (cachedTree, error) {
	var cache cachedTree
	err := readPrivate(path, 128<<20, func(r io.Reader) error { return gob.NewDecoder(r).Decode(&cache) })
	if err == nil && (cache.Version != 1 || cache.Config != cfg || !oidPattern.MatchString(cache.Head) || cache.Files == nil) {
		err = errors.New("cache scope changed")
	}
	if err != nil {
		return cachedTree{}, err
	}
	return cache, nil
}

type shadowRevisions struct {
	defaultBranch, shared, personal string
}

func (g *gitClient) shadowHeads(ctx context.Context, ref reference, cfg configuration) (shadowRevisions, string) {
	var heads shadowRevisions
	remote, err := g.git(ctx, "remote", "get-url", "--all", "origin")
	if err != nil || strings.TrimSpace(remote) != cfg.Remote {
		return heads, "remote_configuration_changed"
	}
	login, err := g.useSSH(ctx, ref)
	if err != nil {
		return heads, "ssh_unavailable"
	}
	if !strings.EqualFold(login, cfg.GitHubLogin) {
		return heads, "ssh_identity_changed"
	}
	raw, err := g.git(ctx, "ls-remote", "--symref", "origin", "HEAD", "refs/heads/"+cfg.PersonalBranch)
	if err != nil {
		return heads, "remote_unavailable"
	}
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		left, right, _ := strings.Cut(strings.TrimSuffix(line, "\r"), "\t")
		switch {
		case right == "HEAD" && strings.HasPrefix(left, "ref: refs/heads/"):
			heads.defaultBranch = strings.TrimPrefix(left, "ref: refs/heads/")
		case right == "HEAD" && oidPattern.MatchString(left):
			heads.shared = left
		case right == "refs/heads/"+cfg.PersonalBranch && oidPattern.MatchString(left):
			heads.personal = left
		}
	}
	if heads.defaultBranch != cfg.DefaultBranch {
		return heads, "default_branch_changed"
	}
	if _, err := g.git(ctx, "check-ref-format", "refs/heads/"+heads.defaultBranch); err != nil || heads.personal == "" || heads.shared == "" {
		return heads, "required_branch_unavailable"
	}
	return heads, ""
}

func (g gitClient) readShadowTree(ctx context.Context, cfg configuration, heads shadowRevisions, old cachedTree, status *ShadowStatus) (cachedTree, string) {
	fail := func(reason string) (cachedTree, string) { return cachedTree{}, reason }
	packsBefore := packBytes(cfg.LocalRepository)
	start := time.Now()
	defer func() { status.PackBytesAdded = packBytes(cfg.LocalRepository) - packsBefore }()
	// The Phase 1 clone already has both tips. Check object presence without an
	// implicit remote fetch so the first shadow run can reuse those objects.
	if !g.localObject(ctx, heads.shared+"^{commit}") || !g.localObject(ctx, heads.personal+"^{commit}") {
		status.Fetches++
		_, err := g.git(ctx, "fetch", "--atomic", "--depth=1", "--no-tags", "--filter=blob:none",
			"--no-write-fetch-head", "--no-auto-maintenance", "--no-recurse-submodules", "--refmap=", "origin",
			"+refs/heads/"+heads.defaultBranch+":refs/clockoli-shadow/default",
			"+refs/heads/"+cfg.PersonalBranch+":refs/clockoli-shadow/personal")
		if err != nil {
			return fail("ref_fetch_failed")
		}
		for name, wanted := range map[string]string{"default": heads.shared, "personal": heads.personal} {
			sha, err := g.git(ctx, "rev-parse", "--verify", "refs/clockoli-shadow/"+name)
			if err != nil || strings.TrimSpace(sha) != wanted {
				return fail("remote_changed_during_fetch")
			}
		}
	}
	paths, err := g.shadowPaths(ctx, cfg, heads)
	if err != nil {
		return fail("incomplete_storage_tree")
	}
	tree := cachedTree{Version: 1, Config: cfg, Default: heads.shared, Head: heads.personal,
		Files: make(map[string]cachedFile, len(paths))}
	tree.PersonalHeads = append([]string{heads.personal}, old.PersonalHeads...)
	if len(tree.PersonalHeads) > 32 {
		tree.PersonalHeads = tree.PersonalHeads[:32]
	}
	const limit = 32 << 20
	var total int64
	markers := []string{sharedMarker, ".clockoli/user.json"}
	// Validate the pinned ownership before fetching other personal blobs.
	if code := g.shadowFiles(ctx, cfg, markers, paths, old, tree.Files, &total, limit, status); code != "" {
		return fail(code)
	}
	files := make([]string, 0, len(paths)-len(markers))
	for path := range paths {
		if !slices.Contains(markers, path) {
			files = append(files, path)
		}
	}
	sort.Strings(files)
	if code := g.shadowFiles(ctx, cfg, files, paths, old, tree.Files, &total, limit, status); code != "" {
		return fail(code)
	}
	status.RetrievalMS += time.Since(start).Milliseconds() - status.ProcessingMS
	start = time.Now()
	defer func() { status.ProcessingMS += time.Since(start).Milliseconds() }()

	snapshot := tree.snapshot()
	activeID := ""
	if snapshot.Active != nil {
		activeID = snapshot.Active.ID
	}
	if err := clockolitime.ValidateGitHistory(tree.Files[".clockoli/tasks.json"].Index, snapshot.Records, activeID); err != nil {
		return fail("index_history_mismatch")
	}
	return tree, ""
}

func (g gitClient) shadowFiles(ctx context.Context, cfg configuration, names []string, paths map[string]string, old cachedTree, files map[string]cachedFile, total *int64, limit int64, status *ShadowStatus) string {
	missing := []string{}
	for _, path := range names {
		oid := paths[path]
		if old.Files[path].OID != oid && !g.localObject(ctx, oid) && !slices.Contains(missing, oid) {
			missing = append(missing, oid)
		}
	}
	if len(missing) > 0 {
		// Match Git's promisor fetch so unrelated missing blobs are not checked
		// or downloaded when Git installs the pack.
		status.Fetches++
		args := []string{"-c", "fetch.negotiationAlgorithm=noop", "fetch", "--filter=blob:none",
			"--no-tags", "--no-write-fetch-head", "--no-auto-maintenance", "--no-recurse-submodules", "--refmap=", "origin"}
		if _, err := g.git(ctx, append(args, missing...)...); err != nil {
			return "storage_blob_fetch_failed"
		}
	}
	start := time.Now()
	defer func() { status.ProcessingMS += time.Since(start).Milliseconds() }()
	for _, path := range names {
		oid := paths[path]
		file := old.Files[path]
		if file.OID == oid {
			status.ReusedFiles++
		} else {
			size, err := g.blobSize(ctx, oid)
			if err != nil || size > limit-*total {
				return "storage_blob_unavailable_or_too_large"
			}
			raw, err := g.gitBounded(ctx, int(size), "--no-lazy-fetch", "cat-file", "blob", oid)
			if err != nil || int64(len(raw)) != size {
				return "storage_blob_unavailable_or_too_large"
			}
			file, err = normalizeGitFile(cfg, path, oid, []byte(raw))
			status.ParsedFiles++
			status.PayloadBytes += size
			if err != nil {
				return err.Error()
			}
		}
		*total += file.Bytes
		if *total > limit {
			return "storage_snapshot_too_large"
		}
		files[path] = file
	}
	return ""
}

func (g gitClient) localObject(ctx context.Context, oid string) bool {
	_, err := g.git(ctx, "--no-lazy-fetch", "cat-file", "-e", oid)
	return err == nil
}

func packBytes(repo string) int64 {
	matches, _ := filepath.Glob(filepath.Join(repo, "objects", "pack", "*.pack"))
	var bytes int64
	for _, path := range matches {
		if info, err := os.Stat(path); err == nil {
			bytes += info.Size()
		}
	}
	return bytes
}
