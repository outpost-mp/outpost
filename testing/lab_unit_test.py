"""Unit tests for the parts of the lab scripts that put a cluster back: no controller, no network beyond 127.0.0.1.

    python3 testing/lab_unit_test.py
"""
import http.server
import os
import shutil
import ssl
import subprocess
import sys
import tempfile
import threading
import types
import unittest
import urllib.error
import urllib.request

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import lab_install
import lab_update
from lab_checks import live_util
from lab_tls import PinnedContext


class FakeCtx:
    """A check's context (lab_checks.Ctx) that records what is posted."""
    def __init__(self, base, fingerprint=""):
        self.lab = types.SimpleNamespace(BASE=base, FINGERPRINT=fingerprint)
        self.posted = []

    def call(self, method, path, body=None, timeout=60):
        self.posted.append((path, body))
        return 200, {}

    def admin(self, method, path, body=None):
        self.posted.append((path, body))
        return {}


class RestoreFile(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.mkdtemp()
        self.old, live_util.RESTORE_FILE = live_util.RESTORE_FILE, os.path.join(self.dir, "restore.json")

    def tearDown(self):
        live_util.RESTORE_FILE = self.old
        shutil.rmtree(self.dir)

    def test_own_controller(self):
        a = FakeCtx("https://192.0.2.10:8443", "aa")
        live_util._remember(a, "setting", "memory", False)
        live_util._remember(a, "setting", "memory", True)  # the first old value is the real one
        live_util._remember(a, "placement", "mode", "auto")
        again = FakeCtx("https://outpost.example.local:8443", "aa")  # the same controller under another address
        self.assertEqual(live_util.restore_all(again), 2)
        self.assertEqual(again.posted, [("/api/placement", {"mode": "auto"}), ("/api/settings", {"memory": False})])
        self.assertFalse(os.path.exists(live_util.RESTORE_FILE))
        self.assertEqual(live_util.restore_all(again), 0)

    def test_other_controller(self):
        live_util._remember(FakeCtx("https://192.0.2.10:8443", "aa"), "placement", "mode", "auto")
        b = FakeCtx("https://192.0.2.20:8443", "bb")
        with self.assertRaisesRegex(AssertionError, "another controller"):
            live_util.restore_all(b)
        with self.assertRaisesRegex(AssertionError, "another controller"):
            live_util._remember(b, "placement", "mode", "ask")
        self.assertEqual(b.posted, [])
        self.assertTrue(os.path.exists(live_util.RESTORE_FILE))


class HoldModels(unittest.TestCase):
    def run_with(self, mode):
        x = FakeCtx("https://192.0.2.10:8443", "aa")
        said, x.state = [], {}
        x.lab.say = lambda level, text: said.append((level, text))
        x.ok = lambda method, path, body=None: {"mode": mode, "prefs": {}}
        x.later = lambda fn, label="": None
        old, live_util.RESTORE_FILE = live_util.RESTORE_FILE, os.path.join(tempfile.mkdtemp(), "restore.json")
        env, os.environ["OUTPOST_LAB_PASSWORD"] = os.environ.get("OUTPOST_LAB_PASSWORD"), "x"
        try:
            live_util.hold_models(x)
            return said, x.posted, live_util._saved(x)
        finally:
            shutil.rmtree(os.path.dirname(live_util.RESTORE_FILE))
            live_util.RESTORE_FILE = old
            if env is None:
                del os.environ["OUTPOST_LAB_PASSWORD"]
            else:
                os.environ["OUTPOST_LAB_PASSWORD"] = env

    def test_auto_is_remembered(self):
        said, posted, saved = self.run_with("auto")
        self.assertEqual(said, [])
        self.assertEqual(posted, [("/api/placement", {"mode": "loaded"})])
        self.assertEqual([(d["kind"], d["old"]) for d in saved], [("placement", "auto")])

    def test_already_loaded_is_said(self):
        said, posted, saved = self.run_with("loaded")
        self.assertEqual([level for level, _ in said], ["warn"])
        self.assertEqual((posted, saved), ([], []))


class InstallPutsNodeBack(unittest.TestCase):
    """run_stage with every Windows step faked: whatever fails after the uninstall, the node is installed again."""
    def stage(self, uninstall_ok, move_ok):
        node = {"id": "n1", "name": "pc", "online": True}
        cmds, fails = [], []
        lab = types.SimpleNamespace(say=lambda *a: None, fail=fails.append,
                                    call=lambda m, p, b=None: (200, {"curl_win": "paste"}))
        root = tempfile.mkdtemp()
        data = os.path.join(root, "outpost")
        os.makedirs(os.path.join(data, "node"))
        for f in ("node/node.json", "outpost.exe"):
            open(os.path.join(data, f), "w").close()
        fakes = {
            lab_install: dict(uninstall=lambda *a: uninstall_ok, move=lambda *a: move_ok, stop_programs=lambda r: None,
                              defender_excluded=lambda r: False, firewall_remote=lambda: "", wait_node=lambda *a: dict(node, hello={"agent_version": "1.0.0"}),
                              run=lambda cmd, t: (cmds.append(cmd[1:]), (0, ""))[1], os=types.SimpleNamespace(name="nt", path=os.path, environ={"ProgramData": root})),
            lab_update: dict(_node=lambda *a: (node, {}), _release=lambda *a: (lab_install.PLATFORM, "1.0.1"), _wait_transfers=lambda *a: True,
                             _snapshot=lambda n: {"version": "1.0.0", "models": []}, _check_kept=lambda *a: None),
        }
        saved = {m: {k: getattr(m, k) for k in f} for m, f in fakes.items()}
        try:
            for m, f in fakes.items():
                for k, v in f.items():
                    setattr(m, k, v)
            lab_install.run_stage(lab)
        finally:
            for m, f in saved.items():
                for k, v in f.items():
                    setattr(m, k, v)
            shutil.rmtree(root)
        return cmds, fails

    def test_failed_uninstall(self):
        self.assertEqual(self.stage(False, True)[0], [["install", "node"]])

    def test_failed_move(self):
        self.assertEqual(self.stage(True, False)[0], [["install", "node"]])


@unittest.skipUnless(shutil.which("openssl"), "needs openssl to make a certificate")
class Pinning(unittest.TestCase):
    def test_every_connection(self):
        with tempfile.TemporaryDirectory() as d:
            subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "2", "-subj", "/CN=lab",
                            "-keyout", d + "/k.pem", "-out", d + "/c.pem"], check=True, capture_output=True)
            seen = []

            class H(http.server.BaseHTTPRequestHandler):
                def do_GET(self):
                    seen.append(self.headers.get("Authorization"))
                    self.send_response(200); self.end_headers(); self.wfile.write(b"ok")

                def log_message(self, *a):
                    pass
            srv = http.server.HTTPServer(("127.0.0.1", 0), H)
            sc = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER); sc.load_cert_chain(d + "/c.pem", d + "/k.pem")
            srv.handle_error = lambda *a: None  # the refused connection ends in the middle
            srv.socket = sc.wrap_socket(srv.socket, server_side=True)
            threading.Thread(target=srv.serve_forever, daemon=True).start()
            with open(d + "/c.pem") as f:
                import hashlib
                fp = hashlib.sha256(ssl.PEM_cert_to_DER_cert(f.read())).hexdigest()
            ctx = PinnedContext()
            op = urllib.request.build_opener(urllib.request.ProxyHandler({}), urllib.request.HTTPSHandler(context=ctx))
            req = urllib.request.Request(f"https://127.0.0.1:{srv.server_port}/", headers={"Authorization": "Bearer t"})
            try:
                ctx.pin = fp
                self.assertEqual(op.open(req, timeout=10).read(), b"ok")
                ctx.pin = "00" * 32
                with self.assertRaises(urllib.error.URLError):
                    op.open(req, timeout=10)
                self.assertEqual(seen, ["Bearer t"])  # the second request never left
            finally:
                srv.shutdown(); srv.server_close()


if __name__ == "__main__":
    unittest.main()
