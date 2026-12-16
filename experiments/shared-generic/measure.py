"""Run only the disposable fixture protocol. Emit aggregate measurements on stdout."""
import csv
import os
from pathlib import Path
import statistics
import subprocess
import sys
import tempfile

binary = Path(sys.argv[1]).resolve()
repeat = int(sys.argv[2]) if len(sys.argv) > 2 else 20
if repeat < 1:
    raise ValueError("positive sample count required")


def run(pattern):
    with tempfile.TemporaryDirectory() as home, tempfile.TemporaryFile() as log:
        p = subprocess.Popen([binary, "-test.v", "-test.run=" + pattern],
                             cwd=home, env={"HOME": home, "TMPDIR": home,
                                           "PATH": os.defpath}, stdout=log, stderr=log)
        _, status, usage = os.wait4(p.pid, 0)
        p.returncode = os.waitstatus_to_exitcode(status)
        if p.returncode:
            raise RuntimeError("fixture failed, run the tests directly")
        log.seek(0)
        return log.read().decode().splitlines(), usage.ru_maxrss * (1 if sys.platform == "darwin" else 1024)


lines, _ = run("^TestSharedProtocol$")
names = [line.split("/", 1)[1] for line in lines if line.startswith("=== RUN   TestSharedProtocol/")]
if not names:
    raise RuntimeError("missing fixtures")
writer = csv.writer(sys.stdout)
writer.writerow(["parser", "stage", "n", "median_us", "p95_us", "max_process_rss_bytes",
                 "guard_bytes", "parser_file_bytes", "sqlite_payload_bytes", "decoded",
                 "distinct", "heartbeats"])
for name in names:
    samples = {}
    peak = 0
    for _ in range(repeat):
        lines, rss = run("^TestSharedProtocol$/^" + name + "$")
        peak = max(peak, rss)
        for line in lines:
            if " metric " not in line:
                continue
            stage, *v = line.split(" metric ", 1)[1].split()
            samples.setdefault(stage, []).append(list(map(int, v)))
    if "initial" not in samples:
        raise RuntimeError("incomplete measurement")
    for stage, rows in samples.items():
        times = sorted(r[0] for r in rows)
        n = len(times)
        counters = {tuple(r[1:]) for r in rows}
        if len(counters) != 1:
            raise ValueError("inconsistent fixture sizes or observations")
        writer.writerow([name, stage, n, statistics.median(times),
                         times[(95*n-1)//100] if n >= 20 else "", peak, *counters.pop()])
