"""Run python3 tools/compare-attribution.py BEFORE AFTER on two offline drafts.
Both projections must share activity and task aliases. No labels or requests
are printed. Matching options do not establish semantic cache equivalence.
"""
import json
import sys
from pathlib import Path


def projection(folder):
    folder = Path(folder)
    tasks = json.loads((folder / "retrieval-frozen-v2.json").read_text())["tasks"]
    draft = json.loads((folder / "provider-input-draft-v4.json").read_text())
    hints = {}
    for task, entry in tasks.items():
        for row in entry["ranked_all"]:
            key = row["activity_alias"], task
            if key in hints:
                raise ValueError("duplicate activity and task")
            hints[key] = row["repository_hint"]
    options = {}
    for case in draft["cases"]:
        key = case["case_id"]
        if key in options or any((key, t) not in hints for t in case["task_options"]):
            raise ValueError("duplicate case or unknown option")
        options[key] = set(case["task_options"])
    return set(tasks), hints, options


def compare(before, after):
    tasks, hints, old = projection(before)
    other, changed, new = projection(after)
    if tasks != other or hints.keys() != changed.keys():
        raise ValueError("requires identical ranked activity and task identities")
    return dict(before=len(old), after=len(new), removed=len(old.keys() - new.keys()),
                added=len(new.keys() - old.keys()),
                changed_options=sum(old[k] != new[k] for k in old.keys() & new.keys()),
                changed_hints=sum(v != changed[k] for k, v in hints.items()))


if __name__ == "__main__":
    print(json.dumps(compare(*sys.argv[1:])))
