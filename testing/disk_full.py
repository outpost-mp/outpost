# The controller's disk fills up, through the API (no browser, no node). It starts a controller of its own on port
# 18462 with its data on a small tmpfs, fills that completely, and checks that
#   1. it still starts, signs people in and answers;
#   2. what it cannot save it either refuses (an account, a token, a task, settings, which then stay as they were) or
#      keeps in memory (a chat, switching an account off), and says at the top of the web UI that it cannot save;
#   3. after space is freed, everything it kept is on disk within seconds: killed without warning, it still has it.
#
#   go build -o /tmp/outpost ./cmd/outpost && sudo python3 testing/disk_full.py /tmp/outpost
#
# Linux only; needs root for the mount. About 30 seconds. Run by hand after changing how state is saved.
import http.cookiejar, json, os, shutil, signal, ssl, subprocess, sys, tempfile, time, urllib.request

PORT, PW = 18462, "disk-full-password"
U = f"https://127.0.0.1:{PORT}"
ctx = ssl.create_default_context(); ctx.check_hostname = False; ctx.verify_mode = ssl.CERT_NONE
op = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()), urllib.request.HTTPSHandler(context=ctx))


def call(method, path, body=None):
    """Returns the status and the decoded answer."""
    req = urllib.request.Request(U + path, json.dumps(body).encode() if body is not None else None, method=method, headers={"Content-Type": "application/json"})
    try:
        with op.open(req, timeout=30) as r:
            return r.status, json.loads(r.read() or b"{}")
    except urllib.error.HTTPError as e:
        return e.code, json.loads(e.read() or b"{}")


def ok(method, path, body=None):
    code, out = call(method, path, body)
    assert code == 200, f"{method} {path}: {code} {out}"
    return out


def until(what, fn, secs=20):
    end = time.time() + secs
    while time.time() < end:
        try:
            if fn():
                return
        except (OSError, ValueError):
            pass
        time.sleep(0.3)
    raise AssertionError("timed out waiting for " + what)


def fill(path):
    with open(path, "ab", 0) as f:
        n = 1 << 16
        while n:
            try:
                if f.write(b"x" * n) < n:
                    n //= 2
            except OSError:
                n //= 2


def main():
    binary = os.path.abspath(sys.argv[1])
    work = tempfile.mkdtemp(prefix="outpost-disk-full-")
    data, filler, log = work + "/data", work + "/data/FILL", open(work + "/log", "ab")
    os.mkdir(data)
    subprocess.run(["mount", "-t", "tmpfs", "-o", "size=48m", "outpost-disk-full", data], check=True)
    proc = None

    def start():
        nonlocal proc
        proc = subprocess.Popen([binary, "controller", "--listen", f"127.0.0.1:{PORT}", "--advertise", U, "--data", data], stdout=log, stderr=log,
                                env={**os.environ, "OUTPOST_GITHUB_API": "http://127.0.0.1:1"})
        until("the controller to answer", lambda: call("GET", "/healthz")[0] == 200)

    def restart(sig):
        proc.send_signal(sig); proc.wait(30); start(); ok("POST", "/api/login", {"password": PW})

    def users():
        return {u["name"]: u for u in ok("GET", "/api/users")}

    try:
        start()
        ok("POST", "/api/setup", {"password": PW})
        ok("POST", "/api/settings", {"default_cap_usd": 3})
        eve = ok("POST", "/api/users", {"name": "eve"})["user"]["id"]

        fill(filler)
        for path, body in (("/api/users", {"name": "bob"}), ("/api/apitokens", {"name": "t"}), ("/api/settings", {"default_cap_usd": 9})):
            code, out = call("POST", path, body)
            assert code in (500, 507) and "disk is full" in out["error"], f"{path}: {code} {out}"
        assert ok("GET", "/api/settings")["default_cap_usd"] == 3, "refused settings are in effect"
        ok("POST", f"/api/users/{eve}", {"disabled": True})
        chat = ok("POST", "/api/chats", {"text": "written on a full disk"})["id"]
        assert "cannot save" in (ok("GET", "/api/state").get("disk_warning") or ""), "no warning"
        print("full disk: refused or kept, and said so")

        os.remove(filler)
        until("the warning to end", lambda: "cannot save" not in (ok("GET", "/api/state").get("disk_warning") or ""))
        restart(signal.SIGKILL)
        assert users()["eve"]["disabled"] and "bob" not in users(), users()
        assert any(c["id"] == chat for c in ok("GET", "/api/chats")), "the chat is gone"
        print("space freed: nothing lost after a kill")

        fill(filler)
        for sig in (signal.SIGTERM, signal.SIGKILL):
            restart(sig)
        assert "eve" in users()
        print("starts and signs in on a full disk")
        print("disk_full: ok")
    except BaseException:
        print("log: " + work + "/log", file=sys.stderr)
        raise
    finally:
        if proc and proc.poll() is None:
            proc.kill(); proc.wait()
        subprocess.run(["umount", data])
    shutil.rmtree(work)


if __name__ == "__main__":
    main()
