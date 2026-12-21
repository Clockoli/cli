package clockoli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributionsource"
)

// Re-measure persisted links after a lifecycle parser correction. Do not
// import a new time snapshot, advance collection or invoke a provider.
func runResourceRefresh(args []string, out, diag io.Writer) int {
	flags := flag.NewFlagSet("refresh-resources", flag.ContinueOnError)
	flags.SetOutput(diag)
	selected := flags.String("source-map", "", "private source inventory")
	lower := flags.String("cohort-start-utc", "", "collected Hermes window start")
	upper := flags.String("cutoff-utc", "", "collected Hermes window end")
	if flags.Parse(args) != nil || flags.NArg() != 0 || !filepath.IsAbs(*selected) || !attributionRunHasConsent() {
		return 2
	}
	lo, e1 := time.Parse(time.RFC3339Nano, *lower)
	hi, e2 := time.Parse(time.RFC3339Nano, *upper)
	raw, e := runPrivateJSON(*selected)
	var entries map[string]attributionsource.Entry
	if e != nil || len(raw) > 1<<20 || json.Unmarshal(raw, &entries) != nil || len(entries) == 0 || len(entries) > 2048 {
		return 2
	}
	paths := map[string]string{}
	for _, v := range entries {
		if !filepath.IsAbs(v.SourcePath) || v.Agent != "codex" && v.Agent != "hermes" || v.Agent == "hermes" && (e1 != nil || e2 != nil || !lo.Before(hi)) || paths[v.SourcePath] != "" && paths[v.SourcePath] != v.Agent {
			return 2
		}
		paths[v.SourcePath] = v.Agent
	}
	ctx := context.Background()
	s, e := activitystore.OpenExistingWritable(ctx, activitystore.Options{})
	if e != nil {
		return 1
	}
	defer s.Close()
	for path, agent := range paths {
		if agent == "hermes" {
			e = activitycollect.CollectLinkedHermes(ctx, s, path, lo, hi)
		} else {
			e = activitycollect.CollectLinkedCodex(ctx, s, path)
		}
		if e != nil {
			fmt.Fprintf(diag, "%s resource refresh incomplete\n", agent)
			return 1
		}
	}
	fmt.Fprintf(out, "{\"state\":\"complete\",\"sources\":%d,\"provider_calls\":0}\n", len(paths))
	return 0
}
