"""Local check. Run python3 tools/check-attribution.py from the checkout."""
from pathlib import Path
import re
import sys

root = Path(__file__).resolve().parents[1]
# Keep this negative list isolated from all runtime paths and prompts.
blocked = re.compile(
    r"(?i)manticore(?:software|search|-)|qrepublik|djklim87|clockoli-(?:data|issues)"
    r"|waiting for the cluster test|ничего не вижу|используй мою"
    r"|2026-(?:11-17|12-02)T00:00:00Z"
)
sources = [root / "internal", root / "pkg/ai", root / "docs/native-generic"]
hits = 0
for folder in sources:
    for path in sorted(folder.rglob("*")):
        if path.suffix not in {".go", ".py", ".sql", ".ts", ".js"}:
            continue
        if "testdata" in path.parts or "fixtures" in path.parts:
            continue
        if folder.name == "ai" and not path.name.startswith("clockoli"):
            continue
        body = path.read_text(encoding="utf-8")
        if path.name.endswith("_test.go") and "go:build clockoli_real_eval" not in body:
            continue
        for n, line in enumerate(body.splitlines(), 1):
            line = line.strip()
            if line.startswith(("//", "#", "/*", "*", '"github.com/Clockoli/cli/')):
                continue
            if blocked.search(line):
                print(f"{path.relative_to(root)}:{n}: review matching literal")
                hits += 1
sys.exit(bool(hits))
