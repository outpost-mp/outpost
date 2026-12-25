#!/usr/bin/env python3
"""Custom data folder and first update on the Windows lab runner (stage datadir of .gitea/workflows/lab-windows.yml).

It CHANGES the machine it runs on, which must be a Windows node of the lab controller, so snapshot the VM first.
It takes this PC's node away as testing/lab_install.py does (service uninstalled, C:\\ProgramData\\outpost moved to
C:\\ProgramData\\outpost.lab-keep), works in C:\\outpost-lab-data, which every account on the PC may change, and always
puts the original node back. What it checks (docs/roadmap/node-read-install.md):

  1. A data folder outside a folder called "outpost". A release from before the fix (OUTPOST_LAB_OLD_RELEASE, from
     GitHub) is installed with --data C:\\outpost-lab-data\\node: an ordinary account can replace the program that runs
     as SYSTEM (the control: without it the rest proves nothing). The node is updated with the Update button and must
     say in node.log that the install has to be run again. `install node` of the new release, without --data, must keep
     the folder and the node, and move the program into it, where the same kind of account can change nothing.
  2. The data folder is not there: `install node` with a join code must stop, join nothing and leave the service's
     setting alone. With the folder back, the node must run again.
  3. The first update after an install. A fresh install must keep a copy of its own version. An "update" that ends right
     after each start (a copy of the release under a higher version number; this script ends it) must go back to that
     copy by itself. Then a real update with the Update button, and Rollback must return to the installed version.

The versions are made from the program this node runs, with its version number changed for one of the same length, so
nothing is uploaded to the controller. The node must run the controller's newest release: run the update stage first.

Not covered: an update that runs but is never accepted by the controller (10 minutes, unit tests only), the tray icon.

Environment: the same as testing/lab_install.py, plus
  OUTPOST_LAB_OLD_RELEASE   a release from before the fix (default v1.6.0)
Run it as an administrator (the Windows runner runs jobs as SYSTEM). Only the standard library.
"""
import hashlib
import json
import os
import re
import shutil
import sys
import time
import urllib.request

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)

import lab_install as li
import lab_update

FIRST_FIXED = "1.6.1-dev.556"  # the first build with the three fixes
RELEASES = "https://github.com/outpost-mp/outpost/releases/download"
NODE_NAME = "lab-datadir"
BLOCK_RULE = "Outpost lab: bad update"
USERS = "*S-1-5-32-545"


def other_version(v, higher):
    """A version of the same length that sorts above or below v: the first three numbers decide."""
    nums = re.match(r"(\d+)\.(\d+)\.(\d+)", v)
    parts = list(nums.groups())
    if higher:
        parts = ["9" * len(p) for p in parts]
    else:  # the last number that can go down by one without getting shorter
        i = max(i for i, p in enumerate(parts) if int(p) > 0 and len(str(int(p) - 1)) == len(p))
        parts[i] = str(int(parts[i]) - 1)
    return ".".join(parts) + v[nums.end():]


def restamp(src, dst, old, new):
    """Copies the program src to dst with another version number of the same length."""
    if len(old) != len(new):
        raise ValueError(f"{old} and {new} differ in length")
    with open(src, "rb") as f:
        b = f.read().replace(old.encode(), new.encode())
    if f"OUTPOST_BUILD_INFO|{new}|".encode() not in b:
        raise ValueError(f"{src} does not hold version {old}")
    with open(dst, "wb") as f:
        f.write(b)


def download(tag, dst):
    """The Windows program of a published release, checked against the release's own SHA256SUMS."""
    name = "outpost-windows-amd64.exe"
    with urllib.request.urlopen(f"{RELEASES}/{tag}/SHA256SUMS", timeout=60) as r:
        want = next(l.split()[0] for l in r.read().decode().splitlines() if l.split()[-1:] and l.split()[-1].lstrip("*").endswith(name))
    with urllib.request.urlopen(f"{RELEASES}/{tag}/{name}", timeout=300) as r:
        b = r.read()
    if hashlib.sha256(b).hexdigest() != want.lower():
        raise ValueError(f"{name} of {tag} does not match its SHA256SUMS")
    with open(dst, "wb") as f:
        f.write(b)


def service_command():
    _, out = li.ps(f"(Get-CimInstance Win32_Service -Filter \"Name='{li.SERVICE}'\").PathName", 60)
    return out.strip()


def set_service(running):
    return li.ps(f"{'Start' if running else 'Stop'}-Service -Name '{li.SERVICE}' -ErrorAction Stop", 120)[0] == 0


def parse_probe(out):
    """{path: True when a standard account could change it} from check-windows.ps1 -ProbePaths."""
    return {l.split("|", 2)[2].strip(): l.split("|", 2)[1] == "yes" for l in out.splitlines() if l.startswith("PROBE|")}


def probe(lab, *paths):
    code, out = li.check_script("-ProbePaths", ";".join(paths), timeout=300)
    print(out, flush=True)
    got = parse_probe(out)
    if code != 0 or set(got) != set(paths):
        lab.fail("the check as an ordinary account did not run (see above)")
        return None
    return got


def read(path):
    try:
        with open(path, encoding="utf-8", errors="replace") as f:
            return f.read()
    except OSError:
        return ""


def wait(pred, timeout, every=2):
    end = time.time() + timeout
    while time.time() < end:
        v = pred()
        if v:
            return v
        time.sleep(every)
    return None


class Stage:
    def __init__(self, lab, o):
        self.lab, self.o = lab, o
        drive = os.environ.get("SystemDrive") or "C:"
        self.top = drive + "\\outpost-lab-data"
        self.data = os.path.join(self.top, "node")
        self.agent = os.path.join(self.data, "agent")
        self.progs = o.root + "-lab-programs"
        self.new = os.path.join(self.progs, "new", "outpost.exe")
        self.old = os.path.join(self.progs, "old", "outpost.exe")
        self.low = os.path.join(self.progs, "low", "outpost.exe")
        self.v = o.rel
        self.v_low, self.v_bad = other_version(o.rel, False), other_version(o.rel, True)
        self.known = set()

    # ---- helpers ----

    def node(self, nid):
        return next((n for n in li.nodes(self.lab) if n.get("id") == nid), None)

    def online(self, nid, version, not_run=None, timeout=None):
        """Waits for the node on this version, and, with not_run, for another start of it than that one."""
        def ok(n):
            h = n.get("hello") or {}
            return (n.get("id") == nid and n.get("online") and h.get("agent_version") == version
                    and (not_run is None or h.get("run_id") != not_run))
        return li.wait_node(self.lab, ok, timeout or self.o.timeout)

    def install(self, exe, *args):
        """Runs an installer; a join code in args is not shown."""
        code, out = li.run([exe, "install", "node", *args], 900)
        if "--join" in args:
            out = out.replace(args[args.index("--join") + 1], "<join code>")
        self.lab.say("info", f"install said (exit {code}):\n    " + out.strip().replace("\n", "\n    "))
        return code, out

    def join_code(self):
        code, tok = self.lab.call("POST", "/api/tokens", {})
        t = (tok or {}).get("token") if code == 200 else None
        if not t:
            self.lab.fail(f"POST /api/tokens returned {code} without a join code")
        return t

    def fresh(self, exe, version):
        """Installs exe as a new node into the custom folder; the node's id, or None after a FAIL line."""
        lab = self.lab
        shutil.rmtree(self.top, ignore_errors=True)
        os.makedirs(self.top)
        # A folder people share, as the ones on a second disk often are: every account may change what is in it.
        li.run(["icacls", self.top, "/grant", USERS + ":(OI)(CI)M"], 60)
        join = self.join_code()
        if not join:
            return None
        have = {n.get("id") for n in li.nodes(lab)}
        code, _ = self.install(exe, "--data", self.data, "--name", NODE_NAME, "--join", join)
        if code != 0:
            lab.fail(f"install of {version} with --data {self.data} exited {code}")
        n = li.wait_node(lab, lambda n: n.get("id") not in have and n.get("name") == NODE_NAME and n.get("online"), self.o.timeout)
        if not n:
            lab.fail(f"{version} with --data {self.data}: no new node came online")
            return None
        lab.say("ok", f"{version} installed with --data {self.data}: node {n['id']} online on {n['hello'].get('agent_version')}")
        return n["id"]

    def press(self, nid, action, want):
        """Update or Rollback in the web UI; the node on the wanted version, or None after a FAIL line."""
        def go():  # the controller may install updates by itself, so the node can be there already or on its way
            n = self.node(nid) or {}
            if (n.get("hello") or {}).get("agent_version") == want or (
                    action == "update" and (n.get("update") or {}).get("state") in ("sent", "downloading", "installing")):
                return "on its way"
            code, res = self.lab.call("POST", f"/api/nodes/{nid}/{action}")
            self.said = f"{code}: {(res or {}).get('error', res)}"
            return code == 200
        if not wait(go, 180, 10):
            self.lab.fail(f"{action} to {want} was refused: {self.said}")
            return None
        n = self.online(nid, want)
        if n:
            self.lab.say("ok", f"{action} to {want}: the node is online on it")
        else:
            self.lab.fail(f"{action} to {want}: the node is not online on it (now {self.node(nid)})")
        return n

    # ---- the three checks ----

    def custom_folder(self):
        lab = self.lab
        nid = self.fresh(self.old, "the release from before the fix")
        if not nid:
            return None
        beside = os.path.join(self.top, "outpost.exe")
        if service_command().lower().find(beside.lower()) < 0:
            lab.fail(f"the old release did not put its program at {beside}; the service runs {service_command()}")
            return None
        got = probe(lab, beside)
        if got is None:
            return None
        if got[beside]:
            lab.say("ok", f"control: with the old release an ordinary account can replace {beside}, which runs as SYSTEM")
        else:
            lab.fail(f"control: an ordinary account cannot replace {beside} here, so the check after the fix would prove nothing")
        if not self.press(nid, "update", self.v):
            return None
        log = os.path.join(self.data, "node.log")
        if wait(lambda: "run the install command again as administrator to move it into" in read(log), 60):
            lab.say("ok", "after the update node.log says that the install command has to be run again")
        else:
            lab.fail("after the update node.log does not say that the install command has to be run again")

        run = (self.node(nid) or {}).get("hello", {}).get("run_id")
        code, out = self.install(self.new)  # as the log asks: no --data, no join code
        if code != 0:
            lab.fail(f"installing again exited {code}")
        exe = os.path.join(self.data, "outpost.exe")
        if service_command().lower().startswith(f'"{exe}"'.lower()):
            lab.say("ok", f"installing again moved the service to {exe}")
        else:
            lab.fail(f"installing again: the service runs {service_command()}, expected {exe}")
        if os.path.exists(beside):
            lab.fail(f"{beside} is still there after installing again")
        else:
            lab.say("ok", f"{beside} is gone")
        if os.path.exists(self.o.root):
            lab.fail(f"installing again made {self.o.root}, so it did not keep the data folder")
        if self.online(nid, self.v, run):
            lab.say("ok", "installing again kept the node: same id, online")
        else:
            lab.fail("installing again: the same node did not come back online")
        paths = [exe, self.data, self.agent, os.path.join(self.agent, f"outpost-{self.v}.exe")]
        got = probe(lab, *[p for p in paths if os.path.exists(p)])
        for p, can in (got or {}).items():
            if can:
                lab.fail(f"an ordinary account can still change {p}")
            else:
                lab.say("ok", f"an ordinary account cannot change {p}")
        return nid

    def missing_folder(self, nid):
        lab = self.lab
        away = self.data + ".away"
        cmd = service_command()
        run = (self.node(nid) or {}).get("hello", {}).get("run_id")
        set_service(False)
        li.stop_programs(self.top)
        if not li.move(self.data, away, lab):
            return
        try:
            have = {n.get("id") for n in li.nodes(lab)}
            join = self.join_code()
            if join:
                code, out = self.install(self.new, "--join", join)
                if code != 0 and "that folder is not there now" in out:
                    lab.say("ok", "with the data folder missing the install stops and says so")
                else:
                    lab.fail(f"with the data folder missing the install exited {code} without saying so")
                time.sleep(15)
                extra = [n.get("id") for n in li.nodes(lab) if n.get("id") not in have]
                if extra or os.path.exists(self.o.root) or os.path.exists(self.data):
                    lab.fail(f"the stopped install left something behind: new nodes {extra}, folders "
                             f"{[p for p in (self.o.root, self.data) if os.path.exists(p)]}")
                else:
                    lab.say("ok", "no new node joined and no new folder was made")
                if service_command() == cmd:
                    lab.say("ok", "the service still points at the missing folder")
                else:
                    lab.fail(f"the service was changed to {service_command()}")
        finally:
            shutil.rmtree(self.data, ignore_errors=True)  # an install that went on would have made it again
            back = li.move(away, self.data, lab)
        if back and set_service(True) and self.online(nid, self.v, run):
            lab.say("ok", "with the folder back the same node is online again")
        else:
            lab.fail("with the folder back the node did not come online again")

    def first_update(self):
        lab = self.lab
        nid = self.fresh(self.low, self.v_low)
        if not nid:
            return
        n = self.node(nid) or {}
        have = (n.get("hello") or {}).get("agent_version")
        if have != self.v_low:
            lab.fail(f"the fresh node is on {have} already, not on {self.v_low}: turn off automatic installs for this stage")
            return
        kept = os.path.join(self.agent, f"outpost-{self.v_low}.exe")
        if wait(lambda: os.path.exists(kept), 30):
            lab.say("ok", f"the fresh install keeps a copy of itself: {kept}")
        else:
            lab.fail(f"the fresh install keeps no copy of itself ({kept}), so its first update has no way back")
        self.bad_update(nid, n["hello"].get("run_id"))
        n = self.press(nid, "update", self.v)
        if not n:
            return
        back = n["hello"].get("rollback_to")
        if back == self.v_low:
            lab.say("ok", f"after the first update the node offers to go back to {back}")
        else:
            lab.fail(f"after the first update the node offers to go back to {back or 'nothing'}, expected {self.v_low}")
            return
        self.press(nid, "rollback", self.v_low)

    def bad_update(self, nid, run):
        """What an installed update leaves in agent, with a program that never stays up."""
        lab = self.lab
        bad = os.path.join(self.agent, f"outpost-{self.v_bad}.exe")
        trial, pin = os.path.join(self.agent, "trial.json"), os.path.join(self.agent, "pin")
        if not set_service(False):
            lab.fail("the service could not be stopped for the bad update")
            return
        restamp(self.new, bad, self.v, self.v_bad)
        with open(trial, "w", encoding="utf-8") as f:
            json.dump({"from": self.v_low, "to": self.v_bad, "starts": 0}, f)
        # It must not reach the controller in the second before it is ended: that would make it a good update.
        li.run(["netsh", "advfirewall", "firewall", "add", "rule", f"name={BLOCK_RULE}", "dir=out", "action=block", f"program={bad}"], 60)
        ended = 0
        try:
            if not set_service(True):
                lab.fail("the service did not start with the bad update")
                return
            end = time.time() + 150
            while time.time() < end and not os.path.exists(pin):
                try:
                    starts = json.loads(read(trial) or "{}").get("starts", 0)
                except ValueError:
                    starts = 0
                if starts > ended:  # counted: end this start
                    li.ps("Get-CimInstance Win32_Process | Where-Object { $_.ExecutablePath -eq '%s' } | "
                          "ForEach-Object { Stop-Process -Id $_.ProcessId -Force }" % bad, 60)
                    ended = starts
                time.sleep(0.5)
        finally:
            li.run(["netsh", "advfirewall", "firewall", "delete", "rule", f"name={BLOCK_RULE}"], 60)
        n = self.online(nid, self.v_low, run, 180)
        if n and read(pin).strip() == self.v_low and ended:
            lab.say("ok", f"an update that ended {ended} times right after its start went back to {self.v_low} by itself")
        else:
            lab.fail(f"an update that ended {ended} times did not go back to {self.v_low}: pin '{read(pin).strip()}', node {self.node(nid)}")
        up = (self.node(nid) or {}).get("update") or {}
        if up.get("version") == self.v_bad and up.get("state") == "failed":
            lab.say("ok", "the controller shows why: " + str(up.get("error")))
        else:
            lab.fail(f"the controller does not show the failed update: {up}")

    # ---- around them ----

    def programs(self, src):
        for p in (self.new, self.old, self.low):
            os.makedirs(os.path.dirname(p), exist_ok=True)
        shutil.copy2(src, self.new)
        restamp(src, self.low, self.v, self.v_low)
        download(os.environ.get("OUTPOST_LAB_OLD_RELEASE", "").strip() or "v1.6.0", self.old)
        for p in (self.new, self.low, self.old):
            code, out = li.run([p, "version"], 60)
            if code != 0:
                raise ValueError(f"{p} does not run: {out.strip()[-200:]}")
            self.lab.say("info", f"{p}: {out.strip().splitlines()[0]}")

    def remove(self):
        """Takes this stage's node off the PC and off the controller."""
        lab = self.lab
        if li.service_state() != "missing":
            li.uninstall(lab, self.new, "custom-folder node")
        li.stop_programs(self.top)
        for i in range(5):
            shutil.rmtree(self.top, ignore_errors=True)
            if not os.path.exists(self.top):
                break
            time.sleep(3)
        else:
            lab.fail(f"{self.top} could not be deleted; delete it by hand")
        for d in (self.top, self.data):
            li.set_defender(d, False)
        for n in li.nodes(lab):
            if n.get("id") in self.known or n.get("name") != NODE_NAME:
                continue
            code, res = lab.call("DELETE", f"/api/nodes/{n['id']}")
            if code != 200:
                lab.fail(f"could not remove the node {n['id']} ({code}: {res}); remove it on the Nodes page")

    def run(self):
        nid = self.custom_folder()
        if nid:
            self.missing_folder(nid)
        self.remove()
        self.first_update()


def run_stage(lab):
    o = li.original(lab)
    if not o:
        return
    if o.before["version"] != o.rel:
        lab.fail(f"{o.name} runs {o.before['version']} and the controller holds {o.rel}: update the node first")
        return
    if lab_update._cmp(o.rel, FIRST_FIXED) < 0:
        lab.fail(f"{o.rel} is older than {FIRST_FIXED}, which this stage tests: update the cluster first")
        return
    src = os.path.join(o.root, "node", "agent", f"outpost-{o.rel}.exe")
    s = Stage(lab, o)
    if os.path.exists(s.top) or not os.path.exists(src):
        lab.fail(f"{s.top} is left from an earlier run; delete it first" if os.path.exists(s.top) else f"{src} is not there")
        return
    s.known = {n.get("id") for n in li.nodes(lab)}
    hold = (o.st.get("github_updates") or {}).get("hold", "")
    remote, excluded = li.firewall_remote(), li.defender_excluded(o.root)
    removed = moved = False
    try:
        s.programs(src)  # before anything changes: this is the part that needs the internet
        if not lab_update._wait_transfers(lab, lab_update.TRANSFER_WAIT):
            lab.fail("files were still moving, so the node was not removed; try again when the Models page shows none")
            return
        removed = True
        if not li.uninstall(lab, o.exe, "original node"):
            return
        li.stop_programs(o.root)
        if not li.move(o.root, o.keep, lab):
            return
        moved = True
        s.run()
    except Exception as e:  # whatever went wrong, the original node comes back and the report says what it was
        lab.fail(f"the stage stopped: {type(e).__name__}: {e}")
    finally:
        try:
            if moved:
                s.remove()
        except Exception as e:
            lab.fail(f"clean-up: {type(e).__name__}: {e}")
        if moved:
            li.restore(lab, o.root, o.keep, o.exe, excluded, remote, o.old, o.before, o.name, None, o.timeout)
        elif removed:
            li.reinstall(lab, o.root, o.exe, excluded, remote, o.old, o.before, o.name, None, o.timeout)
        shutil.rmtree(s.progs, ignore_errors=True)
        _, st = lab.call("GET", "/api/state")
        now = ((st or {}).get("github_updates") or {}).get("hold", "")
        if now != hold:  # Rollback makes the controller hold that version back
            code, res = lab.call("POST", "/api/github-updates/hold", {"version": hold})
            if code == 200:
                lab.say("ok", f"update hold put back to {hold or 'none'} (the rollback had set {now})")
            else:
                lab.fail(f"could not put the update hold back to {hold or 'none'} ({code}: {res})")


def main():
    import lab_smoke as lab
    if os.environ.get("GITHUB_EVENT_NAME", "") not in ("", "workflow_dispatch"):
        print("the datadir stage changes this machine and never runs on a schedule", file=sys.stderr)
        return 2
    lab.pin_certificate()
    run_stage(lab)
    lab.report()
    return 0


if __name__ == "__main__":
    sys.exit(main())
