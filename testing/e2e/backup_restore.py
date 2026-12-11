# Backup and restore round trip on the stub rig, through the API (no browser): create a chat, a project, a group
# and a memory entry; download a backup; restore it into an empty folder with
# `outpost install controller --restore FILE --no-service`; start a second controller on that folder (port 18461);
# check that every id exists there, a chat's messages match, and the same admin password signs in.
#
#   OUTPOST_E2E_DIR=$PWD/testing/e2e/run python3 testing/e2e/backup_restore.py
import http.cookiejar, json, os, shutil, signal, ssl, subprocess, sys, time, urllib.request

E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
PW = open(E + "pw.txt").read().strip()
ctx = ssl.create_default_context(); ctx.check_hostname = False; ctx.verify_mode = ssl.CERT_NONE

class Api:
    def __init__(self, base):
        self.base = base
        self.op = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()), urllib.request.HTTPSHandler(context=ctx))
    def call(self, method, path, body=None, raw=False):
        req = urllib.request.Request(self.base + path, json.dumps(body).encode() if body is not None else None, method=method, headers={"Content-Type": "application/json"})
        try:
            with self.op.open(req, timeout=120) as r:
                b = r.read()
                return b if raw else (json.loads(b) if b else {})
        except urllib.error.HTTPError as e:
            raise AssertionError(f"{method} {path}: {e.code} {e.read().decode()[:200]}")

def until(what, fn, secs=60):
    end = time.time() + secs
    while time.time() < end:
        try:
            v = fn()
            if v: return v
        except Exception:
            pass
        time.sleep(0.5)
    raise AssertionError("timed out waiting for " + what)

def ids(items):
    return sorted(i["id"] for i in items)

def main():
    a = Api("https://127.0.0.1:18460")
    a.call("POST", "/api/login", {"password": PW})
    chat = a.call("POST", "/api/chats", {"text": "backup round trip hello"})
    cid = chat["id"]
    until("the chat answer", lambda: len(a.call("GET", f"/api/chats/{cid}").get("messages", [])) >= 2, 90)
    proj = a.call("POST", "/api/projects", {"name": "Backup round trip project"})
    grp = a.call("POST", "/api/groups", {"name": "Backup round trip group"})
    a.call("POST", "/api/memory", {"text": "backup round trip memory"})
    before = {
        "chats": ids(a.call("GET", "/api/chats?project=all")),
        "projects": ids(a.call("GET", "/api/projects")),
        "groups": ids(a.call("GET", "/api/groups")),
        "memory": ids(a.call("GET", "/api/memory")["memories"]),
    }
    for k in ("chats", "projects", "groups", "memory"):
        assert before[k], "nothing created for " + k
    msgs = [m.get("text") or m.get("content") for m in a.call("GET", f"/api/chats/{cid}")["messages"]]
    bk = a.call("POST", "/api/backup", {"passphrase": "e2e-backup-passphrase"}, raw=True)
    assert len(bk) > 1000, "backup is too small"
    dest = E + "restored"; shutil.rmtree(dest, ignore_errors=True)
    opb = E + "roundtrip.opb"; open(opb, "wb").write(bk)
    env = dict(os.environ, OUTPOST_BACKUP_PASSPHRASE="e2e-backup-passphrase")
    # `install` refuses to run without root even with --no-service (a product wart, noted in the PR), so as a normal
    # user (CI) go through sudo, then hand the restored folder back to this user.
    pre = [] if os.geteuid() == 0 else ["sudo", "-n", "--preserve-env=OUTPOST_BACKUP_PASSPHRASE"]
    if pre and shutil.which("sudo") is None:
        print("skip: restore needs root and sudo is not available"); return
    r = subprocess.run(pre + [E + "outpost", "install", "controller", "--restore", opb, "--data", dest, "--no-service"], env=env, capture_output=True, text=True)
    if pre:
        subprocess.run(["sudo", "-n", "chown", "-R", f"{os.getuid()}:{os.getgid()}", dest], check=False)
    assert r.returncode == 0, "restore failed: " + r.stdout + r.stderr
    assert "Restored" in r.stdout, r.stdout
    wrong = subprocess.run(pre + [E + "outpost", "install", "controller", "--restore", opb, "--data", E + "restored-bad", "--no-service"], env=dict(os.environ, OUTPOST_BACKUP_PASSPHRASE="wrong-passphrase"), capture_output=True, text=True)
    assert wrong.returncode != 0 and not os.path.exists(E + "restored-bad/admin.json"), "a wrong passphrase must restore nothing"

    log = open(E + "restored.log", "w")
    p = subprocess.Popen([E + "outpost", "controller", "--listen", "127.0.0.1:18461", "--data", dest], stdout=log, stderr=log, cwd=E)
    try:
        b = Api("https://127.0.0.1:18461")
        until("the restored controller", lambda: b.call("POST", "/api/login", {"password": PW}) is not None, 60)
        after = {
            "chats": ids(b.call("GET", "/api/chats?project=all")),
            "projects": ids(b.call("GET", "/api/projects")),
            "groups": ids(b.call("GET", "/api/groups")),
            "memory": ids(b.call("GET", "/api/memory")["memories"]),
        }
        for k, v in before.items():
            missing = set(v) - set(after[k])
            assert not missing, f"{k} missing after restore: {sorted(missing)}"
        msgs2 = [m.get("text") or m.get("content") for m in b.call("GET", f"/api/chats/{cid}")["messages"]]
        assert msgs == msgs2, "the chat's messages differ after restore"
    finally:
        p.send_signal(signal.SIGTERM)
        try: p.wait(10)
        except Exception: p.kill()
    print("backup and restore round trip: ok")

try:
    main()
except AssertionError as e:
    print("FAIL:", e); sys.exit(1)
