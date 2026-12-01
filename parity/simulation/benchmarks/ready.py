"""Time a local benchmark writer from process launch through its first ready response."""

import argparse
import http.client
import json
import math
import signal
import socket
import subprocess
import sys
import time


def measure(command, port, timeout):
    # An existing listener could return another deployment's readiness signal.
    with socket.socket() as probe:
        probe.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        probe.bind(("127.0.0.1", port))

    started = time.monotonic()
    with subprocess.Popen(command, stdout=sys.stderr) as writer:
        try:
            while True:
                if writer.poll() is not None:
                    raise RuntimeError(f"writer exited before readiness with status {writer.returncode}")
                remaining = timeout - (time.monotonic() - started)
                if remaining <= 0:
                    raise TimeoutError("writer did not reach HTTP 200 before the timeout")
                connection = http.client.HTTPConnection("127.0.0.1", port, timeout=min(remaining, 2.0))
                try:
                    connection.request("GET", "/ready")
                    status = connection.getresponse().status
                except (ConnectionError, TimeoutError):
                    status = None
                finally:
                    connection.close()
                elapsed = time.monotonic() - started
                if status == 200 and elapsed <= timeout:
                    break
                if status not in (None, 200, 503):
                    raise RuntimeError(f"/ready returned unexpected HTTP {status}")
                time.sleep(min(0.05, max(0.0, timeout - elapsed)))
        finally:
            if writer.poll() is None:
                writer.terminate()
            try:
                writer.wait(timeout=30)
            except subprocess.TimeoutExpired:
                writer.kill()
                writer.wait()
                raise RuntimeError("writer did not stop after termination")
    if writer.returncode not in (0, -signal.SIGTERM):
        raise RuntimeError(f"writer exited with status {writer.returncode} after readiness")
    return elapsed


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--port", type=int, required=True, help="port configured on the writer")
    parser.add_argument("--timeout", type=float, required=True, help="maximum startup time in seconds")
    parser.add_argument("command", nargs=argparse.REMAINDER, help="-- followed by the writer command")
    options = parser.parse_args()
    command = options.command
    if command[:1] == ["--"]:
        command = command[1:]
    if not command or not 1 <= options.port <= 65535 or not (math.isfinite(options.timeout) and options.timeout > 0):
        parser.error("provide a writer command, a valid TCP port and a positive finite timeout")
    try:
        elapsed = measure(command, options.port, options.timeout)
    except (OSError, http.client.HTTPException, RuntimeError) as error:
        parser.exit(1, f"{error}\n")
    print(json.dumps({"secondsToFirstHTTP200": elapsed}))


if __name__ == "__main__":
    main()
