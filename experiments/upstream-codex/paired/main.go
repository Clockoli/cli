// Generate a local Go overlay. No CLI registration and no file edits in pkg/ai.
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

//go:embed adapter.go.txt
var adapter []byte

//go:embed regression_test.go.txt
var regression []byte

const upstream = "285bcc8d4c243241b630026cdae741fcd950e8ce89394df1aad1f76882e1d04f"
const local = "e2bab31e77ddb5f6363d327f3034efee0c1b7aedc9e70394de5a0dc96d845858"

func must(e error) {
	if e != nil {
		panic(e)
	}
}

type patch struct {
	start, end int
	text       string
}

// A missing, duplicated or moved anchor must stop generation before output.
func rewrite(src []byte, pin string) []byte {
	if fmt.Sprintf("%x", sha256.Sum256(src)) != pin {
		panic("unreviewed parser or adapter version")
	}
	fs := token.NewFileSet()
	file, err := parser.ParseFile(fs, "input.go", src, parser.ParseComments)
	must(err)
	pos := func(p token.Pos) int { return fs.Position(p).Offset }
	var edits []patch
	add := func(a, b token.Pos, s string) { edits = append(edits, patch{pos(a), pos(b), s}) }
	insert := func(a token.Pos, s string) { add(a, a, s) }
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				if t, ok := spec.(*ast.TypeSpec); ok && t.Name.Name == "codexParseState" {
					insert(t.Type.(*ast.StructType).Fields.Opening+1, "\n capture *pairedCapture\n")
				}
			}
		case *ast.FuncDecl:
			switch d.Name.Name {
			case "handleTranscriptLine":
				for _, stmt := range d.Body.List {
					body := src[pos(stmt.Pos()):pos(stmt.End())]
					if bytes.HasPrefix(body, []byte("if err := json.Unmarshal(line, &logLine)")) {
						x := stmt.(*ast.IfStmt)
						arg := x.Init.(*ast.AssignStmt).Rhs[0].(*ast.CallExpr).Args[1]
						add(arg.Pos(), arg.End(), "state.decodeTarget(&logLine)")
						insert(x.Body.Lbrace+1, "\n if state.capture != nil {return}\n")
						insert(x.End(), "\n if state.capture!=nil {logLine=state.capture.bind()}\n")
					}
					if bytes.HasPrefix(body, []byte("if session.parentID != \"\" && !session.created.IsZero()")) {
						insert(stmt.(*ast.IfStmt).Body.Lbrace+1, "\n if state.capture!=nil {state.capture.inherited=true}\n")
					}
					if string(body) == "state.trackUserMessage(logLine)" {
						insert(stmt.End(), "\n if state.capture!=nil {state.capture.accepted=true; return}\n")
					}
				}
			case "readLocalCodexSourceWithReaderAndBudget":
				for _, stmt := range d.Body.List {
					if !bytes.HasPrefix(src[pos(stmt.Pos()):], []byte("projectLine := func(")) {
						continue
					}
					insert(stmt.Pos(), "parserState := codexParseState{usageOwner:owner}; points,_:=ctx.Value(pairedPageKey{}).(*[]pairedPoint)\n")
					block := stmt.(*ast.AssignStmt).Rhs[0].(*ast.FuncLit).Body
					var start token.Pos
					for _, s := range block.List {
						body := src[pos(s.Pos()):pos(s.End())]
						switch {
						case string(body) == "var event localCodexLine":
							start = s.Pos()
						case bytes.HasPrefix(body, []byte("if index != nil {")):
							if !start.IsValid() {
								panic("projection order changed")
							}
							add(start, s.Pos(), "event, contextOnly, inherited, decodeErr := pairedDecode(&parserState,&session,line)\n if decodeErr!=nil{return decodeErr}\n if points!=nil { *points=append(*points, pairedPoint{start,parserState.model,event.Type}) }\n")
						case bytes.HasPrefix(body, []byte("if event.Timestamp.IsZero()")):
							cond := s.(*ast.IfStmt).Cond
							add(cond.Pos(), cond.End(), "event.Timestamp.IsZero() || inherited")
						case bytes.HasPrefix(body, []byte("switch {")):
							ast.Inspect(s, func(n ast.Node) bool {
								if x, ok := n.(*ast.IfStmt); ok && string(src[pos(x.Cond.Pos()):pos(x.Cond.End())]) == `record.Role == "user"` {
									add(x.Pos(), x.End(), "if record.Role == \"user\" {record.ContextOnly=contextOnly}")
								}
								return true
							})
						}
					}
				}
			}
		}
	}
	count := map[string]int{upstream: 6, local: 4}[pin]
	if len(edits) != count || count == 0 {
		panic(fmt.Sprintf("unexpected anchor count %d", len(edits)))
	}
	sort.Slice(edits, func(i, j int) bool { return edits[i].start > edits[j].start })
	for _, e := range edits {
		src = append(src[:e.start], append([]byte(e.text), src[e.end:]...)...)
	}
	result, err := format.Source(src)
	must(err)
	return result
}
func main() {
	if len(os.Args) != 2 {
		panic("run from CLI root with a new private output directory")
	}
	dir, err := filepath.Abs(os.Args[1])
	must(err)
	pkg, err := filepath.Abs("pkg/ai")
	must(err)
	files := map[string][]byte{"paired_adapter.go": adapter, "paired_regression_test.go": regression}
	for name, pin := range map[string]string{"codex.go": upstream, "clockoli_incremental_codex.go": local} {
		b, e := os.ReadFile(filepath.Join(pkg, name))
		must(e)
		files[name] = rewrite(b, pin)
	}
	must(os.Mkdir(dir, 0700))
	paths := map[string]string{}
	for name, content := range files {
		path := filepath.Join(dir, name)
		must(os.WriteFile(path, content, 0600))
		paths[filepath.Join(pkg, name)] = path
	}
	b, err := json.MarshalIndent(map[string]any{"Replace": paths}, "", "  ")
	must(err)
	must(os.WriteFile(filepath.Join(dir, "paired.json"), b, 0600))
}
