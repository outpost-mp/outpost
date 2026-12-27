"""Unit tests for the parts of the lab scripts that put a cluster back: no controller, no network beyond 127.0.0.1.

    python3 testing/lab_unit_test.py
"""
import contextlib
import http.server
import io
import json
import os
import shutil
import ssl
import subprocess
import sys
import tempfile
import threading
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
import lab_install
import lab_pool
import lab_soak
import lab_update
import runner
import selftest
import tasks as taskset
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

    def test_starting_files_are_sent_as_one_zip(self):
        body, ctype = runner.multipart({"prompt": "x"}, taskset.zip_files({"a/b.txt": "hi"}))
        self.assertIn(b'name="payload"\r\n\r\n{"prompt": "x"}', body)
        self.assertTrue(body.rstrip().endswith(ctype.split("boundary=")[1].encode() + b"--"))
        z = body[body.index(b"PK\x03\x04"):]
        self.assertEqual(zipfile.ZipFile(io.BytesIO(z)).read("a/b.txt"), b"hi")


class UpdateVersions(unittest.TestCase):
    def test_dev_builds_are_told_apart(self):
        order = ["1.5.9", "1.5.16-dev.99", "1.5.16-dev.436", "1.5.16", "1.5.17-dev.1"]
        for a, b in zip(order, order[1:]):
            self.assertEqual((lab_update._cmp(a, b), lab_update._cmp(b, "v" + a), lab_update._cmp(a, a)), (-1, 1, 0), (a, b))


if __name__ == "__main__":
    unittest.main()
