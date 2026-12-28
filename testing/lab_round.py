"""Lab stage "round": a whole round on the main cluster. Snapshots, Update everything, then the smoke, inspect, core and
live checks, and one short report.

This stage CHANGES the cluster: every node and the controller restart, and the live checks make (and delete) throwaway
chats, projects and tasks. It runs only when OUTPOST_LAB_STAGES contains "round"; the Gitea workflow offers it only on a
manual "Run workflow", never on the nightly schedule, and never for the second cluster (lab2).

  1. looks before it touches anything: all settings below are there, Proxmox shows the machines to snapshot,
     the first of them (the controller) running, the controller answers and no update is under way. Anything missing ends the run here. Another machine
     that is switched off is left out of the round and named in the report; the round never starts a machine
  2. waits until no files move (OUTPOST_LAB_TRANSFER_WAIT), then takes a snapshot of each machine and waits for all of them
  3. asks for updates and presses Update everything. Fails when a node is left on an older version, a node does not come
     back with the model it had, or all nodes went in one step. With nothing newer it goes on with the checks
  4. lab_smoke.py then runs the stages smoke, inspect and features (tiers read, account and live), about 1 to 2 hours
A failed step 1 to 3 skips the checks. Nothing is ever rolled back by itself: the report names the snapshots.

Environment, besides the usual OUTPOST_LAB_* (testing/lab_smoke.py; OUTPOST_LAB_PASSWORD is needed for the live checks):
  OUTPOST_LAB_PROXMOX_URL          for example https://192.0.2.2:8006
  OUTPOST_LAB_PROXMOX_TOKEN        an API token, user@realm!name=secret, with only VM.Audit and VM.Snapshot on those machines
  OUTPOST_LAB_PROXMOX_FINGERPRINT  the SHA-256 of that Proxmox server's certificate, which is self-signed
  OUTPOST_LAB_SNAPSHOT_VMS         ids of the virtual machines to snapshot, comma-separated (controller first)
  OUTPOST_LAB_UPDATE_TIMEOUT       seconds the whole update may take, default 3600
  OUTPOST_LAB_ROUND_REPORT         also write the report to this file
"""
import json
import os
import re
import time
import urllib.error
import urllib.parse
import urllib.request

import lab_update
from lab_tls import PinnedContext

NEEDED = ("OUTPOST_LAB_PROXMOX_URL", "OUTPOST_LAB_PROXMOX_TOKEN", "OUTPOST_LAB_PROXMOX_FINGERPRINT",
          "OUTPOST_LAB_SNAPSHOT_VMS", "OUTPOST_LAB_PASSWORD")
CHECK_STAGES = {"smoke", "inspect", "features"}
CHECK_TIERS = "read,account,live"
POLL = float(os.environ.get("OUTPOST_LAB_POLL", "3"))


def _env(name):
    return os.environ.get(name, "").strip()


class Proxmox:
    """The few calls a round needs. The token is sent only over a connection whose certificate is the pinned one."""

    def __init__(self, url, token, fingerprint):
        self.base, self.token = url.rstrip("/"), token
        self.ctx = PinnedContext()
        self.ctx.pin = fingerprint.replace(":", "").lower()
        if not self.base.startswith("https://"):
            raise ValueError("OUTPOST_LAB_PROXMOX_URL must start with https://")
        if not re.fullmatch(r"[0-9a-f]{64}", self.ctx.pin):
            raise ValueError("OUTPOST_LAB_PROXMOX_FINGERPRINT must be a SHA-256 fingerprint (64 hex digits, colons allowed)")
        if not re.fullmatch(r"[^\s@!=]+@[^\s@!=]+![^\s@!=]+=\S+", token):
            raise ValueError("OUTPOST_LAB_PROXMOX_TOKEN must look like user@realm!name=secret")

    def call(self, method, path, form=None):
        req = urllib.request.Request(self.base + "/api2/json" + path, method=method,
                                     data=urllib.parse.urlencode(form).encode() if form is not None else None)
        req.add_header("Authorization", "PVEAPIToken=" + self.token)
        try:
            with urllib.request.urlopen(req, timeout=30, context=self.ctx) as r:
                return json.loads(r.read() or b"{}").get("data")
        except urllib.error.HTTPError as e:
            raise OSError(f"Proxmox answered {e.code} {e.reason} to {method} {path}") from None

    def machines(self):
        return {str(m.get("vmid")): m for m in self.call("GET", "/cluster/resources?type=vm") or []}

    def snapshot(self, m, name, description):
        return self.call("POST", f"/nodes/{m['node']}/{m.get('type') or 'qemu'}/{m['vmid']}/snapshot",
                         {"snapname": name, "description": description})

    def task(self, m, upid):
        """None while the task runs, then its result ("OK" when it worked)."""
        t = self.call("GET", f"/nodes/{m['node']}/tasks/{urllib.parse.quote(upid, safe='')}/status") or {}
        return None if t.get("status") != "stopped" else t.get("exitstatus") or "no result"


def snapshot_name(version, now):
    """Letters, digits and dashes only, and at most 40 characters, as Proxmox wants."""
    v = re.sub(r"[^0-9A-Za-z]+", "-", version).strip("-")[:20].strip("-")
    return f"pre-v{v}-{time.strftime('%m%d-%H%M', time.gmtime(now))}"


def version_of(n):
    return (n.get("hello") or {}).get("agent_version") or "?"


def looks_done(st, want):
    """None while the update goes on, "" when the controller runs `want`, or why it stopped."""
    ev = st.get("update_everything") or {}
    if ev.get("state") == "failed":
        return ev.get("text") or "no reason given"
    if ev.get("ended") and st.get("version") != want:  # for example: someone cancelled the controller's restart
        return ev.get("text") or f"the controller still runs {st.get('version')}"
    if st.get("version") != want or ev and not ev.get("ended"):
        return None
    return ""


def too_wide(waves, total, pooled):
    """The steps that updated more nodes at once than Outpost's own rule allows (rollout_waves.go: a third, at least 2).
    The nodes of a pool go together, and one first node per system goes in the first step, so those are not judged."""
    return [w for i, w in enumerate(waves) if i > 0 and len([x for x in w if x not in pooled]) > max(2, (total + 2) // 3)]


class Round:
    def __init__(self, lab):
        self.lab, self.lines = lab, []
        self.changed = False

    def note(self, text):
        self.lines.append(text)
        self.lab.say("ok", text)

    def state(self):
        code, st = self.lab.call("GET", "/api/state")
        return st if code == 200 and isinstance(st, dict) else None

    # ---- 1. look first ----

    def preflight(self):
        missing = [k for k in NEEDED if not _env(k)]
        if missing:
            self.lab.fail("round: nothing was changed, because these are not set: " + ", ".join(missing) + " (testing/LAB.md, \"Main cluster round\")")
            return None
        if os.environ.get("OUTPOST_LAB_CLUSTER", "main") != "main":
            self.lab.fail("round: only for the main cluster; lab2 has its own release run (testing/LAB.md)")
            return None
        ids = [x.strip() for x in _env("OUTPOST_LAB_SNAPSHOT_VMS").split(",") if x.strip()]
        try:
            px = Proxmox(*(_env(k) for k in NEEDED[:3]))
            seen = px.machines()
        except (OSError, ValueError) as e:
            self.lab.fail(f"round: nothing was changed, because Proxmox cannot be used: {e}")
            return None
        bad = [f"{i} is not visible to the token" if i not in seen else f"{i} is {seen[i].get('status')}"
               for n, i in enumerate(ids) if (seen.get(i) or {}).get("status") not in (("running",) if n == 0 else ("running", "stopped"))]
        if bad or not ids:
            self.lab.fail("round: nothing was changed. Machines to snapshot: " + ("; ".join(bad) or "none named"))
            return None
        st = self.state()
        if not st:
            self.lab.fail("round: nothing was changed, because the controller does not answer")
            return None
        for key, what in (("update_everything", "an update"), ("rollout", "a node update"), ("restart_hold", "a controller restart")):
            if st.get(key) and not st[key].get("ended"):
                self.lab.fail(f"round: nothing was changed, because {what} is already under way")
                return None
        off = [seen[i].get("name") or i for i in ids if seen[i]["status"] == "stopped"]
        if off:  # its node is offline too, so the update does not touch it: no snapshot needed
            self.note(f"Left out, because switched off: {', '.join(off)}")
        return px, [seen[i] for i in ids if seen[i]["status"] == "running"]

    # ---- 2. snapshots ----

    def snapshots(self, px, machines, version):
        name = snapshot_name(version, time.time())
        text = f"Before the lab round that started on {version} (Gitea run {os.environ.get('GITHUB_RUN_NUMBER') or 'by hand'}). Auto delete enabled"
        self.lab.say("info", f"snapshot {name} of {len(machines)} machine(s): {text}")
        open_, done = [], []
        for m in machines:
            try:
                open_.append((m, px.snapshot(m, name, text)))
            except OSError as e:
                self.lab.fail(f"round: snapshot of {m['vmid']} was refused: {e}")
        deadline, errors = time.time() + 900, 0
        while open_ and time.time() < deadline:
            time.sleep(POLL)
            for m, upid in list(open_):
                try:
                    res = px.task(m, upid)
                except OSError as e:
                    errors += 1
                    if errors > 20:
                        self.lab.fail(f"round: cannot follow the snapshot of {m['vmid']}: {e}")
                        return False
                    continue
                if res is None:
                    continue
                open_.remove((m, upid))
                if res == "OK":
                    done.append(m)
                else:
                    self.lab.fail(f"round: snapshot of {m['vmid']} failed: {res}")
        for m, _ in open_:
            self.lab.fail(f"round: snapshot of {m['vmid']} was not ready after 15 minutes")
        if done:
            self.note(f"Snapshot {name} of {', '.join(m.get('name') or str(m['vmid']) for m in done)}")
        return len(done) == len(machines)

    # ---- 3. update ----

    def newer(self):
        """The state once it shows something to update, or None when everything is current."""
        code, res = self.lab.call("POST", "/api/github-updates/check", {}, timeout=900)  # it downloads the programs too
        if code != 200:
            self.lab.say("warn", f"looking for updates returned {code}: {(res or {}).get('error', res)}; using what the controller already has")
        deadline = time.time() + float(os.environ.get("OUTPOST_LAB_FETCH_WAIT", "180"))
        while True:
            st = self.state()
            if st and (st.get("controller_update_to") or any(n.get("update_to") and n.get("online") for n in st.get("nodes") or [])):
                return st
            if time.time() > deadline:
                if code != 200:
                    self.lab.fail("round: it is unknown whether there is anything newer, because the controller could not look for updates")
                return None
            time.sleep(POLL)

    def update(self, st):
        lab = self.lab
        want = st.get("controller_update_to") or st["version"]
        online = {n["id"]: n for n in st["nodes"] if n.get("online")}
        due = [i for i, n in online.items() if n.get("update_to")]
        had = {i: hb["loaded_model"] for i, n in online.items() for hb in [n.get("heartbeat") or {}] if hb.get("loaded_model") and hb.get("inference_ready")}
        names = {n["id"]: n.get("name") or n["id"] for n in st["nodes"]}
        pooled = {n["id"] for n in st["nodes"] if n.get("pool_names") or n.get("lending_to")}
        lab.say("info", f"updating {len(due)} node(s), then the controller, from {st['version']} to {want}")
        t0 = time.time()
        res = (0, None)
        while time.time() - t0 < 600:  # refused while a node works
            res = lab.call("POST", "/api/update-everything", {}, timeout=60)
            now = self.state() or {}
            if res[0] == 200 or not (now.get("update_everything") or {"ended": 1}).get("ended"):
                break  # also when only the answer was lost
            time.sleep(10)
        else:
            lab.fail(f"round: Update everything was refused for 10 minutes ({res[0]}: {(res[1] or {}).get('error', res[1])})")
            return False
        limit = t0 + int(os.environ.get("OUTPOST_LAB_UPDATE_TIMEOUT", "3600") or 3600)
        waves, why = [], None
        while why is None and time.time() < limit:
            time.sleep(min(POLL, 1))
            st = self.state()
            if not st:
                continue  # the controller restarts
            ro = st.get("rollout") or {}
            if ro.get("wave") and not ro.get("ended") and (not waves or waves[-1] != ro["wave"]):
                waves.append(ro["wave"])
                lab.say("info", f"step {len(waves)}: {', '.join(names.get(i, i) for i in ro['wave'])}")
            why = looks_done(st, want)
        if why is None:
            lab.fail(f"round: the update was not over after {int(time.time() - t0)} s")
        elif why:
            lab.fail(f"round: the update stopped: {why}")
        for w in too_wide(waves, len(due), pooled):
            lab.fail(f"round: {len(w)} of {len(due)} nodes were updated in one step: {', '.join(names.get(i, i) for i in w)}")
        took = int(time.time() - t0)
        ok = why == "" and self.nodes_back(online, had, names)
        if ok:
            self.note(f"Updated {len(due)} node(s) and the controller to {want} in {took // 60} min {took % 60} s, "
                      f"{len(waves)} step(s): " + " | ".join(", ".join(names.get(i, i) for i in w) for w in waves))
            self.note(f"All {len(online)} nodes are back; {len(had)} model(s) loaded again")
        return ok

    def nodes_back(self, online, had, names):
        """Every node that was online is back and has nothing left to install, and each that had a model has one: the same,
        or the one saved for the node."""
        deadline, late = time.time() + 900, {}
        while time.time() < deadline:
            st, late = self.state(), {}
            now = {n["id"]: n for n in (st or {}).get("nodes") or []}
            for i in online:
                n = now.get(i) or {}
                hb = n.get("heartbeat") or {}
                own = (n.get("load_prefs") or {}).get("name")
                if not n.get("online"):
                    late[i] = "is offline"
                elif n.get("update_to"):
                    late[i] = f"still runs {version_of(n)}" + (f" ({n['update']['error']})" if (n.get("update") or {}).get("error") else "")
                elif i in had and not (hb.get("inference_ready") and hb.get("loaded_model") in (had[i], own)):
                    late[i] = f"does not have {had[i]} loaded (now: {hb.get('loaded_model') or 'none'})"
            if st and not late:
                return True
            time.sleep(POLL)
        for i, why in late.items():
            self.lab.fail(f"round: 15 minutes after the update {names.get(i, i)} {why}")
        if not late:
            self.lab.fail("round: the controller did not answer for 15 minutes after the update")
        return False

    def transfers_done(self):
        if lab_update._wait_transfers(self.lab, lab_update.TRANSFER_WAIT):
            return True
        self.lab.fail(f"round: files were still moving after {lab_update.TRANSFER_WAIT} s, so nothing was restarted")
        return False

    def run(self):
        ready = self.preflight()
        if not ready:
            return False
        st = self.state() or {}
        if not self.transfers_done() or not self.snapshots(*ready, st.get("version") or "unknown"):
            return False
        st = self.newer()
        if not st:
            if self.lab.failures:
                return False
            self.note("Nothing to install; the checks ran on the version that was there")
            return True
        return self.transfers_done() and self.update(st)

    def report(self):
        """The short report, printed last."""
        st = self.state() or {}
        lines = ["Main cluster round: " + ("FAILED" if self.lab.failures else "passed"),
                 f"Controller now on {st.get('version', '(no answer)')}"] + self.lines
        lines += [f"FAILED: {f}" for f in self.lab.failures]
        text = "\n".join("- " + l if i else l for i, l in enumerate(lines))
        print("\n" + text + "\n", flush=True)
        if _env("OUTPOST_LAB_ROUND_REPORT"):
            with open(_env("OUTPOST_LAB_ROUND_REPORT"), "w") as f:
                f.write(text + "\n")
