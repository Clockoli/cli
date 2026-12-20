package clockoli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	ap "github.com/Clockoli/cli/internal/attributionprovider"
	"github.com/Clockoli/cli/internal/clockolitime"
)

// The ordinary collector reports newly committed native observations and
// usage events independently of whether a semantic pass is due. A changed
// source can add resources to an already assigned instruction.
func strategyCollectionChanged(current, prior []collectionHarness) bool {
	previous := map[string]collectionHarness{}
	for _, h := range prior {
		previous[h.Harness] = h
	}
	for _, h := range current {
		old := previous[h.Harness]
		if h.Observations > 0 || h.UsageEvents > 0 || h.Sources != old.Sources || h.Missing != old.Missing || h.State != old.State {
			return true
		}
	}
	return false
}

// Collection-only wakes never call inference. Publication uses a newly
// authenticated bridge generation; failure leaves local native progress intact.
func strategyPublishAfterCollection(d *dailyRun, report collectionReport, prior []collectionHarness) {
	if strategyCollectionChanged(report.Harnesses, prior) {
		d.PublishPending = true
	}
	if !d.PublishPending || d.Repo == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	transport, err := clockolitime.AwaitBridgeTransport(ctx)
	if err != nil {
		d.Partial = true
		return
	}
	strategyPublishCollectedAt(d, report, transport)
}

func strategyPublishCollectedAt(d *dailyRun, report collectionReport, transport clockolitime.TransportSnapshot) {
	if transport.Repository.ID != d.Repo || transport.Repository.Branch != d.Branch || transport.Repository.StorageLogin != d.Login {
		d.Partial = true
		return
	}
	now := time.Now()
	_, limited, err := publishCalendarAt(transport, now, report.State != "complete")
	if err != nil {
		d.Partial = true
		return
	}
	d.Partial = d.Partial || limited
	d.Publication = now.UnixMilli()
	d.PublishPending = false
}

// strategyBackgroundMatch is the single semantic branch of the existing
// scheduler. Native collection, consent, lock, bridge and calendar format are
// unchanged. Tests inject an inert runner; the installed opt-in uses Codex CLI.
func strategyBackgroundMatch(ctx context.Context, d *dailyRun, transport clockolitime.TransportSnapshot, root string, report collectionReport, selected map[string]bool, deferred int, generic *genericPass, window activityWindow, model string, runner ap.StructuredRunner, out, diag io.Writer) int {
	repo := transport.Repository
	if d.Repo != repo.ID || d.Branch != repo.Branch || d.Login != repo.StorageLogin {
		d.dailyHealth = dailyHealth{Repo: repo.ID, Branch: repo.Branch, Login: repo.StorageLogin, Collection: d.Collection, Partial: true}
	}
	d.Engine = "strategy-d"
	d.stage("matching")
	result, extra, err := strategyAutomaticPass(ctx, transport, root, report, selected, time.Now().UTC(), d.contextDepth, d.reviewAfter, model, runner)
	deferred += extra
	d.Cases, d.Published, d.Withheld = result.Cases, result.Published, result.Withheld
	d.Calls, d.Deferred = &result.Calls, &deferred
	d.Partial = d.Partial || report.State != "complete" || deferred > 0 || result.Withheld > 0 || err != nil
	d.Groups = map[string]dailyMatch{"strategy-d": {State: "complete", Cases: result.Cases, Calls: d.Calls, Published: result.Published, Deferred: d.Deferred, Withheld: result.Withheld}}
	if err != nil {
		group := d.Groups["strategy-d"]
		group.State, group.Reason = "partial", "semantic_pass_failed"
		d.Groups["strategy-d"] = group
		d.Reason = "semantic_pass_failed"
	}
	// Generic WakaTime adapters are a separate, non-overlapping source class.
	// Their already authorized MVP path remains available in the opt-in mode.
	if generic != nil {
		if scope, e := automaticSyncScope(transport); e == nil && generic.authorized(scope.prepare) {
			var buf bytes.Buffer
			code := generic.match(transport, window, &buf, diag)
			var pass dailyMatch
			if code != 0 || json.Unmarshal(buf.Bytes(), &pass) != nil {
				d.Partial = true
				d.Groups["generic"] = dailyMatch{State: "partial", Reason: "generic_preparation_incomplete"}
			} else {
				d.Groups["generic"] = pass
				d.Cases += pass.Cases
				d.Published += pass.Published
				d.Withheld += pass.Withheld
				if pass.Calls != nil {
					*d.Calls += *pass.Calls
				} else {
					d.Calls = nil
				}
			}
		}
	}
	now := time.Now()
	_, limited, publicationErr := publishCalendarAt(transport, now, d.Partial)
	d.Partial = d.Partial || limited || publicationErr != nil
	if publicationErr == nil {
		d.Publication = now.UnixMilli()
		d.PublishPending = false
		if operation != nil {
			operation.Published = time.Now().UnixMilli()
		}
	}
	if err != nil || publicationErr != nil {
		if publicationErr != nil {
			d.PublishPending = true
		}
		d.Retry = err != nil || d.Published > 0
		if err == nil {
			d.Matching = now.UnixMilli()
		}
		if publicationErr != nil {
			d.Reason = "export_unavailable"
		}
		d.Phase = "partial"
		_ = json.NewEncoder(out).Encode(d.Groups)
		return 1
	}
	d.Matching = now.UnixMilli()
	d.Retry = false
	d.Reason = ""
	d.Phase = "ready"
	if d.Partial {
		d.Phase = "partial"
	}
	_ = json.NewEncoder(out).Encode(d.Groups)
	return 0
}

func strategyBackgroundRunner() (string, ap.StructuredRunner, error) {
	model, err := automaticCodexModel()
	if err != nil {
		return "", nil, err
	}
	executable, err := exec.LookPath("codex")
	if err != nil || !filepath.IsAbs(executable) {
		return model, nil, nil
	}
	if _, err := os.Stat(executable); err != nil {
		return model, nil, nil
	}
	return model, ap.Provider{Executable: executable, Model: model}, nil
}
