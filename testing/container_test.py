#!/usr/bin/env python3
"""The container image as a person uses it: a controller and a node, replaced, limited and removed (about a minute).

    docker build -t outpost:test -f container/Dockerfile dist/outpost-<version>/bin
    python3 testing/container_test.py outpost:test

Needs Docker and nothing else. It makes containers, volumes and a network named outpost-ct-*, and removes them again.
Models, graphics cards and Kubernetes are not covered.
"""
import http.client, json, os, ssl, subprocess, sys, time

IMAGE = sys.argv[1] if len(sys.argv) > 1 else "outpost:test"
SECCOMP = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "container", "seccomp.json")
CTL, NODE, NET, VC, VN = "outpost-ct-ctl", "outpost-ct-node", "outpost-ct-net", "outpost-ct-ctl-data", "outpost-ct-node-data"
PORT = int(os.environ.get("OUTPOST_CT_PORT", "18443"))
DATA = "/var/lib/outpost"
tls = ssl.create_default_context()
tls.check_hostname, tls.verify_mode = False, ssl.CERT_NONE  # its own self-signed certificate
cookie, failed = "", []


def docker(*a, ok=True):
    r = subprocess.run(["docker", *a], capture_output=True, text=True)
    if ok and r.returncode:
        sys.exit(f"docker {' '.join(a)}: {r.stdout}{r.stderr}")
    return (r.stdout + r.stderr).strip()


def api(method, path, body=None):
    global cookie
    for _ in range(60):
        try:
            h = http.client.HTTPSConnection("127.0.0.1", PORT, context=tls, timeout=20)
            h.request(method, path, json.dumps(body) if body is not None else None,
                      {"Content-Type": "application/json", "Cookie": cookie, "Origin": f"https://127.0.0.1:{PORT}"})
            r = h.getresponse()
            text = r.read().decode()
            if r.getheader("Set-Cookie"):
                cookie = r.getheader("Set-Cookie").split(";")[0]
            return r.status, json.loads(text) if text[:1] in "{[" else text
        except OSError:
            time.sleep(0.5)
    sys.exit("the controller does not answer:\n" + docker("logs", "--tail", "30", CTL, ok=False))


def check(what, good, why=""):
    print(("ok    " if good else "FAIL  ") + what + ("" if good else f": {why}"), flush=True)
    if not good:
        failed.append(what)


def until(f, seconds=30):
    end = time.time() + seconds
    while time.time() < end:
        v = f()
        if v:
            return v
        time.sleep(0.5)
    return f()


def controller():
    docker("run", "-d", "--name", CTL, "--network", NET, "-p", f"127.0.0.1:{PORT}:8443", "-v", f"{VC}:{DATA}", IMAGE,
           "controller", "--advertise", f"https://{CTL}:8443", "--setup-allow-from", "any")


def node(*args, limits=()):
    docker("run", "-d", "--name", NODE, "--network", NET, "-v", f"{VN}:{DATA}", "--security-opt", f"seccomp={SECCOMP}", *limits, IMAGE, "node", *args)


def nodes():
    return api("GET", "/api/state")[1]["nodes"]


def online():
    return [n for n in nodes() if n["online"]]


def clean():
    docker("rm", "-f", "-v", CTL, NODE, ok=False)
    docker("volume", "rm", VC, VN, ok=False)
    docker("network", "rm", NET, ok=False)


def main():
    version = docker("run", "--rm", IMAGE, "version").split()[1]
    print(f"image {IMAGE}, Outpost {version}")
    apparmor = "name=apparmor" in docker("info", "-f", "{{.SecurityOptions}}")
    out = docker("run", "--rm", IMAGE, "controller", ok=False)
    check("a controller that was not told its address says so", "--advertise" in out, out[-300:])
    docker("network", "create", NET)
    controller()
    st, _ = api("POST", "/api/setup", {"password": "container-test-pw"})
    check("first password", st == 200, st)
    token = api("POST", "/api/tokens", {})[1]["token"]
    node("--join", token, limits=("--memory", "1g", "--cpus", "1"))
    got = until(online)
    check("the node joins", len(got) == 1, docker("logs", "--tail", "10", NODE, ok=False))
    if not got:
        return
    first, h = got[0]["id"], got[0]["hello"]
    check("the node reports its memory limit", h["ram_bytes"] <= 1 << 30, h["ram_bytes"])
    check("the node reports its CPU limit", h["cpu"]["threads"] == 1, h["cpu"])
    check("the node says that it is a container", h.get("container") is True)
    api("POST", f"/api/nodes/{first}/settings", {"exec_enabled": True, "sandbox": "strict"})
    layers = until(lambda: next((n["hello"].get("sandbox_layers") for n in online() if n["hello"].get("sandbox") == "strict"), None)) or []
    # Docker's AppArmor profile (Ubuntu, Debian) forbids mount, and with it the file tree that hides local sockets.
    want = {"netns"} if apparmor else {"netns", "sockets"}
    check(f"the sandbox has {' and '.join(sorted(want))} with the shipped seccomp profile", want <= set(layers), layers)
    st, job = api("POST", f"/api/nodes/{first}/jobs", {"command": "echo it-ran; git --version"})
    jid = job.get("id") or job.get("job_id")
    done = until(lambda: (lambda j: j if j.get("status") not in ("queued", "dispatched", "running") else None)(api("GET", f"/api/jobs/{jid}")[1])) or {}
    check("a command runs in the sandbox", "it-ran" in json.dumps(done) and "git version" in json.dumps(done), (job, done))

    # A newer copy in the volumes, as an update made before the move into a container would leave.
    for name, mode in ((CTL, "controller"), (NODE, "node")):
        docker("exec", name, "sh", "-c", f"mkdir -p {DATA}/{mode}/agent && printf '#!/bin/sh\\necho STARTED THE COPY\\nsleep 60\\n' > {DATA}/{mode}/agent/outpost-99.0.0 && chmod 755 {DATA}/{mode}/agent/outpost-99.0.0")
    docker("rm", "-f", CTL, NODE)
    controller()
    node("--join", token)  # the same command, with the code that is used up
    got = until(online)
    logs = docker("logs", CTL, ok=False) + docker("logs", NODE, ok=False)
    check("replaced containers find each other, with the used join code still in the command", len(got) == 1 and got[0]["id"] == first and len(nodes()) == 1, logs[-600:])
    check("the image decides the version", "STARTED THE COPY" not in logs and got and got[0]["hello"]["agent_version"] == version)
    s = api("GET", "/api/state")[1]
    check("no update or rollback is offered", not s["controller_update_to"] and not s["controller_rollback_to"] and s["controller_container"] is True and not (got and got[0]["hello"].get("rollback_to")))
    check("no notice about another machine", not s["notices"], s["notices"])
    st, r = api("POST", "/api/controller/rollback", {})
    check("a rollback is refused with the reason", st == 409 and "image" in r["error"], (st, r))

    api("POST", f"/api/nodes/{first}/restart", {})
    time.sleep(3)
    check("Restart in the web UI", bool(until(online)) and docker("inspect", "-f", "{{.RestartCount}} {{.State.Running}}", NODE) == "0 true", docker("logs", "--tail", "10", NODE, ok=False))
    begin = time.time()
    docker("stop", CTL)
    took = time.time() - begin
    check("docker stop ends the controller at once", took < 8, f"{took:.0f} s")
    docker("start", CTL)
    check("and it comes back", bool(until(online)))

    api("DELETE", f"/api/nodes/{first}")
    until(lambda: docker("inspect", "-f", "{{.State.Running}}", NODE) == "false", 15)
    docker("start", NODE)
    time.sleep(2)
    out = docker("logs", "--tail", "3", NODE, ok=False)
    check("a removed node says that it was removed", "was removed in the controller UI" in out, out)

    docker("rm", "-f", NODE)
    docker("volume", "rm", VN)
    node("--join", api("POST", "/api/tokens", {})[1]["token"], limits=("--user", "1000:1000", *(("--security-opt", "apparmor=unconfined") if apparmor else ())))
    got = until(online)
    check("a node that does not run as root", len(got) == 1, docker("logs", "--tail", "10", NODE, ok=False))
    if apparmor and got:
        print("      its sandbox without Docker's AppArmor profile:", ", ".join(got[0]["hello"].get("sandbox_layers") or []))


if __name__ == "__main__":
    clean()
    try:
        main()
    finally:
        clean()
    if failed:
        sys.exit(f"{len(failed)} failed")
    print("all passed")
