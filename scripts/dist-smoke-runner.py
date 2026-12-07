"""Stage 2.5 packaged fishd smoke runner (test-only, not shipped).

Starts a packaged fishd against an isolated database, waits for readiness,
triggers the operator shutdown endpoint and verifies a zero exit code.
Stdio is redirected to files (not pipes) so the runner also works under
restricted Windows sandboxes.
"""

import argparse
import json
import os
import signal
import subprocess
import sys
import time
import urllib.error
import urllib.request


def wait_url(url, timeout):
    deadline = time.time() + timeout
    while time.time() < deadline:
        try:
            with urllib.request.urlopen(url, timeout=2) as response:
                if response.status == 200:
                    return True
        except Exception:
            pass
        time.sleep(0.4)
    return False


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--exe", required=True)
    parser.add_argument("--config", required=True)
    parser.add_argument("--cwd", required=True)
    parser.add_argument("--port", required=True, type=int)
    parser.add_argument("--out", required=True)
    parser.add_argument("--err", required=True)
    parser.add_argument("--token-env", default="FISH_OPERATOR_TOKEN")
    parser.add_argument("--timeout", default=60, type=int)
    args = parser.parse_args()

    creationflags = 0
    if os.name == "nt":
        creationflags = subprocess.CREATE_NEW_PROCESS_GROUP

    out = open(args.out, "w", encoding="utf-8", errors="replace")
    err = open(args.err, "w", encoding="utf-8", errors="replace")
    proc = subprocess.Popen(
        [args.exe, "-config", args.config, "run"],
        cwd=args.cwd,
        env=os.environ.copy(),
        stdin=subprocess.DEVNULL,
        stdout=out,
        stderr=err,
        creationflags=creationflags,
    )
    result = {
        "pid": proc.pid,
        "healthz": False,
        "readyz": False,
        "login": False,
        "shutdown_status": None,
        "exit_code": None,
        "graceful": False,
    }
    try:
        result["healthz"] = wait_url("http://127.0.0.1:%d/healthz" % args.port, args.timeout)
        result["readyz"] = wait_url("http://127.0.0.1:%d/readyz" % args.port, args.timeout)
        result["login"] = wait_url("http://127.0.0.1:%d/login" % args.port, 30)
        if result["readyz"] and proc.poll() is None:
            body = json.dumps({"confirmed": True, "reason": "stage2.5 smoke"}).encode("utf-8")
            request = urllib.request.Request(
                "http://127.0.0.1:%d/api/operator/shutdown" % args.port,
                data=body,
                method="POST",
                headers={
                    "Content-Type": "application/json",
                    "X-Operator-Token": os.environ.get(args.token_env, ""),
                },
            )
            try:
                with urllib.request.urlopen(request, timeout=10) as response:
                    result["shutdown_status"] = response.status
            except urllib.error.HTTPError as exc:
                result["shutdown_status"] = exc.code
            except Exception as exc:
                result["shutdown_status"] = str(exc)
        try:
            result["exit_code"] = proc.wait(timeout=45)
            result["graceful"] = result["exit_code"] == 0
        except subprocess.TimeoutExpired:
            proc.kill()
            result["exit_code"] = proc.wait(timeout=10)
    finally:
        if proc.poll() is None:
            proc.kill()
            proc.wait(timeout=10)
        out.close()
        err.close()

    print(json.dumps(result, sort_keys=True))
    ok = all([
        result["healthz"],
        result["readyz"],
        result["login"],
        result["shutdown_status"] == 200,
        result["graceful"],
    ])
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main())
