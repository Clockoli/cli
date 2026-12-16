// Generate a test-only Go overlay. Run from the repository root.
// No generated file is written into pkg/ai or linked into the CLI.
package main

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
)

//go:embed observe.go.txt
var observer []byte

//go:embed run_test.go.txt
var runner []byte

// Pinned to the import-normalized upstream Codex parser at 7ab26b5.
const pin = "285bcc8d4c243241b630026cdae741fcd950e8ce89394df1aad1f76882e1d04f"

func check(err error) {
	if err != nil {
		panic(err)
	}
}

func main() {
	if len(os.Args) != 2 {
		panic("usage: go run ./experiments/upstream-codex NEW_OUTPUT_DIRECTORY")
	}
	out, e := filepath.Abs(os.Args[1])
	check(e)
	src, e := filepath.Abs("pkg/ai/codex.go")
	check(e)
	raw, e := os.ReadFile(src)
	check(e)
	switch fmt.Sprintf("%x", sha256.Sum256(raw)) {
	case pin:
	case "9daf16f9e945428d3774aeb5fb7f5027dc2aae60285b04657d52e152ce166fe3":
		runner = bytes.ReplaceAll(runner, []byte("github.com/Clockoli/cli/pkg/log"), []byte("github.com/wakatime/wakatime-cli/pkg/log"))
	default:
		panic("Codex changed: review anchors and parity before repinning")
	}
	changed := instrument(raw)
	check(os.Mkdir(out, 0700))
	put := func(name string, body []byte) string {
		dst := filepath.Join(out, name)
		check(os.WriteFile(dst, body, 0600))
		return dst
	}
	virtual := func(name string) string { return filepath.Join(filepath.Dir(src), name) }
	overlay := map[string]string{virtual("upstream_poc_test.go"): put("run_test.go", runner)}
	write := func(name string) {
		data, err := json.MarshalIndent(map[string]any{"Replace": overlay}, "", "  ")
		check(err)
		put(name, data)
	}
	// The control uses the original codex.go with only the common test driver.
	write("control.json")
	if bytes.Count(runner, []byte("// bind probe")) != 1 {
		panic("missing probe binding")
	}
	const bind = `
 capture = observationRun{sink:sink, headers:make(map[string]header)}
 defer func(){
   check(capture.err)
   f:=output("headers.json")
   check(json.NewEncoder(f).Encode(capture.headers))
   check(f.Close())
   result["stats"]=capture
   result["partial"]=capture.Oversize+capture.Malformed+capture.NoFinalNewline>0 || len(capture.headers)!=len(cp.Sources)
 }()`
	instrumented, err := format.Source(bytes.Replace(runner, []byte("// bind probe"), []byte(bind), 1))
	check(err)
	overlay[virtual("upstream_poc_test.go")] = put("instrumented_test.go", instrumented)
	overlay[src] = put("codex.go", changed)
	overlay[virtual("upstream_poc.go")] = put("observe.go", observer)
	write("probe.json")
}

type edit struct {
	from, to int
	text     string
}

func instrument(raw []byte) []byte {
	fs := token.NewFileSet()
	file, e := parser.ParseFile(fs, "codex.go", raw, parser.ParseComments)
	check(e)
	var edits []edit
	offset := func(p token.Pos) int { return fs.Position(p).Offset }
	add := func(p token.Pos, text string) { i := offset(p); edits = append(edits, edit{i, i, text}) }
	ast.Inspect(file, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.TypeSpec:
			if x.Name.Name == "codexPayload" {
				add(x.Type.(*ast.StructType).Fields.Opening+1, "\n\t\tobservationFields\n")
			}
		case *ast.FuncDecl:
			fn := x.Name.Name
			ast.Inspect(x.Body, func(child ast.Node) bool {
				switch y := child.(type) {
				case *ast.CallExpr:
					name := string(raw[offset(y.Fun.Pos()):offset(y.Fun.End())])
					if (fn == "readSessionState" || fn == "codexReader") && (name == "bufio.NewReader" || name == "bufio.NewReaderSize") {
						arg := y.Args[0]
						if string(raw[offset(arg.Pos()):offset(arg.End())]) != "fh" {
							panic("reader changed")
						}
						edits = append(edits, edit{offset(arg.Pos()), offset(arg.End()), "meterSource(fh)"})
					}
					if fn == "readSessionState" && name == "g.updateSessionInfo" {
						add(y.End(), "\n observeHeader(transcript, state, sessionMeta)")
					}
					if fn == "parseTranscriptFrom" && name == "g.handleTranscriptLine" {
						add(y.Pos(), "if errors.Is(readErr,io.EOF) && len(line)>0 {capture.NoFinalNewline++}\n\t\t")
					}
					if fn == "handleTranscriptLine" && name == "state.trackUserMessage" {
						add(y.End(), "\n\tobserveDecoded(transcript, session, state, logLine)")
					}
				case *ast.AssignStmt:
					if fn == "parseTranscriptFrom" && len(y.Rhs) == 1 && bytes.HasPrefix(raw[offset(y.Rhs[0].Pos()):], []byte("grokBuildReadJSONLLine(")) {
						add(y.Pos(), "markPosition(reader)\n\t\t")
					}
				case *ast.IfStmt:
					cond := string(raw[offset(y.Cond.Pos()):offset(y.Cond.End())])
					if fn == "parseTranscriptFrom" && cond == "errors.Is(readErr, errGrokBuildLineTooLong)" {
						add(y.Body.Lbrace+1, "\n\t\t\tcapture.Oversize++")
					}
					if fn == "handleTranscriptLine" && y.Init != nil && bytes.Contains(raw[offset(y.Init.Pos()):offset(y.Init.End())], []byte("json.Unmarshal(line, &logLine)")) {
						add(y.Body.Lbrace+1, "\n\t\tcapture.Malformed++")
						add(y.End(), "\n\tcapture.Decoded++")
					}
				}
				return true
			})
			return false
		}
		return true
	})
	if len(edits) != 11 {
		panic(fmt.Sprintf("unexpected Codex anchors: %d", len(edits)))
	}
	sort.Slice(edits, func(i, j int) bool { return edits[i].from > edits[j].from })
	for _, patch := range edits {
		raw = append(raw[:patch.from], append([]byte(patch.text), raw[patch.to:]...)...)
	}
	result, e := format.Source(raw)
	check(e)
	return result
}
