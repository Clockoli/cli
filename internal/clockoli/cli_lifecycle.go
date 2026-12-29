package clockoli

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Clockoli/cli/internal/agentrecord"
	"github.com/Clockoli/cli/internal/clockoligit"
	"github.com/Clockoli/cli/internal/clockolitime"
	"github.com/Clockoli/cli/internal/privatefs"
	"github.com/Clockoli/cli/internal/terminalui"
	"github.com/gofrs/flock"
)

const lifecycleFile = "tracking-mode"

func trackingMode(root string) (string, error) {
	path := filepath.Join(root, lifecycleFile)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil || !info.Mode().IsRegular() || privatefs.Perm(path, info) != 0600 || info.Size() > 8 {
		return "", errors.New("invalid Clockoli tracking setting")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	switch string(b) {
	case "running\n", "stopped\n":
		return strings.TrimSpace(string(b)), nil
	}
	return "", errors.New("invalid Clockoli tracking setting")
}
func saveTrackingMode(root, mode string) error {
	f, err := os.CreateTemp(root, ".tracking-mode-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = fmt.Fprintln(f, mode)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return privatefs.Replace(f.Name(), filepath.Join(root, lifecycleFile))
}
func trackingLock(root, name string) *flock.Flock {
	return flock.New(filepath.Join(root, name+".lock"), flock.SetPermissions(0600))
}

func calendarTimezone() string {
	// Match the host calendar on Unix. Persist the first usable IANA zone
	// in the Git output settings; later changes do not move existing records.
	link, _ := filepath.EvalSymlinks("/etc/localtime")
	_, zone, _ := strings.Cut(filepath.ToSlash(link), "/zoneinfo/")
	for _, candidate := range []string{strings.TrimPrefix(os.Getenv("TZ"), ":"), time.Now().Location().String(), zone} {
		if _, err := agentrecord.CanonicalDate(0, candidate); err == nil {
			return candidate
		}
	}
	return "UTC"
}

// Preserve the established numeric bridge scope only after proving that the
// configured branch overlaps its complete ledger. A fresh installation uses
// the native Git identity and never needs browser account metadata.
func ensureLifecycleBinding(ctx context.Context, root string, connection clockoligit.ConnectionInfo) error {
	if clockoligit.AttributionBound() {
		return nil
	}
	path := filepath.Join(root, "activity.sqlite")
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return clockoligit.BindNativeAttribution(ctx, connection.Repository)
	} else if err != nil {
		return err
	}
	uri := url.URL{Scheme: "file", Path: sqliteURIPath(path), RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return err
	}
	defer db.Close()
	var scopes int
	if err = db.QueryRowContext(ctx, `SELECT count(*) FROM time_scopes WHERE projection='phase4a' AND last_completeness='complete'`).Scan(&scopes); err != nil {
		return err
	}
	if scopes == 0 {
		return clockoligit.BindNativeAttribution(ctx, connection.Repository)
	}
	d := dailyRun{root: root}
	if d.read() != nil || d.Repo <= 0 || d.Branch != connection.Branch {
		return errors.New("cannot identify the previous attribution scope; restore the Git binding or use the ledger recovery diagnostic")
	}
	return clockoligit.BindLedgerAttribution(ctx, connection.Repository, d.Repo, func(t clockolitime.TransportSnapshot) error {
		return verifyGitLedgerScope(ctx, root, t)
	})
}

func runLifecycle(ctx context.Context, command string, out io.Writer) error {
	return runLifecycleWithScheduler(ctx, command, os.Stdin, out, localBackgroundScheduler)
}

func runLifecycleWithScheduler(ctx context.Context, command string, in io.Reader, out io.Writer, schedulerFor func(string) (backgroundScheduler, error)) error {
	ui := terminalui.New(out)
	connection, err := clockoligit.Connection()
	if command == "init" {
		if err != nil {
			if e := clockoligit.Init(ctx, in, out); e != nil {
				return e
			}
			connection, err = clockoligit.Connection()
			if err != nil {
				return nil
			} // The existing wizard reports a declined save.
		} else {
			ui.Note(terminalui.Success, "Already connected to "+connection.Repository)
		}
	}
	if command == "status" {
		return showLifecycle(out, connection, err, schedulerFor)
	}
	if command == "start" && err != nil {
		return errors.New("run clockoli init to connect your Clockoli repository")
	}
	consent, e := attributionConsentPath()
	if e != nil {
		return e
	}
	root := filepath.Dir(consent)
	if command == "init" {
		if e := ensureLifecycleBinding(ctx, root, connection); e != nil {
			return e
		}
		if e := clockoligit.ConfigureAI(calendarTimezone(), false); e != nil {
			return e
		}
		ui.Blank()
		ui.Text("Run clockoli start to begin tracking.")
		return nil
	}
	scheduler, e := schedulerFor(root)
	if e != nil {
		return e
	}
	installed, loaded := scheduler.status()
	if command == "stop" && !installed && !loaded {
		ui.Note(terminalui.Muted, "Clockoli is already stopped")
		return nil
	}
	if e = privatefs.MkdirAll(root, 0700); e != nil {
		return e
	}
	guard := trackingLock(root, "lifecycle")
	if ok, e := guard.TryLock(); e != nil || !ok {
		return errors.New("another Clockoli start or stop is in progress")
	}
	defer guard.Close()
	installed, loaded = scheduler.status()

	if command == "stop" {
		// A wake that starts after this marker becomes visible exits before
		// collection. Wait for any old wake to finish committing its work.
		if e = saveTrackingMode(root, "stopped"); e != nil {
			return e
		}
		cycle := trackingLock(root, "background-cycle")
		defer cycle.Close()
		if ok, e := cycle.TryLockContext(ctx, time.Second); e != nil || !ok {
			return errors.New("Clockoli is stopping; wait for the current operation to finish and retry stop")
		}
		if e = scheduler.pause(); e != nil {
			return e
		}
		ui.Note(terminalui.Success, "Clockoli stopped")
		return nil
	}

	previous, e := trackingMode(root)
	if e != nil {
		return e
	}
	if previous == "running" && loaded {
		ui.Note(terminalui.Muted, "Clockoli is already scheduled")
		ui.Field("Repository", connection.Repository)
		ui.Text("Check progress with clockoli status.")
		return nil
	}
	if e = ensureLifecycleBinding(ctx, root, connection); e != nil {
		return e
	}
	var job backgroundJob
	if !installed {
		job.binary, e = os.Executable()
		if e != nil || !filepath.IsAbs(job.binary) {
			return errors.New("cannot locate the Clockoli binary")
		}
		job.provider, e = automaticCodexExecutable()
		if e != nil || !filepath.IsAbs(job.provider) {
			return errors.New("install and sign in to the Codex CLI before starting Clockoli")
		}
		job.collect, job.match = 3*time.Minute, 30*time.Minute
	}

	if allowed, e := attributionHistoryConsent(consent, true); e != nil || !allowed {
		return errors.New("unable to save local tracking consent")
	}
	if e = saveAttributionInput(root, "git"); e != nil {
		return e
	}
	if e = clockoligit.ConfigureAI(calendarTimezone(), true); e != nil {
		return e
	}
	if e = saveTrackingMode(root, "running"); e != nil {
		return e
	}
	if !installed {
		e = scheduler.enable(job)
	} else if !loaded {
		e = scheduler.resume()
	}
	if e != nil {
		_ = saveTrackingMode(root, "stopped")
		return e
	}
	ui.Note(terminalui.Success, "Clockoli started")
	ui.Blank()
	ui.Field("Repository", connection.Repository)
	ui.Field("Account", connection.Account)
	ui.Field("Attribution", "Codex CLI")
	boundary := lifecycleBoundary(root)
	if !installed && boundary == "" {
		ui.Field("Initial history", "Last 7 days")
	} else if at, err := time.Parse(time.RFC3339Nano, boundary); err == nil {
		ui.Field("History since", statusTime(at.UnixMilli()))
	}
	if !installed {
		ui.Field("Collection", "Every 3 minutes")
		ui.Field("Matching", "Every 30 minutes when due")
	}
	ui.Blank()
	if !loaded {
		wake := "Collection requested"
		if !installed && boundary == "" {
			wake = "Initial collection requested"
		}
		ui.Note(terminalui.Active, wake)
		ui.Blank()
	}
	ui.Text("Check progress with clockoli status.")
	return nil
}

func showLifecycle(out io.Writer, connection clockoligit.ConnectionInfo, connectionErr error, schedulerFor func(string) (backgroundScheduler, error)) error {
	return showLifecycleUI(terminalui.New(out), connection, connectionErr, schedulerFor)
}

func showLifecycleUI(ui terminalui.UI, connection clockoligit.ConnectionInfo, connectionErr error, schedulerFor func(string) (backgroundScheduler, error)) error {
	if connectionErr != nil {
		ui.Title("Clockoli", terminalui.Active, "Connection needed")
		ui.Text("Run clockoli init to check your connection.")
		return nil
	}
	path, err := attributionConsentPath()
	if err != nil {
		return err
	}
	root := filepath.Dir(path)
	d := dailyRun{root: root}
	if err = d.read(); err != nil {
		return errors.New("unable to read background tracking status")
	}
	mode, err := trackingMode(root)
	if err != nil {
		return err
	}
	scheduler, err := schedulerFor(root)
	if err != nil {
		return err
	}
	runtimeKnown := scheduler.runtime != nil
	var runtime schedulerRuntime
	if runtimeKnown {
		runtime = scheduler.runtime()
	} else {
		_, runtime.loaded = scheduler.status()
	}
	git := clockoligit.ShadowHealth(time.Now())
	p, err := clockoligit.AIStatus()
	if err != nil {
		return errors.New("unable to read Git publication status")
	}
	renderLifecycleStatus(ui, connection, mode, d, runtime, runtimeKnown, git, p, time.Now())
	return nil
}
