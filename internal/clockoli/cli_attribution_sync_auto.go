package clockoli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/Clockoli/cli/internal/attributionprovider"
	"github.com/Clockoli/cli/internal/clockolitime"
	"github.com/Clockoli/cli/pkg/ai"
	"github.com/pelletier/go-toml/v2"
)

// Immutable owner-only inputs preserve run's exact hashing and replay contract.
func automaticPrivateInput(root, name string, body []byte) (string, error) {
	path := filepath.Join(root, name)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err == nil {
		_, err = f.Write(body)
		if err == nil {
			err = f.Sync()
		}
		if e := f.Close(); err == nil {
			err = e
		}
		if err != nil {
			os.Remove(path)
			return "", err
		}
	} else if !errors.Is(err, os.ErrExist) {
		return "", err
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() != int64(len(body)) {
		return "", errors.New("unsafe private input")
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, body) {
		return "", errors.New("private input changed")
	}
	return path, nil
}

func automaticCodexModel() (string, error) {
	root := os.Getenv("CODEX_HOME")
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		root = filepath.Join(home, ".codex")
	}
	raw, err := os.ReadFile(filepath.Join(root, "config.toml"))
	if errors.Is(err, os.ErrNotExist) {
		return attributionprovider.CodexCLIDefaultModel, nil
	}
	if err != nil || len(raw) > 1<<20 {
		return "", errors.New("Codex model unavailable")
	}
	var config struct {
		Model string `toml:"model"`
	}
	if toml.Unmarshal(raw, &config) != nil {
		return "", errors.New("Codex model unavailable")
	}
	if config.Model == "" {
		return attributionprovider.CodexCLIDefaultModel, nil
	}
	if len(config.Model) > 64 || strings.IndexFunc(config.Model, func(r rune) bool { return r < 33 || r > 126 }) >= 0 {
		return "", errors.New("Codex model unavailable")
	}
	return config.Model, nil
}

func automaticEmptyHermesState(path string) error {
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
			return errors.New("unsafe Hermes state")
		}
		if err := ai.CheckHermesSourceSealed(path); err != nil {
			return err
		}
		// An existing placeholder must remain empty. It cannot stand in for
		// a missing live source or an accidentally copied historical database.
		db, err := sql.Open("sqlite", path)
		if err != nil {
			return err
		}
		defer db.Close()
		for _, table := range []string{"sessions", "messages"} {
			var count int
			if err := db.QueryRow("select count(*) from " + table).Scan(&count); err != nil || count != 0 {
				return errors.New("nonempty or invalid Hermes placeholder")
			}
		}
		return ai.CheckHermesSourceSealed(path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return err
	}
	_, err = db.Exec(`create table sessions(id text,started_at real,ended_at real,title text,cwd text,git_repo_root text,git_branch text,parent_session_id text,created_source text); create table messages(id integer,session_id text,timestamp real,content text,message_uid text,role text,display_kind text,_compressed_summary integer)`)
	if e := db.Close(); err == nil {
		err = e
	}
	if err != nil {
		os.Remove(path)
		return err
	}
	return os.Chmod(path, 0600)
}

// Recheck absence at the point of creating/reusing a placeholder. Discovery
// failures and late arrivals both fail closed instead of hiding live work.
func automaticHermesState(ctx context.Context, root string, sources []ai.LocalActivitySource, discover func(context.Context) ([]ai.LocalActivitySource, error)) (string, error) {
	if len(sources) != 0 {
		return automaticSealedHermesState(ctx, root, sources)
	}
	again, err := discover(ctx)
	if err != nil || len(again) != 0 || ctx.Err() != nil {
		return "", errAutomaticHermesSeal
	}
	state := filepath.Join(root, "empty-hermes.sqlite")
	if err := automaticEmptyHermesState(state); err != nil {
		return "", err
	}
	// Creating or checking the placeholder can take long enough for a live
	// database to appear after the first empty inventory. Do not return it in
	// that case; absence cannot be pinned across a concurrent creation.
	again, err = discover(ctx)
	if err != nil || len(again) != 0 || ctx.Err() != nil {
		return "", errAutomaticHermesSeal
	}
	return state, nil
}

func runAutomaticAttributionSync(t clockolitime.TransportSnapshot, consentPath string, out, diag io.Writer) int {
	partial := func(reason string) int {
		return attributionResult(out, diag, attributionSyncReport("partial", reason), 1)
	}
	c, err := automaticSyncScope(t)
	if err != nil || !filepath.IsAbs(t.Directory) {
		return partial("time_scope_ambiguous")
	}
	root := filepath.Dir(consentPath)
	hermesSources, err := ai.LocalHermesSQLiteSources(context.Background())
	if err != nil {
		return partial("hermes_discovery_unavailable")
	}
	// Never substitute an empty placeholder for a discovered live database.
	state, err := automaticHermesState(context.Background(), root, hermesSources, ai.LocalHermesSQLiteSources)
	if err != nil {
		return partial("sealed_hermes_unavailable")
	}
	inventory, err := automaticAttributionSourceMap(context.Background(), state)
	if err != nil || len(inventory) == 0 {
		return partial("source_map_incomplete")
	}
	raw, err := json.Marshal(inventory)
	if err != nil {
		return partial("source_map_incomplete")
	}
	digest := sha256.Sum256(raw)
	sourceMap, err := automaticPrivateInput(root, "source-map-"+hex.EncodeToString(digest[:])+".json", raw)
	if err != nil {
		return partial("source_map_incomplete")
	}
	graph, err := automaticPrivateInput(root, "empty-graph.json", []byte(`{"nodes":[],"edges":[]}`))
	if err != nil {
		return partial("graph_unavailable")
	}
	executable, err := exec.LookPath("codex")
	if err != nil {
		return partial("codex_cli_unavailable")
	}
	executable, err = filepath.Abs(executable)
	if err != nil {
		return partial("codex_cli_unavailable")
	}
	model, err := automaticCodexModel()
	if err != nil {
		return partial("codex_model_unavailable")
	}
	// Replay the sealed completion immediately before handing its directory to
	// the advanced run's own complete-snapshot validator.
	nonce := filepath.Base(t.Directory)
	again, err := clockolitime.LoadTransport(filepath.Dir(t.Directory), nonce)
	if err != nil || again.Repository != t.Repository || len(again.Actors) != 1 || again.Actors[0] != t.Actors[0] {
		return partial("time_snapshot_changed")
	}
	c.prepare.DB = filepath.Join(root, "activity.sqlite")
	c.prepare.SourceMap = sourceMap
	c.prepare.IdentityKey = filepath.Join(root, "identity.key")
	c.prepare.AliasKey = filepath.Join(root, "alias.key")
	c.prepare.HermesState = state
	c.prepare.Graph = graph
	c.cacheRoot = filepath.Join(root, "cache")
	c.codexExecutable = executable
	c.codexModel = model
	args := []string{"--db", c.prepare.DB, "--directory", c.prepare.Directory, "--source-map", c.prepare.SourceMap, "--identity-key", c.prepare.IdentityKey, "--alias-key", c.prepare.AliasKey, "--hermes-state", c.prepare.HermesState, "--graph", c.prepare.Graph, "--cache-root", c.cacheRoot, "--storage-login", c.prepare.StorageLogin, "--destination", c.prepare.Destination, "--actor-kind", c.prepare.ActorKind, "--actor-id", c.prepare.ActorID, "--cohort-start-utc", c.prepare.CohortStartUTC, "--cutoff-utc", c.prepare.CutoffUTC, "--complete", "--attest-unfiltered", "--provider", "codex", "--codex-executable", c.codexExecutable, "--codex-model", c.codexModel}
	return runAttributionRun(args, out, diag)
}
