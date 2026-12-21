#!/usr/bin/env python3
"""Reboot survival check for the machine this runs on, which must be an Outpost node of the lab controller.

  python3 testing/lab_reboot.py save  STATEFILE   before a restart: notes this node's id, version, model files,
                                                  loaded model and settings, and the time, in STATEFILE
  python3 testing/lab_reboot.py check STATEFILE   after the restart: the machine booted after `save`, and the same
                                                  node came back online by itself on the same version, with the
                                                  same model files and settings, and loaded its model again

Used by the Windows lab workflow (stages reboot and afterreboot, .gitea/workflows/lab-windows.yml) and the macOS one
(prereboot and afterreboot; the macOS runner is a standard account and cannot restart the Mac, so a person restarts
it between the two). It never restarts anything itself and changes nothing in the controller. STATEFILE holds no
secrets; `check` deletes it, so an old note is never checked twice.

Environment: the same as testing/lab_smoke.py (OUTPOST_LAB_URL, OUTPOST_LAB_TOKEN, OUTPOST_LAB_FINGERPRINT), plus
  OUTPOST_LAB_UPDATE_NODE    this machine's node name in Outpost (default: the node whose hostname is this machine's)
  OUTPOST_LAB_REBOOT_TIMEOUT seconds to wait for the node after the restart (default 600)
Only the standard library; keep it Python 3.9 compatible (the macOS runner uses Apple's /usr/bin/python3).
"""
import json
import os
import platform
import re
import socket
import subprocess
import sys
import time

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)


def boot_time():
    """Unix time of the last boot of this machine, or None."""
    sysname = platform.system()
    try:
        if sysname == "Windows":
            import ctypes
            k = ctypes.windll.kernel32
            k.GetTickCount64.restype = ctypes.c_ulonglong
            return time.time() - k.GetTickCount64() / 1000.0
        if sysname == "Darwin":
            out = subprocess.run(["sysctl", "-n", "kern.boottime"], capture_output=True, text=True, timeout=20).stdout
            m = re.search(r"sec\s*=\s*(\d+)", out)
            return float(m.group(1)) if m else None
        with open("/proc/uptime") as f:
            return time.time() - float(f.read().split()[0])
    except (OSError, ValueError, AttributeError, subprocess.SubprocessError):
        return None


def find_node(lab, st):
    want = os.environ.get("OUTPOST_LAB_UPDATE_NODE", "").strip().lower()
    host = socket.gethostname().split(".")[0].lower()
    for n in st.get("nodes") or []:
        h = n.get("hello") or {}
        if want and (n.get("name") or "").lower() == want:
            return n
        if not want and (h.get("hostname") or "").split(".")[0].lower() == host:
            return n
    lab.fail(f"no node named {want!r}" if want else
             f"no node has this machine's hostname ({host}); set OUTPOST_LAB_UPDATE_NODE to its name in Outpost")
    return None


def by_id(lab, nid):
    code, st = lab.call("GET", "/api/state")
    if code != 200 or not isinstance(st, dict):
        return None
    for n in st.get("nodes") or []:
        if n.get("id") == nid:
            return n
    return None


def save(lab, path):
    import lab_update
    st = lab.check_state()
    n = find_node(lab, st)
    if not n:
        return
    if not n.get("online"):
        lab.fail(f"{n.get('name')}: offline before the restart, so there is nothing to compare with afterwards")
        return
    snap = lab_update._snapshot(n)
    note = {"id": n.get("id"), "name": n.get("name"), "saved": time.time(), "boot": boot_time(),
            "version": snap["version"], "models": sorted(snap["models"]), "loaded": snap["loaded"],
            "settings": snap["settings"]}
    os.makedirs(os.path.dirname(os.path.abspath(path)), exist_ok=True)
    with open(path, "w") as f:
        json.dump(note, f)
    lab.say("ok", f"{note['name']}: noted {note['version']}, {len(note['models'])} model file(s), "
                  f"loaded: {note['loaded'] or 'none'}; restart the machine now")


def check(lab, path):
    import lab_update
    try:
        with open(path) as f:
            note = json.load(f)
    except (OSError, ValueError):
        lab.fail(f"no note from before the restart in {path}: run the reboot (Windows) or prereboot (macOS) stage first")
        return
    try:
        os.remove(path)
    except OSError:
        pass
    name = note.get("name")
    boot = boot_time()
    if boot is None:
        lab.say("warn", "could not read this machine's boot time")
    elif boot < note["saved"]:
        lab.fail(f"this machine has not restarted since the note was taken "
                 f"({time.ctime(note['saved'])}; last boot {time.ctime(boot)})")
        return
    else:
        lab.say("ok", f"machine restarted at {time.ctime(boot)}, {int(boot - note['saved'])} s after the note")
    timeout = int(os.environ.get("OUTPOST_LAB_REBOOT_TIMEOUT", "600") or 600)
    deadline = time.time() + timeout
    n = None
    while time.time() < deadline:
        n = by_id(lab, note["id"])
        if n and n.get("online"):
            break
        time.sleep(5)
    if not n:
        lab.fail(f"{name}: the node ({note['id']}) is no longer listed by the controller")
        return
    if not n.get("online"):
        lab.fail(f"{name}: not back online within {timeout} s of this check starting")
        return
    lab.say("ok", f"{name}: back online by itself, same node id")
    v = (n.get("hello") or {}).get("agent_version")
    if v != note["version"]:
        lab.fail(f"{name}: came back on {v}, was {note['version']} before the restart")
    else:
        lab.say("ok", f"{name}: same version {v}")
    before = {"version": note["version"], "models": set(note["models"]), "loaded": note["loaded"],
              "settings": note["settings"]}
    lab_update._check_kept(lab, name, before, n)


def main():
    if len(sys.argv) != 3 or sys.argv[1] not in ("save", "check"):
        print(__doc__, file=sys.stderr)
        return 2
    import lab_smoke as lab
    lab.pin_certificate()
    if sys.argv[1] == "save":
        save(lab, sys.argv[2])
    else:
        check(lab, sys.argv[2])
    lab.report()
    return 0


if __name__ == "__main__":
    sys.exit(main())
