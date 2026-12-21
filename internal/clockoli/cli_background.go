package clockoli

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"github.com/Clockoli/cli/internal/privatefs"
	"io"
	"os"
	"os/exec"
	pathpkg "path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/clockolitime"
	"github.com/Clockoli/cli/pkg/ai"
	"github.com/gofrs/flock"
)

const dailyLabel = "com.clockoli.attribution"
const defaults = "Usage: clockoli attribution background enable [--collect-every 3m] [--match-every 30m] [--context-depth 2] [--review-after 72h] | disable | status"

// Only timestamps, a closed set of states and scope travel through the
// calendar folder. Never write errors, command lines or native identities.
type dailyHealth struct {
	Version     int    `json:"version"`
	Repo        int64  `json:"repo"`
	Branch      string `json:"branch"`
	Login       string `json:"login"`
	Collection  int64  `json:"collection"`
	Matching    int64  `json:"matching"`
	Publication int64  `json:"publication"`
	Partial     bool   `json:"partial"`
	Phase       string `json:"phase"`
}
type dailyRun struct {
	Engine           string          `json:"engine,omitempty"`
	EvidenceVersion  int             `json:"evidence_version,omitempty"`
	Buffered         map[string]bool `json:"collected_while_busy,omitempty"`
	Recent           bool            `json:"recent_peers,omitempty"`
	Pending          map[string]bool `json:"pending_agents,omitempty"`
	Catalog          string          `json:"catalog_digest,omitempty"`
	Maintenance      int64           `json:"maintenance_ms,omitempty"`
	CacheMaintenance int64           `json:"cache_maintenance_ms,omitempty"`
	Direct           bool            `json:"direct_only,omitempty"`
	dailyHealth
	Groups          map[string]dailyMatch `json:"groups,omitempty"`
	Sources         []collectionHarness   `json:"sources,omitempty"`
	Withheld        int                   `json:"withheld,omitempty"`
	ResponsesReady  bool                  `json:"codex_refresh_complete"`
	Reason          string                `json:"reason,omitempty"`
	Calls           *int                  `json:"provider_calls"`
	Cases           int                   `json:"provider_cases"`
	Published       int                   `json:"published_decisions"`
	Deferred        *int                  `json:"deferred_sources"`
	Started         int64                 `json:"started_ms"`
	Finished        int64                 `json:"finished_ms"`
	CompletionSince int64                 `json:"completion_since_ms,omitempty"`
	ScheduledMatch  int64                 `json:"match_started_ms,omitempty"`
	Retry           bool                  `json:"retry"`
	PublishPending  bool                  `json:"publish_pending,omitempty"`
	root            string
	interval        time.Duration
	contextDepth    int
	reviewAfter     time.Duration
}

// Upgrade existing linked turns once under the sync lock. Re-read only
// committed native prefixes. No new decisions or model requests are involved.
// An unavailable source must never hold up the other collectors.
func refreshLinkedResponses(ctx context.Context) bool {
	store, err := activitystore.OpenExistingWritable(ctx, activitystore.Options{})
	if err != nil {
		return false
	}
	defer store.Close()
	sources, err := ai.LocalCodexSources(ctx)
	if err != nil {
		return false
	}
	complete := true
	for _, source := range sources {
		id, err := store.SourceID("codex", "jsonl", source.Path)
		if err != nil {
			complete = false
			continue
		}
		cursor, ok, err := store.Cursor(ctx, id)
		if err != nil {
			complete = false
			continue
		}
		if ok && cursor.Status == "complete" && activitycollect.CollectLinkedCodex(ctx, store, source.Path) != nil {
			complete = false
		}
	}
	return complete
}

func lockSync(dir string) (*flock.Flock, error) {
	path := filepath.Join(dir, "sync.lock")
	if info, e := os.Lstat(path); e == nil && !info.Mode().IsRegular() || e != nil && !os.IsNotExist(e) {
		return nil, errors.New("unsafe lock")
	}
	l := flock.New(path, flock.SetPermissions(0600))
	if ok, e := l.TryLock(); e != nil || !ok {
		return nil, errors.New("sync busy")
	}
	return l, nil
}

func (d *dailyRun) due(now time.Time) bool {
	anchor := d.ScheduledMatch
	if anchor <= 0 || anchor > d.Matching {
		anchor = d.Matching
	}
	last := time.UnixMilli(anchor)
	return d.Retry || d.Groups["codex"].Reason == "source_selection_changed" || d.Phase == "paused" || d.Phase == "waiting" || d.Matching == 0 || now.Before(last) || now.Sub(last) >= d.interval
}

func (d *dailyRun) read() error {
	p := filepath.Join(d.root, "background.json")
	info, e := os.Lstat(p)
	if os.IsNotExist(e) {
		return nil
	}
	if e != nil || !info.Mode().IsRegular() || privatefs.Perm(p, info) != 0600 || info.Size() > 4096 {
		return errors.New("invalid progress")
	}
	raw, e := os.ReadFile(p)
	if e != nil {
		return e
	}
	return json.Unmarshal(raw, d)
}

func (d *dailyRun) persist() error {
	d.Version = 1
	f, e := os.CreateTemp(d.root, ".daily-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	e = json.NewEncoder(f).Encode(d)
	if e == nil {
		e = f.Sync()
	}
	if closeErr := f.Close(); e == nil {
		e = closeErr
	}
	if e != nil {
		return e
	}
	if e = privatefs.Replace(f.Name(), filepath.Join(d.root, "background.json")); e != nil {
		return e
	}
	if d.Repo != 0 {
		if dir, _, err := clockolitime.BridgeDirectory(); err == nil {
			raw, _ := json.Marshal(d.dailyHealth)
			// The browser may be disconnected. Progress is independent of that folder.
			_ = clockolitime.WriteCalendarHealth(dir, raw)
		}
	}
	return nil
}

func (d *dailyRun) stage(phase string) {
	d.Phase = phase
	_ = d.persist()
}

func backgroundPlist(binary, bridge, path string, collect, match time.Duration, extra ...string) string {
	esc := func(v string) string { var b bytes.Buffer; _ = xml.EscapeText(&b, []byte(v)); return b.String() }
	env := ""
	if bridge != "" {
		env = "<key>CLOCKOLI_BRIDGE_DIR</key><string>" + esc(bridge) + "</string>"
	}
	var args strings.Builder
	for _, entry := range extra {
		args.WriteString("<string>" + esc(entry) + "</string>\n")
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>%s</string>
<key>WorkingDirectory</key><string>%s</string>
<key>ProgramArguments</key><array>
<string>%s</string><string>attribution</string><string>background</string><string>tick</string>
<string>--match-every</string><string>%s</string>
%s
</array>
<key>EnvironmentVariables</key><dict><key>PATH</key><string>%s</string>%s</dict>
<key>RunAtLoad</key><true/>
<key>StartInterval</key><integer>%d</integer>
<key>ProcessType</key><string>Background</string>
<key>Umask</key><integer>63</integer>
</dict></plist>
`, dailyLabel, esc(pathpkg.Dir(binary)), esc(binary), match, args.String(), esc(path), env, int(collect.Seconds()))
}

func runBackground(args []string, out, diag io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(diag, defaults)
		return 2
	}
	flags := flag.NewFlagSet("background", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	collect := flags.Duration("collect-every", 3*time.Minute, "")
	match := flags.Duration("match-every", 30*time.Minute, "")
	depth := flags.Int("context-depth", 2, "")
	review := flags.Duration("review-after", 72*time.Hour, "")
	arguments := args[1:]
	// Existing launchd jobs can still carry the former opt-in argument. A
	// timer wake accepts it once as a compatibility marker; new jobs never
	// emit it, and interactive commands do not expose an algorithm selector.
	if args[0] == "tick" {
		clean := make([]string, 0, len(arguments))
		for _, arg := range arguments {
			if arg == "--strategy-d" || arg == "--strategy-d=true" {
				fmt.Fprintln(diag, "Legacy background job detected; disable and enable it when convenient to update its launchd arguments")
				continue
			}
			clean = append(clean, arg)
		}
		arguments = clean
	}
	if flags.Parse(arguments) != nil {
		fmt.Fprintln(diag, defaults)
		return 2
	}
	if flags.NArg() != 0 || *collect < time.Minute || *collect > time.Hour || *match < time.Minute || *match > 24*time.Hour || (*collect > *match && args[0] == "enable") || (flags.NFlag() > 0 && args[0] != "enable" && args[0] != "tick") || *depth < 0 || *depth > 1000 || *review < time.Hour || *review > 30*24*time.Hour {
		fmt.Fprintln(diag, defaults)
		return 2
	}
	consent, e := attributionConsentPath()
	if e != nil {
		return 1
	}
	root := filepath.Dir(consent)
	home, e := os.UserHomeDir()
	if e != nil {
		return 1
	}
	file := filepath.Join(home, "Library", "LaunchAgents", dailyLabel+".plist")
	domain := "gui/" + strconv.Itoa(os.Getuid())
	r := dailyRun{root: root, interval: *match, contextDepth: *depth, reviewAfter: *review}
	switch args[0] {
	case "status":
		if r.read() != nil {
			fmt.Fprintln(diag, "Background status unavailable")
			return 1
		}
		_, e := os.Stat(file)
		returnCode := 0
		loaded := runtime.GOOS == "darwin" && exec.Command("/bin/launchctl", "print", domain+"/"+dailyLabel).Run() == nil
		if json.NewEncoder(out).Encode(map[string]any{"installed": e == nil, "loaded": loaded, "last": r, "operations_today": readOperations(root, time.Now())}) != nil {
			returnCode = 1
		}
		return returnCode
	case "disable":
		if runtime.GOOS != "darwin" {
			return 2
		}
		l, e := lockSync(root)
		if e != nil {
			fmt.Fprintln(diag, "Sync busy, retry after it finishes")
			return 1
		}
		defer l.Close()
		if exec.Command("/bin/launchctl", "print", domain+"/"+dailyLabel).Run() == nil && exec.Command("/bin/launchctl", "bootout", domain+"/"+dailyLabel).Run() != nil {
			return 1
		}
		if e = os.Remove(file); e != nil && !os.IsNotExist(e) {
			return 1
		}
		if r.read() == nil {
			r.stage("paused")
		}
		fmt.Fprintln(out, "Background attribution disabled")
		return 0
	case "tick":
		// Timer invocations never create or upgrade consent.
		if !attributionRunHasConsent() {
			fmt.Fprintln(diag, "History and inference consent required")
			return 1
		}
		return runSyncPass(nil, out, diag, &r)
	case "enable":
		if runtime.GOOS != "darwin" {
			fmt.Fprintln(diag, "Login installation requires macOS")
			return 2
		}
		if !attributionRunHasConsent() {
			fmt.Fprintln(diag, "Run clockoli attribution sync --consent-history first")
			return 1
		}
		binary, e := os.Executable()
		if e != nil || !filepath.IsAbs(binary) {
			return 1
		}
		provider, e := exec.LookPath("codex")
		if e != nil || !filepath.IsAbs(provider) {
			fmt.Fprintln(diag, "Codex CLI unavailable")
			return 1
		}
		path := strings.Join([]string{filepath.Dir(provider), "/usr/bin", "/bin", "/usr/sbin", "/sbin"}, ":")
		var extra []string
		if *depth != 2 {
			extra = append(extra, "--context-depth", strconv.Itoa(*depth))
		}
		if *review != 72*time.Hour {
			extra = append(extra, "--review-after", review.String())
		}
		if !ensureInteractiveBridge(diag) {
			return 1
		}
		body := backgroundPlist(binary, os.Getenv("CLOCKOLI_BRIDGE_DIR"), path, *collect, *match, extra...)
		if privatefs.MkdirAll(filepath.Dir(file), 0700) != nil {
			return 1
		}
		f, e := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			fmt.Fprintln(diag, "Cannot create login agent. Disable the existing job before changing its schedule.")
			return 1
		}
		_, e = f.WriteString(body)
		if closeErr := f.Close(); e != nil || closeErr != nil || exec.Command("/bin/launchctl", "bootstrap", domain, file).Run() != nil {
			_ = os.Remove(file)
			fmt.Fprintln(diag, "Login agent installation failed")
			return 1
		}
		fmt.Fprintf(out, "Background attribution enabled. Collection %s, matching %s.\n", *collect, *match)
		return 0
	default:
		fmt.Fprintln(diag, defaults)
		return 2
	}
}

type dailyMatch struct {
	State     string `json:"state"`
	Reason    string `json:"reason,omitempty"`
	Cases     int    `json:"provider_cases"`
	Withheld  int    `json:"withheld,omitempty"`
	Invalid   int    `json:"invalid_provider_cases,omitempty"`
	Calls     *int   `json:"provider_calls"`
	Published int    `json:"published_decisions"`
	Deferred  *int   `json:"deferred_sources,omitempty"`
}

// Independent bounded passes stop a busy or unavailable history from
// starving another. Never retry a failed or uncertain call in this wake.
func (d *dailyRun) runGroups(selected map[string]bool, missing int, run func(string) (dailyMatch, int)) bool {
	d.Reason = ""
	d.Groups = map[string]dailyMatch{}
	d.Calls, d.Deferred = new(int), &missing
	d.Cases, d.Published, d.Withheld = 0, 0, 0
	d.Partial = missing > 0
	ok := false
	for _, agent := range []string{"codex", "hermes", "claude", "opencode", "generic"} {
		if !selected[agent] {
			continue
		}
		pass, code := run(agent)
		d.Groups[agent] = pass
		d.Cases += pass.Cases
		d.Published += pass.Published
		d.Withheld += pass.Withheld
		if pass.Calls == nil {
			d.Calls = nil
		} else if d.Calls != nil {
			*d.Calls += *pass.Calls
		}
		if pass.Deferred == nil && code != 0 {
			d.Deferred = nil
		} else if pass.Deferred != nil && d.Deferred != nil {
			*d.Deferred += *pass.Deferred
		}
		if code == 0 || pass.Reason == "sources_deferred_retryable" {
			ok = true
		} else {
			d.Reason = "group_failed"
		}
		d.Partial = d.Partial || code != 0 || pass.Withheld > 0
		d.stage("matching")
	}
	return ok
}

// Browser I/O may take minutes. A complete JSONL source can grow during
// that wait. Advance only changed files, using the same bounded collector
// and retaining the full independent before/after matching checks.
func catchUpAppends(ctx context.Context, agent string, w activityWindow, r *collectionReport) int {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var sources []ai.LocalActivitySource
	var e error
	switch agent {
	case "codex":
		sources, e = ai.LocalCodexSources(ctx)
	case "claude":
		sources, e = ai.LocalClaudeSources(ctx)
	default:
		return 0
	}
	if e != nil {
		return 0
	}
	store, e := activitystore.OpenExistingWritable(ctx, activitystore.Options{})
	if e != nil {
		return 0
	}
	defer store.Close()
	n := 0
	for _, src := range sources {
		if ctx.Err() != nil || n >= 16 {
			break
		}
		id, e := store.SourceID(agent, src.Type, src.Path)
		if e != nil {
			continue
		}
		cur, ok, e := store.Cursor(ctx, id)
		if e != nil || !ok || cur.Status != "complete" {
			continue
		}
		info, e := os.Lstat(src.Path)
		if e != nil || !info.Mode().IsRegular() || info.Size() <= cur.SourceSize {
			continue
		}
		o, e := activitycollect.CollectDateRange(ctx, store, src, w.Start, w.End)
		n++
		for i := range r.Harnesses {
			item := &r.Harnesses[i]
			if item.Harness != agent {
				continue
			}
			item.Observations += o.Observations
			item.UsageEvents += o.UsageEvents
			if e != nil || o.Status != "complete" {
				item.State = "partial"
				item.ErrorCode = o.ErrorCode
				r.State = "partial"
			}
		}
	}
	return n
}
