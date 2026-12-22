# Update and rollback on the stub rig, through the API (no browser): upload a "newer" build, update the node, check it
# came back on the new version, roll it back, check the old version is back; then the same for the controller.
# The newer build is the rig's own binary with its version string rewritten to a higher one of the same length, so it
# needs no second Go build; the controller's own self-check (`outpost version`) accepts it like any release.
#
#   OUTPOST_E2E_DIR=$PWD/testing/e2e/run python3 testing/e2e/update_rollback.py
#
# Leaves the rig on the old version when it passes. A failure leaves it wherever it stopped: run.sh up starts fresh.
import http.cookiejar, json, os, re, ssl, subprocess, sys, time, urllib.request

E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
ctx = ssl.create_default_context(); ctx.check_hostname = False; ctx.verify_mode = ssl.CERT_NONE
op = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()), urllib.request.HTTPSHandler(context=ctx))

def call(method, path, body=None, raw=None, headers=None, tries=1):
    data = raw if raw is not None else (json.dumps(body).encode() if body is not None else None)
    req = urllib.request.Request(U + path, data, method=method, headers={"Content-Type": "application/json", **(headers or {})})
    last = None
    for _ in range(tries):
        try:
            with op.open(req, timeout=60) as r:
                b = r.read()
                return json.loads(b) if b else {}
        except urllib.error.HTTPError as e:
            raise AssertionError(f"{method} {path}: {e.code} {e.read().decode()[:200]}")
        except Exception as e:
            last = e; time.sleep(1)
    raise AssertionError(f"{method} {path}: {last}")

def until(what, fn, secs=90):
    end = time.time() + secs
    while time.time() < end:
        try:
            v = fn()
            if v: return v
        except Exception:
            pass
        time.sleep(1)
    raise AssertionError("timed out waiting for " + what)

def node():
    return call("GET", "/api/state")["nodes"][0]

def main():
    call("POST", "/api/login", {"password": open(E + "pw.txt").read().strip()})
    old = node()["hello"]["agent_version"]
    new = re.sub("[0-9]", "9", old)  # same length and higher, also for 1.0.10 or 1.10.0
    assert new != old, old
    binary = open(E + "outpost", "rb").read()
    # everywhere, not only in the OUTPOST_BUILD_INFO string: `outpost version` prints a copy of its own
    patched = binary.replace(old.encode(), new.encode())
    assert f"OUTPOST_BUILD_INFO|{new}|".encode() in patched, "version string not found in the rig binary"
    rel = call("POST", "/api/releases", raw=patched, headers={"X-Filename": "outpost-linux-amd64", "Content-Type": "application/octet-stream"})
    assert rel["version"] == new, rel
    print("uploaded", new, "over", old)

    nid = node()["id"]
    idle = lambda: not [j for j in call("GET", "/api/state")["jobs"] if j.get("status") in ("running", "dispatched")]
    until("no running jobs (the model benchmark after the load)", idle, 120)
    call("POST", f"/api/nodes/{nid}/update")
    until("node on " + new, lambda: node().get("online") and node()["hello"]["agent_version"] == new, 120)
    print("node updated to", new)
    n = node()
    assert n["hello"].get("rollback_to") == old, n["hello"].get("rollback_to")
    until("no running jobs", idle, 120)
    call("POST", f"/api/nodes/{nid}/rollback")
    until("node back on " + old, lambda: node().get("online") and node()["hello"]["agent_version"] == old, 120)
    print("node rolled back to", old)

    until("no running jobs", idle, 120)
    call("POST", "/api/controller/update")
    until("controller on " + new, lambda: call("GET", "/api/state", tries=1).get("version") == new, 120)
    print("controller updated to", new)
    call("POST", "/api/login", {"password": open(E + "pw.txt").read().strip()})
    call("POST", "/api/controller/rollback")
    until("controller back on " + old, lambda: call("GET", "/api/state", tries=1).get("version") == old, 120)
    print("controller rolled back to", old)
    until("node reconnected", lambda: node().get("online"), 120)
    print("update and rollback: ok")

try:
    main()
except AssertionError as e:
    print("FAIL:", e); sys.exit(1)
