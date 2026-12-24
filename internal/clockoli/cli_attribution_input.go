package clockoli

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/clockoligit"
	"github.com/Clockoli/cli/internal/clockolitime"
	"github.com/Clockoli/cli/internal/privatefs"
)

const inputUsage = "Usage: clockoli attribution input status|bridge|git | bind --confirm-repository OWNER/REPO [--from-ledger | ABSOLUTE_SEALED_GENERATION]"
const inputFile = "attribution-input"

func attributionInputMode(root string) (string, error) {
	path := filepath.Join(root, inputFile)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "bridge", nil
	}
	if err != nil || !info.Mode().IsRegular() || privatefs.Perm(path, info) != 0600 || info.Size() > 8 {
		return "unavailable", errors.New("invalid attribution input setting")
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return "unavailable", err
	}
	switch string(body) {
	case "bridge\n":
		return "bridge", nil
	case "git\n":
		return "git", nil
	default:
		return "unavailable", errors.New("invalid attribution input setting")
	}
}

func saveAttributionInput(root, mode string) error {
	if mode != "bridge" && mode != "git" {
		return errors.New("unknown attribution input")
	}
	file, err := os.CreateTemp(root, ".attribution-input-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = fmt.Fprintln(file, mode)
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return privatefs.Replace(file.Name(), filepath.Join(root, inputFile))
}

func runAttributionInput(args []string, out, diag io.Writer) int {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprintln(out, inputUsage)
		return 0
	}
	if len(args) != 1 && args[0] != "bind" {
		fmt.Fprintln(diag, inputUsage)
		return 2
	}
	path, err := attributionConsentPath()
	if err != nil {
		return 1
	}
	root := filepath.Dir(path)
	switch args[0] {
	case "status":
		mode, err := attributionInputMode(root)
		status := clockoligit.ShadowHealth(time.Now())
		_ = json.NewEncoder(out).Encode(map[string]any{"source": mode, "git_scope_bound": clockoligit.AttributionBound(), "git": status})
		if err != nil {
			return 1
		}
		return 0
	case "bridge", "git":
		if args[0] == "git" && !clockoligit.AttributionBound() {
			fmt.Fprintln(diag, "Bind the existing verified repository scope before selecting Git attribution.")
			return 1
		}
		if err := privatefs.MkdirAll(root, 0700); err != nil {
			return 1
		}
		lock, err := lockSync(root)
		if err != nil {
			fmt.Fprintln(diag, "Attribution is busy; retry after the current cycle.")
			return 1
		}
		defer lock.Close()
		if err := saveAttributionInput(root, args[0]); err != nil {
			fmt.Fprintln(diag, "Unable to save attribution input.")
			return 1
		}
		fmt.Fprintln(out, args[0])
		return 0
	case "bind":
		flags := flag.NewFlagSet("attribution input bind", flag.ContinueOnError)
		flags.SetOutput(diag)
		repository := flags.String("confirm-repository", "", "verified owner/repository shown in Clockoli Settings")
		fromLedger := flags.Bool("from-ledger", false, "bind an independently verified previously published local ledger scope")
		if err := flags.Parse(args[1:]); err != nil || *repository == "" ||
			(*fromLedger && flags.NArg() != 0) || (!*fromLedger && (flags.NArg() != 1 || !filepath.IsAbs(flags.Arg(0)))) {
			fmt.Fprintln(diag, inputUsage)
			return 2
		}
		if *fromLedger {
			d := dailyRun{root: root}
			if d.read() != nil || d.Repo <= 0 || d.Publication <= 0 || d.Matching <= 0 {
				fmt.Fprintln(diag, "No previously published ledger scope is available to verify.")
				return 1
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			if err := clockoligit.BindLedgerAttribution(ctx, *repository, d.Repo, func(t clockolitime.TransportSnapshot) error {
				if t.Repository.Branch != d.Branch || t.Repository.StorageLogin != d.Login {
					return errors.New("Git and the last published ledger refer to different storage scopes")
				}
				return verifyGitLedgerScope(ctx, root, t)
			}); err != nil {
				fmt.Fprintln(diag, err)
				return 1
			}
			fmt.Fprintln(out, "Git attribution scope bound from the existing ledger.")
			return 0
		}
		sealed := filepath.Clean(flags.Arg(0))
		bridge, err := clockolitime.LoadTransport(filepath.Dir(sealed), filepath.Base(sealed))
		if err != nil {
			fmt.Fprintln(diag, "The selected sealed bridge generation is unavailable.")
			return 1
		}
		if err := clockoligit.BindAttribution(context.Background(), bridge, *repository); err != nil {
			fmt.Fprintln(diag, err)
			return 1
		}
		fmt.Fprintln(out, "Git attribution scope verified and bound.")
		return 0
	default:
		fmt.Fprintln(diag, inputUsage)
		return 2
	}
}

func loadAttributionInput(ctx context.Context, mode string) (clockolitime.TransportSnapshot, string, error) {
	switch mode {
	case "bridge":
		t, err := clockolitime.AwaitBridgeTransport(ctx)
		if err != nil {
			return t, "unavailable", err
		}
		return t, "fresh", nil
	case "git":
		return clockoligit.AttributionInput(ctx)
	default:
		return clockolitime.TransportSnapshot{}, "unavailable", errors.New("invalid attribution input setting")
	}
}

// The output uses a verified browser directory when available. The Git
// snapshot supplies the entire calendar projection for a Git matching pass.
func publishStrategyInputCalendar(t clockolitime.TransportSnapshot, now time.Time, partial bool) (limited, pending bool, err error) {
	if t.Directory == "" {
		bridge, err := latestCalendarSnapshot()
		if err != nil || bridge.Repository.ID != t.Repository.ID || bridge.Repository.Branch != t.Repository.Branch ||
			bridge.Repository.StorageLogin != t.Repository.StorageLogin || len(bridge.Actors) != 1 || len(t.Actors) != 1 ||
			bridge.Actors[0] != t.Actors[0] {
			return false, true, nil
		}
		t.Directory = bridge.Directory
	}
	_, limited, err = publishCalendarAt(t, now, partial)
	return limited, err != nil, err
}

// Verify actual scoped entries in addition to the background status. Neither
// the local repository name nor the numeric ID alone establishes ledger scope.
func verifyGitLedgerScope(ctx context.Context, root string, t clockolitime.TransportSnapshot) error {
	if len(t.Actors) != 1 {
		return errors.New("cannot verify an ambiguous Git ledger actor")
	}
	path := filepath.Join(root, "activity.sqlite")
	store, err := activitystore.OpenExisting(ctx, activitystore.Options{ConfigDir: root, DBPath: path})
	if err != nil {
		return errors.New("the existing activity ledger is unavailable")
	}
	defer store.Close()
	actor := t.Actors[0]
	scope := store.ScopedID("clockoli-time-scope", fmt.Sprintf("github:%d:%s", t.Repository.ID, t.Repository.Branch),
		t.Repository.StorageLogin, actor.Kind, actor.ID)
	records := make(map[string]clockolitime.Record, len(t.Snapshot.Records))
	for _, r := range t.Snapshot.Records {
		records[store.ScopedID("clockoli-time-record", scope, r.ID)] = r
	}
	u := url.URL{Scheme: "file", Path: sqliteURIPath(path), RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `SELECT t.id,t.task_id,t.start_ms,t.end_ms
		FROM time_entries t JOIN time_scopes sc ON sc.id=t.scope_id
		WHERE t.scope_id=? AND sc.projection='phase4a' AND sc.last_completeness='complete'`, scope)
	if err != nil {
		return errors.New("cannot verify the previously imported time scope")
	}
	defer rows.Close()
	for rows.Next() {
		var record, task string
		var start, end int64
		if err := rows.Scan(&record, &task, &start, &end); err != nil {
			return err
		}
		if r, ok := records[record]; ok && r.StartUTC.UnixMilli() == start && r.EndUTC.UnixMilli() == end &&
			task == store.ScopedID("clockoli-time-task", scope, r.TaskKind, r.TaskID) {
			return nil
		}
	}
	return errors.New("no validated Git record matches the previously published ledger scope")
}
