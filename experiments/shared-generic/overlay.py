"""Create a test-only Go overlay. Run from the CLI root. No in-tree writes."""
import json
import re
import sys
from pathlib import Path

HERE = Path(__file__).resolve().parent


def inventory(root):
    """Read the registered parser list and classify direct shared entry calls."""
    pkg = root / "pkg/ai"
    spec = (pkg / "ai.go").read_text().split("parsers := []Parser{", 1)[1].split("\n\t}", 1)[0]
    listed = re.findall(r"(?m)^\s*(\w+)\(", spec)
    if not listed or len(listed) != len(spec.strip().splitlines()):
        raise ValueError("unreviewed registration shape")
    methods = {}
    for f in sorted(pkg.glob("*.go")):
        if f.name.endswith(("_test.go", "_stub.go")):
            continue
        for name, body in re.findall(r"(?ms)^func \((?:\w+ )?\*?(\w+)\) Parse\(.*?{(.*?)^}", f.read_text()):
            calls = re.findall(r"\b(parseGeneric(?:AI)?Provider)\(", body)
            if name in methods or len(calls) > 1:
                raise ValueError("ambiguous parser entry")
            methods[name] = (f.name, calls[0] if calls else "specialized")
    # Constructor wrapper in the upstream registration list.
    return {n: methods[n] for n in
            ("OpenCode" if v == "newCheckpointOpenCode" else v for v in listed)}


def build(out):
    out.mkdir(mode=0o700)
    pkg = Path("pkg/ai").resolve()
    changes = {}

    def put(file, text):
        path = out / file
        path.write_text(text)
        changes[str(pkg / file)] = str(path)

    # No generic parser is registered here. A test must explicitly construct
    # a parser and an isolated context. Fail loudly when shared anchors drift.
    def inject(file, edits):
        s = (pkg / file).read_text()
        for before, after in edits:
            if s.count(before) != 1:
                raise ValueError(f"review changed hook in {file}: {before}")
            s = s.replace(before, after)
        put(file, s)

    inject("generic_json.go", [
        ("type genericAIProvider struct {", "type genericAIProvider struct {\n\twatch *sharedWatch"),
        ("paths, discoveryErr := provider.transcriptPaths()",
         "provider.watch, _ = ctx.Value(sharedKey{}).(*sharedWatch)\n\tpaths, discoveryErr := provider.transcriptPaths()"),
        ("var prefix Heartbeats", "if provider.watch != nil && !provider.watch.begin(ctx, provider, path, false) { continue }\n\t\tvar prefix Heartbeats"),
        ("genericAIContainerValues(object, provider.containerKey)", "genericAIContainerValues(object, provider.containerKey, provider.watch)"),
        ("func genericAIContainerValues(object map[string]any, key string)", "func genericAIContainerValues(object map[string]any, key string, watches ...*sharedWatch)"),
        ("sessionID := genericAIString(genericAIFind(object, genericAISessionKeys()...))",
         "if len(watches) != 0 && watches[0] != nil { watches[0].container(object, values) }\n\tsessionID := genericAIString(genericAIFind(object, genericAISessionKeys()...))"),
        ("func genericAIEvents(path string, values iter.Seq[any])", "func genericAIEvents(path string, values iter.Seq[any], watch *sharedWatch)"),
        ("genericAIEvents(path, values)", "genericAIEvents(path, values, provider.watch)"),
        ("event := genericAIEventFromValue(value)", "event := watch.decode(value)"),
    ])
    inject("generic_sqlite.go", [
        ("parsed, err := parseGenericAISQLiteDB(parseCtx, provider, path)",
         "if provider.watch != nil && !provider.watch.begin(parseCtx, provider, path, true) { continue }\n\t\tparsed, err := parseGenericAISQLiteDB(parseCtx, provider, path)"),
        ("func genericAISQLiteContainerValues(values []any, key string)", "func genericAISQLiteContainerValues(values []any, key string, watches ...*sharedWatch)"),
        ("genericAIContainerValues(object, key)", "genericAIContainerValues(object, key, watches...)"),
    ])
    inject("sqlite_cursor.go", [
        ("parsed, err := genericAISQLiteRowHeartbeats(provider, path, table, row, singleRow, &cursor.State)",
         "if provider.watch != nil { provider.watch.row(table, key) }\n\t\tparsed, err := genericAISQLiteRowHeartbeats(provider, path, table, row, singleRow, &cursor.State)"),
        ("genericAISQLiteContainerValues(values, provider.containerKey)", "genericAISQLiteContainerValues(values, provider.containerKey, provider.watch)"),
        ("events = append(events, genericAIEventFromValue(value))", "events = append(events, provider.watch.decode(value))"),
    ])
    for f in sorted(HERE.glob("*.go.txt")):
        put(f.name[:-4], f.read_text())
    (out / "overlay.json").write_text(json.dumps({"Replace": changes}, indent=2))


if __name__ == "__main__":
    if sys.argv[1] == "list":
        print(json.dumps(inventory(Path(sys.argv[2])), indent=2))
    elif sys.argv[1] == "build":
        build(Path(sys.argv[2]).resolve())
    else:
        raise SystemExit("list ROOT | build NEW_DIRECTORY")
