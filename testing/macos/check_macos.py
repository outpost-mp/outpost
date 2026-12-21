#!/usr/bin/env python3
"""macOS node check, run by .gitea/workflows/lab-macos.yml on the macOS lab runner (testing/LAB.md, "macOS lab runner").

It looks at the Outpost node installed on the same Mac and changes nothing. It runs as the runner's own standard
account (scripts/lab-runner-setup-macos.sh), so it reads only what any account can:

  this Mac   the node's LaunchDaemon is installed and running, the installed binary's version, Apple GPU and Metal,
             system sleep is off, and the runner account is not an admin and cannot read other people's Documents
  boot       when the node's service started compared with the Mac's last boot: right after boot means the LaunchDaemon
             came back by itself after a restart (with OUTPOST_MAC_REBOOT_CHECK=1, set by the afterreboot stage, a node
             that did not start at boot is a failure)
  controller (when OUTPOST_LAB_URL and OUTPOST_LAB_TOKEN are set) this Mac's node is online with the same version,
             reports darwin and this CPU, its Metal build did not fail, it lists a GPU, and its node log has no
             Local Network block

Environment: the same as testing/lab_smoke.py (OUTPOST_LAB_URL, OUTPOST_LAB_TOKEN, OUTPOST_LAB_FINGERPRINT), plus
  OUTPOST_MAC_NODE   the node's name in Outpost (default: the node whose hostname is this Mac's)
Exit code 0 when every check passed, 1 otherwise. Only the Python standard library is used, and it must run on
Python 3.9: the workflow uses Apple's /usr/bin/python3 from the Command Line Tools.
"""
import os
import platform
import re
import socket
import subprocess
import sys
import time

LABEL = "io.outpost.node"
PLIST = f"/Library/LaunchDaemons/{LABEL}.plist"
BINARY = "/usr/local/bin/outpost"

failures = []


def say(level, text):
    print(f"[{level}] {text}", flush=True)


def fail(text):
    failures.append(text)
    say("FAIL", text)


def run(*cmd, timeout=60):
    try:
        p = subprocess.run(cmd, capture_output=True, text=True, timeout=timeout)
        return p.returncode, (p.stdout or "") + (p.stderr or "")
    except (OSError, subprocess.TimeoutExpired) as e:
        return -1, str(e)


def check_local():
    if platform.system() != "Darwin":
        fail(f"this is {platform.system()}, not macOS")
        return ""
    say("info", f"macOS {platform.mac_ver()[0]} on {platform.machine()}")

    if os.path.exists(PLIST):
        say("ok", f"node LaunchDaemon installed ({PLIST})")
    else:
        fail(f"no {PLIST}: the node is not installed as a system service here (sudo outpost install node)")

    code, out = run("launchctl", "print", f"system/{LABEL}")
    if code == 0 and "state = running" in out:
        say("ok", "launchd says the node service is running")
    elif code == 0:
        m = re.search(r"state = (\S+)", out)
        fail(f"node service is loaded but {m.group(0) if m else 'not running'}")
    else:
        say("warn", "launchctl print needs more rights here; using the process list instead")

    code, out = run("ps", "-axo", "user=,args=")
    procs = [l for l in out.splitlines() if re.search(r"/outpost[^/ ]*\s+node\b", l)]
    if procs:
        say("ok", f"node process running as {procs[0].split()[0]}")
    else:
        fail("no 'outpost node' process is running")

    version = ""
    code, out = run(BINARY, "version")
    if code == 0:
        m = re.search(r"\d+\.\d+\.\d+\S*", out)
        version = m.group(0) if m else ""
        say("ok", f"{BINARY} is {version or out.strip()[:60]}")
    else:
        fail(f"{BINARY} version failed: {out.strip()[:200]}")

    code, out = run("system_profiler", "SPDisplaysDataType", timeout=120)
    gpu = re.search(r"Chipset Model:\s*(.+)", out)
    metal = re.search(r"Metal(?: Support| Family)?:\s*(.+)", out)
    if gpu and metal:
        say("ok", f"GPU {gpu.group(1).strip()}, Metal {metal.group(1).strip()}")
    elif gpu:
        say("warn", f"GPU {gpu.group(1).strip()} but system_profiler shows no Metal support")
    else:
        say("warn", "system_profiler lists no GPU")

    code, out = run("pmset", "-g")
    m = re.search(r"(?m)^\s*sleep\s+(\d+)", out)
    if m and m.group(1) == "0":
        say("ok", "system sleep is off")
    elif m:
        say("warn", f"this Mac sleeps after {m.group(1)} minutes; nightly runs and the node go away while it sleeps")

    code, out = run("id", "-Gn")
    if "admin" in out.split():
        fail("the runner runs as an administrator; it should be its own standard account (scripts/lab-runner-setup-macos.sh)")
    else:
        say("ok", f"runner account {os.environ.get('USER') or os.getuid()} is not an administrator")
    me = os.path.realpath(os.path.expanduser("~"))
    try:
        homes = [os.path.join("/Users", h) for h in os.listdir("/Users")]
    except OSError:
        homes = []
    for h in sorted(homes):
        if os.path.realpath(h) == me or os.path.basename(h) in ("Shared", "Guest") or os.path.basename(h).startswith("."):
            continue
        docs = os.path.join(h, "Documents")
        try:
            os.listdir(docs)
            fail(f"the runner account can read {docs}; lock it (chmod 700) so jobs cannot see what is inside")
        except FileNotFoundError:
            pass
        except OSError:
            say("ok", f"cannot read {docs}")
    return version


def check_boot():
    """Did the node's service start by itself at the last boot? The launcher process keeps running across agent
    updates, so the oldest 'outpost node' process is the one launchd started."""
    strict = os.environ.get("OUTPOST_MAC_REBOOT_CHECK") == "1"
    code, out = run("sysctl", "-n", "kern.boottime")
    m = re.search(r"sec\s*=\s*(\d+)", out)
    if not m:
        msg = "could not read the boot time (sysctl kern.boottime)"
        fail(msg) if strict else say("warn", msg)
        return
    boot = int(m.group(1))
    code, out = run("ps", "-axo", "lstart=,args=")
    starts = []
    for line in out.splitlines():
        if not re.search(r"/outpost[^/ ]*\s+node\b", line):
            continue
        try:
            starts.append(time.mktime(time.strptime(" ".join(line.split()[:5]), "%a %b %d %H:%M:%S %Y")))
        except ValueError:
            pass
    if not starts:
        return  # check_local already failed on the missing process
    first = min(starts)
    after = int(first - boot)
    when = time.strftime("%Y-%m-%d %H:%M", time.localtime(boot))
    if after <= 300:
        say("ok", f"node service started {max(after, 0)} s after the last boot ({when}): it came back by itself")
    elif strict:
        fail(f"node service started {after} s after the last boot ({when}), not at boot; it did not come back by itself "
             "after the restart (or was restarted by hand since)")
    else:
        say("info", f"node service started {after // 60} min after the last boot ({when}), so this run says nothing "
                    "about reboot survival (restart the Mac and run the afterreboot stage for that)")


def node_matches(n, want):
    h = n.get("hello") or {}
    if want:
        return n.get("name") == want
    host = socket.gethostname().split(".")[0].lower()
    return (h.get("hostname") or "").split(".")[0].lower() == host


def check_controller(local_version):
    if not os.environ.get("OUTPOST_LAB_URL") or not os.environ.get("OUTPOST_LAB_TOKEN"):
        say("info", "OUTPOST_LAB_URL or OUTPOST_LAB_TOKEN not set: controller checks skipped")
        return
    here = os.path.dirname(os.path.abspath(__file__))
    sys.path.insert(0, os.path.dirname(here))
    import lab_smoke as lab
    import lab_features
    lab.pin_certificate()
    st = lab.check_state()
    want = os.environ.get("OUTPOST_MAC_NODE", "").strip()
    mine = [n for n in (st.get("nodes") or []) if node_matches(n, want)]
    failures.extend(lab.failures)
    if not mine:
        fail(f"no node named {want!r}" if want else
             "no node in the controller has this Mac's hostname; set OUTPOST_MAC_NODE to its name in Outpost")
        return
    n = mine[0]
    name, h = n.get("name"), n.get("hello") or {}
    if not n.get("online"):
        fail(f"{name}: offline in the controller")
        return
    say("ok", f"{name}: online in the controller")
    if h.get("os") != "darwin":
        fail(f"{name}: controller says os {h.get('os')!r}, expected darwin")
    want_arch = {"arm64": "arm64", "x86_64": "amd64"}.get(platform.machine(), platform.machine())
    if h.get("arch") != want_arch:
        fail(f"{name}: controller says arch {h.get('arch')!r}, this Mac is {want_arch}")
    v = h.get("agent_version") or ""
    if local_version and v and not (v == local_version or v.startswith(local_version) or local_version.startswith(v)):
        say("warn", f"{name}: running {v} but {BINARY} is {local_version} (an update not yet restarted, or a newer copy in agent/)")
    else:
        say("ok", f"{name}: agent {v}")
    if h.get("metal_failed"):
        fail(f"{name}: the Metal build did not start, so it runs on the CPU: {h.get('metal_failed')}")
    gpus = h.get("gpus") or []
    if gpus:
        listed = ", ".join("%s (%s)" % (g.get("name") or "?", g.get("backend") or "no backend") for g in gpus)
        say("ok", f"{name}: GPU {listed}")
    elif want_arch == "arm64":
        fail(f"{name}: no GPU reported on Apple Silicon")
    rt = h.get("runtime") or {}
    if rt:
        say("info", f"{name}: llama.cpp runtime {rt.get('build')} {rt.get('variant')}")
    if rt and want_arch == "arm64" and "metal" not in (rt.get("variant") or "").lower() and "arm64" not in (rt.get("variant") or "").lower():
        say("warn", f"{name}: llama.cpp variant {rt.get('variant')!r} does not look like the Apple Silicon (Metal) build")
    text = lab_features._log(lab, n)
    if text is None:
        fail(f"{name}: could not read its node log through the controller")
    elif lab_features.LNP_MARK in text:
        fail(f"{name}: node log says macOS is blocking the local network (System Settings > Privacy & Security > Local Network)")
    else:
        say("ok", f"{name}: node log has no Local Network block")


def main():
    version = check_local()
    if platform.system() == "Darwin":
        check_boot()
    check_controller(version)
    print()
    if failures:
        print(f"{len(failures)} check(s) failed:")
        for f in dict.fromkeys(failures):
            print("  - " + f)
        return 1
    print("All macOS node checks passed.")
    return 0


if __name__ == "__main__":
    sys.exit(main())
