package clockoli

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/clockolitime"
	"github.com/Clockoli/cli/internal/privatefs"
	d "github.com/Clockoli/cli/internal/strategyd"
)

type strategyFlags struct {
	input, out, zone, from, to, replay, model, exe, approve string
	full, bounded, downstream, ack                          bool
}

func runStrategyD(args []string, out, diag io.Writer) int {
	var c strategyFlags
	f := flag.NewFlagSet("strategy-d", flag.ContinueOnError)
	f.SetOutput(diag)
	f.StringVar(&c.input, "snapshot", "", "private native snapshot")
	f.StringVar(&c.out, "out", "", "new private output directory")
	f.StringVar(&c.zone, "zone", "UTC", "IANA timezone")
	f.StringVar(&c.from, "from", "", "first calendar date")
	f.StringVar(&c.to, "to", "", "exclusive end date")
	f.StringVar(&c.replay, "replay", "", "offline receipt directory")
	f.BoolVar(&c.full, "full-session-context", false, "include full available conversation context")
	f.BoolVar(&c.bounded, "bounded-context", false, "three-day context (default)")
	f.BoolVar(&c.downstream, "downstream-only", false, "reuse verified ownership for matching turn IDs and times despite changed text")
	f.StringVar(&c.model, "codex-model", "", "explicit live model")
	f.StringVar(&c.exe, "codex-executable", "", "explicit live executable")
	f.StringVar(&c.approve, "approve-requests", "", "comma-separated SHA256 of reviewed private requests")
	f.BoolVar(&c.ack, "ack-codex-read-only-risk", false, "authorize reviewed conversation transmission")
	err := f.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil || f.NArg() != 0 {
		return 2
	}
	if err := c.run(context.Background(), out); err != nil {
		fmt.Fprintln(diag, "strategy-d", err)
		return 1
	}
	return 0
}

func snapshotDigest(root string) (string, error) {
	h := sha256.New()
	err := filepath.WalkDir(root, func(path string, de os.DirEntry, err error) error {
		if err != nil || de.IsDir() {
			return err
		}
		if !de.Type().IsRegular() || strings.HasSuffix(path, "-wal") || strings.HasSuffix(path, "-journal") {
			return errors.New("require regular checkpointed snapshot files")
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		file := sha256.New()
		if _, err = io.Copy(file, f); err != nil {
			return err
		}
		fmt.Fprintf(h, "%q %x\n", path[len(root):], file.Sum(nil))
		return nil
	})
	return fmt.Sprintf("%x", h.Sum(nil)), err
}

func privateDirectory(path string) bool {
	info, err := os.Stat(path)
	resolved, e := filepath.EvalSymlinks(path)
	return filepath.IsAbs(path) && err == nil && e == nil && resolved == path && info.IsDir() && privatefs.Perm(path, info)&0077 == 0
}

func saveD(dir, name string, v any) error {
	raw, ok := v.([]byte)
	if !ok {
		var err error
		raw, err = json.Marshal(v)
		if err != nil {
			return err
		}
	}
	return os.WriteFile(filepath.Join(dir, name), raw, 0600)
}

func (c strategyFlags) run(ctx context.Context, w io.Writer) error {
	if !privateDirectory(c.input) || !filepath.IsAbs(c.out) || filepath.Clean(c.out) != c.out || !privateDirectory(filepath.Dir(c.out)) || strings.HasPrefix(c.out, c.input+string(filepath.Separator)) {
		return errors.New("require isolated private absolute paths")
	}
	zone, err := time.LoadLocation(c.zone)
	if err != nil {
		return err
	}
	start, err := time.ParseInLocation(time.DateOnly, c.from, zone)
	if err != nil {
		return err
	}
	end, err := time.ParseInLocation(time.DateOnly, c.to, zone)
	if err != nil || !end.After(start) {
		return errors.New("invalid end")
	}
	// The reporting period limits evaluated turns. The frozen independent
	// evaluation uses three days of preceding context; the existing full
	// session option permits a separately reviewed wider ancestry.
	if c.bounded && c.full {
		return errors.New("conflicting context options")
	}
	contextLo := start.AddDate(0, 0, -3).UTC()
	if c.full {
		contextLo = time.Unix(0, 0).UTC()
	}
	// These two projection switches reproduce the historical retrospective
	// wires. Context depth, report bounds and data availability remain separate.
	r := retrospective{cleanEvaluatedIDs: !c.full, rawHermesPreperiod: c.full, lo: start.AddDate(0, 0, -3).UTC(), contextLo: contextLo, start: start.UTC(), end: end.UTC(), in: c.input, out: c.out, tasks: map[string]string{}}
	seal, err := snapshotDigest(c.input)
	if err != nil {
		return err
	}
	bridge := filepath.Join(c.input, "bridge")
	files, err := filepath.Glob(filepath.Join(bridge, "*.complete.json"))
	if err != nil || len(files) != 1 {
		return errors.New("one sealed human snapshot required")
	}
	tr, err := clockolitime.LoadTransport(bridge, strings.TrimSuffix(filepath.Base(files[0]), ".complete.json"))
	if err != nil {
		return err
	}
	flags, err := automaticSyncScopeForWindow(tr, activityWindow{Start: r.lo, End: r.end})
	if err != nil {
		return err
	}
	p := flags.prepare
	if err = os.Mkdir(c.out, 0700); err != nil {
		return err
	}
	store, err := activitystore.Open(ctx, attributionOptions(filepath.Join(c.out, "activity.sqlite")))
	if err != nil {
		return err
	}
	defer store.Close()
	r.store = store
	scope := activitystore.TimeImportScope{
		Destination:            p.Destination,
		StorageLogin:           p.StorageLogin,
		ActorKind:              p.ActorKind,
		ActorID:                p.ActorID,
		CompleteIndexValidated: true,
	}
	r.scope = store.ScopedID("clockoli-time-scope", p.Destination, p.StorageLogin, p.ActorKind, p.ActorID)
	if err = store.ImportClockoliSnapshot(ctx, scope, tr.Snapshot); err != nil {
		return err
	}
	p.Graph, err = automaticPrivateInput(c.out, "graph.json", []byte("{}"))
	if err != nil {
		return err
	}
	if err = runPreparationTasks(ctx, store, p, tr.Snapshot); err != nil {
		return err
	}
	var records []d.Record
	for _, t := range tr.Snapshot.Records {
		id := store.ScopedID("clockoli-time-task", r.scope, t.TaskKind, t.TaskID)
		k := runPreparationTaskAlias(t.TaskKind + "\x00" + t.TaskID)
		if t.URL != "" {
			k = runPreparationTaskAlias(t.URL)
		}
		if prev := r.tasks[k]; prev != "" && prev != id {
			return errors.New("ambiguous task identifier")
		}
		r.tasks[k] = id
		records = append(records, d.Record{Key: k, Title: t.Title, Description: t.WorkDescription, Start: t.StartUTC.UnixMilli(), End: t.EndUTC.UnixMilli(), Known: t.KnownMS})
	}
	if err = r.discover(ctx, p); err != nil {
		return err
	}
	plan, err := d.Prepare(r.events, records, start.UnixMilli(), end.UnixMilli())
	if err != nil {
		return err
	}
	plan, err = plan.IsolateUnsafe()
	if err != nil {
		return err
	}
	if err = r.verify(ctx, seal); err != nil {
		return err
	}
	if err = saveD(c.out, "tasks.json", plan.Keys); err != nil {
		return err
	}
	if err = saveD(c.out, "events.json", plan.Events); err != nil {
		return err
	}
	if err = saveD(c.out, "withheld.json", plan.Withheld); err != nil {
		return err
	}
	if err = saveD(c.out, "reduced.json", plan.Reduced); err != nil {
		return err
	}
	withheldContext := make(map[string]d.Event, len(plan.WithheldContext))
	for _, id := range plan.WithheldContext {
		withheldContext[id] = plan.ContextEvents[id]
	}
	if err = saveD(c.out, "withheld-context.json", withheldContext); err != nil {
		return err
	}
	fmt.Fprintf(w, "sources=%d tasks=%d evaluated=%d packets=%d\n", len(r.sources), len(plan.Keys), len(plan.Events), len(plan.Packets))
	for i, b := range plan.Packets {
		dir := filepath.Join(c.out, fmt.Sprint(i))
		if err = os.Mkdir(dir, 0700); err != nil {
			return err
		}
		raw := b.Request()
		if err = saveD(dir, "request", raw); err != nil {
			return err
		}
		if err = saveD(dir, "schema.json", []byte(d.Schema)); err != nil {
			return err
		}
		fmt.Fprintf(w, "packet=%d bytes=%d sha256=%x\n", i, len(raw), sha256.Sum256(raw))
	}
	return r.publish(ctx, c, tr, plan, seal, start, end)
}

func (r *retrospective) verify(ctx context.Context, seal string) error {
	if now, err := snapshotDigest(r.in); err != nil || now != seal {
		return errors.New("native snapshot changed")
	}
	if r.generic != nil {
		return r.generic.verify(ctx)
	}
	return nil
}
