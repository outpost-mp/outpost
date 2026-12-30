"""Registry for the feature checks of the lab "features" stage (testing/lab_suite.py).

A check is a function decorated with @check("id", tier). It gets a Ctx and either returns (pass), raises Skip("why")
(not applicable here, e.g. no model loaded) or raises AssertionError / any exception (fail). Tiers:
  read     only reads from the cluster (model calls that store nothing included); safe on a schedule
  account  signs in as the one test user "lab-test-user" (reused, disabled again at the end); safe on a schedule
  write    makes throwaway items (names start with the run prefix) on the controller and deletes them again
  cluster  changes node state (loads models) and puts it back; needs a snapshot first
  live     drives real chats, 3D models, skills and tasks through the models already loaded on the cluster and checks
           the results (live_*.py); makes throwaway items like write and deletes them; loads nothing; takes long
  prompts  scores the built-in prompts on every loaded chat model (prompts.py, testing/prompt_eval.py); read-only but
           30 to 60 minutes per model, so hand-started only
  tasks    grades about 30 project tasks on the loaded models (tasks.py, testing/task_grade): makes and deletes tasks in the
           test account; several hours, in parts, hand-started only
Every check id must be named by a roadmap row (testing/features/manifest.json) or a docs/roadmap/<slug>.md item
(cmd/outpost/roadmap_manifest_test.go checks that in CI).
"""
import json
import os
import time

CHECKS = {}   # id -> (tier, function)
TIERS = ("read", "account", "write", "cluster", "live", "prompts", "tasks")
PREFIX = "lab-test-"


class Skip(Exception):
    pass


def check(cid, tier="read"):
    assert tier in TIERS, tier

    def deco(fn):
        assert cid not in CHECKS, "duplicate check id " + cid
        CHECKS[cid] = (tier, fn)
        return fn
    return deco


class Ctx:
    """What a check may use. `lab` is the lab_smoke module (call, say, fail, BASE, TOKEN, CTX)."""

    def __init__(self, lab, state, run_id):
        self.lab, self.state, self.run_id = lab, state, run_id
        self.name = f"{PREFIX}{run_id}"
        self._cleanups = []

    def call(self, method, path, body=None, timeout=60):
        return self.lab.call(method, path, body, timeout=timeout)

    def ok(self, method, path, body=None, want=200, timeout=60):
        code, res = self.call(method, path, body, timeout)
        if code != want:
            raise AssertionError(f"{method} {path} returned {code}, expected {want}: {str(res)[:200]}")
        return res

    def admin(self, method, path, body=None, timeout=60, want=200):
        """Routes that refuse API tokens (users, sessions, TLS, backup, config export) need a sign-in:
        set OUTPOST_LAB_PASSWORD (the admin password) or the check is skipped. Returns the JSON body."""
        import os, urllib.request, urllib.error, http.cookiejar
        pw = os.environ.get("OUTPOST_LAB_PASSWORD", "")
        if not pw:
            raise Skip("needs a sign-in: set OUTPOST_LAB_PASSWORD (admin password)")
        if getattr(self, "_opener", None) is None:
            self._opener = urllib.request.build_opener(urllib.request.HTTPSHandler(context=self.lab.CTX),
                                                       urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
            code, res = self._session("POST", "/api/login", {"name": os.environ.get("OUTPOST_LAB_USER", ""), "password": pw})
            if code != 200:
                self._opener = None
                raise AssertionError(f"sign-in returned {code}: {str(res)[:120]}")
            self._signed_in = True  # signed out in cleanup() after every other step: a restore may still need the sign-in
        code, res = self._session(method, path, body, timeout)
        if code != want:
            raise AssertionError(f"{method} {path} (signed in) returned {code}, expected {want}: {str(res)[:200]}")
        return res

    def person(self, method, path, body=None):
        """The same account, signed in as in a browser (what an API token may not do). Returns (status, JSON body)."""
        self.admin("GET", "/api/me")  # signs in (or skips)
        return self._session(method, path, body)

    def admin_raw(self, method, path, body=None, timeout=60, data=None, ctype="application/json"):
        self.admin("GET", "/api/me")  # signs in (or skips)
        import urllib.request, urllib.error
        if data is None and body is not None:
            data = json.dumps(body).encode()
        req = urllib.request.Request(self.lab.BASE + path, data=data, method=method, headers={"Content-Type": ctype})
        try:
            with self._opener.open(req, timeout=timeout) as r:
                return r.status, r.read()
        except urllib.error.HTTPError as e:
            return e.code, e.read()

    def _session(self, method, path, body=None, timeout=60):
        import urllib.request, urllib.error
        req = urllib.request.Request(self.lab.BASE + path, data=None if body is None else json.dumps(body).encode(), method=method,
                                     headers={"Content-Type": "application/json"})
        try:
            with self._opener.open(req, timeout=timeout) as r:
                raw = r.read()
                return r.status, json.loads(raw or b"null")
        except urllib.error.HTTPError as e:
            try:
                return e.code, json.loads(e.read() or b"null")
            except ValueError:
                return e.code, None

    def later(self, fn, label=""):
        """Run fn when the stage ends (newest first), even if a check failed."""
        self._cleanups.append((label, fn))

    def cleanup(self):
        bad = []
        while self._cleanups:
            label, fn = self._cleanups.pop()
            try:
                fn()
            except Exception as e:  # keep going: one stuck item must not leave the rest behind
                bad.append(f"cleanup {label or fn}: {e}")
        if getattr(self, "_signed_in", False):
            self._signed_in = False
            try:
                self._session("POST", "/api/logout", {})
            except Exception:
                pass
        return bad

    def online(self):
        return [n for n in (self.state.get("nodes") or []) if n.get("online")]

    def model_ready(self):
        """True when some node has a model that answers (a chat or /v1 call can work)."""
        code, res = self.call("GET", "/v1/models")
        ids = [m.get("id") for m in ((res or {}).get("data") or []) if m.get("loaded", True) and not m.get("capabilities")] if code == 200 else []
        return any(i and i != "auto" for i in ids)

    def need_model(self):
        if not self.model_ready():
            raise Skip("no model is loaded on any node")

    def need_real_model(self):
        """For a check that needs a model that follows instructions: the e2e rig's fake llama-server only returns canned text."""
        self.need_model()
        if os.environ.get("OUTPOST_LAB_FAKE_MODEL"):
            raise Skip("the model is the rig's fake llama-server, which cannot follow instructions")

    def v1(self, path, body, timeout=180):
        code, res = self.call("POST", path, body, timeout)
        if code != 200:
            raise AssertionError(f"POST {path} returned {code}: {str(res)[:200]}")
        return res

    def raw(self, method, path, body=None, timeout=60, headers=None, data=None, ctype="application/octet-stream"):
        """Plain bytes (streams, downloads, HTML): returns (status, content_type, bytes). data sends raw bytes instead of JSON."""
        import urllib.request, urllib.error
        if data is None and body is not None:
            data, ctype = json.dumps(body).encode(), "application/json"
        req = urllib.request.Request(self.lab.BASE + path, data=data, method=method)
        req.add_header("Authorization", "Bearer " + self.lab.TOKEN)
        if data is not None:
            req.add_header("Content-Type", ctype)
        for k, v in (headers or {}).items():
            req.add_header(k, v)
        try:
            with urllib.request.urlopen(req, timeout=timeout, context=self.lab.CTX) as r:
                return r.status, r.headers.get("Content-Type", ""), r.read()
        except urllib.error.HTTPError as e:
            return e.code, e.headers.get("Content-Type", ""), e.read()

    def wait(self, what, test, timeout=180, every=2, state=None):
        """Waits until test() gives something. state() is asked at the end of a wait that got nothing: what was seen instead."""
        end = time.time() + timeout
        while time.time() < end:
            got = test()
            if got:
                return got
            time.sleep(every)
        raise AssertionError(f"{what}: not seen within {timeout} s" + (f"; {state()}" if state else ""))

    def chat_state(self, cid):
        """What a chat that has not answered is doing, for the message of a failed check."""
        code, c = self.call("GET", f"/api/chats/{cid}")
        if code != 200:
            return f"the chat cannot be read ({code})"
        busy = {"": "it is not busy", "waiting": f"it waits for a node, {c.get('ahead', 0)} calls before it",
                "answering": "its answer is still being written", "running": f"it runs code on {c.get('run_on')}"}.get(c.get("busy") or "", c.get("busy"))
        if c.get("loading"):
            busy += f", {c['loading']} is loading the model"
        if c.get("prompt"):
            busy += f", a card is open ({c['prompt'].get('state')}: {c['prompt'].get('text') or c['prompt'].get('title') or c['prompt'].get('label')})"
        return f"{busy}; {len(c.get('messages') or [])} messages" + (f"; it looked at: {', '.join(c['reading'])}" if c.get("reading") else "")


def load_all():
    from . import core, apis, chat, projects, admin, cluster, security, recent, dec21  # noqa: F401  (importing registers the checks)
    from . import live_files, live_skills, live_features, live_projects, live_users, live_ui, live_gitea  # noqa: F401
    from . import prompts, tasks  # noqa: F401
