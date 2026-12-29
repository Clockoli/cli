package clockoligit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Clockoli/cli/internal/agentrecord"
	"github.com/Clockoli/cli/internal/clockolitime"
)

const aiOutputFile = "ai-output.json"

type AIOutput struct {
	Enabled    bool   `json:"enabled"`
	Repository string `json:"repository,omitempty"`
	Branch     string `json:"branch,omitempty"`
	Timezone   string `json:"timezone,omitempty"`

	LastCommit           string             `json:"last_commit,omitempty"`
	LastSuccess          *time.Time         `json:"last_success,omitempty"`
	LastError            string             `json:"latest_error,omitempty"`
	WriteAccess          string             `json:"remote_write_access,omitempty"`
	UnprovenAssignments  int                `json:"unproven_assignments,omitempty"`
	DeferredMeasurements int                `json:"deferred_measurements,omitempty"`
	Pending              int                `json:"pending_records"`
	Created              int                `json:"created_records"`
	Updated              int                `json:"updated_records"`
	Removed              int                `json:"removed_records"`
	Files                int                `json:"changed_files"`
	Requests             *AIRequestProgress `json:"request_progress,omitempty"`
	PendingKnown         bool               `json:"pending_count_known"`
	ElapsedMS            int64              `json:"elapsed_ms,omitempty"`
	Known                map[string]string  `json:"known"`
	PendingTree          map[string]string  `json:"pending_tree,omitempty"`
	PendingCommit        string             `json:"pending_commit,omitempty"`
	LedgerRevision       string             `json:"ledger_revision,omitempty"`
}

// AIRequestProgress compares verified published identities against the
// assembled publication target. Updates and removals are separate operations.
type AIRequestProgress struct {
	Published int `json:"published"`
	Eligible  int `json:"eligible"`
}

type AITree struct {
	Files   map[string][]byte
	Records []agentrecord.Record
}
type AIChanges struct {
	Files                                     map[string][]byte
	Created, Updated, Removed                 int
	InitialParity                             bool
	UnprovenAssignments, DeferredMeasurements int
}
type AIPlan func(clockolitime.TransportSnapshot, AITree) (AIChanges, error)

func AIStatus() (AIOutput, error) {
	dir, err := connectionPath()
	if err != nil {
		return AIOutput{}, err
	}
	status, err := readAIOutput(dir)
	if err != nil {
		return status, err
	}
	if status.Repository == "" {
		if cfg, _, e := readConnection(dir); e == nil {
			status.Repository, status.Branch, status.WriteAccess = cfg.Repository, cfg.PersonalBranch, cfg.RemoteWrite
		}
	}
	return status, nil
}
func readAIOutput(dir string) (AIOutput, error) {
	var out AIOutput
	err := readPrivate(filepath.Join(dir, aiOutputFile), 4<<20, func(r io.Reader) error {
		d := json.NewDecoder(r)
		d.DisallowUnknownFields()
		var stored struct {
			AIOutput
			FormerApproval string `json:"approval,omitempty"`
		}
		if e := d.Decode(&stored); e != nil {
			return e
		}
		out = stored.AIOutput
		if d.Decode(new(any)) != io.EOF {
			return errors.New("invalid Git AI publication status")
		}
		return nil
	})
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	return out, err
}
func saveAIOutput(dir string, out AIOutput) error {
	return writePrivate(dir, aiOutputFile, func(w io.Writer) error { return json.NewEncoder(w).Encode(out) })
}
func DisableAI() error {
	dir, err := connectionPath()
	if err != nil {
		return err
	}
	lock, err := lockShadow(dir)
	if err != nil {
		return err
	}
	defer lock.Close()
	out, err := readAIOutput(dir)
	if err != nil {
		return err
	}
	out.Enabled = false
	return saveAIOutput(dir, out)
}

func RunAI(ctx context.Context, action, ledgerRevision string, plan AIPlan) (AIOutput, error) {
	dir, err := connectionPath()
	if err != nil {
		return AIOutput{}, err
	}
	return runAI(ctx, dir, action, ledgerRevision, plan, runCommand)
}

// The managed clone is bare. A private temporary index and unreferenced
// commit objects isolate publisher staging from ingestion and recovery.
func runAI(ctx context.Context, dir, action, ledgerRevision string, plan AIPlan, runner commandRunner) (out AIOutput, err error) {
	started := time.Now()
	ctx, cancel := context.WithTimeout(ctx, 80*time.Second)
	defer cancel()
	lock, err := lockShadow(dir)
	if err != nil {
		return out, err
	}
	defer lock.Close()
	out, err = readAIOutput(dir)
	if err != nil {
		return out, err
	}
	if action == "flush" && !out.Enabled {
		return out, nil
	}
	if action == "flush" && ledgerRevision != "" && ledgerRevision == out.LedgerRevision && out.Pending == 0 && out.PendingCommit == "" && out.LastError == "" {
		return out, nil
	}
	if action == "flush" {
		defer func() {
			out.ElapsedMS = time.Since(started).Milliseconds()
			if err != nil {
				out.LastError = err.Error()
			}
			if e := saveAIOutput(dir, out); err == nil {
				err = e
			}
		}()
	}
	out.PendingKnown = false
	out.Requests = nil
	cfg, ref, err := readConnection(dir)
	if err != nil {
		return out, errors.New("Git AI connection unavailable")
	}
	binding, err := readBinding(dir, cfg)
	if err != nil {
		return out, errors.New("bind the authorized Git attribution scope first")
	}
	if out.Repository != "" && (out.Repository != cfg.Repository || out.Branch != cfg.PersonalBranch) {
		return out, errors.New("Git AI output belongs to a different connection")
	}
	if out.WriteAccess == "" {
		out.WriteAccess = cfg.RemoteWrite
	}
	out.Repository, out.Branch = cfg.Repository, cfg.PersonalBranch
	g := gitClient{dir: cfg.LocalRepository, env: gitEnvironment(), run: runner}
	for attempt := 0; attempt < 3; attempt++ {
		heads, code := g.shadowHeads(ctx, ref, cfg)
		if code != "" {
			return out, fmt.Errorf("Git AI remote: %s", code)
		}
		previous, _ := readShadowTree(filepath.Join(dir, shadowCache), cfg)
		var tree cachedTree
		if previous.Head == heads.personal && previous.Default == heads.shared &&
			g.localObject(ctx, heads.personal+"^{commit}") && g.localObject(ctx, heads.shared+"^{commit}") {
			tree = previous
		} else {
			var status ShadowStatus
			tree, code = g.readShadowTree(ctx, cfg, heads, previous, &status)
			if code != "" {
				return out, fmt.Errorf("Git AI storage: %s", code)
			}
		}
		if !checkPersonalAncestry(ctx, cfg, binding.Head, heads.personal, runner) {
			return out, errors.New("Git AI branch lineage is unverified")
		}
		manifest, err := g.aiPaths(ctx, heads.personal)
		if err != nil {
			return out, err
		}
		if action == "flush" && out.PendingCommit != "" && maps.Equal(out.PendingTree, manifest) {
			if !checkPersonalAncestry(ctx, cfg, out.PendingCommit, heads.personal, runner) || g.verifyAICommit(ctx, out.PendingCommit, manifest) != nil {
				return out, errors.New("Git AI pending commit lineage is unverified")
			}
			out.Known, out.LastCommit, out.PendingCommit, out.PendingTree = manifest, out.PendingCommit, "", nil
			now := time.Now().UTC()
			out.LastSuccess = &now
			out.WriteAccess = "confirmed"
			if err = saveAIOutput(dir, out); err != nil {
				return out, err
			}
		}
		if action == "flush" && out.Known != nil && !maps.Equal(out.Known, manifest) {
			return out, errors.New("unexpected AI changes on personal branch; compare remote agents files before enabling again")
		}
		transport, err := attributionTransport(tree.snapshot(), binding, time.Now())
		if err != nil {
			return out, err
		}
		published, err := g.aiFiles(ctx, manifest)
		if err != nil {
			return out, err
		}
		changes, err := plan(transport, published)
		if err != nil {
			return out, err
		}
		out.Created, out.Updated, out.Removed, out.Files = changes.Created, changes.Updated, changes.Removed, len(changes.Files)
		out.Pending = changes.Created + changes.Updated + changes.Removed
		out.PendingKnown = true
		retained := len(published.Records) - changes.Removed
		if retained >= 0 && changes.Created >= 0 {
			out.Requests = &AIRequestProgress{Published: retained, Eligible: retained + changes.Created}
		}
		out.UnprovenAssignments, out.DeferredMeasurements = changes.UnprovenAssignments, changes.DeferredMeasurements
		switch action {
		case "plan", "verify":
			return out, nil
		case "flush":
			if out.LastSuccess == nil && !changes.InitialParity {
				return out, errors.New("initial Git AI export differs from confirmed ledger; inspect local attribution and Git output status")
			}
			if out.Known == nil && len(manifest) > 0 && len(changes.Files) > 0 {
				return out, errors.New("unrecognized existing Git AI records; restore the original publication state before writing")
			}
			out.Known = manifest
		default:
			return out, errors.New("invalid Git AI action")
		}
		if len(changes.Files) == 0 {
			out.Pending, out.PendingCommit, out.PendingTree, out.LastError, out.LedgerRevision = 0, "", nil, "", ledgerRevision
			return out, nil
		}
		commit, result, err := g.aiCommit(ctx, dir, heads.personal, manifest, changes.Files)
		if err != nil {
			return out, err
		}
		out.PendingCommit, out.PendingTree = commit, result
		if err = saveAIOutput(dir, out); err != nil {
			return out, err
		}
		refname := "refs/heads/" + cfg.PersonalBranch
		_, pushErr := g.git(ctx, "push", "--porcelain", "--no-verify", "--no-signed", "--no-follow-tags", "--recurse-submodules=no", "origin", commit+":"+refname)
		after, reason := g.shadowHeads(ctx, ref, cfg)
		if reason != "" {
			return out, errors.New("AI push outcome unknown; verify on next cycle")
		}
		if after.personal == commit || pushErr == nil && checkPersonalAncestry(ctx, cfg, commit, after.personal, runner) {
			if err := g.verifyAICommit(ctx, commit, result); err != nil {
				return out, err
			}
			now := time.Now().UTC()
			out.Known, out.LastCommit, out.LastSuccess, out.WriteAccess = result, commit, &now, "confirmed"
			if out.Requests != nil {
				out.Requests.Published = out.Requests.Eligible
			}
			out.Pending, out.PendingCommit, out.PendingTree, out.LastError, out.LedgerRevision = 0, "", nil, "", ledgerRevision
			return out, nil
		}
		if after.personal == heads.personal {
			return out, errors.New("AI push rejected; check write access to the personal branch")
		}
		// The next attempt compares all AI blob identities before rebasing on
		// the new parent. A browser-only change is safe; an AI change is not.
	}
	return out, errors.New("personal branch kept advancing during AI publication")
}

func (g gitClient) aiPaths(ctx context.Context, head string) (map[string]string, error) {
	raw, err := g.gitBounded(ctx, 2<<20, "--no-lazy-fetch", "ls-tree", "-r", "-z", head, "--", "agents")
	if err != nil {
		return nil, errors.New("unable to read AI tree")
	}
	out := map[string]string{}
	for _, entry := range strings.Split(strings.TrimSuffix(raw, "\x00"), "\x00") {
		if entry == "" {
			continue
		}
		meta, path, ok := strings.Cut(entry, "\t")
		fields := strings.Fields(meta)
		if !ok || !agentrecord.ValidPath(path) || len(fields) != 3 || fields[0] != "100644" || fields[1] != "blob" || !oidPattern.MatchString(fields[2]) || out[path] != "" {
			return nil, errors.New("invalid agents tree path or object")
		}
		out[path] = fields[2]
	}
	return out, nil
}
func (g gitClient) aiFiles(ctx context.Context, paths map[string]string) (AITree, error) {
	result := AITree{Files: map[string][]byte{}}
	var size int
	for path, oid := range paths {
		raw, err := g.gitBounded(ctx, agentrecord.MaxFile, "cat-file", "blob", oid)
		if err != nil {
			return AITree{}, errors.New("unable to read AI daily blob")
		}
		size += len(raw)
		if size > 128<<20 {
			return AITree{}, errors.New("AI tree exceeds read limit")
		}
		b := []byte(raw)
		rows, err := agentrecord.Decode(path, b)
		if err != nil {
			return AITree{}, err
		}
		result.Files[path] = b
		result.Records = append(result.Records, rows...)
	}
	if _, err := agentrecord.Analyze(result.Records); err != nil {
		return AITree{}, err
	}
	return result, nil
}
func (g gitClient) aiCommit(ctx context.Context, dir, head string, known map[string]string, changes map[string][]byte) (string, map[string]string, error) {
	tmp, err := os.MkdirTemp(dir, ".ai-stage-")
	if err != nil {
		return "", nil, err
	}
	defer os.RemoveAll(tmp)
	env := []string{}
	for _, v := range g.env {
		if !strings.HasPrefix(v, "GIT_INDEX_FILE=") {
			env = append(env, v)
		}
	}
	g.env = append(env, "GIT_INDEX_FILE="+filepath.Join(tmp, "index"))
	if _, err = g.git(ctx, "read-tree", head); err != nil {
		return "", nil, errors.New("unable to stage Git AI parent")
	}
	result := map[string]string{}
	for p, o := range known {
		result[p] = o
	}
	files := make([]string, 0, len(changes))
	for path, raw := range changes {
		if !agentrecord.ValidPath(path) {
			return "", nil, errors.New("invalid AI write path")
		}
		files = append(files, path)
		if len(raw) == 0 {
			if _, err = g.git(ctx, "update-index", "--force-remove", "--", path); err != nil {
				return "", nil, errors.New("unable to stage AI removal")
			}
			delete(result, path)
			continue
		}
		if _, err = agentrecord.Decode(path, raw); err != nil {
			return "", nil, err
		}
		file := filepath.Join(tmp, "payload")
		if err = os.WriteFile(file, raw, 0600); err != nil {
			return "", nil, err
		}
		oid, e := g.git(ctx, "hash-object", "-w", "--no-filters", "--", file)
		oid = strings.TrimSpace(oid)
		if e != nil || !oidPattern.MatchString(oid) {
			return "", nil, errors.New("unable to save AI blob")
		}
		if _, err = g.git(ctx, "update-index", "--add", "--cacheinfo", "100644,"+oid+","+path); err != nil {
			return "", nil, errors.New("unable to stage AI file")
		}
		result[path] = oid
	}
	raw, err := g.gitBounded(ctx, 2<<20, "diff-index", "--cached", "--name-only", "--no-renames", "-z", head, "--")
	actual := strings.Split(strings.TrimSuffix(raw, "\x00"), "\x00")
	slices.Sort(actual)
	slices.Sort(files)
	if err != nil || !slices.Equal(actual, files) {
		return "", nil, errors.New("Git AI staging affected unexpected paths")
	}
	tree, err := g.git(ctx, "write-tree")
	tree = strings.TrimSpace(tree)
	if err != nil || !oidPattern.MatchString(tree) {
		return "", nil, errors.New("unable to write AI commit tree")
	}
	commit, err := g.git(ctx, "-c", "user.useConfigOnly=true", "-c", "commit.gpgSign=false", "commit-tree", tree, "-p", head, "-m", "Update confirmed AI activity")
	commit = strings.TrimSpace(commit)
	if err != nil || !oidPattern.MatchString(commit) {
		return "", nil, errors.New("unable to create Git AI commit; check configured Git identity")
	}
	return commit, result, nil
}

func (g gitClient) verifyAICommit(ctx context.Context, commit string, want map[string]string) error {
	paths, err := g.aiPaths(ctx, commit)
	if err != nil || !maps.Equal(paths, want) {
		return errors.New("remote AI commit does not match the staged manifest")
	}
	if _, err = g.aiFiles(ctx, paths); err != nil {
		return errors.New("remote AI commit failed independent read-back")
	}
	return nil
}

type ConnectionInfo struct {
	Repository, Branch, Account, WriteAccess string
}

func Connection() (ConnectionInfo, error) {
	dir, err := connectionPath()
	if err != nil {
		return ConnectionInfo{}, err
	}
	cfg, _, err := readConnection(dir)
	if err != nil {
		return ConnectionInfo{}, err
	}
	return ConnectionInfo{cfg.Repository, cfg.PersonalBranch, cfg.GitHubLogin, cfg.RemoteWrite}, nil
}

func ConfigureAI(zone string, activate bool) error {
	dir, err := connectionPath()
	if err != nil {
		return err
	}
	return configureAI(dir, zone, activate)
}
func configureAI(dir, zone string, activate bool) error {
	if _, err := agentrecord.CanonicalDate(0, zone); err != nil {
		return err
	}
	lock, err := lockShadow(dir)
	if err != nil {
		return err
	}
	defer lock.Close()
	cfg, _, err := readConnection(dir)
	if err != nil {
		return err
	}
	if _, err = readBinding(dir, cfg); err != nil {
		return err
	}
	out, err := readAIOutput(dir)
	if err != nil {
		return err
	}
	if out.Repository != "" && (out.Repository != cfg.Repository || out.Branch != cfg.PersonalBranch) {
		return errors.New("Git AI state belongs to a different connection")
	}
	out.Enabled = out.Enabled || activate
	out.Repository, out.Branch = cfg.Repository, cfg.PersonalBranch
	if out.Timezone == "" {
		out.Timezone = zone
	}
	if out.WriteAccess == "" {
		out.WriteAccess = cfg.RemoteWrite
	}
	return saveAIOutput(dir, out)
}
