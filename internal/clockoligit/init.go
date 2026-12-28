// Package clockoligit validates and saves a Git connection. It is independent
// of tracking, attribution, and the browser bridge.
package clockoligit

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Clockoli/cli/internal/clockolitime"
	"github.com/Clockoli/cli/internal/privatefs"
)

const (
	connectionDir = "git-connection"
	configFile    = "connection.json"
	indexLimit    = 32 << 20
)

type configuration struct {
	Version         int    `json:"version"`
	Repository      string `json:"repository"`
	Remote          string `json:"remote"`
	LocalRepository string `json:"local_repository"`
	DefaultBranch   string `json:"default_branch"`
	PersonalBranch  string `json:"personal_branch"`
	GitHubLogin     string `json:"github_login"`
	GitHubUserID    int64  `json:"github_user_id"`
	StorageLogin    string `json:"storage_login"`
	Ownership       string `json:"ownership"`
	ReadAccess      string `json:"read_access"`
	LocalCommit     string `json:"local_commit"`
	RemoteWrite     string `json:"remote_write"`
}

type wizard struct {
	input  *bufio.Scanner
	output io.Writer
}

func (w wizard) ask(ctx context.Context, prompt string) (string, error) {
	if _, err := fmt.Fprint(w.output, prompt); err != nil {
		return "", err
	}
	type result struct {
		text string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		if !w.input.Scan() {
			err := w.input.Err()
			if err == nil {
				err = io.EOF
			}
			done <- result{err: err}
			return
		}
		done <- result{text: strings.TrimSpace(w.input.Text())}
	}()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case r := <-done:
		return r.text, r.err
	}
}

// Init interactively validates a connection and saves it under Clockoli's
// existing per-user configuration directory.
func Init(ctx context.Context, input io.Reader, output io.Writer) error {
	base, err := os.UserConfigDir()
	if err != nil {
		return fmt.Errorf("find the Clockoli configuration directory: %w", err)
	}
	return initialize(ctx, filepath.Join(base, "clockoli"), input, output, runCommand)
}

func initialize(ctx context.Context, root string, input io.Reader, output io.Writer, runner func(context.Context, string, []string, int, string, ...string) (string, error)) error {
	target := filepath.Join(root, connectionDir)
	if err := ensureUninitialized(target); err != nil {
		return err
	}
	w := wizard{input: bufio.NewScanner(input), output: output}
	w.input.Buffer(make([]byte, 4096), 4096)
	raw, err := w.ask(ctx, "GitHub time repository or personal branch URL: ")
	if err != nil {
		return fmt.Errorf("initialization interrupted: %w", err)
	}
	ref, err := parseReference(raw)
	if err != nil {
		return err
	}
	if err := privatefs.MkdirAll(root, 0700); err != nil {
		return fmt.Errorf("create Clockoli configuration directory: %w", err)
	}
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || privatefs.Perm(root, info) != 0700 {
		return fmt.Errorf("Clockoli configuration directory must be a private directory: %s", root)
	}
	stage, err := os.MkdirTemp(root, ".git-connection-")
	if err != nil {
		return fmt.Errorf("create isolated Git connection directory: %w", err)
	}
	defer os.RemoveAll(stage)
	repo := filepath.Join(stage, "repository")
	if err := privatefs.Mkdir(repo, 0700); err != nil {
		return err
	}
	g := gitClient{dir: repo, run: runner, env: gitEnvironment()}
	if _, err := g.git(ctx, "--version"); err != nil {
		return fmt.Errorf("install Git and make it available on PATH: %w", err)
	}
	if _, err := g.git(ctx, "init", "--bare", "--template=", "."); err != nil {
		return fmt.Errorf("Git cannot initialize its managed directory: %w", err)
	}
	readCtx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	done := w.progress("Authenticating with GitHub")
	login, err := g.useSSH(readCtx, ref)
	done(err)
	if err != nil {
		return err
	}
	fmt.Fprintf(output, "GitHub SSH account: %s\nRepository: %s\n", login, ref)

	done = w.progress("Resolving default and personal branches")
	branches, err := g.branches(readCtx, ref)
	done(err)
	if err != nil {
		return err
	}
	done = w.progress("Downloading repository branch tips")
	err = g.fetch(readCtx, ref, branches)
	done(err)
	if err != nil {
		return err
	}
	done = w.progress("Verifying repository and personal branch ownership")
	g.prefetchInitMarkers(readCtx, branches)
	rawMarker, err := g.gitFile(readCtx, branches.defaultBranch, ".clockoli/config.json", markerLimit)
	if err != nil || !validRepositoryMarker(rawMarker) {
		if err == nil {
			err = errors.New("invalid or unsupported .clockoli/config.json")
		}
		done(err)
		return fmt.Errorf("default branch %q is not a validated Clockoli time repository; check it in Clockoli: %w", branches.defaultBranch, err)
	}
	owner, err := g.owner(readCtx, branches.personal, login, ref.branch != "")
	done(err)
	if err != nil {
		return err
	}
	branch := branchForID(owner.GitHubUserID)
	done = w.progress("Reading and checking the personal task index")
	index, err := g.gitFile(readCtx, branch, ".clockoli/tasks.json", indexLimit)
	if err == nil {
		if checkErr := clockolitime.ValidateGitTaskIndex(index, owner.StorageLogin); checkErr != nil {
			err = fmt.Errorf("invalid .clockoli/tasks.json for %s; check the personal branch in Clockoli: %w", branch, checkErr)
		}
	}
	done(err)
	if err != nil {
		return err
	}
	cancel()
	if err := g.ensureIdentity(ctx, w); err != nil {
		return err
	}
	done = w.progress("Checking remote write access (dry run)")
	err = g.probeWrite(ctx, branch)
	done(err)
	if err != nil {
		return err
	}
	cfg := configuration{
		Version: 1, Repository: ref.coordinates, Remote: ref.remote, LocalRepository: filepath.Join(target, "repository"),
		DefaultBranch: branches.defaultBranch, PersonalBranch: branch, GitHubLogin: login,
		GitHubUserID: owner.GitHubUserID, StorageLogin: owner.StorageLogin,
		Ownership: "verified", ReadAccess: "verified", LocalCommit: "verified", RemoteWrite: "preliminary",
	}
	fmt.Fprintf(output, "Default branch: %s\nPersonal branch: %s\nOwnership: verified (%s, GitHub ID %d)\nRead access: verified\nLocal commit: verified\nRemote write access: preliminary (dry run passed; branch policies may still reject a real push)\nRepository directory: %s\nConfiguration file: %s\n",
		cfg.DefaultBranch, cfg.PersonalBranch, cfg.StorageLogin, cfg.GitHubUserID, cfg.LocalRepository, filepath.Join(target, configFile))
	answer, err := w.ask(ctx, "Save this connection? [y/N] ")
	if err != nil {
		return fmt.Errorf("initialization interrupted: %w", err)
	}
	if !strings.EqualFold(answer, "y") && !strings.EqualFold(answer, "yes") {
		fmt.Fprintln(output, "Connection was not saved.")
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := save(stage, target, cfg); err != nil {
		return fmt.Errorf("save Git connection: %w", err)
	}
	fmt.Fprintln(output, "Git connection saved.")
	return nil
}

func ensureUninitialized(path string) error {
	_, err := os.Lstat(path)
	switch {
	case err == nil:
		return fmt.Errorf("a Git connection path already exists at %s; review the existing connection before running init again", path)
	case errors.Is(err, os.ErrNotExist):
		return nil
	default:
		return err
	}
}

func save(stage, target string, cfg configuration) error {
	file, err := os.OpenFile(filepath.Join(stage, configFile), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(file)
	encoder.SetIndent("", "  ")
	err = encoder.Encode(cfg)
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := syncDirectory(stage); err != nil {
		return err
	}
	if err := ensureUninitialized(target); err != nil {
		return err
	}
	// The repository and config become visible together. A concurrent successful
	// init installs a nonempty directory which Rename cannot replace.
	if err := privatefs.Replace(stage, target); err != nil {
		return err
	}
	if err := syncDirectory(filepath.Dir(target)); err != nil {
		return errors.Join(err, privatefs.Replace(target, stage))
	}
	return nil
}

func syncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return privatefs.SyncDirectory(dir)
}

func (g gitClient) fetch(ctx context.Context, ref reference, branches remoteBranches) error {
	if _, err := g.git(ctx, "config", "--local", "remote.origin.url", ref.remote); err != nil {
		return err
	}
	for _, option := range [][]string{
		{"config", "--local", "remote.origin.promisor", "true"},
		{"config", "--local", "remote.origin.partialclonefilter", "blob:none"},
	} {
		if _, err := g.git(ctx, option...); err != nil {
			return err
		}
	}
	for _, args := range [][]string{{"remote", "get-url", "--all", "origin"}, {"remote", "get-url", "--push", "--all", "origin"}} {
		url, err := g.git(ctx, args...)
		if err != nil || strings.TrimSpace(url) != ref.remote {
			return errors.New("Git rewrites or adds an origin URL; verify that fetch and push use exactly the repository and SSH identity selected")
		}
	}
	args := []string{"fetch", "--depth=1", "--no-tags", "--filter=blob:none", "--no-recurse-submodules", "--refmap=", "origin"}
	names := branches.personal
	if !slices.Contains(names, branches.defaultBranch) {
		names = append([]string{branches.defaultBranch}, names...)
	}
	for _, branch := range names {
		args = append(args, "refs/heads/"+branch+":refs/remotes/origin/"+branch)
	}
	if _, err := g.git(ctx, args...); err != nil {
		return fmt.Errorf("fetch Clockoli branch tips: %w", err)
	}
	_, err := g.git(ctx, "symbolic-ref", "HEAD", "refs/remotes/origin/"+branches.defaultBranch)
	return err
}

// A partial clone would otherwise fetch each marker in its own SSH
// operation. Fetch only exact blobs from the fetched trees before the same
// size, type, owner and default repository checks.
func (g gitClient) prefetchInitMarkers(ctx context.Context, branches remoteBranches) {
	var objects []string
	add := func(branch, path string) {
		raw, err := g.git(ctx, "ls-tree", "refs/remotes/origin/"+branch, "--", path)
		fields := strings.Fields(raw)
		if err == nil && len(fields) == 4 && fields[3] == path && fields[1] == "blob" &&
			(fields[0] == "100644" || fields[0] == "100755") && oidPattern.MatchString(fields[2]) &&
			!slices.Contains(objects, fields[2]) {
			objects = append(objects, fields[2])
		}
	}
	add(branches.defaultBranch, ".clockoli/config.json")
	for _, branch := range branches.personal {
		add(branch, ".clockoli/user.json")
	}
	for len(objects) > 1 && ctx.Err() == nil {
		// Keep each command line within Windows process limits.
		n := min(128, len(objects))
		// The targets are blobs, so skip commit negotiation as Git's
		// own lazy promisor fetch does.
		args := append([]string{"-c", "fetch.negotiationAlgorithm=noop", "fetch", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules", "--filter=blob:none", "origin"}, objects[:n]...)
		if _, err := g.git(ctx, args...); err != nil {
			return // Ordinary verified reads can fall back to Git's lazy fetch.
		}
		objects = objects[n:]
	}
}

func (g gitClient) owner(ctx context.Context, branches []string, login string, explicit bool) (ownerMarker, error) {
	var match ownerMarker
	for _, branch := range branches {
		raw, err := g.gitFile(ctx, branch, ".clockoli/user.json", markerLimit)
		if err != nil {
			return match, fmt.Errorf("cannot verify branch ownership: %w; check the branch in Clockoli or supply your exact storage branch URL", err)
		}
		owner, err := parseOwner(raw, branch)
		if err != nil {
			return match, fmt.Errorf("cannot verify ownership of %s: %w", branch, err)
		}
		if !strings.EqualFold(owner.StorageLogin, login) {
			if explicit {
				return match, fmt.Errorf("branch %s belongs to storage login %q, but SSH authenticated as %q; check your SSH account or verify a renamed account in Clockoli", branch, owner.StorageLogin, login)
			}
			continue
		}
		if match.GitHubUserID != 0 {
			return match, fmt.Errorf("multiple personal branches claim storage login %q; resolve ownership in Clockoli before initializing", login)
		}
		match = owner
	}
	if match.GitHubUserID == 0 {
		return match, fmt.Errorf("no verified personal branch matches GitHub account %q; check your SSH account or verify a renamed account in Clockoli", login)
	}
	return match, nil
}

func (g gitClient) ensureIdentity(ctx context.Context, w wizard) error {
	_, authorErr := g.git(ctx, "-c", "user.useConfigOnly=true", "var", "GIT_AUTHOR_IDENT")
	_, committerErr := g.git(ctx, "-c", "user.useConfigOnly=true", "var", "GIT_COMMITTER_IDENT")
	if authorErr == nil && committerErr == nil {
		return nil
	}
	for _, field := range []struct{ config, prompt string }{
		{"user.name", "Git commit name (saved only in the managed repository): "},
		{"user.email", "Git commit email (saved only in the managed repository): "},
	} {
		value, err := g.git(ctx, "config", "--get", field.config)
		if err != nil && !exitCode(err, 1) {
			return fmt.Errorf("check Git commit identity: %w", err)
		}
		if strings.TrimSpace(value) != "" {
			continue
		}
		value, err = w.ask(ctx, field.prompt)
		if err != nil {
			return fmt.Errorf("initialization interrupted: %w", err)
		}
		if value == "" || strings.ContainsAny(value, "\r\n\x00<>") {
			return fmt.Errorf("enter a valid Git %s or configure it before running init", field.config)
		}
		if _, err := g.git(ctx, "config", "--local", "--", field.config, value); err != nil {
			return fmt.Errorf("configure local Git identity: %w", err)
		}
	}
	return nil
}

func (g gitClient) probeWrite(ctx context.Context, branch string) error {
	tip := "refs/remotes/origin/" + branch
	// The probe shares the original tree and is unreachable from every ref.
	// Force signing off for this local capability check to avoid pinentry.
	commit, err := g.git(ctx, "-c", "commit.gpgSign=false", "commit-tree", tip+"^{tree}", "-p", tip, "-m", "Clockoli local connection probe")
	commit = strings.TrimSpace(commit)
	if err != nil {
		return fmt.Errorf("local Git commit check failed; verify Git author and committer settings: %w", err)
	}
	if !oidPattern.MatchString(commit) {
		return errors.New("Git did not return a valid local probe commit")
	}
	result, err := g.git(ctx, "push", "--dry-run", "--porcelain", "--no-verify", "--no-signed", "--no-follow-tags",
		"--recurse-submodules=no", "origin", commit+":refs/heads/"+branch)
	if err != nil {
		return fmt.Errorf("read access and local commit verified, but the push dry run failed; check write access to the personal branch: %w", err)
	}
	for _, line := range strings.Split(result, "\n") {
		fields := strings.SplitN(line, "\t", 3)
		if len(fields) == 3 && fields[0] == " " && fields[1] == commit+":refs/heads/"+branch {
			return nil
		}
	}
	return errors.New("push dry run did not confirm a fast-forward of the existing personal branch; recheck its current state")
}
