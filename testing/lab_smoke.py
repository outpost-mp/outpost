#!/usr/bin/env python3
"""Smoke checks against a REAL Outpost controller (the home lab), over its HTTP API.

Not part of CI and not the local e2e rig: it needs a running cluster. It is run by
.gitea/workflows/lab.yml on a runner inside the home network, or by hand:

    OUTPOST_LAB_URL=https://192.0.2.10:8443 OUTPOST_LAB_TOKEN=... python3 testing/lab_smoke.py

What it checks (read-only apart from one short chat message):
  1. the controller answers and reports its version and nodes
  2. "Check cluster" (the Nodes page button) on every online node: model call, command,
     file-sharing port, disk, clock, version; any failed step on an online node fails the run
  3. GET /v1/models, then one tiny chat completion through the OpenAI-compatible API

Environment:
  OUTPOST_LAB_URL        controller address, e.g. https://192.0.2.10:8443 (required)
  OUTPOST_LAB_TOKEN      an API token from Settings, API tokens (required; never printed)
  OUTPOST_LAB_FINGERPRINT the controller certificate's SHA-256 (hex, colons allowed). Required for an
                         https address: the certificate is self-signed, so this pin is the only check that
                         the token and password go to your controller. Without it the run stops before
                         sending anything and prints the value to save.
  OUTPOST_LAB_INSECURE   1 skips that requirement (a throwaway rig on 127.0.0.1; never for a real cluster)
  OUTPOST_LAB_REQUIRE    optional: comma-separated node names that must be online
  OUTPOST_LAB_SKIP_CHAT  optional: 1 skips step 3 (it needs a free model slot on some node)
  OUTPOST_LAB_STAGES     optional: comma-separated stages, default "smoke". "inspect" adds the
                         read-only feature checks in testing/lab_features.py (versions, Pick best,
                         model-sharing ports, Mac and Windows node logs, update check).
                         "update" CHANGES the cluster: update, roll back and update again one node
                         (testing/lab_update.py); refused on a scheduled run
  OUTPOST_LAB_UPDATE_NODE  (update) the name of a spare node to restart three times
  OUTPOST_LAB_UPDATE_TIMEOUT  (update) seconds each switch may take, default 600
                         "pool" CHANGES the cluster: memory pooling across two nodes
                         (testing/lab_pool.py, which lists its variables); refused on a scheduled run
                         "share" CHANGES the cluster: downloads a small model into the network model folder,
                         loads it on one node and removes it again (testing/lab_share.py); refused on a schedule
                         "chaos" CHANGES the cluster: failure drills on one node in the middle of chat answers
                         (testing/lab_chaos.py, which lists its variables); refused on a schedule
                         "attack" CHANGES the cluster: tries real attacks on sign-in, accounts and the node
                         connection and fails when one gets through (testing/lab_attack.py, which lists its
                         variables); needs OUTPOST_LAB_PASSWORD; refused on a schedule; for a throwaway cluster
                         "uipass" is read-only: clicks every button of the web UI with writes blocked in the
                         browser (testing/lab_uipass.py; Playwright from OUTPOST_UIPASS_PYTHON)
                         "benchmark" CHANGES the cluster while it runs: loads each node's model a few times and
                         times loads, first words, reading and writing against the committed history
                         (testing/lab_bench.py, which lists its variables); refused on a schedule
                         "round" CHANGES the whole cluster: snapshots, Update everything, then the stages smoke, inspect and
                         features with the live checks (testing/lab_round.py, which lists its variables); refused on a schedule
  "features" runs one check per roadmap row (testing/lab_suite.py, tiers read/write/cluster in OUTPOST_LAB_TIERS);
                         read is the default and is safe on a schedule, write and cluster are refused on a schedule
  OUTPOST_LAB_SKIP_PEER  optional (inspect): node names the runner cannot reach on their sharing port
Exit code 0 when every check passed, 1 otherwise. Only the Python standard library is used.
"""
import hashlib
import json
import os
import socket
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

from lab_tls import PinnedContext

failures = []


def say(level, text):
    print(f"[{level}] {text}", flush=True)


def fail(text):
    failures.append(text)
    say("FAIL", text)


def need_env(name):
    v = os.environ.get(name, "").strip()
    if not v:
        print(f"{name} is not set. See the header of testing/lab_smoke.py.", file=sys.stderr)
        sys.exit(2)
    return v


BASE = need_env("OUTPOST_LAB_URL").rstrip("/")
if urllib.parse.urlparse(BASE).scheme not in ("http", "https") or not urllib.parse.urlparse(BASE).hostname:
    print("OUTPOST_LAB_URL must start with http:// or https:// and name the controller, "
          "for example https://192.0.2.10:8443 (the value is not shown here in case it is private).",
          file=sys.stderr)
    sys.exit(2)
TOKEN = need_env("OUTPOST_LAB_TOKEN")
FINGERPRINT = os.environ.get("OUTPOST_LAB_FINGERPRINT", "").replace(":", "").strip().lower()

# The controller's certificate is self-signed, so the normal chain check cannot pass: it is pinned (pin_certificate).
CTX = PinnedContext()


def pin_certificate():
    u = urllib.parse.urlparse(BASE)
    if u.scheme != "https":
        return
    host, port = u.hostname, u.port or 443
    try:
        with socket.create_connection((host, port), timeout=15) as raw:
            with CTX.wrap_socket(raw, server_hostname=host) as tls:
                der = tls.getpeercert(binary_form=True)
    except OSError as e:
        fail(f"cannot connect to the controller: {e}")
        report()
    got = hashlib.sha256(der).hexdigest()
    if FINGERPRINT:
        if got != FINGERPRINT:
            fail("the controller's certificate does not match OUTPOST_LAB_FINGERPRINT "
                 f"(it is {got}); refusing to send the token")
            report()
        CTX.pin = FINGERPRINT  # from here on every connection is checked, not only this one
        say("ok", "certificate fingerprint matches")
    elif os.environ.get("OUTPOST_LAB_INSECURE") == "1":
        say("warn", "certificate not verified (OUTPOST_LAB_INSECURE=1)")
    else:
        fail("OUTPOST_LAB_FINGERPRINT is not set, so the controller's certificate cannot be checked and the "
             f"token and password would go to whoever answers. Set it to {got} if that is your controller's "
             "certificate (Settings shows it; it is public), or set OUTPOST_LAB_INSECURE=1 for a throwaway rig")
        report()


def call(method, path, body=None, timeout=30):
    data = None if body is None else json.dumps(body).encode()
    req = urllib.request.Request(BASE + path, data=data, method=method)
    req.add_header("Authorization", "Bearer " + TOKEN)
    if data is not None:
        req.add_header("Content-Type", "application/json")
    try:
        with urllib.request.urlopen(req, timeout=timeout, context=CTX) as r:
            return r.status, json.loads(r.read() or b"null")
    except urllib.error.HTTPError as e:
        try:
            return e.code, json.loads(e.read() or b"null")
        except ValueError:
            return e.code, None
    except (urllib.error.URLError, OSError, ValueError) as e:
        return 0, {"error": str(e)}


def report():
    print()
    if failures:
        print(f"{len(failures)} check(s) failed:")
        for f in failures:
            print("  - " + f)
        sys.exit(1)
    print("All lab checks passed.")
    sys.exit(0)


def check_state():
    code, st = call("GET", "/api/state")
    if code != 200 or not isinstance(st, dict):
        hint = " (the controller serves HTTPS: use https:// in OUTPOST_LAB_URL)" if code == 400 and BASE.startswith("http://") else \
            " (wrong URL, or a token that is revoked or chat-only?)"
        fail(f"GET /api/state returned {code}: {st}{hint}")
        report()
    nodes = st.get("nodes") or []
    online = [n for n in nodes if n.get("online")]
    say("ok", f"controller {st.get('version')} on {st.get('platform')}; "
              f"{len(online)} of {len(nodes)} nodes online")
    names = {n.get("name") for n in online}
    for need in filter(None, (s.strip() for s in os.environ.get("OUTPOST_LAB_REQUIRE", "").split(","))):
        if need not in names:
            fail(f"required node '{need}' is not online")
    for n in nodes:
        if not n.get("online"):
            say("info", f"node '{n.get('name')}' is offline (fine unless it is in OUTPOST_LAB_REQUIRE)")
    return st


def check_cluster():
    code, res = call("POST", "/api/cluster/check")
    if code == 409:
        say("info", "a cluster check was already running; waiting for it")
    elif code != 200:
        fail(f"starting Check cluster returned {code}: {res}")
        return
    deadline = time.time() + 300
    while time.time() < deadline:
        code, res = call("GET", "/api/cluster/check")
        if code == 200 and isinstance(res, dict) and not res.get("running"):
            break
        time.sleep(3)
    else:
        fail("Check cluster did not finish within 5 minutes")
        return
    for row in res.get("rows") or []:
        name = row.get("name") or row.get("id")
        if not row.get("online"):
            say("info", f"{name}: offline, not checked")
            continue
        bad = []
        for step, s in (row.get("steps") or {}).items():
            state = s.get("state")
            if state == "fail":
                bad.append(f"{step}: {s.get('text')}")
            elif state == "warn":
                say("warn", f"{name} {step}: {s.get('text')}")
        for note in row.get("notes") or []:
            if note.get("level") == "bad":
                bad.append(note.get("text", ""))
            if note.get("fix"):
                say("fix", f"{name}: run this on that machine: {note['fix']}")
        if bad:
            fail(f"{name}: " + "; ".join(bad))
        else:
            say("ok", f"{name}: all steps passed")


def check_chat():
    if os.environ.get("OUTPOST_LAB_SKIP_CHAT") == "1":
        say("info", "chat check skipped (OUTPOST_LAB_SKIP_CHAT=1)")
        return
    code, res = call("GET", "/v1/models")
    if code != 200:
        fail(f"GET /v1/models returned {code}: {res}")
        return
    models = [m.get("id") for m in (res.get("data") or [])]
    say("ok", f"/v1/models lists {len(models)} model(s): {', '.join(m for m in models if m)[:200]}")
    code, res = call("POST", "/v1/chat/completions", {
        "model": "auto", "max_tokens": 1024, "temperature": 0,
        "messages": [{"role": "user", "content": "Reply with the single word: ok"}],
    }, timeout=180)
    if code != 200:
        fail(f"chat completion returned {code}: {res} (no model loaded, or every node busy?)")
        return
    try:
        msg = res["choices"][0]["message"]
        text = msg["content"]
    except (KeyError, IndexError, TypeError):
        fail(f"chat completion had no answer: {res}")
        return
    if not (text or "").strip() and (msg.get("reasoning_content") or msg.get("reasoning") or "").strip():
        say("warn", "chat completion had only thinking text within 1024 tokens (a reasoning model); no final answer")
    elif not (text or "").strip():
        fail("chat completion answered with empty text")
    else:
        say("ok", f"chat completion answered: {text.strip()[:80]!r}")


def run_uipass():
    """Stage uipass: the read-only web UI click-through (lab_uipass.py) in the Playwright venv the workflow made.
    Its findings are reported, not failed: a click with no visible effect is often fine."""
    import subprocess
    py = os.environ.get("OUTPOST_UIPASS_PYTHON") or sys.executable
    out = os.environ.get("OUTPOST_UIPASS_OUT", "uipass-out")
    here = os.path.dirname(os.path.abspath(__file__))
    t0 = time.time()
    r = subprocess.Popen([py, "-I", os.path.join(here, "lab_uipass.py"), out], env={**os.environ, "UIPASS_QUIET": "1"})
    try:
        r.wait(timeout=200 * 60)
    except subprocess.TimeoutExpired:
        r.terminate()  # it signs out on this
        try:
            r.wait(timeout=60)
        except subprocess.TimeoutExpired:
            r.kill()
        fail("uipass: the click-through ran over 200 minutes and was stopped")
        return
    if r.returncode != 0:
        fail(f"uipass: the click-through stopped with exit code {r.returncode}")
        return
    try:
        lines = open(os.path.join(out, "report.txt")).read().splitlines()
        short = open(os.path.join(out, "short.txt")).read().splitlines()
    except OSError as e:
        fail(f"uipass: no report ({e})")
        return
    # the findings grouped, then the rest of the report; the whole list is report.txt, which lab.yml uploads
    print("\n".join(short + [l for l in lines if not l.startswith(("LOAD ", "CLICK "))]), flush=True)
    probs = [l for l in lines if l.startswith(("LOAD ", "CLICK "))]
    say("warn" if probs else "ok", f"uipass: {lines[-1] if lines else ''}, {len(probs)} findings, {round((time.time() - t0) / 60)} min")


if __name__ == "__main__":
    stages = {x.strip() for x in os.environ.get("OUTPOST_LAB_STAGES", "smoke").split(",") if x.strip()} or {"smoke"}
    unknown = stages - {"smoke", "inspect", "update", "pool", "share", "features", "chaos", "uipass", "benchmark", "attack", "round"}
    if "round" in stages and len(stages) > 1:
        print("stage round runs alone: it brings its own checks, and nothing else may change the cluster beside it", file=sys.stderr)
        sys.exit(2)
    if unknown:
        print(f"unknown OUTPOST_LAB_STAGES: {', '.join(sorted(unknown))} (known: smoke, inspect, update, pool, share, features, chaos, uipass, benchmark, attack, round)", file=sys.stderr)
        sys.exit(2)
    if stages & {"update", "pool", "share", "chaos", "benchmark", "attack", "round"} and os.environ.get("GITHUB_EVENT_NAME", "") not in ("", "workflow_dispatch"):
        print("stages update, pool, share, chaos, benchmark, attack and round change the cluster and never run on a schedule; start them by hand", file=sys.stderr)
        sys.exit(2)
    pin_certificate()
    state = check_state()
    the_round = None
    if "round" in stages:
        sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
        import lab_round
        the_round = lab_round.Round(sys.modules[__name__])
        if not the_round.run():
            the_round.report()
            report()
        stages |= lab_round.CHECK_STAGES
        os.environ["OUTPOST_LAB_TIERS"], os.environ["OUTPOST_LAB_ROWS"] = lab_round.CHECK_TIERS, ""
        state = check_state()
    if "smoke" in stages:
        check_cluster()
        check_chat()
    if "inspect" in stages:
        sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
        import lab_features
        lab_features.run(sys.modules[__name__], state)
    if "update" in stages:
        sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
        import lab_update
        lab_update.run(sys.modules[__name__], state)
    if "pool" in stages:
        sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
        import lab_pool
        lab_pool.run(sys.modules[__name__], state)
    if "share" in stages:
        sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
        import lab_share
        lab_share.run(sys.modules[__name__], state)
    if "features" in stages:
        sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
        import lab_suite
        lab_suite.run(sys.modules[__name__], state)
    if "chaos" in stages:
        sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
        import lab_chaos
        lab_chaos.run(sys.modules[__name__], state)
    if "attack" in stages:
        sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
        import lab_attack
        lab_attack.run(sys.modules[__name__], state)
    if "benchmark" in stages:
        sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
        import lab_bench
        lab_bench.run(sys.modules[__name__], state)
    if "uipass" in stages:
        run_uipass()
    if the_round:
        the_round.report()
    report()
