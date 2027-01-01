"""Unit tests for the parts of the lab scripts that put a cluster back: no controller, no network beyond 127.0.0.1.

    python3 testing/lab_unit_test.py
"""
import contextlib
import http.server
import io
import json
import os
import re
import shutil
import ssl
import subprocess
import sys
import tempfile
import threading
import time
import types
import unittest
import unittest.mock
import urllib.error
import urllib.request
import zipfile

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
sys.path.append(os.path.join(os.path.dirname(os.path.abspath(__file__)), "task_grade"))
import bench_history
import grade_tasks
import lab_bench
import lab_datadir
import lab_features
import lab_install
import lab_issue
import lab_pool
import lab_round
import lab_scrub
import lab_soak
import lab_update
import model_library
import request_check
import runner
import selftest
import tasks as taskset
from lab_checks import live_projects, live_util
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


class CustomDataFolder(unittest.TestCase):
    def test_versions(self):
        for v, low in (("1.6.1-dev.557", "1.6.0-dev.557"), ("1.6.0", "1.5.0"), ("1.10.0", "0.10.0"), ("1.10.12-dev.7", "1.10.11-dev.7")):
            high = lab_datadir.other_version(v, True)
            self.assertEqual(lab_datadir.other_version(v, False), low)
            self.assertEqual((len(low), len(high)), (len(v), len(v)))
            self.assertLess(lab_update._cmp(low, v), 0)
            self.assertGreater(lab_update._cmp(high, v), 0)

    def test_restamp(self):
        with tempfile.TemporaryDirectory() as d:
            a, b = os.path.join(d, "a"), os.path.join(d, "b")
            with open(a, "wb") as f:
                f.write(b"x 1.6.1 OUTPOST_BUILD_INFO|1.6.1| y")
            lab_datadir.restamp(a, b, "1.6.1", "1.6.0")
            with open(b, "rb") as f:
                self.assertEqual(f.read(), b"x 1.6.0 OUTPOST_BUILD_INFO|1.6.0| y")
            self.assertRaises(ValueError, lab_datadir.restamp, a, b, "1.6.2", "1.6.0")

    def test_probe_lines(self):
        self.assertEqual(lab_datadir.parse_probe("== x ==\nPROBE|yes|C:\\a b\\x.exe\nPROBE|no|C:\\a\n[FAIL] y\n"),
                         {"C:\\a b\\x.exe": True, "C:\\a": False})

    def stage(self, **broken):
        """run_stage with every Windows step faked; broken replaces some of them. What was done, and the failures."""
        done, fails = [], []
        lab = types.SimpleNamespace(say=lambda *a: None, fail=fails.append, call=lambda *a: (200, {}))
        root = tempfile.mkdtemp()
        data = os.path.join(root, "outpost")
        os.makedirs(os.path.join(data, "node", "agent"))
        open(os.path.join(data, "node", "agent", "outpost-1.6.2.exe"), "w").close()
        o = types.SimpleNamespace(root=data, keep=data + ".lab-keep", exe="x", timeout=1, name="pc", old={"id": "n1"}, rel="1.6.2",
                                  st={}, before={"version": "1.6.2"})
        def step(name, result=True):
            return lambda *a: (done.append(name), result)[1]
        def boom(*a):
            raise OSError("broken")
        li, S = lab_install, lab_datadir.Stage
        with contextlib.ExitStack() as st:
            for obj, name, new in ((li, "original", lambda lab: o), (li, "nodes", lambda lab: []), (li, "firewall_remote", lambda: ""),
                                   (li, "defender_excluded", lambda r: False), (li, "uninstall", step("uninstall")), (li, "stop_programs", lambda r: None),
                                   (li, "move", step("move")), (li, "restore", step("restore")), (li, "reinstall", step("reinstall")),
                                   (lab_update, "_wait_transfers", lambda *a: True), (S, "programs", step("programs")),
                                   (S, "run", step("run")), (S, "remove", step("remove"))):
                new = boom if broken.get(name) == "raise" else step(name, False) if name in broken else new
                st.enter_context(unittest.mock.patch.object(obj, name, new))
            lab_datadir.run_stage(lab)
        shutil.rmtree(root)
        return done, fails

    def test_node_always_comes_back(self):
        self.assertEqual(self.stage(), (["programs", "uninstall", "move", "run", "remove", "restore"], []))
        self.assertEqual(self.stage(run="raise")[0][-2:], ["remove", "restore"])
        self.assertEqual(self.stage(remove="raise")[0][-1], "restore")
        self.assertEqual(self.stage(move=False)[0], ["programs", "uninstall", "move", "reinstall"])
        self.assertEqual(self.stage(uninstall=False)[0], ["programs", "uninstall", "reinstall"])
        self.assertEqual(self.stage(programs="raise")[0], [])  # nothing was changed yet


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


def result(**kw):
    rec = {"v": 1, "date": "2026-12-22", "outpost": "1.5.0", "llama": "b1", "cluster": "main", "node": "cpu-1a2b3c", "model": "m",
           "settings": "default", "ctx": 4096, "load_s": 5.0, "first_chat_s": 1.0, "ttft_s": 10.0, "prompt_tps": 260.0,
           "gen_tps": 20.0, "prompt_tokens": 2600, "gen_tokens": 128, "runs": 3}
    return {**rec, **kw}


class GraphicsCards(unittest.TestCase):
    """testing/lab_features.py: what counts as a graphics card a node cannot use."""

    def check(self, hello, heartbeat=None, prefs=None):
        said = []
        lab = types.SimpleNamespace(say=lambda *a: None, fail=said.append)
        lab_features.check_gpus(lab, [{"name": "a", "hello": hello, "heartbeat": heartbeat or {}, "load_prefs": prefs}], ["off"])
        return said

    def test_what_fails(self):
        card = [{"name": "RTX", "vendor": "nvidia"}]
        cuda, cpu = {"variant": "linux-x64-cuda"}, {"variant": "linux-x64-cpu"}
        self.assertEqual(self.check({"gpus": card, "os": "linux", "runtime": cuda}), [])
        self.assertEqual(self.check({"os": "linux", "runtime": cpu}), [])  # a node without a card
        self.assertIn("not found", self.check({"missing_gpus": card})[0])
        self.assertIn("not usable", self.check({"gpu_trouble": "driver updated"})[0])
        self.assertIn("without the graphics card", self.check({"gpus": card}, {"loaded_without_gpu": True, "loaded_model": "m"})[0])
        self.assertIn("processor-only", self.check({"gpus": card, "os": "windows", "runtime": cpu})[0])
        self.assertEqual(self.check({"gpus": card, "os": "linux", "runtime": cpu}, prefs={"gpu_layers": "0"}), [])
        self.assertEqual(self.check({"gpus": card, "os": "linux", "runtime": cpu, "gpu_check": {"slower": True}}), [])


class FixRoundTask(unittest.TestCase):
    def test_the_tests_can_all_pass(self):
        """The long fix-round check asks a model to pass tests that one solution here passes."""
        src = os.path.join(os.path.dirname(os.path.abspath(__file__)), "lab_checks", "fix_rounds")
        with tempfile.TemporaryDirectory() as d:
            shutil.copy(os.path.join(src, "test_ledger.py"), d)
            shutil.copy(os.path.join(src, "ledger_reference.py"), os.path.join(d, "ledger.py"))
            r = subprocess.run([sys.executable, "-B", "-m", "unittest", "test_ledger"], cwd=d, capture_output=True, text=True)
        self.assertEqual(r.returncode, 0, r.stderr[-2000:])


class BenchHistory(unittest.TestCase):
    def slower(self, history, **kw):
        return [(r[0], r[4]) for r in bench_history.compare(history, result(**kw))]

    def test_committed_history_is_valid(self):
        bench_history.load()

    def test_sudden_drop_and_noise(self):
        past = [result(gen_tps=g) for g in (19.5, 20, 20.5)]
        self.assertEqual(self.slower(past, gen_tps=18), [])
        self.assertEqual(self.slower(past, gen_tps=16), [("gen_tps", "recent")])
        self.assertEqual(self.slower(past, ttft_s=5, prompt_tps=520, gen_tps=40), [])  # faster is never a regression
        self.assertEqual(self.slower([result(load_s=1.0)], load_s=2.0), [])  # twice as long, but only a second
        self.assertEqual(self.slower([], gen_tps=1), [])

    def test_many_small_drops(self):
        past = [result(gen_tps=20 * 0.97 ** i) for i in range(11)]
        self.assertEqual(self.slower(past, gen_tps=20 * 0.97 ** 11), [("gen_tps", "first")])

    def test_only_its_own_series(self):
        for other in ({"node": "cpu-ffffff"}, {"model": "x"}, {"settings": "set-1"}, {"cluster": "lab2"}):
            self.assertEqual(self.slower([result(gen_tps=90, **other)]), [], other)
        self.assertEqual(self.slower([result(gen_tps=90, llama="b0", outpost="1.4.0")]), [("gen_tps", "recent")])

    def test_new_baseline(self):
        past = [result(gen_tps=40), result(gen_tps=20, baseline="bigger context")]
        self.assertEqual(self.slower(past), [])

    def test_parse_log_and_refuse_names(self):
        log = "2026-12-22T10:00:00Z [info] x\n2026-12-22T10:00:01Z BENCH " + bench_history.line(result()) + "\n[ok] done"
        self.assertEqual(bench_history.parse(log), [result()])
        for bad in ({"node": "office-pc"}, {"gen_tps": 0}, {"v": 2}, {"date": "today"}, {"extra": 1}):
            with self.assertRaises(bench_history.BadHistory):
                bench_history.parse(json.dumps(result(**bad)))

    def test_add_twice(self):
        path = os.path.join(tempfile.mkdtemp(), "h.jsonl")
        self.assertEqual(bench_history.add([result()], path, "start"), 1)
        self.assertEqual(bench_history.add([result(), result(gen_tps=21)], path), 1)
        self.assertEqual([r.get("baseline") for r in bench_history.load(path)], ["start", None])
        self.assertIn("(+5%)", bench_history.trend(bench_history.load(path)))


class BenchNodes(unittest.TestCase):
    def pick(self, nodes, names=(), model="", **state):
        said = []
        lab = types.SimpleNamespace(fail=lambda t: said.append("FAIL " + t), say=lambda level, t: said.append(level + " " + t))
        got = lab_bench._pick(lab, {"nodes": nodes, **state}, list(names), model)
        return [(n["name"], body) for n, body in got], said

    def node(self, name, model="m", **kw):
        return {"id": name + "-id", "name": name, "online": True, "heartbeat": {"loaded_model": model},
                "hello": {"models": [{"name": "m"}, {"name": "x"}], "cpu": {"model": "c", "threads": 8}}, **kw}

    def test_own_settings_come_back_whole(self):
        prefs = {"name": "m", "ctx": 8192, "extra_args": ["-ub", "2048"], "split_mode": "tensor", "gpu_layers": "", "threads": 0}
        body = {"name": "m", "ctx": 8192, "extra_args": "-ub 2048", "split_mode": "tensor"}
        self.assertEqual(lab_pool.load_body(prefs), body)
        self.assertEqual(self.pick([self.node("a", load_prefs=prefs)])[0], [("a", body)])
        self.assertEqual(self.pick([self.node("a", load_prefs=prefs)], model="x")[0], [("a", {"name": "x"})])

    def test_left_out(self):
        self.assertEqual(self.pick([self.node("a", "x"), self.node("b", online=False), self.node("c", running_jobs=1), self.node("d", "")])[0],
                         [("a", {"name": "x"})])
        got, said = self.pick([self.node("a"), self.node("b")], ["A"])
        self.assertEqual(got, [])
        self.assertIn("also loaded on b", said[0])
        self.assertTrue(said[0].startswith("FAIL"))  # asked for by name, so silence would hide it
        self.assertEqual(self.pick([self.node("a")], transfers=["m downloading"])[0], [])

    def test_code_follows_hardware_not_name(self):
        a, b = self.node("a"), self.node("a")
        b["name"] = "renamed"
        self.assertEqual(lab_bench.node_code(a), lab_bench.node_code(b))
        b["hello"]["cpu"]["threads"] = 4
        self.assertNotEqual(lab_bench.node_code(a), lab_bench.node_code(b))

    def test_a_result_names_the_nodes_own_version(self):
        st = {"version": "1.5.0"}
        self.assertEqual(lab_bench.agent_version({"hello": {"agent_version": "1.5.2"}}, st), "1.5.2")
        self.assertEqual(lab_bench.agent_version({"hello": {}}, st), "1.5.0")


class SoakJudging(unittest.TestCase):
    """testing/lab_soak.py: what counts as a leak, a restart, a crash and a waiting job."""
    START = 1_000_000

    def slices(self, value, hours=18, metric="goroutines", start=None):
        """One reading every half hour; value(h) gives the number h hours in."""
        return [{"at": self.START + h * 1800, "idle": {"controller": {"start": start or self.START, metric: value(h / 2)}}}
                for h in range(hours * 2)]

    def test_leak(self):
        self.assertEqual(len(lab_soak.leaks(self.slices(lambda h: 40 + 5 * h))), 1)
        mb = 1 << 20
        self.assertIn("heap_bytes keeps rising", lab_soak.leaks(self.slices(lambda h: (30 + 4 * h) * mb, metric="heap_bytes"))[0])

    def test_not_a_leak(self):
        flat = self.slices(lambda h: 40 + (h * 7) % 9)
        filled = self.slices(lambda h: 40 if h < 3 else 90)      # a step up that stays
        small = self.slices(lambda h: 40 + h * 0.5)              # under the least growth
        short = self.slices(lambda h: 40 + 20 * h, hours=6)
        for name, s in (("flat", flat), ("filled", filled), ("small", small), ("short", short)):
            self.assertEqual(lab_soak.leaks(s), [], name)

    def test_restart_starts_over(self):
        a = self.slices(lambda h: 40 + 5 * h, hours=6)
        b = [dict(s, at=s["at"] + 6 * 3600, idle={"controller": {"start": self.START + 6 * 3600, "goroutines": 40 + i * 2}})
             for i, s in enumerate(self.slices(lambda h: 0, hours=6))]
        self.assertEqual(lab_soak.leaks(a + b), [])

    def test_ended_life_is_not_reported_for_ever(self):
        old = self.slices(lambda h: 40 + 5 * h)
        now = {"at": self.START + 19 * 3600, "idle": {"controller": {"start": self.START + 18 * 3600, "goroutines": 40}}}
        self.assertEqual(lab_soak.leaks(old + [now]), [])

    def test_metrics(self):
        got = lab_soak.parse_metrics("# TYPE x gauge\noutpost_controller_goroutines 36\noutpost_controller_start_time_seconds 1.7e+09\n"
                                     'outpost_controller_closing 0\noutpost_node_agent_open_files{node="a \\"b"} 17\noutpost_node_up{node="x"} 1\n')
        self.assertEqual(got, {"controller": {"goroutines": 36, "start": 1.7e9}, 'node a \\"b': {"open_files": 17}})

    def test_trouble(self):
        got = lab_soak.parse_trouble('outpost_node_disconnects_total{node="a",reason="planned"} 4\noutpost_node_disconnects_total{node="a",reason="timeout"} 2\n'
                                     'outpost_node_model_server_crashes_total{node="a"} 1\noutpost_node_jobs_total{node="a",kind="exec",result="failed"} 3\n')
        self.assertEqual(got, {"node a: disconnects (timeout)": 2, "node a: model server crashes": 1})

    def test_restarted(self):
        was, now = {"controller": {"start": 10}, "node a": {"start": 10}}, {"controller": {"start": 99}, "node a": {"start": 11}, "node b": {"start": 5}}
        self.assertEqual(lab_soak.restarted(was, now, set()), ["controller"])
        self.assertEqual(lab_soak.restarted(was, now, {"controller"}), [])

    def test_gives_way(self):
        def job(run, status, label="lab-runner"):
            return {"id": run * 10, "run_id": run, "status": status, "labels": [label]}
        self.assertEqual(lab_soak.others_waiting([job(7, "queued"), job(8, "completed")], "7"), "")
        self.assertIn("run 9", lab_soak.others_waiting([job(7, "in_progress"), job(9, "queued")], "7"))
        self.assertEqual(lab_soak.others_waiting([job(9, "queued", "lab-windows")], "7"), "")

    def test_next_break(self):
        self.assertEqual(lab_soak.next_break("", {"nodes": [{}]}, 3), ("node-rollback", 4))
        self.assertEqual(lab_soak.next_break("", None, 4), ("ctl-rollback", 5))
        self.assertEqual(lab_soak.next_break("", {"nodes": [{"update_to": "1.2.0"}]}, 3), ("update", 3))
        self.assertEqual(lab_soak.next_break("", {"controller_update_to": "1.2.0"}, 3), ("update", 3))
        self.assertEqual(lab_soak.next_break("unload", {"controller_update_to": "1.2.0"}, 3), ("unload", 4))

    def test_node_rollback_waits_without_new_work(self):
        """The controller refuses while the node writes answers, so the load must pause (lab2, 2026-12-24)."""
        with tempfile.TemporaryDirectory() as d:
            said = []
            s = lab_soak.Soak(types.SimpleNamespace(say=lambda *a: said.append(a)))
            s.pending, version, quiet = os.path.join(d, "p"), ["2.0.0"], []

            def call(method, path, body=None, timeout=30):
                if path == "/api/state":
                    return 200, {"nodes": [{"id": "n", "online": True, "hello": {"agent_version": version[0]}}], "releases": [{"version": "2.0.0"}]}
                if path == "/api/nodes/n/rollback":
                    quiet.append(s.quiet)
                    version[0] = "1.0.0"
                elif path == "/api/nodes/n/update":
                    quiet.append(s.quiet)
                    version[0] = "2.0.0"
                return 200, {}
            s.call = call
            self.assertTrue(s.switch_node("n", {"hello": {"agent_version": "2.0.0", "rollback_to": "1.0.0"}}))
            self.assertEqual((quiet, s.quiet, version, s.failures, os.path.exists(s.pending)), ([True, True], False, ["2.0.0"], [], False))
            self.assertFalse(s.switch_node("n", {"hello": {"agent_version": "2.0.0"}}))

    def test_a_failed_task_says_why_before_it_is_deleted(self):
        """Runs 607, 611 and 647 ended "failed" and nothing was left to read."""
        task = {"status": "failed", "error": "1 subtask could not be completed",
                "subtasks": [{"id": "s1", "status": "failed", "attempts": 3, "error": "Post \"https://192.0.2.7:8443/v1\": EOF"}],
                "events": [{"level": "info", "text": "old"}] * 20 + [{"level": "error", "text": "Subtask s1 failed: tok-SECRET"}]}
        did = []
        lab = types.SimpleNamespace(say=lambda level, text: did.append(text), TOKEN="tok-SECRET", BASE="https://box:8443")
        s = lab_soak.Soak(lab)
        s.end = time.time() + 60
        s.state = lambda: {"nodes": [{"id": "n", "online": True}]}

        def call(method, path, body=None, timeout=30):
            if method == "DELETE":
                did.append("deleted")
            if method == "GET" and path == "/api/tasks":
                return 200, [{"id": "t1", "status": "failed"}]
            return 200, task if path == "/api/tasks/t1" else {"id": "t1"}
        s.call = call
        s.do_task()
        log = "\n".join(did)
        for want in ("could not be completed", "part s1 failed, 3 attempts", "EOF", "Subtask s1 failed"):
            self.assertIn(want, log)
        self.assertNotIn("192.0.2.7", log)
        self.assertNotIn("tok-SECRET", log)
        self.assertEqual((did[-1], len([x for x in did if "step " in x]), s.failures), ("deleted", 15, []))

    def test_private_things_stay_out_of_the_log(self):
        for text, gone in (("dial tcp 192.0.2.5:8444: refused", "192.0.2.5"), ("at [fe80::1ff:fe23:4567:890a%eth0]:80", "fe80"),
                           ("from 2001:db8:0:0:0:0:2:1", "db8"), ("lookup nas on [::1]:53: no such host", "nas"),
                           ("get http://box/x?t=1", "box"), ("open /home/someone/f: denied", "someone"),
                           (r"C:\Users\Someone\x", "Someone"), ("ssh admin@box", "admin"), ("Authorization: Bearer abc123", "abc123"),
                           ("password=hunter2", "hunter2"), ("op_9f8e7d6c5b4a39281706f5e4d3c2", "9f8e7d"),
                           ("reach gpu.example.local:8443 now", "example")):
            self.assertNotIn(gone, lab_soak.scrub(text), text)
        for text in ("max tokens reached at 12:34:56", "subtask s1 on node01: 1.6.7-dev.3, context 4096", "std::vector"):
            self.assertEqual(lab_soak.scrub(text), text)
        self.assertEqual(lab_soak.scrub("a\n" + "b" * 400, limit=10), "..." + "b" * 10)

    def test_a_load_a_chat_asked_for_first_is_fine(self):
        """After the unload break a waiting chat may load the model before the soak does (lab2, 2026-12-27)."""
        s = lab_soak.Soak(types.SimpleNamespace(say=lambda *a: None))
        s.call = lambda *a, **k: (409, {"error": "this node is already setting up a model: wait until it has finished, then try again"})
        self.assertTrue(s.post("/api/nodes/n/load", "unload", {}, fine="already setting up a model"))
        self.assertEqual(s.failures, [])
        self.assertFalse(s.post("/api/nodes/n/unload", "unload"))
        s.call = lambda *a, **k: (409, {"error": "the node is offline"})
        self.assertFalse(s.post("/api/nodes/n/load", "unload", {}, fine="already setting up a model"))
        self.assertEqual(len(s.failures), 2)

    def test_unload_while_the_node_is_away(self):
        """The refused Unload of an offline node must leave its saved load settings (PR 1219)."""
        prefs = {"name": "m", "ctx": 4096}

        def run(after, unload=409):
            s = lab_soak.Soak(types.SimpleNamespace(say=lambda *a: None))
            seen = iter([{"id": "n", "online": False}])
            node = {"id": "n", "online": True, "load_prefs": after, "heartbeat": {"loaded_model": "m", "inference_ready": True}}
            s.state = lambda: {"nodes": [next(seen, node)]}
            s.call = lambda method, path, *a, **k: (unload if path.endswith("unload") else 200, {})
            return s.unload_while_away("n", "m", prefs), s.failures
        self.assertEqual(run(dict(prefs)), (True, []))
        done, failures = run(None)
        self.assertIn("name 'm' is now None", failures[0])
        done, failures = run(dict(prefs), unload=500)
        self.assertIn("returned 500", failures[0])

    def test_upgrade_hours(self):
        day = 1_800_000_000 // 86400 * 86400
        self.assertEqual([h for h in range(24) if lab_soak.upgrade_hours(day + h * 3600 + 59)], [6, 7])

    def test_save_keeps_the_file_small(self):
        with tempfile.TemporaryDirectory() as d:
            p = os.path.join(d, "s.jsonl")
            first = {"at": 1, "counts": {}, "kept": {"a": "text"}}
            lab_soak.save(p, [], first)
            lab_soak.save(p, [first], {"at": 2, "skipped": "busy"})
            self.assertEqual(lab_soak.load_state(p)[0]["kept"], {"a": "text"})  # a skipped slice keeps them
            lab_soak.save(p, lab_soak.load_state(p), {"at": 3, "counts": {}, "kept": {"a": "text"}})
            self.assertEqual(["kept" in s for s in lab_soak.load_state(p)], [False, False, True])

    def test_cut_off_rollback_is_finished(self):
        with tempfile.TemporaryDirectory() as d:
            s = lab_soak.Soak(types.SimpleNamespace(say=lambda *a: None))
            s.pending, version, posted = os.path.join(d, "p"), ["1.0.0"], []

            def call(method, path, body=None, timeout=30):
                if method == "POST":
                    posted.append((path, body))
                    if path == "/api/controller/update":
                        version[0] = "1.1.0"
                return 200, {"version": version[0], "releases": [{"version": "1.1.0"}]}
            s.call = call
            s.remember("", "1.1.0", {"github_updates": {"hold": "0.9.0"}})
            self.assertTrue(s.put_back())
            self.assertEqual(posted, [("/api/controller/update", {}), ("/api/github-updates/hold", {"version": "0.9.0"})])
            self.assertFalse(os.path.exists(s.pending) or s.failures)

    def test_versions(self):
        order = ["1.5.9", "1.5.11-dev.99", "1.5.11-dev.305", "1.5.11", "1.5.12-dev.1"]
        self.assertEqual(sorted(reversed(order), key=lab_soak.version_key), order)

    def test_log_lines(self):
        log = "job failed: exit 1\nhttp: panic serving 192.0.2.1:1: boom\nmodel load failed: out of memory\nall fine\n"
        self.assertEqual(len(lab_soak.bad_log_lines(log)), 2)

    def test_following_releases(self):
        day, due = 24 * 3600, lab_soak.release_due
        done = [{"at": 1000, "release": "1.6.4"}, {"at": 2000, "counts": {}}]
        self.assertEqual(due([], "1.6.4", "", 0), "check")                    # switched on: this version was never checked
        self.assertEqual(due(done, "1.6.4", "", 1000 + day - 1), "soak")
        self.assertEqual(due(done, "1.6.4", "", 1000 + day), "rest")
        self.assertEqual(due(done, "1.6.4", "1.6.5", 1100), "update")          # also in the middle of a soak
        self.assertEqual(due(done, "1.6.5", "", 1100), "check")                # it installed itself
        self.assertEqual(due(done, "1.6.3", "", 1100), "soak")                 # a rollback break is no new release
        failed = done + [{"at": 5000, "tried": "1.6.5", "failures": ["x"]}]
        self.assertEqual(due(failed, "1.6.4", "1.6.5", 5000 + 3600), "soak")   # not every half hour
        self.assertEqual(due(failed, "1.6.4", "1.6.5", 5000 + 7 * 3600), "update")
        self.assertEqual(due(failed, "1.6.4", "1.6.6", 5000 + 3600), "update")
        red = [{"at": 1000, "release": "1.6.4", "failures": ["x"]}]
        self.assertEqual([due(red, "1.6.4", "", 1000 + h * 3600) for h in (5, 6)], ["soak", "check"])
        self.assertEqual(due(red * 4, "1.6.4", "", 1000 + 7 * 3600), "soak")    # not for ever
        bad = done[:1] + [{"at": 2000, "counts": {}, "failures": ["x"]}]
        self.assertEqual([due(bad, "1.6.4", "", 1000 + d * day) for d in (1, 2)], ["soak", "rest"])

    def test_a_failed_update_is_not_checked(self):
        with tempfile.TemporaryDirectory() as d, unittest.mock.patch.dict(os.environ, {"OUTPOST_LAB_RAN": d + "/ran"}), \
                unittest.mock.patch.object(lab_soak.subprocess, "run") as checks, contextlib.redirect_stdout(io.StringIO()):
            s = lab_soak.Soak(types.SimpleNamespace(say=lambda *a: None))
            st = {"version": "1.6.4", "controller_update_to": "1.6.5", "nodes": []}
            s.call = lambda *a, **k: (200, st)
            s.update_all = lambda st: s.fail("refused")
            self.assertEqual(lab_soak.follow_release(s, d + "/s.jsonl", [], st), 1)
            checks.assert_not_called()
            self.assertEqual(lab_soak.load_state(d + "/s.jsonl")[0]["tried"], "1.6.5")
            self.assertEqual(lab_issue.scope({"OUTPOST_LAB_RAN": d + "/ran"}), ["look", "release"])
            s.call = lambda *a, **k: (502, {"error": "no route"})
            s.update_all = None
            self.assertEqual(lab_soak.follow_release(s, d + "/s.jsonl", [], st), 1)  # not "nothing to do"

    def test_only_on_lab2(self):
        for cluster in ("", "main"):
            r = subprocess.run([sys.executable, lab_soak.__file__], env={"PATH": os.environ["PATH"], "OUTPOST_LAB_CLUSTER": cluster}, capture_output=True, text=True)
            self.assertEqual((r.returncode, "lab2" in r.stderr), (2, True))

    def test_state_survives_a_cut_line(self):
        with tempfile.TemporaryDirectory() as d:
            p = os.path.join(d, "s.jsonl")
            with open(p, "w") as f:
                f.write('{"at": 1}\n{"at": 2, "cou')
            self.assertEqual(lab_soak.load_state(p), [{"at": 1}])


class FakeProxmox:
    def __init__(self, status="running", result="OK", log=None, second=None):
        self.status, self.result, self.log = {"1": status, "2": second or status}, result, log

    def machines(self):
        return {i: {"vmid": int(i), "node": "p", "name": "vm" + i, "status": self.status[i]} for i in ("1", "2")}

    def snapshot(self, m, name, description):
        self.log.append("snapshot")
        self.text = (name, description)
        return "UPID"

    def task(self, m, upid):
        return self.result


class RoundLab:
    """A controller with two nodes that the update brings from 1.0.0 to 1.1.0, one look at a time."""
    BASE = ""

    def __init__(self, log, forget_model=False, stuck=False):
        self.log, self.failures, self.looks, self.forget, self.stuck = log, [], None, forget_model, stuck

    def say(self, level, text):
        pass

    def fail(self, text):
        self.failures.append(text)

    def call(self, method, path, body=None, timeout=30):
        if method == "POST":
            if path == "/api/update-everything":
                self.log.append("update")
                self.looks = 0
            return 200, {}
        n = self.looks
        if n is not None:
            self.looks += 1
        if n == 2 and not self.stuck:
            return 0, {"error": "restarting"}
        new = n is not None and n > 2 and not self.stuck
        node = lambda i: {"id": i, "name": i, "online": True, "update_to": "" if new else "1.1.0", "hello": {"agent_version": "1.1.0" if new else "1.0.0"},
                          "heartbeat": {"loaded_model": "" if new and self.forget else "m", "inference_ready": True}}
        st = {"version": "1.1.0" if new else "1.0.0", "controller_update_to": "" if new else "1.1.0", "nodes": [node("a"), node("b")]}
        if n is not None and not new:
            st["update_everything"] = {"state": "failed", "text": "a crashed", "ended": "t"} if self.stuck else {"state": "nodes"}
            st["rollout"] = {"wave": ["ab"[min(n, 1)]]}
        return 200, st


class MainClusterRound(unittest.TestCase):
    ENV = {"OUTPOST_LAB_PROXMOX_URL": "https://192.0.2.2:8006", "OUTPOST_LAB_PROXMOX_TOKEN": "a@pve!b=c", "OUTPOST_LAB_PROXMOX_FINGERPRINT": "ab" * 32,
           "OUTPOST_LAB_SNAPSHOT_VMS": "1, 2", "OUTPOST_LAB_PASSWORD": "x", "OUTPOST_LAB_FETCH_WAIT": "0", "OUTPOST_LAB_CLUSTER": "main"}

    def play(self, env=None, px=None, **kw):
        log = []
        lab, px = RoundLab(log, **kw), px or FakeProxmox()
        px.log = log
        clock = [1e9]
        fake = types.SimpleNamespace(time=lambda: clock[0], sleep=lambda s: clock.__setitem__(0, clock[0] + s), strftime=time.strftime, gmtime=time.gmtime)
        with unittest.mock.patch.dict(os.environ, {**self.ENV, **(env or {})}), unittest.mock.patch.object(lab_round, "Proxmox", lambda *a: px), \
                unittest.mock.patch.object(lab_round, "time", fake), unittest.mock.patch.object(lab_update, "time", fake):
            return lab_round.Round(lab).run(), lab, log, px

    def test_whole(self):
        ok, lab, log, px = self.play()
        self.assertEqual((ok, lab.failures, log), (True, [], ["snapshot", "snapshot", "update"]))
        self.assertRegex(px.text[0], r"^pre-v1-0-0-\d{4}-\d{4}$")
        self.assertTrue(px.text[1].endswith("Auto delete enabled"))

    def test_nothing_is_touched_unless_all_is_there(self):
        for env, px in ([({k: ""}, None) for k in lab_round.NEEDED] + [({"OUTPOST_LAB_CLUSTER": "lab2"}, None),
                        ({"OUTPOST_LAB_SNAPSHOT_VMS": "1,3"}, None), ({}, FakeProxmox("stopped", second="running")), ({}, FakeProxmox(second="paused"))]):
            ok, lab, log, _ = self.play(env, px)
            self.assertEqual((ok, len(lab.failures), log), (False, 1, []), env)

    def test_a_machine_that_is_switched_off_is_left_out(self):
        ok, lab, log, _ = self.play(px=FakeProxmox(second="stopped"))
        self.assertEqual((ok, lab.failures, log), (True, [], ["snapshot", "update"]))

    def test_no_update_without_snapshots(self):
        ok, lab, log, _ = self.play(px=FakeProxmox(result="disk full"))
        self.assertEqual((ok, "update" in log), (False, False))
        self.assertIn("disk full", lab.failures[0])

    def test_a_bad_update_fails(self):
        self.assertIn("does not have m loaded", self.play(forget_model=True)[1].failures[0])
        self.assertIn("a crashed", self.play(stuck=True)[1].failures[0])

    def test_steps(self):
        ids = list("abcdefghi")
        self.assertEqual(lab_round.too_wide([ids[:3], ids[3:6], ids[6:9]], 9, set()), [])
        self.assertEqual(lab_round.too_wide([ids[:1], ids[1:]], 9, set()), [ids[1:]])
        self.assertEqual(lab_round.too_wide([ids[:1], ids[1:]], 9, set(ids[1:7])), [])  # a pool goes together

    def test_snapshot_name(self):
        for v in ("1.6.6-dev.621", "1.6.6-some-long-branch-name.1234"):
            self.assertRegex(lab_round.snapshot_name(v, 0), r"^[A-Za-z][A-Za-z0-9-]{1,39}$")

    def test_refuses_an_unpinned_or_plain_address(self):
        for url, fp in (("http://192.0.2.2:8006", "ab" * 32), ("https://192.0.2.2:8006", "ab")):
            with self.assertRaises(ValueError):
                lab_round.Proxmox(url, "a@pve!b=c", fp)

    def test_never_on_a_schedule(self):
        r = subprocess.run([sys.executable, os.path.join(os.path.dirname(lab_round.__file__), "lab_smoke.py")], capture_output=True, text=True,
                           env={"PATH": os.environ["PATH"], "OUTPOST_LAB_URL": "https://127.0.0.1:1", "OUTPOST_LAB_TOKEN": "x", "OUTPOST_LAB_STAGES": "round", "GITHUB_EVENT_NAME": "schedule"})
        self.assertEqual((r.returncode, "never run on a schedule" in r.stderr), (2, True))

    def test_runs_alone(self):
        r = subprocess.run([sys.executable, os.path.join(os.path.dirname(lab_round.__file__), "lab_smoke.py")], capture_output=True, text=True,
                           env={"PATH": os.environ["PATH"], "OUTPOST_LAB_URL": "https://127.0.0.1:1", "OUTPOST_LAB_TOKEN": "x", "OUTPOST_LAB_STAGES": "round,chaos"})
        self.assertEqual((r.returncode, "runs alone" in r.stderr), (2, True))


class LabIssue(unittest.TestCase):
    """testing/lab_issue.py against a GitHub that keeps its issues in a list."""

    def setUp(self):
        self.issues = [{"number": 1, "title": "Lab failure: Lab", "state": "open", "user": "stranger", "body": '<!-- lab-issue: {"open": []} -->'}]
        self.dir = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, self.dir)

    def github(self, token, method, path, body=None):
        if path == "/user":
            return {"login": "me"}
        if method == "GET":
            return [i for i in self.issues if i["state"] == "open" and i["user"] == "me"]
        if path.endswith("/comments"):
            return {}
        if method == "POST":
            self.issues.append({"number": len(self.issues) + 1, "state": "open", "user": "me", **body})
            return self.issues[-1]
        i = self.issues[int(path.rsplit("/", 1)[1]) - 1]
        i.update(body)
        return i

    def go(self, state, stages="smoke,features", tiers="read", **env):
        with contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(lab_issue.main({"OUTPOST_GITHUB_ISSUE_TOKEN": "t", "OUTPOST_LAB_JOB": "Lab", "OUTPOST_LAB_STATE": state, "GITHUB_RUN_NUMBER": "7",
                                             "OUTPOST_LAB_STAGES": stages, "OUTPOST_LAB_TIERS": tiers, **env}, self.github), 0)
        return [(i["number"], i["state"]) for i in self.issues[1:]]

    def test_one_issue_until_all_of_it_passed(self):
        self.assertEqual(self.go("failure"), [(2, "open")])
        self.assertEqual(self.go("failure"), [(2, "open")])
        self.assertIn("Failed runs: 2", self.issues[1]["body"])
        self.assertEqual(self.go("cancelled"), [(2, "open")])
        self.assertEqual(self.go("success", "smoke"), [(2, "open")])
        self.assertIn("Not passed since it failed: `features/read`\n", self.issues[1]["body"])
        self.assertEqual(self.go("success", OUTPOST_LAB_ROWS="26"), [(2, "open")])
        self.assertEqual(self.go("success", tiers="read,account"), [(2, "closed")])
        self.assertEqual(self.go("failure"), [(2, "closed"), (3, "open")])
        self.assertEqual(self.issues[0]["state"], "open")  # someone else's issue with the same title

    def test_a_run_that_did_nothing_closes_nothing(self):
        ran = os.path.join(self.dir, "ran")
        for what, state, want in (("release", "failure", "open"), ("", "success", "open"), ("soak", "success", "open"), ("release", "success", "closed")):
            with open(ran, "w") as f:
                f.write(what)
            self.assertEqual(self.go(state, OUTPOST_LAB_RAN=ran), [(2, want)], what)

    def test_nothing_private_gets_in(self):
        failed = os.path.join(self.dir, "failed")
        with open(failed, "w") as f:
            f.write("core.tls 192.0.2.7 https://ctl.example.local:8443 node-7")
        self.go("failure", "smoke,https://192.0.2.9 secret-node", "read,my.node", OUTPOST_LAB_FAILED=failed, OUTPOST_LAB_ROWS="host.example.local")
        body = self.issues[1]["body"]
        self.assertIn("core.tls", body)
        for word in ("192.0.2", "example.local", "node-7", "secret-node", "my.node"):
            self.assertNotIn(word, body)

    def test_without_a_token(self):
        self.assertEqual(self.go("failure", OUTPOST_GITHUB_ISSUE_TOKEN=""), [])


class TaskGrades(unittest.TestCase):
    REC = {"task": "a", "kind": "new", "lang": "go", "level": "easy", "status": "done", "tests": "passed", "subtasks": 2, "passed": 3, "cases": 4, "minutes": 5.0}

    def test_every_check_passes_on_its_right_answer_and_fails_on_the_start(self):
        self.assertGreaterEqual(len(taskset.load()), 30)
        with contextlib.redirect_stdout(io.StringIO()) as out:
            code = selftest.main([])
        self.assertEqual(code, 0, out.getvalue())

    def test_verdict(self):
        for change, want in (({"passed": 4}, "right"), ({}, "wrong, own tests pass"), ({"tests": "failing"}, "wrong, own tests fail"), ({"tests": ""}, "wrong, not tested"),
                             ({"status": "failed"}, "not finished"), ({"status": "failed", "subtasks": 0}, "no plan"), ({"status": "timed out"}, "too slow")):
            self.assertEqual(runner.verdict({**self.REC, **change}), want)

    def test_a_lost_run_keeps_the_earlier_score_and_leaves_the_summary(self):
        lost = {"task": "a", "class": "not scored", "why": "gone"}
        good = {**self.REC, "class": "right", "passed": 4}
        self.assertEqual(grade_tasks.latest([good, lost])["a"], good)
        s = "\n".join(runner.summary([good, {**lost, "task": "b"}]))
        self.assertIn("1 of 1 tasks right (100%)", s)
        self.assertIn("not scored: b (gone)", s)

    def test_a_label_that_no_online_node_has_starts_nothing(self):
        state = {"nodes": [{"id": "1", "name": "a", "online": True, "labels": ["gpu-box"]}, {"id": "2", "name": "b", "online": False, "labels": ["office"]}, {"id": "3", "name": "c", "online": True}]}
        for label, starts in (("plan-on1", False), ("office", False), ("gpu-box", True), ("GPU box", True), ("", True)):
            made, err = [], io.StringIO()

            def made_runner(*a, **k):
                made.append(k["label"])
                raise InterruptedError

            http = types.SimpleNamespace(call=lambda method, path: (200, state))
            with unittest.mock.patch.object(grade_tasks.prompt_eval, "setup", lambda: ("", "", None)), unittest.mock.patch.object(grade_tasks, "Http", lambda *a: http), \
                    unittest.mock.patch.object(runner, "Runner", made_runner), contextlib.redirect_stderr(err):
                try:
                    code = grade_tasks.main(["run", "--label", label])
                except InterruptedError:
                    code = 0
            self.assertEqual((bool(made), code), (starts, 0 if starts else 2), label)
            if starts:
                self.assertEqual(made, [label.lower().replace(" ", "-")])
            else:
                self.assertIn(f"no online node has the label '{label}'", err.getvalue())
                self.assertIn("Labels of online nodes: gpu-box", err.getvalue())

    def test_seconds_reads_go_times(self):
        self.assertEqual(runner.seconds("2026-01-02T03:04:05.123456789Z", "2026-01-02T03:05:06Z"), 61)
        self.assertIsNone(runner.seconds("", "2026-01-02T03:05:06Z"))

    def test_a_project_in_one_folder_keeps_that_folder(self):
        sent = []
        user = types.SimpleNamespace(raw=lambda m, p, data=None, ctype="": sent.append(data) or (200, "", b'{"id": "t"}'), call=lambda *a: (200, None))
        t = next(t for t in taskset.load() if len({k.split("/")[0] for k in t.seed}) == 1 and "/" in "".join(t.seed))
        self.assertEqual(runner.Runner(user, user, print).create(t), "t")
        z = zipfile.ZipFile(io.BytesIO(sent[0][sent[0].index(b"PK\x03\x04"):]))
        self.assertEqual({n.split("/", 1)[1] for n in z.namelist()}, set(t.seed))

    def graded_run(self, away_for, cases=(("a", True, ""),)):
        """A run of one task against a controller that stops answering for away_for seconds once the task exists. Returns the
        record and the calls it got."""
        now, calls, away = [1000.0], [], [0.0]
        t = next(t for t in taskset.load() if not t.seed and not t.followups)

        def call(method, path, body=None, timeout=60):
            if now[0] < away[0]:
                return 0, {"error": "no route to host"}
            calls.append((method, path, body))
            if (method, path) == ("POST", "/api/tasks"):
                away[0] = now[0] + away_for
                return 200, {"id": "t1"}
            if path == "/api/state":
                return 200, {"nodes": [{"id": "n", "online": True, "exec_enabled": True,
                                        "hello": {"os": "linux", "tools": [{"name": x} for x in ["python", *t.needs]]}}]}
            return 200, {"status": "done"}

        def raw(method, path, **kw):
            if now[0] < away[0]:
                raise ConnectionResetError("gone")  # as lab_checks.Ctx.raw, which does not catch it
            return 200, "", b"zip"
        clock = types.SimpleNamespace(time=lambda: now[0], sleep=lambda s: now.__setitem__(0, now[0] + s),
                                      strftime=time.strftime, gmtime=time.gmtime)
        api = types.SimpleNamespace(call=call, raw=raw)
        r = runner.Runner(api, api, lambda *a: None, minutes=1)

        def grade(*a):
            if cases is None:
                raise runner.Lost("the checks could not start")
            return list(cases)
        with unittest.mock.patch.object(runner, "time", clock), unittest.mock.patch.object(r, "grade", grade):
            return r.run(t), calls

    def test_a_controller_away_for_hours_is_waited_for(self):
        rec, calls = self.graded_run(3 * 3600)
        self.assertEqual(rec["class"], "right", rec)
        self.assertIn(("DELETE", "/api/tasks/t1", None), calls)
        self.assertEqual(rec["status"], "done")

    def test_a_task_that_was_not_graded_is_never_deleted(self):
        for away_for, cases in ((runner.LOST_WAIT * 3, ()), (0, None)):
            rec, calls = self.graded_run(away_for, cases)
            self.assertEqual((rec["class"], rec["kept"]), ("not scored", "t1"), rec)
            self.assertFalse([c for c in calls if c[0] == "DELETE"])

    def test_a_follow_up_whose_answer_was_lost_is_not_sent_twice(self):
        sent, messages = [], []

        def call(method, path, body=None, timeout=60):
            if method == "POST":
                sent.append(body["text"])
                messages.append({"text": body["text"]})
                return 0, {"error": "the answer was lost"}
            return 200, {"status": "done", "messages": messages}
        r = runner.Runner(types.SimpleNamespace(call=call), None, lambda *a: None)
        with unittest.mock.patch.object(runner.time, "sleep", lambda s: None):
            r.follow("t1", types.SimpleNamespace(followups=["and more"]), {"questions": 0})
        self.assertEqual(sent, ["and more"])

    def test_a_sweep_deletes_only_graded_tasks(self):
        deleted, said = [], []
        tasks = [{"id": "a", "title": runner.MARK + "x"}, {"id": "b", "title": runner.GRADED + "y"}, {"id": "c", "title": "mine"}]

        def call(method, path, body=None, timeout=60):
            if method == "DELETE":
                deleted.append(path)
            return 200, tasks
        runner.Runner(types.SimpleNamespace(call=call), None, lambda level, s: said.append(s)).sweep()
        self.assertEqual(deleted, ["/api/tasks/b"])
        self.assertIn("a", said[0])

    def test_starting_files_are_sent_as_one_zip(self):
        body, ctype = runner.multipart({"prompt": "x"}, taskset.zip_files({"a/b.txt": "hi"}))
        self.assertIn(b'name="payload"\r\n\r\n{"prompt": "x"}', body)
        self.assertTrue(body.rstrip().endswith(ctype.split("boundary=")[1].encode() + b"--"))
        z = body[body.index(b"PK\x03\x04"):]
        self.assertEqual(zipfile.ZipFile(io.BytesIO(z)).read("a/b.txt"), b"hi")


class RequestCheck(unittest.TestCase):
    """The measured check against the request, with a stand-in for the model; the examples really run."""
    EX = "<<<EXAMPLE {}>>>\nSAYS: {}\nSO: it holds\nCODE:\n{}\n<<<END>>>\n"

    def checked(self, files, writes, says, tid="py-wordcount"):
        t = types.SimpleNamespace(id=tid, prompt="add(a, b) returns the sum. Below zero counts as zero.", followups=[], seed={}, needs=[],
                                  check="@case('sum')\ndef _():\n    py('from m import add; assert add(1, 2) == 3 and add(-1, 2) == 2')\n",
                                  reference=lambda: {"m.py": "def add(a, b):\n    return max(a, 0) + max(b, 0)\n"})
        asked, answers = [], [writes, says]

        def call(method, path, body=None, timeout=60):
            if path == "/v1/models":
                return 200, {"data": [{"id": "on-disk", "loaded": False}, {"id": "planner", "loaded": True}]}
            asked.append(body)
            return 200, {"choices": [{"message": {"content": answers.pop(0)}}]}
        r = runner.Runner(types.SimpleNamespace(call=call), None, print)

        def grade(t, z, ns, check=""):
            with zipfile.ZipFile(io.BytesIO(z)) as a:
                return selftest.grade({n: a.read(n).decode() for n in a.namelist()}, check or t.check)["cases"]
        with unittest.mock.patch.object(r, "grade", grade), unittest.mock.patch.object(r, "fresh_nodes", lambda: {"n": {"model": "planner"}}):
            return request_check.Checker(r).check(t, taskset.zip_files(files), "n"), asked

    def test_catches_a_wrong_result_and_judges_the_examples(self):
        ex = lambda says, code: self.EX.format("python", says, "from m import add\n" + code)
        writes = "Let me see.\n" + ex("Below zero counts as zero.", "expect(add(-1, 2), 2)") + ex("returns the sum", "expect(add(1, 2), 3)") \
            + ex("returns the sum", "expect(add(1, 2), 4)") + ex("It also subtracts numbers", "expect(add(1, 2), -1)") + ex("add(a, b)", "expect(add(1), 1)")
        rec, asked = self.checked({"m.py": "def add(a, b):\n    return a + b\n"}, writes, "1: yes - stated\n**2**: Yes\n3: no - it is 3\n4: yes\n5: yes - x")
        self.assertNotIn("error", rec)
        self.assertFalse(rec["right"])
        self.assertEqual([(e["quoted"], e["agreed"], e["result"], e["on_right"]) for e in rec["examples"]],
                         [(True, True, "failed", "passed"), (True, True, "passed", "passed"), (True, False, "failed", "failed"), (False, True, "failed", "failed"), (True, True, "error", "error")])
        self.assertEqual(rec["examples"][0]["said"], "EXPECTED 2 GOT 1")
        self.assertIn("5 examples, 1 with a made-up quote, 1 dropped by the second call, 1 passed, 1 failed (1 of them right), 1 did not run", request_check.line(rec))
        self.assertEqual([a["model"] for a in asked], ["planner", "planner"])
        self.assertNotIn("return a + b", str(asked), "the model is never shown the result")
        s = "\n".join(request_check.summary([rec, {**rec, "right": True}, {**rec, "task": request_check.APART[0]}, {"task": "b", "error": "gone"}]))
        self.assertIn("the check: flags 1 of 1 right results; catches 1 of 1 wrong ones, 1 of them for a right reason", s)

    def test_an_example_without_a_verdict_does_not_count(self):
        rec, _ = self.checked({"m.py": "add = None\n"}, self.EX.format("python", "returns the sum", "expect(1, 2)"), "I am not sure.")
        self.assertIn("no verdict", rec["error"])
        rec, _ = self.checked({"m.py": "add = None\n"}, 2 * self.EX.format("python", "returns the sum", "expect(1, 2)"), "1. No error is raised here.\n- **2** - No.")
        self.assertEqual((request_check.alarms(rec), len(request_check.alarms(rec, second=False))), ([], 2))

    def test_a_check_that_goes_wrong_is_a_record_too(self):
        rec, _ = self.checked({"m.py": ""}, "I cannot help with that.", "")
        self.assertEqual((rec["examples"], rec["answer"]), ([], "I cannot help with that."))
        self.assertIn("1 without a usable example", request_check.summary([rec])[0])
        with unittest.mock.patch.object(request_check, "parse", side_effect=ValueError("x")):
            self.assertIn("ValueError", self.checked({"m.py": ""}, "", "")[0]["error"])

    def test_verdicts(self):
        got = request_check.VERDICT.findall("1: yes because it matches\n2: Yes it must\n3: no\n4. No error is raised\n**5**: no - it differs")
        self.assertEqual([(n, v.lower()) for n, v, _ in got], [("1", "yes"), ("2", "yes"), ("3", "no"), ("5", "no")])

    def test_only_a_loaded_model_is_asked(self):
        have = [{"id": "auto", "loaded": True}, {"id": "on-disk", "loaded": False}, {"id": "a", "loaded": True}, {"id": "b", "loaded": True}]
        c = request_check.Checker(types.SimpleNamespace(user=None, call=lambda *a: (200, {"data": have})))
        self.assertEqual(c.loaded(), "a")
        c.first = "b"
        self.assertEqual(c.loaded(), "b")
        c.model = "on-disk"
        self.assertRaises(RuntimeError, c.loaded)

    def test_the_language_of_the_examples(self):
        got = {t.id: request_check.language(t) for t in taskset.load()}
        for tid, want in (("go-lru", "go"), ("feature-go-export", "python"), ("go-jsonl-filter", "python"), ("js-slugify", "node"), ("web-tip-calculator", "node"),
                          ("sh-backup", "python"), ("fix-cart-bugs", "python"), ("fix-go-race", "go"), ("py-dice", "python")):
            self.assertEqual(got[tid], want, tid)
        prompts = {t.id: request_check.write_prompt(t) for t in taskset.load(["go-lru", "go-jsonl-filter"])}
        self.assertIn("<<<EXAMPLE go>>>", prompts["go-lru"])
        self.assertIn("Run it with sh", prompts["go-jsonl-filter"])
        self.assertFalse([p for p in prompts.values() if "LANGUAGE" in p or "HELP" in p])

    def test_examples_in_go_and_node(self):
        have = [x for x in ("go", "node") if shutil.which(x)]
        files = {"go.mod": "module cache\n\ngo 1.21\n", "m.go": "package cache\n\nfunc Two() int { return 2 }\n", "m.mjs": "export const two = () => ({n: 2});\n",
                 "m2.mjs": "export const two = () => ({n: 2});\nexport const load = () => 2;\n"}
        g = lambda body: f'package cache\n\nimport (\n\t"testing"\n\t"time"\n)\n\nfunc TestExample(t *testing.T) {{\n\t{body}\n\t_ = time.Now\n}}'
        code = {"go": tuple(g(x) for x in ("expect(t, Two(), int(2*time.Nanosecond))", "expect(t, Two(), 3+int(0*time.Second))", "expect(t, Three(), 3)")),
                "node": ("const { two } = await load('./m.mjs');\nexpect(two(), {n: 2});\nawait expectError(() => two().x.y);", "expect([1], [2])", "await load('./none.mjs')")}
        more = [("python", "expect({'a': [0.1 + 0.2]}, {'a': [0.3]})", "passed"), ("python", "assert 1 == 2, 'x'", "failed"), ("python", "assert 1 == 1", "passed"),
                ("python", "def test_a():\n    expect(1, 2)", "error"), ("python", "try:\n    expect(1, 2)\nexcept BaseException:\n    pass", "failed"), ("python", "expect(", "error"),
                ("python", "from __future__ import annotations\nfrom math import inf as expected_rate\nexpect(expected_rate > 1, True)", "passed"),
                ("python", "expect_error(ValueError, lambda: None.x)", "failed"), ("python", "if 1 > 2:\n    assert False", "error"),
                ("python", "import sh\nfrom helpers import expect, sh\nexpect(sh('echo', 'hi').out, 'hi\\n')", "passed")]
        if "node" in have:
            more += [("node", "import assert from 'node:assert';\nassert.equal(1, 2)", "failed"), ("node", "const f = () => expect(1, 2)", "error"), ("node", "if (1 !== 2) throw new Error('not one')", "failed"), ("node", "if (1 !== 1) throw new Error('x')", "passed"),
                     ("node", "import { two, load } from './m2.mjs';\nexpect(load(), two().n)", "passed"), ("node", "// assert nothing\nconst a = 1", "error"),
                     ("node", "import { expect } from './helpers.js';\nconst { two } = await load('./m.mjs');\nconst sh = 1;\nexpect(two().n, sh)", "failed"),
                     ("node", "expect(sh('cat', {stdin: 'hi'}), {code: 0, out: 'hi', err: ''})", "passed")]
        if "go" in have:
            more += [("go", g('expect(t, []string{"a b"}, []string{"a", "b"})'), "failed"), ("go", g('expect(t, 1, "1")'), "failed"),
                     ("go", g('if Two() != 3 {\n\t\tt.Fatalf("no: %d", Two())\n\t}'), "failed"), ("go", "func helper() {}", "error"), ("go", g("panic(1)"), "error")]
        exs = [{"lang": x, "code": c + "\n"} for x in have for c in code[x]] + [{"lang": x, "code": c + "\n"} for x, c, _ in more]
        got = [request_check.outcome(c)[0] for c in selftest.grade(files, request_check.check_text(exs))["cases"]]
        self.assertEqual(got, ["passed", "failed", "error"] * len(have) + [w for _, _, w in more])


class ProjectChatTask(unittest.TestCase):
    """live.project-chat-task finds the task that the project chat started: it is in a thread, not in the answer."""

    def find(self, answer, chats):
        x = types.SimpleNamespace(ok=lambda method, path, body=None: chats[path.rsplit("/", 1)[1]])
        return live_projects.started_task(x, answer)

    def test_the_task_is_in_the_thread(self):
        chats = {"th1": {"messages": [{"role": "user"}, {"role": "assistant", "tasks": ["t1"]}]}}
        self.assertEqual(self.find({"text": "I started it.", "threads": ["th1"]}, chats), ("t1", "th1"))

    def test_a_task_in_the_answer_itself(self):
        self.assertEqual(self.find({"tasks": ["t1"]}, {}), ("t1", None))

    def test_words_alone_start_nothing(self):
        self.assertEqual(self.find({"text": "Task has been started."}, {}), (None, None))
        chats = {"th1": {"messages": [{"role": "user"}, {"role": "assistant", "text": "Which one?"}]}}
        self.assertEqual(self.find({"threads": ["th1"]}, chats), (None, None))


class UpdateVersions(unittest.TestCase):
    def test_dev_builds_are_told_apart(self):
        order = ["1.5.9", "1.5.16-dev.99", "1.5.16-dev.436", "1.5.16", "1.5.17-dev.1"]
        for a, b in zip(order, order[1:]):
            self.assertEqual((lab_update._cmp(a, b), lab_update._cmp(b, "v" + a), lab_update._cmp(a, a)), (-1, 1, 0), (a, b))


class Answers(unittest.TestCase):
    """The answer to a message is not always the last one: a project chat also writes on its own."""

    MINE = {"role": "user", "text": "Start a task"}
    ANSWER = {"role": "assistant", "text": "I started one.", "threads": ["t2"]}
    LIST = {"role": "assistant", "text": "Nothing needs you.", "status": {"items": []}}

    def test_answer_after(self):
        heard = {"role": "assistant", "heard": {}}
        report = {"role": "user", "auto": "Task finished", "text": "[From Outpost]"}
        old = [self.MINE, self.ANSWER]
        for tail in ([self.LIST], [report, {"role": "assistant", "text": "It is done."}]):
            self.assertIs(live_util.answer_after(old + [self.MINE, self.ANSWER] + tail, 2), self.ANSWER)
        self.assertIs(live_util.answer_after(old + [self.MINE, heard, self.ANSWER], 2), self.ANSWER)
        self.assertIsNone(live_util.answer_after(old + [self.MINE], 2))
        self.assertIsNone(live_util.answer_after(old + [self.LIST], 2))

    def test_a_busy_chat_is_waited_for(self):
        chats = [{"busy": "answering"}, {"messages": [1, 2]}, {"messages": [1, 2, 3, 4]}]
        codes = [409, 200]
        x = types.SimpleNamespace(ok=lambda method, path: chats.pop(0))
        with unittest.mock.patch.object(live_util.time, "sleep"):
            n = live_util.post_when_free(x, "c", {"text": "What needs me?"}, lambda *a, **k: (codes.pop(0), {}))
        self.assertEqual((n, codes, chats), (4, [], []))


class ScrubReport(unittest.TestCase):
    """What the button check's report may say (lab_scrub.py): nothing of the cluster's."""
    def setUp(self):
        web = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "web")
        names = lab_scrub.private_names({"nodes": [{"name": "Attic-Box", "hostname": "attic"}], "chats": [{"title": "My tax letter"}]})
        self.s = lab_scrub.Scrub(web, names)

    def test_free_text(self):
        for said, kept in (("GET /api/chats/chat_001a2c6fd57a84d2/events", "GET /api/chats/chat_<id>/events"),
                           ("Attic-Box did not answer 192.0.2.7:8443", "<name> did not answer <ip>:8443"),
                           ("at https://box.example.local:8443/x", "at https://<host>/x"),
                           ("fe80::1c2b:3aff:fe4d:5e6f refused admin@example.com", "<ip> refused <email>"),
                           ("open /home/someone/x with op_AbCdEf0123456789AbCdEf0123456789", "open /home/<user>/x with <token>")):
            self.assertEqual(self.s.text(said), kept)
        self.assertEqual(self.s.text("overflow 40px at 12:30:05"), "overflow 40px at 12:30:05")

        self.assertEqual(self.s.page("settings@outpost.settingsSec=mem"), "settings@outpost.settingsSec=mem")
        self.assertEqual(self.s.page("chat/chat_001a2c6fd57a84d2"), "chat/chat_<id>")

    def test_controls(self):
        self.assertEqual(self.s.control({"tag": "button", "text": "Delete"}), "Delete")
        for own in ("My tax letter", "Attic-Box", "Quarterly zebra numbers"):
            said = self.s.control({"tag": "a", "text": own, "sig": "A||open-chat||" + own + "|#0"})
            self.assertEqual(said, "<a open-chat>", own)


class ModelLibrary(unittest.TestCase):
    """testing/model_library.py: grading, the choice of a node, and that a node is put back."""

    def node(self, name, **kw):
        n = {"id": name, "name": name, "online": True, "heartbeat": {"storage": {"disk_free": 100e9, "total": 20e9}}, "hello": {"models": []}}
        return {**n, **kw}

    def pick(self, nodes, fits=None, held=(), size=5e9):
        fits = fits or [{"node_id": n["id"], "fit": "vram", "rating": 3} for n in nodes]
        n, why = model_library.choose_node({"name": "m", "type": "Chat", "bytes": size}, nodes, fits, held)
        return n and n["name"], why

    def test_answers(self):
        self.assertTrue(model_library.has("It is **43**.", "43"))
        self.assertFalse(model_library.has("It is 143.", "43"))
        self.assertEqual(model_library.code_of("x\n```python\na = 1\n```\ny"), "a = 1\n")
        self.assertEqual(model_library.word_errors("The old bridge", "the old, bridge!"), 0)
        self.assertAlmostEqual(model_library.word_errors("one two three four", "one three for"), 0.5)

    def test_pictures(self):
        for data, _, _ in model_library.test_pictures():
            self.assertNotEqual(model_library.picture_problem(data), "the file is damaged")
        self.assertIn("flat", model_library.picture_problem(model_library.png(200, 200, lambda x, y: (9, 9, 9))))
        self.assertIn("not a PNG", model_library.picture_problem(b"GIF89a"))

    def test_page(self):
        lab = types.SimpleNamespace(call=None, failures=[], say=lambda *a: None)
        todo = [{"name": x, "type": "Chat", "gb": 2} for x in ("a", "b", "c")]
        lib = model_library.Library(lab, todo, os.path.join(tempfile.mkdtemp(), "r.json"))
        for done in (0.5e9, 1e9):
            with unittest.mock.patch.object(time, "time", return_value=1000 + done / 1e8):
                lib.look({"a": {"status": "ready"}, "b": {"status": "downloading", "bytes_done": done, "bytes_total": 2e9}})
        self.assertEqual(lib.now, ["Downloading: b, 50% of 2.0 GB, 100 MB/s"])
        lib.record(todo[0], "works", node="n")
        with open(lib.path[:-5] + ".md", encoding="utf-8") as f:
            page = f.read()
        for want in ("1 of 3 downloaded", "1 work, 0 run but answer weakly, 0 fail", "2 waiting", "- Downloading: b", "| a | Chat | 2 | works | n |", "| c | Chat | 2 | waiting |"):
            self.assertIn(want, page)

    def test_hours(self):
        self.assertTrue(model_library.in_hours("23-7", 23) and model_library.in_hours("23-7", 6))
        self.assertFalse(model_library.in_hours("23-7", 7) or model_library.in_hours("9-17", 17))

    def test_best_node(self):
        a, b = self.node("a"), self.node("b")
        fits = [{"node_id": "a", "fit": "ram", "rating": 2}, {"node_id": "b", "fit": "vram", "rating": 5}]
        self.assertEqual(self.pick([a, b], fits)[0], "b")
        self.assertEqual(self.pick([a, b], fits, held=("b",))[0], "a")

    def test_left_alone(self):
        full = {"storage": {"disk_free": 100e9, "total": 48e9}}
        for n, say in ((self.node("a", online=False), "offline"), (self.node("a", running_jobs=["x"]), "busy"),
                       (self.node("a", lending_to="b"), "pool"), (self.node("a", heartbeat={"storage": {"disk_free": 6e9}}), "disk"),
                       (self.node("a", heartbeat=full, storage_limit_gb=48), "storage limit"),
                       (self.node("a", heartbeat={"loaded_model": "own", "storage": {"disk_free": 100e9}}), "put back")):
            got, why = self.pick([n])
            self.assertIsNone(got, say)
            self.assertIn(say, why)

    def run_with(self, builds, env=None):
        """Runs one chat model that fails on every node; returns what was recorded, and the nodes it was tried on."""
        nodes = [self.node(n, hello={"models": [], "runtime": {"build": b}}) for n, b in builds.items()]
        fits = [{"node_id": n, "fit": "vram", "rating": 3, "online": True} for n in builds]

        def call(method, path, body=None, timeout=30):
            if path == "/api/models":
                return 200, {"models": [{"name": "m", "status": "ready", "bytes_total": 1e9}], "fits": {"m": fits}}
            return 200, {"nodes": nodes}
        lab, tried = types.SimpleNamespace(call=call, failures=[], say=lambda *a: None), []
        clock = iter(range(0, 10**7, 20))

        def check(m, rec, node):
            tried.append(node["name"])
            raise model_library.Failed("no")
        with unittest.mock.patch.dict(os.environ, {"OUTPOST_LIBRARY_PATIENCE": "5", **(env or {})}), unittest.mock.patch.object(time, "sleep"), \
                unittest.mock.patch.object(time, "time", lambda: next(clock)), unittest.mock.patch.object(model_library.Library, "feeder", lambda self: None):
            lib = model_library.Library(lab, [{"name": "m", "type": "Chat", "gb": 1}], os.path.join(tempfile.mkdtemp(), "r.json"))
            lib.check = check
            lib.run()
        return (lib.done.get("m") or {}).get("result"), tried

    def test_when_a_model_fails(self):
        self.assertEqual(self.run_with({"a": "b200", "b": "b200", "c": "b200"}), ("fails", ["a", "b"]))
        # An old llama.cpp does not count: the model is tried on both newer nodes before it is said to fail.
        self.assertEqual(self.run_with({"a": "v1.2.0", "b": "b100", "c": "b200", "d": "b200"}), ("fails", ["a", "b", "c", "d"]))
        # Nodes that may not be used now can still show that it works: no result yet, and the run ends by itself.
        self.assertEqual(self.run_with({"a": "v1.2.0", "b": "b200"}, {"OUTPOST_LIBRARY_NODES": "a"}), (None, ["a"]))

    def test_weak_or_failing(self):
        """A model that runs but misses some answers is weak, not failing, and still gets its other checks and a speed."""
        right = {"17 + 26": "43", "capital": "Canberra", "larger": "9.11", "train": "16:55", "garage": "Red"}

        def lib(answers, tools=True):
            asked = []

            def ask(name, content, max_tokens=3000, **more):
                asked.append(content)
                if more.get("tools"):
                    return "", {"tool_calls": [{"function": {"name": "get_weather", "arguments": '{"city": "Oslo"}'}}]} if tools else {"content": "{}"}, 0
                return next((a for w, a in answers.items() if w in str(content)), "x"), {}, 30 if content == model_library.SPEED_ASK else 0
            got = model_library.Library(types.SimpleNamespace(call=None, failures=[], say=lambda *a: None), [], os.path.join(tempfile.mkdtemp(), "r.json"))
            got.ask, got.run_code = ask, lambda code: "function passes its tests"
            return got, asked
        m = {"name": "m", "type": "Code"}
        good, _ = lib({**right, "larger": "9.9"})
        self.assertEqual(good.check_loaded(m)[1], 30)
        weak, asked = lib(right, tools=False)
        with self.assertRaises(model_library.Weak) as e:
            weak.check_loaded(m)
        for want in ("3 of 5 right", "function passes", "no proper tool call"):
            self.assertIn(want, str(e.exception))
        self.assertIn(model_library.SPEED_ASK, asked)
        bad, _ = lib({"17 + 26": "43"})
        with self.assertRaises(model_library.Failed) as e:
            bad.check_loaded(m)
        self.assertNotIsInstance(e.exception, model_library.Weak)
        # A model with a picture file is asked about pictures even when it is listed as chat.
        seeing, asked = lib({**right, "larger": "9.9", "number is written": "7294", "How many": "3", "square": "blue"})
        self.assertIn("pictures 3 of 3", seeing.check_loaded({"name": "m", "type": "Chat"}, sees=True)[0])

    def test_picture_nodes(self):
        def view(*nodes):
            return {"nodes": [{"id": i, "fit": fit, "can_run": run, "online": True, "why": why} for i, fit, run, why in nodes]}
        fits = {f["node_id"]: f["fit"] for f in model_library.picture_fits(view(
            ("card", "vram", True, "busy"), ("cpu", "ram", True, ""), ("old", "vram", False, "update this node's Outpost to make images")))}
        self.assertEqual(fits, {"card": "vram", "cpu": "no", "old": "no"})
        fits = model_library.picture_fits(view(("cpu", "ram", True, ""), ("small", "no", False, "the model does not fit")))
        self.assertEqual([f["fit"] for f in fits], ["ram", "no"])

    def test_picture_model(self):
        """Downloaded through its own route, installed on the node, asked for a picture, and off the node again afterwards."""
        calls, state = [], {"stored": None, "on_node": False}
        made = model_library.png(200, 200, lambda x, y: (x, y, (x * y) % 255))

        def call(method, path, body=None, timeout=30):
            calls.append(method + " " + path)
            if path.endswith("/store"):
                state["stored"] = "ready"
                return 202, {}
            if path.endswith("/install"):
                state["on_node"] = True
                return 202, {}
            if path == "/api/images/models":
                return 200, {"models": [{"id": "sd", "accepted": True, "nodes": [{"id": "a", "fit": "vram", "can_run": True, "online": True,
                                                                                "has_model": state["on_node"], "ready": state["on_node"]}]}]}
            if path == "/api/images":
                return 200, {"id": "g"}
            if path == "/api/images/g":
                return 200, {"items": [{"status": "done", "node": "a", "node_name": "a", "seconds": 3}]}
            if path == "/api/models":
                return 200, {"models": [{"name": "img-sd", "status": state["stored"], "share": "s", "bytes_total": 1e9}] if state["stored"] else []}
            if path == "/api/model-shares":
                return 200, {"shares": [{"id": "s", "name": "nas", "downloads": True, "state": "ok", "free": 9e12}]}
            if path == "/api/state":
                return 200, {"nodes": [self.node("a", hello={"models": [{"name": "img-sd"}] if state["on_node"] else []})]}
            if method == "DELETE" and path == "/api/nodes/a/models/img-sd":
                state["on_node"] = False
            return 200, {}
        lab = types.SimpleNamespace(call=call, failures=[], say=lambda *a: None)
        lab.fail = lab.failures.append
        lib = model_library.Library(lab, [{"name": "sd", "type": "Picture", "gb": 1}], os.path.join(tempfile.mkdtemp(), "r.json"))
        lib.raw = lambda *a, **k: contextlib.closing(io.BytesIO(made))
        with unittest.mock.patch.object(time, "sleep"):
            lib.feed()
            m, rec, node = lib.next_model()
            lib.record(m, "works", **lib.check(m, rec, node))
            self.assertEqual(list(lib.left), ["a/img-sd"])  # the picture server still holds it for some minutes
            lib.tidy(after=0)
        self.assertEqual((state["on_node"], lib.left, lab.failures, lib.done["sd"]["node"]), (False, {}, [], "a"))
        self.assertNotIn("POST /api/images/models/sd/accept", calls)
        with open(os.path.join(os.path.dirname(lib.path), "pictures", "sd.png"), "rb") as f:
            self.assertEqual(f.read(), made)

    def test_node_is_put_back_after_a_failure(self):
        calls, state = [], {"loaded": "m", "models": ["own", "m"]}

        def call(method, path, body=None, timeout=30):
            calls.append((method, path, body))
            if path.endswith("/unload"):
                state["loaded"] = ""
            elif method == "DELETE":
                state["models"].remove(path.rsplit("/", 1)[1])
            elif path.endswith("/load"):
                state["loaded"] = body["name"]
            elif path == "/api/state":
                return 200, {"nodes": [self.node("a", heartbeat={"loaded_model": state["loaded"], "inference_ready": True},
                                                 hello={"models": [{"name": x} for x in state["models"]]})]}
            return 200, {}
        lab = types.SimpleNamespace(call=call, failures=[], say=lambda *a: None)
        lab.fail = lab.failures.append
        lib = model_library.Library(lab, [], os.path.join(tempfile.mkdtemp(), "r.json"))
        with unittest.mock.patch.object(time, "sleep"):
            lib.put_back({"id": "a", "name": "a"}, "m", "own", {"name": "own", "ctx": 4096}, False)
        self.assertEqual((state, lab.failures), ({"loaded": "own", "models": ["own"]}, []))
        self.assertIn(("POST", "/api/nodes/a/load", {"name": "own", "ctx": 4096}), calls)

    def put_back_after_failed_load(self, had, prefs):
        """Outpost keeps a model whose load failed as the node's load setting. Returns the setting and the model after put_back."""
        state = {"loaded": had, "asked": "m"}

        def call(method, path, body=None, timeout=30):
            if path.endswith("/unload"):
                state.update(loaded="", asked="")
            elif path.endswith("/load"):
                state.update(loaded=body["name"], asked=body["name"])
            elif path == "/api/state":
                return 200, {"nodes": [self.node("a", heartbeat={"loaded_model": state["loaded"], "inference_ready": True},
                                                 load_prefs={"name": state["asked"]} if state["asked"] else None)]}
            return 200, {}
        lab = types.SimpleNamespace(call=call, failures=[], say=lambda *a: None)
        lab.fail = lab.failures.append
        lib = model_library.Library(lab, [], os.path.join(tempfile.mkdtemp(), "r.json"))
        with unittest.mock.patch.object(time, "sleep"):
            lib.put_back({"id": "a", "name": "a"}, "m", had, prefs, True)
        self.assertEqual(lab.failures, [])
        return state["asked"], state["loaded"]

    def test_stopped_while_the_model_loads(self):
        """Outpost refuses another load while one is being set up, so that one is ended first."""
        for op, step in (("model.load", "starting"), ("model.push", "downloading"), ("model.push", "done")):
            with self.subTest(op=op, step=step):
                self.stopped_while(op, step)

    def stopped_while(self, op, step):
        state = {"loaded": "own", "asked": "m", "setup": True}

        def call(method, path, body=None, timeout=30):
            if path.endswith("/unload"):
                state.update(loaded="", asked="", setup=False)
            elif path.endswith("/load"):
                if state["setup"]:
                    return 409, {"error": "this node is already setting up a model"}
                state.update(loaded=body["name"], asked=body["name"])
            elif path == "/api/state":
                return 200, {"ops": {"a": {"op": op, "target": "m", "state": step}} if state["setup"] else {},
                             "nodes": [self.node("a", heartbeat={"loaded_model": state["loaded"], "inference_ready": True},
                                                 load_prefs={"name": state["asked"]} if state["asked"] else None)]}
            return 200, {}
        lab = types.SimpleNamespace(call=call, failures=[], say=lambda *a: None)
        lab.fail = lab.failures.append
        lib = model_library.Library(lab, [], os.path.join(tempfile.mkdtemp(), "r.json"))
        with unittest.mock.patch.object(time, "sleep"):
            lib.put_back({"id": "a", "name": "a"}, "m", "own", {"name": "own"}, True)
        self.assertEqual((lab.failures, state["loaded"], state["asked"]), ([], "own", "own"))

    def test_document_reader(self):
        asked = []

        def call(method, path, body=None, timeout=30):
            asked.append(body["messages"][0]["content"][0]["text"])
            return 200, {"choices": [{"message": {"content": "<text>7 2 9 4</text>" if "docling" in asked[-1] else "what?"}}]}
        lib = model_library.Library(types.SimpleNamespace(call=call), [], os.path.join(tempfile.mkdtemp(), "r.json"))
        self.assertIn("docling", lib.check_loaded({"name": "m", "type": "Document reader", "mmproj": "x"})[0])
        with unittest.mock.patch.object(model_library, "READ_ASKS", ["OCR"]), self.assertRaises(model_library.Failed):
            lib.check_loaded({"name": "m", "type": "Document reader", "mmproj": "x"})

    def test_type_is_set(self):
        """A model that was added as a chat model although the list has it as a helper gets its type before its check."""
        posts = []

        def call(method, path, body=None, timeout=30):
            if method == "POST":
                posts.append((path, body))
            if path == "/api/models":
                return 200, {"models": [{"name": x, "status": "ready", "decision": x == "set"} for x in ("m", "set", "chat")]}
            return 200, {"nodes": []}
        todo = [{"name": "m", "type": "Decision"}, {"name": "set", "type": "Decision"}, {"name": "chat", "type": "Chat"}]
        lib = model_library.Library(types.SimpleNamespace(call=call, say=lambda *a: None), todo, os.path.join(tempfile.mkdtemp(), "r.json"))
        lib.next_model()
        self.assertEqual(posts, [("/api/models/m/kind", {"kind": "decision"})])

    def test_slow_model(self):
        """A slow model is not asked everything, and one that never answers counts as failing instead of being asked for ever."""
        now, took, code = [0.0], [700], [200]

        def call(method, path, body=None, timeout=30):
            now[0] += min(took[0], timeout)
            return code[0], {"choices": [{"message": {"content": "yes"}}], "error": "timed out"}
        lib = model_library.Library(types.SimpleNamespace(call=call), [], os.path.join(tempfile.mkdtemp(), "r.json"))
        asks = [("q", lambda t: t == "yes")] * 5
        with unittest.mock.patch.object(time, "monotonic", lambda: now[0]):
            self.assertIn("2 of 2 right, the other 3 not asked", lib.quiz("m", asks, 4)[0])
            took[0] = 10
            self.assertEqual(lib.quiz("m", asks, 4)[0], "5 of 5 right")
            code[0] = 0
            with self.assertRaises(model_library.NotNow):
                lib.ask("m", "q")
            took[0] = 9999
            with self.assertRaisesRegex(model_library.Failed, "within 30 minutes"):
                lib.ask("m", "q")

    def test_waits_for_the_speed_test(self):
        """A node that still measures the new model's speed would refuse the first question."""
        busy = [{"benching": True}, {"heartbeat": {"inference_busy": 1}}, {}]
        looks = []

        def call(method, path, body=None, timeout=30):
            now = dict(busy[min(max(len(looks) - 1, 0), 2)])
            looks.append(1)
            hb = {"loaded_model": "m", "inference_ready": True, **now.pop("heartbeat", {})}
            return 200, {"nodes": [{"id": "a", "heartbeat": hb, **now}]}
        lib = model_library.Library(types.SimpleNamespace(call=call), [], os.path.join(tempfile.mkdtemp(), "r.json"))
        with unittest.mock.patch.object(time, "sleep"):
            lib.wait_ready({"id": "a"}, "m")
        self.assertEqual(len(looks), 4)

    def side_by_side(self, during):
        """Two models on two nodes; during(lib, n) is called when the n-th question is asked. Returns the library, the nodes and the questions."""
        nodes = {n: {"loaded": "own-" + n, "asked": "own-" + n, "disk": {"own-" + n}} for n in "ab"}
        ops, asked, both, lock = {}, [], threading.Event(), threading.Lock()

        def call(method, path, body=None, timeout=30):
            n = path.split("/")[3] if path.startswith("/api/nodes/") else ""
            if path == "/api/models":
                fits = [{"node_id": x, "fit": "vram", "rating": 3, "online": True} for x in "ab"]
                return 200, {"models": [{"name": x, "status": "ready", "bytes_total": 1e9} for x in ("m1", "m2")], "fits": {"m1": fits, "m2": fits}}
            if path.endswith("/load"):
                nodes[n].update(loaded=body["name"], asked=body["name"])
                nodes[n]["disk"].add(body["name"])
                ops[n] = {"op": "model.load", "target": body["name"], "state": "ready", "updated": str(time.monotonic())}
            elif path.endswith("/unload"):
                nodes[n].update(loaded="", asked="")
            elif method == "DELETE":
                nodes[n]["disk"].discard(path.rsplit("/", 1)[1])
            elif path == "/v1/chat/completions":
                with lock:
                    asked.append(body["model"])
                    k = len(asked)
                during(lib, k, both)
                return 200, {"choices": [{"message": {"content": "43"}}]}
            return 200, {"ops": dict(ops), "nodes": [self.node(x, heartbeat={"loaded_model": v["loaded"], "inference_ready": True, "storage": {"disk_free": 100e9}},
                                                               load_prefs={"name": v["asked"]}, hello={"models": [{"name": y} for y in v["disk"]]}) for x, v in nodes.items()]}
        lab = types.SimpleNamespace(call=call, failures=[], say=lambda *a: None)
        lab.fail = lab.failures.append
        nap = time.sleep
        with unittest.mock.patch.object(time, "sleep", lambda s: nap(0.002)), unittest.mock.patch.object(model_library.Library, "feeder", lambda self: None), \
                unittest.mock.patch.object(model_library, "FAKE", True), unittest.mock.patch.object(model_library, "SPOKEN", []):
            lib = model_library.Library(lab, [{"name": x, "type": "Chat", "gb": 1} for x in ("m1", "m2")], os.path.join(tempfile.mkdtemp(), "r.json"))
            lib.run()
        self.assertEqual(lab.failures, [])
        self.assertEqual({n: (v["loaded"], v["asked"], v["disk"]) for n, v in nodes.items()}, {n: ("own-" + n, "own-" + n, {"own-" + n}) for n in "ab"})
        self.assertEqual(lib.checking, {})
        return lib, both

    def test_checks_side_by_side(self):
        def during(lib, k, both):
            if k == 2:
                both.set()  # asked while the first question still waits: the two checks run at the same time
            elif k == 1:
                both.wait(10)
        lib, both = self.side_by_side(during)
        self.assertTrue(both.is_set())
        self.assertEqual({m: (r["result"], r["node"]) for m, r in lib.done.items()}, {"m1": ("works", "a"), "m2": ("works", "b")})

    def test_stop_puts_every_node_back(self):
        """Also while questions wait for their answers, which can take half an hour."""
        hang = threading.Event()

        def during(lib, k, both):
            if k == 2:
                lib.halt.set()
            hang.wait(10)
        since = time.monotonic()
        lib, _ = self.side_by_side(during)
        hang.set()
        self.assertEqual(lib.done, {})
        self.assertLess(time.monotonic() - since, 8)

    def test_unload_that_answers_late(self):
        """Only a node that did not get its own model back counts as a failure, which ends the run."""
        for works in (True, False):
            with self.subTest(works=works):
                state = {"loaded": "m", "asked": "m"}

                def call(method, path, body=None, timeout=30):
                    if path.endswith("/unload"):
                        if works:
                            state.update(loaded="", asked="")
                        return 0, {"error": "timed out"}
                    if path.endswith("/load"):
                        if not works:
                            return 0, {"error": "timed out"}
                        state.update(loaded=body["name"], asked=body["name"])
                    return 200, {"nodes": [self.node("a", heartbeat={"loaded_model": state["loaded"], "inference_ready": True},
                                                     load_prefs={"name": state["asked"]} if state["asked"] else None)]}
                lab = types.SimpleNamespace(call=call, failures=[], say=lambda *a: None)
                lab.fail = lab.failures.append
                lib = model_library.Library(lab, [], os.path.join(tempfile.mkdtemp(), "r.json"))
                with unittest.mock.patch.object(time, "sleep"):
                    lib.put_back({"id": "a", "name": "a"}, "m", "own", {"name": "own"}, True)
                self.assertEqual((state["loaded"], bool(lab.failures)), ("own", False) if works else ("m", True))

    def test_helper_copy_leaves_the_own_model_alone(self):
        own = self.node("a", heartbeat={"loaded_model": "own", "inference_ready": True}, load_prefs={"name": "own"})
        posts = []

        def call(method, path, body=None, timeout=30):
            if method == "POST":
                posts.append(path)
            return 200, {"ops": {"a": {"op": "model.push", "target": "m", "state": "done"}}, "nodes": [own]}
        lab = types.SimpleNamespace(call=call, failures=[], say=lambda *a: None, fail=lambda *a: None)
        lib = model_library.Library(lab, [], os.path.join(tempfile.mkdtemp(), "r.json"))
        lib.put_back({"id": "a", "name": "a"}, "m", "own", {"name": "own"}, True, helper=True)
        self.assertEqual(posts, [])

    def test_load_setting_after_a_failed_load(self):
        self.assertEqual(self.put_back_after_failed_load("own", {"name": "own"}), ("own", "own"))
        self.assertEqual(self.put_back_after_failed_load("", {"name": "own"}), ("own", "own"))  # its model was resting
        self.assertEqual(self.put_back_after_failed_load("", {}), ("", ""))
        # A node whose setting names another model than it runs is left alone: it could not be put back.
        got, why = self.pick([self.node("a", heartbeat={"loaded_model": "own", "storage": {"disk_free": 100e9}}, load_prefs={"name": "m"})])
        self.assertIsNone(got)
        self.assertIn("put back", why)

    def test_lists(self):
        """The lists in the repository have names of their own, and no two files that macOS and Windows would take for one."""
        seen = set()
        for name in ("model_library_all.json", "model_library_first_batch.json", "model_library_more.json", "model_library_later.json"):
            with open(os.path.join(os.path.dirname(os.path.abspath(__file__)), name), encoding="utf-8") as f:
                todo = json.load(f)
            if "first" not in name:  # the first batch is a part of the first list; the others share nothing
                self.assertEqual(seen & {m["name"] for m in todo}, set())
                seen |= {m["name"] for m in todo}
            self.assertEqual(len({m["name"] for m in todo}), len(todo))
            for m in todo:
                files = [x.lower() for x in [*(m.get("files") or []), m.get("mmproj") or ""] if x]
                self.assertEqual(len(set(files)), len(files), m["name"])
                # dspark-*, draft-* and the like are helpers that speed up another model; alone they don't load.
                self.assertFalse([x for x in files if re.match(r"(dspark|dflash|draft|eagle|mtp)[-_.]", x.rsplit("/", 1)[-1])], m["name"])


if __name__ == "__main__":
    unittest.main()
