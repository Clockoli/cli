package clockoli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"github.com/Clockoli/cli/internal/privatefs"
	"io"
	"os"
	"path/filepath"

	"github.com/Clockoli/cli/pkg/ai"
)

// Discovery writes paths only to an owner-private, create-once inventory. The
// public report contains no original session identifiers or filesystem paths.
// Selecting relevant sources and their direct-user evidence is a separate
// label-blind step; this command does not open or transmit journal content.
func runAttributionDiscover(args []string, out, diag io.Writer) int {
	f := flag.NewFlagSet("attribution discover", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	harness := f.String("harness", "", "codex or hermes")
	output := f.String("output", "", "owner-private inventory path")
	if f.Parse(args) != nil || f.NArg() != 0 || (*harness != "codex" && *harness != "hermes") || !filepath.IsAbs(*output) {
		fmt.Fprintln(diag, "Discover requires --harness codex|hermes and absolute --output")
		return 2
	}
	parent, err := os.Lstat(filepath.Dir(*output))
	if err != nil || !parent.IsDir() || privatefs.Perm(filepath.Dir(*output), parent)&0077 != 0 {
		fmt.Fprintln(diag, "Discover requires an existing owner-only output directory")
		return 2
	}
	var sources []ai.LocalActivitySource
	if *harness == "codex" {
		sources, err = ai.LocalCodexSources(context.Background())
	} else {
		sources, err = ai.LocalHermesSQLiteSources(context.Background())
	}
	if err != nil {
		fmt.Fprintln(diag, "Native source discovery incomplete")
		return 1
	}
	paths := make([]string, 0, len(sources))
	for _, source := range sources {
		if source.Harness != *harness || !filepath.IsAbs(source.Path) {
			fmt.Fprintln(diag, "Native source discovery incomplete")
			return 1
		}
		paths = append(paths, source.Path)
	}
	file, err := os.OpenFile(*output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		fmt.Fprintln(diag, "Private inventory already exists or cannot be created")
		return 1
	}
	if err = json.NewEncoder(file).Encode(paths); err != nil {
		file.Close()
		os.Remove(*output)
		fmt.Fprintln(diag, "Unable to write private inventory")
		return 1
	}
	if err = file.Sync(); err != nil {
		file.Close()
		os.Remove(*output)
		fmt.Fprintln(diag, "Unable to sync private inventory")
		return 1
	}
	if err = file.Close(); err != nil {
		os.Remove(*output)
		fmt.Fprintln(diag, "Unable to finish private inventory")
		return 1
	}
	if err = json.NewEncoder(out).Encode(struct {
		State   string `json:"state"`
		Sources int    `json:"sources"`
	}{"complete", len(paths)}); err != nil {
		fmt.Fprintln(diag, "Unable to write discovery report")
		return 1
	}
	return 0
}
