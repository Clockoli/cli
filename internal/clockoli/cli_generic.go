package clockoli

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"github.com/Clockoli/cli/internal/privatefs"
	"io"
	"os"
	"path/filepath"

	"time"

	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/clockolitime"
	"github.com/Clockoli/cli/pkg/ai"
	"github.com/gofrs/flock"
)

const genericUsage = "clockoli generic list | collect --grants FILE --state NEW_DIRECTORY | review --grants FILE --state DIRECTORY --bridge SEALED_COPY --nonce NONCE [--as-of UTC]"

// Only a directory created by this command may be reused. Never accept an
// arbitrary --db path, default ConfigDir, background settings or executable.
func genericWorkspace(root string) bool {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return false
	}
	parent := filepath.Dir(root)
	p, e := filepath.EvalSymlinks(parent)
	if e != nil || p != parent {
		return false
	}
	marker := filepath.Join(root, ".clockoli-generic-v1")
	if e = privatefs.Mkdir(root, 0700); e == nil {
		return privatefs.Mkdir(filepath.Join(root, "store"), 0700) == nil && os.WriteFile(marker, []byte("isolated\n"), 0600) == nil
	}
	if !os.IsExist(e) {
		return false
	}
	for _, dir := range []string{root, filepath.Join(root, "store")} {
		info, e := os.Lstat(dir)
		if e != nil || !info.IsDir() || privatefs.Perm(dir, info)&0077 != 0 {
			return false
		}
	}
	st, e := os.Lstat(marker)
	if e != nil || !st.Mode().IsRegular() || st.Size() != 9 {
		return false
	}
	b, e := os.ReadFile(marker)
	return e == nil && string(b) == "isolated\n"
}
func runGeneric(args []string, out, diag io.Writer) int {
	usage := func() int { fmt.Fprintln(diag, genericUsage); return 2 }
	fail := func() int {
		fmt.Fprintln(diag, "Generic operation incomplete. Check grants, source completeness, limits and isolated workspace.")
		return 1
	}
	if len(args) == 0 {
		return usage()
	}
	if len(args) == 1 && args[0] == "list" {
		if json.NewEncoder(out).Encode(ai.GenericProviders()) != nil {
			return fail()
		}
		return 0
	}
	review := args[0] == "review"
	if !review && args[0] != "collect" {
		return usage()
	}
	f := flag.NewFlagSet("generic", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	path := f.String("grants", "", "")
	root := f.String("state", "", "")
	bridge := f.String("bridge", "", "")
	nonce := f.String("nonce", "", "")
	cutoff := f.String("as-of", "", "")
	if f.Parse(args[1:]) != nil || f.NArg() != 0 || *path == "" || *root == "" || review && (*bridge == "" || *nonce == "") || !review && (*bridge != "" || *nonce != "" || *cutoff != "") {
		return usage()
	}
	now := time.Now().UTC()
	if *cutoff != "" {
		stamp, e := time.Parse(time.RFC3339, *cutoff)
		if e != nil {
			return usage()
		}
		now = stamp.UTC()
	}
	st, e := os.Lstat(*path)
	if e != nil || !st.Mode().IsRegular() || st.Size() > 65536 {
		return fail()
	}
	data, e := os.ReadFile(*path)
	if e != nil {
		return fail()
	}
	var grants []ai.GenericGrant
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(&grants) != nil || d.Decode(new(any)) != io.EOF || len(grants) == 0 || len(grants) > 32 {
		return usage()
	}
	var snap clockolitime.TransportSnapshot
	if review {
		snap, e = clockolitime.LoadTransport(*bridge, *nonce)
		if e != nil {
			return fail()
		}
	}
	if !genericWorkspace(*root) {
		return fail()
	}
	lockPath := filepath.Join(*root, "collector.lock")
	if stat, e := os.Lstat(lockPath); e == nil && !stat.Mode().IsRegular() {
		return fail()
	}
	lock := flock.New(lockPath)
	if ok, e := lock.TryLock(); e != nil || !ok {
		return fail()
	}
	defer lock.Unlock()
	ctx := context.Background()
	s, e := activitystore.Open(ctx, activitystore.Options{ConfigDir: filepath.Join(*root, "store")})
	if e != nil {
		return fail()
	}
	defer s.Close()
	stats, requests, e := activitycollect.CollectGeneric(ctx, s, grants, review)
	if e != nil {
		return fail()
	}
	result := struct {
		Collection    activitycollect.GenericStats
		Review        *genericReview `json:",omitempty"`
		ProviderCalls int
	}{Collection: stats}
	if review {
		scratch, e := os.MkdirTemp(*root, "review-")
		if e != nil {
			return fail()
		}
		defer os.RemoveAll(scratch)
		result.Review = &genericReview{adjacent: true}
		if e = result.Review.run(ctx, s, snap, requests, now, scratch); e != nil {
			return fail()
		}
	}
	if json.NewEncoder(out).Encode(result) != nil {
		return fail()
	}
	return 0
}
