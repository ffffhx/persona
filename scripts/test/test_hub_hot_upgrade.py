"""Exercise the v0.23.0 bare-metal hot-upgrade helper with disposable fixtures and a local health HTTP server."""
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import subprocess
import tempfile
import threading
import unittest


SCRIPT = Path(__file__).resolve().parents[1] / "deploy" / "hub-hot-upgrade.sh"


class _HealthStub:
    def __init__(self, health_code=200, deep_code=200, health_body=None, deep_body=None):
        self.health_code = health_code
        self.deep_code = deep_code
        self.health_body = health_body or {"ok": True, "version": "0.23.0"}
        self.deep_body = deep_body or {"ok": True, "pools": {"fg": "ok", "bg": "ok", "ctl": "ok"}}
        self.paths = []
        stub = self

        class Handler(BaseHTTPRequestHandler):
            def do_GET(self):
                stub.paths.append(self.path)
                if self.path == "/api/v1/health":
                    code, body = stub.health_code, stub.health_body
                elif self.path == "/api/v1/health/deep":
                    code, body = stub.deep_code, stub.deep_body
                else:
                    code, body = 404, {"error": "not_found"}
                raw = json.dumps(body).encode()
                self.send_response(code)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(raw)))
                self.end_headers()
                self.wfile.write(raw)

            def log_message(self, fmt, *args):
                pass

        self.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.url = f"http://127.0.0.1:{self.server.server_port}"
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()

    def close(self):
        self.server.shutdown()
        self.server.server_close()


class HotUpgrade(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.home = Path(tmp.name)
        self.target = self.home / "bin" / "personad"
        self.target.parent.mkdir()
        self.prev = self.target.with_suffix(".prev")
        self.candidate = self.home / "new version"
        for binary, label in [(self.target, "old"), (self.candidate, "new")]:
            binary.write_text(f"""#!/bin/sh
echo "{label} $* map_writes=${{PERSONA_SETTING_MAP_WRITES:-unset}}" >> "$PERSONA_HOME/calls"
[ "$1 $2" = "hub switch" ] || exit 2
if [ "$3" = "--status" ]; then
    [ -z "$NO_EDGE" ] || exit 3
    slot=a
    [ ! -f "$PERSONA_HOME/active" ] || slot=$(cat "$PERSONA_HOME/active")
    echo "slot $slot serving ($PERSONA_HOME/bin/personad)"
    exit 0
fi
[ "$3" = "--binary" ] && [ "$4" = "$0" ] || exit 2
[ "$5" = "--prev" ] && [ "$6" = "$0.prev" ] && [ -x "$6" ] || exit 2
case "${{SWITCH_RC:-0}}" in
  0) echo "{label}" > "$PERSONA_HOME/active" ;;
  1) echo "hub switch: rejected (serving: old, build 1)" >&2 ;;
  *) echo "lost control connection" >&2 ;;
esac
exit "${{SWITCH_RC:-0}}"
""")
            binary.chmod(0o755)
        self.old = self.target.read_bytes()
        self.new = self.candidate.read_bytes()

    def invoke(self, *args, **env):
        return subprocess.run(
            ["bash", str(SCRIPT), *args],
            capture_output=True,
            text=True,
            env={**os.environ, "PERSONA_HOME": str(self.home), **env},
        )

    def test_switch_health_deep_and_rollback(self):
        stub = _HealthStub()
        self.addCleanup(stub.close)
        result = self.invoke(
            "--binary", str(self.candidate),
            "--health-url", stub.url,
            "--health-timeout", "5",
            PERSONA_SETTING_MAP_WRITES="1",
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual((self.target.read_bytes(), self.prev.read_bytes()), (self.new, self.old))
        self.assertEqual(stub.paths, ["/api/v1/health", "/api/v1/health/deep"])
        calls = (self.home / "calls").read_text()
        self.assertIn("map_writes=unset", calls)
        self.assertNotIn("map_writes=1", calls)

        result = self.invoke("--rollback", "--health-url", stub.url, "--health-timeout", "5")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual((self.target.read_bytes(), self.prev.read_bytes()), (self.old, self.new))

    def test_auto_derives_health_url_from_hub_json_and_fails_on_unhealthy_deep(self):
        stub = _HealthStub(health_code=200, deep_code=503, deep_body={"ok": False, "reason": "pool_degraded"})
        self.addCleanup(stub.close)
        port = stub.server.server_port
        (self.home / "hub.json").write_text(json.dumps({"listen": f":{port}"}))
        result = self.invoke("--binary", str(self.candidate), "--health-timeout", "2")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("/api/v1/health/deep", result.stderr)
        self.assertIn("--rollback", result.stderr)
        # Lock must be released after slot activation so --rollback can run immediately.
        self.assertFalse((self.home / "bin" / "personad.upgrade-lock").exists())

    def test_failed_switch_restores_installed_program(self):
        self.assertNotEqual(
            self.invoke("--binary", str(self.candidate), "--skip-health", SWITCH_RC="1").returncode,
            0,
        )
        self.assertEqual(self.target.read_bytes(), self.old)
        self.assertEqual(self.prev.read_bytes(), self.old)

    def test_unknown_outcome_preserves_both_images_and_blocks_retry(self):
        result = self.invoke("--binary", str(self.candidate), "--skip-health", SWITCH_RC="2")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("outcome uncertain", result.stderr)
        self.assertEqual((self.target.read_bytes(), self.prev.read_bytes()), (self.new, self.old))
        self.assertNotEqual(self.invoke("--rollback", "--skip-health").returncode, 0)

    def test_dry_run_and_missing_edge_leave_files_alone(self):
        res = self.invoke("--binary", str(self.candidate), "--health-url", "http://127.0.0.1:18660", "--dry-run")
        self.assertEqual(res.returncode, 0, res.stderr)
        self.assertIn("/api/v1/health/deep", res.stdout)
        self.assertFalse((self.home / "calls").exists())
        self.assertNotEqual(
            self.invoke("--binary", str(self.candidate), "--skip-health", NO_EDGE="1").returncode,
            0,
        )
        self.assertEqual(self.target.read_bytes(), self.old)
        self.assertFalse(self.prev.exists())


if __name__ == "__main__":
    unittest.main()
