"""Check native scheduling on disposable Linux and Windows CI runners."""

import datetime
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import time


CADENCE_SECONDS = 60


def test_scheduler(binary, directory):
    windows = sys.platform == "win32"
    codex = directory / ("codex.exe" if windows else "codex")
    # Satisfy native executable discovery without making a real provider available.
    shutil.copy2(binary, codex)
    env = dict(os.environ, PATH=str(directory) + os.pathsep + os.environ["PATH"])
    env.update(
        CLOCKOLI_BRIDGE_DIR=str(directory / "missing" / "bridge"),
        CODEX_HOME=str(directory / "codex-history"),
        CLAUDE_CONFIG_DIR=str(directory / "claude-history"),
        HERMES_HOME=str(directory / "hermes-history"),
        OPENCODE_DATA_DIR=str(directory / "opencode-history"),
        XDG_DATA_HOME=str(directory / "data"),
    )
    # Linux units must be in the default user manager's search path.
    # The Actions runner is disposable, so its normal config is isolated already.
    if windows:
        env["APPDATA"] = str(directory / "config")

    def call(*args):
        return subprocess.run(
            [str(binary), "attribution", *args], env=env, stdin=subprocess.DEVNULL,
            capture_output=True, text=True, encoding="utf-8", errors="replace",
            timeout=30,
        )

    def status():
        result = call("background", "status")
        if result.returncode:
            raise RuntimeError(f"cannot read background status: {result.stderr.strip()}")
        return json.loads(result.stdout)

    def wait_for_tick(after, seconds, require_observation=False):
        deadline = time.monotonic() + seconds
        while time.monotonic() < deadline:
            current = status()
            if not (current["installed"] and current["loaded"]):
                raise RuntimeError(f"native job stopped before completing its tick: {current}")
            last = current["last"]
            if last["started_ms"] > after and last["finished_ms"] >= last["started_ms"]:
                if last["phase"] != "waiting" or last["collection"] < last["started_ms"]:
                    raise RuntimeError(f"scheduled worker did not collect and wait for Chrome: {last}")
                if (last.get("provider_calls") or 0) or (current["operations_today"].get("provider_calls") or 0):
                    raise RuntimeError("test unexpectedly reached inference")
                codex_reports = [agent for agent in last["sources"] if agent["harness"] == "codex"]
                if require_observation and not any(agent["observations"] == 1 for agent in codex_reports):
                    raise RuntimeError(f"scheduled worker missed the new synthetic observation: {codex_reports}")
                return last["started_ms"]
            time.sleep(2)
        raise RuntimeError(f"no completed scheduler tick within {seconds}s: {status()}")

    def disable():
        deadline = time.monotonic() + 30
        while time.monotonic() < deadline:
            result = call("background", "disable")
            if result.returncode == 0:
                return
            if "Sync busy" not in result.stderr:
                raise RuntimeError(f"cannot disable the native job: {result.stderr.strip()}")
            time.sleep(1)
        raise RuntimeError("native job remained busy during cleanup")

    first = status()
    if first["installed"] or first["loaded"]:
        raise RuntimeError("the scheduler smoke test requires a disposable user without an existing Clockoli job")

    init = call("sync", "--consent-history")
    if init.returncode != 1 or json.loads(init.stdout)["reason"] != "time_snapshot_unavailable":
        raise RuntimeError(f"did not initialize without Chrome: {init.stdout} {init.stderr}")

    # Appears after the manual setup pass. Only the scheduled worker can collect it.
    transcript = directory / "codex-history" / "sessions" / "test.jsonl"
    transcript.parent.mkdir(parents=True)
    moment = datetime.datetime.now(datetime.timezone.utc).isoformat()
    events = [
        {"type": "session_meta", "timestamp": moment, "payload": {"id": "scheduler-fixture"}},
        {"type": "response_item", "timestamp": moment, "payload": {
            "type": "message", "role": "user", "content": [],
        }},
    ]
    transcript.write_text("".join(json.dumps(event) + "\n" for event in events), encoding="utf-8")

    try:
        result = call("background", "enable", "--collect-every", "1m", "--match-every", "3m")
        if result.returncode:
            raise RuntimeError(f"cannot register the native job: {result.stdout} {result.stderr}")
        started = wait_for_tick(first["last"]["started_ms"], 85, require_observation=True)
        print(f"{sys.platform}: native scheduler ran Clockoli and collected the synthetic observation", flush=True)
        repeated = wait_for_tick(started, 100)
        print(f"{sys.platform}: native scheduler ran a second tick automatically", flush=True)
    finally:
        disable()
    stopped = status()
    if stopped["installed"] or stopped["loaded"] or stopped["last"]["phase"] != "paused":
        raise RuntimeError(f"native scheduler was not disabled: {stopped}")
    last_started = stopped["last"]["started_ms"]
    if last_started < repeated:
        raise RuntimeError(f"did not retain scheduler progress when disabling: {stopped}")
    time.sleep(CADENCE_SECONDS + 7)
    after = status()
    if after["installed"] or after["loaded"] or after["last"]["started_ms"] != last_started:
        raise RuntimeError(f"native scheduler ran again after disable: {after}")
    print(f"{sys.platform}: native job removed; no further tick after one collection interval", flush=True)


if __name__ == "__main__":
    if os.environ.get("GITHUB_ACTIONS") != "true" or sys.platform not in ("linux", "win32"):
        raise SystemExit("Use a disposable GitHub Actions Linux or Windows runner.")
    with tempfile.TemporaryDirectory(prefix="clockoli-scheduler-") as directory:
        test_scheduler(Path(sys.argv[1]).resolve(strict=True), Path(directory).resolve(strict=True))
