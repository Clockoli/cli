// Command parser-audit compares the upstream parser registry and source files
// with the current checkout. It never executes code from the supplied revision.
package main

import (
	"archive/tar"
	"bytes"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const pin = "7ab26b5db6fe233fd7ead543bf70ffae2dd7c188"

var (
	registry    = regexp.MustCompile("(?s)parsers := \\[\\]Parser\\{(.*?)\\n\\s*\\}")
	constructor = regexp.MustCompile(`^\s*(\w+)\(.*\),\s*$`)
	declaration = regexp.MustCompile(`(?m)^type (\w+) (?:ParserConfig|struct\b)`)
	generic     = regexp.MustCompile(`\bparseGeneric(?:AI)?Provider\(`)
	imports     = regexp.MustCompile(`(?m)^([ \t]*(?:(?:import|\w+)[ \t]+)?")github.com/wakatime/wakatime-cli/`)
)

func entries(src []byte) ([]string, error) {
	m := registry.FindSubmatch(src)
	if m == nil {
		return nil, fmt.Errorf("unrecognized parser registry")
	}
	var result []string
	seen := map[string]bool{}
	for _, line := range strings.Split(string(m[1]), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "//") {
			continue
		}
		parts := constructor.FindStringSubmatch(line)
		if parts == nil {
			return nil, fmt.Errorf("inspect changed parser constructor %q", line)
		}
		name := strings.TrimPrefix(parts[1], "newCheckpoint")
		if seen[name] {
			return nil, fmt.Errorf("duplicate parser %s", name)
		}
		seen[name] = true
		result = append(result, name)
	}
	if len(result) == 0 {
		return nil, fmt.Errorf("empty registry")
	}
	return result, nil
}
func readRevision(rev string) (map[string][]byte, error) {
	if !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(rev) {
		return nil, fmt.Errorf("use a full commit ID")
	}
	raw, err := exec.Command("git", "archive", "--format=tar", rev, "pkg/ai").Output()
	if err != nil {
		return nil, fmt.Errorf("fetch revision locally first: %w", err)
	}
	tr := tar.NewReader(bytes.NewReader(raw))
	files := map[string][]byte{}
	for {
		h, e := tr.Next()
		if e == io.EOF {
			break
		}
		if e != nil {
			return nil, e
		}
		if h.Typeflag != tar.TypeReg || !strings.HasSuffix(h.Name, ".go") || !strings.HasPrefix(h.Name, "pkg/ai/") || !filepath.IsLocal(h.Name) {
			continue
		}
		b, e := io.ReadAll(tr)
		if e != nil {
			return nil, e
		}
		files[h.Name] = imports.ReplaceAll(b, []byte("${1}github.com/Clockoli/cli/"))
	}
	return files, nil
}
func compare(rev string, patch io.Writer, report io.Writer) error {
	src, e := readRevision(rev)
	if e != nil {
		return e
	}
	names, e := entries(src["pkg/ai/ai.go"])
	if e != nil {
		return e
	}
	current, e := os.ReadFile("pkg/ai/ai.go")
	if e != nil {
		return e
	}
	local, e := entries(current)
	if e != nil {
		return e
	}
	present := map[string]bool{}
	for _, name := range local {
		present[name] = true
	}
	tmp, e := os.MkdirTemp("", "parser-audit-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(tmp)
	impl := map[string]string{}
	changed := map[string]bool{}
	for f, data := range src {
		if !strings.HasSuffix(f, "_test.go") {
			for _, m := range declaration.FindAllSubmatch(data, -1) {
				name := string(m[1])
				if old := impl[name]; old == "" || strings.HasSuffix(old, "_stub.go") {
					impl[name] = f
				}
			}
		}
		b, err := os.ReadFile(f)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		if err == nil && bytes.Equal(data, b) {
			continue
		}
		changed[f] = true
		for _, side := range []string{"a", "b"} {
			path := filepath.Join(tmp, side, f)
			if e = os.MkdirAll(filepath.Dir(path), 0700); e != nil {
				return e
			}
			content := data
			if side == "b" {
				if err != nil {
					continue
				}
				content = b
			}
			if e = os.WriteFile(path, content, 0600); e != nil {
				return e
			}
		}
	}
	n := 0
	for _, name := range names {
		f := impl[name]
		if f == "" {
			return fmt.Errorf("inspect implementation for %s", name)
		}
		kind := "specialized"
		if generic.Match(src[f]) && name != "Hermes" {
			kind = "generic"
			n++
		}
		status := "unchanged"
		if changed[f] {
			status = "different"
		}
		if !present[name] {
			status = "new upstream"
		}
		delete(present, name)
		fmt.Fprintf(report, "%s\t%s\t%s\t%s\n", name, kind, f, status)
	}
	for _, name := range local {
		if present[name] {
			fmt.Fprintln(report, "local only", name)
		}
	}
	var paths []string
	for f := range changed {
		paths = append(paths, f)
	}
	sort.Strings(paths)
	fmt.Fprintf(report, "registered %d, generic %d, specialized %d\n", len(names), n, len(names)-n)
	for _, p := range paths {
		fmt.Fprintln(report, "diff", p)
	}
	if len(paths) == 0 {
		return nil
	}
	cmd := exec.Command("git", "-c", "core.autocrlf=false", "diff", "--no-index", "--no-ext-diff", "--no-textconv", "--no-prefix", "--no-color", "--unified=0", "--", "a", "b")
	cmd.Dir = tmp
	diff, err := cmd.Output()
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 || len(diff) == 0 {
		return fmt.Errorf("git diff failed: %v", err)
	}
	_, e = patch.Write(diff)
	return e
}

func main() {
	rev := flag.String("revision", pin, "full upstream SHA")
	flag.Parse()
	if e := compare(*rev, os.Stdout, os.Stderr); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
