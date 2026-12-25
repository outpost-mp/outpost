#!/usr/bin/env python3
"""Clean-install check on the Windows lab runner (stage install of .gitea/workflows/lab-windows.yml).

It CHANGES the machine it runs on, which must be a Windows node of the lab controller, so snapshot the VM first.
It installs Outpost on this PC the way a new user does, as if Outpost had never been here, and then puts the
original node back:

  1. notes this node (id, version, model files, settings) and waits until the controller moves no files
  2. makes a join code through the controller API and checks the controller holds a windows-amd64 release
  3. `outpost.exe uninstall node`: the service and the firewall rule must be gone, and the node offline
  4. moves C:\\ProgramData\\outpost aside to C:\\ProgramData\\outpost.lab-keep (models and node.json included) and
     removes the Defender exclusion, so the PC looks like one Outpost never touched
  4b. plants the folder: a throwaway standard local account makes C:\\ProgramData\\outpost before the install,
     owns it, gives itself full control of everything in it, and leaves a file named like a newer agent program
     and a tray-sid file naming itself (check-windows.ps1 -PlantFolder; OUTPOST_LAB_INSTALL_PLANT=0 skips this)
  5. runs the controller's own one-paste Windows command (curl_win from the Add node dialog), unchanged
  6. checks the result: a NEW node with this computer's name joins and comes online on the controller's version,
     the service runs, the firewall rule and Defender exclusion are back, and testing/windows/check-windows.ps1
     -NoPrompts passes on the fresh install; after 4b it runs with -PlantedFolder, which also checks that the
     planted program, rule and ownership are gone, tests the folder lock as that same account, and removes it
  6b. removes the fresh install and installs per user: a throwaway standard account runs the same release with
     `install node --no-service` (check-windows.ps1 -PerUserInstall), the node must run and connect as that account,
     a second standard account must be kept out of its folder, and Quit and a new start must work. The tray icon
     itself is not tested: the runner has no desktop. OUTPOST_LAB_INSTALL_PERUSER=0 skips this
  7. always, even after a failure: uninstalls the fresh node, deletes the fresh folder, moves the kept folder
     back, runs the kept outpost.exe `install node` (no join code: it reuses node.json), checks the original
     node comes back online with the same version, model files and settings, and deletes the fresh node's
     entry from the controller

If step 7 fails it says what to do by hand; the snapshot is the way back. A folder C:\\ProgramData\\outpost.lab-keep
left from an earlier run stops the stage before it changes anything.

Environment: the same as testing/lab_smoke.py, plus
  OUTPOST_LAB_UPDATE_NODE   this PC's node name in Outpost (default: the computer name)
  OUTPOST_LAB_INSTALL_TIMEOUT  seconds to wait for a node to come online (default 600)
Run it as an administrator (the Windows runner runs jobs as SYSTEM). Only the standard library.
"""
import os
import shutil
import subprocess
import sys
import time
import types

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)

SERVICE = "OutpostNode"
FIREWALL_RULE = "Outpost model sharing"  # internal/platform/firewall.go PeerFirewallRule
PLATFORM = "windows-amd64"

START_MENU = os.path.join(os.environ.get("ProgramData") or r"C:\ProgramData", r"Microsoft\Windows\Start Menu\Programs\Outpost.lnk")


def ps(cmd, timeout=600):
    try:
        p = subprocess.run(["powershell", "-NoProfile", "-NonInteractive", "-Command", cmd],
                           capture_output=True, text=True, timeout=timeout)
        return p.returncode, (p.stdout or "") + (p.stderr or "")
    except (OSError, subprocess.TimeoutExpired) as e:
        return -1, str(e)


def run(args, timeout=600):
    try:
        p = subprocess.run(args, capture_output=True, text=True, timeout=timeout)
        return p.returncode, (p.stdout or "") + (p.stderr or "")
    except (OSError, subprocess.TimeoutExpired) as e:
        return -1, str(e)


def service_state():
    """'missing', or the service's status such as 'Running'."""
    code, out = ps(f"$s = Get-Service -Name '{SERVICE}' -ErrorAction SilentlyContinue; if ($s) {{ $s.Status }} else {{ 'missing' }}", 60)
    return out.strip().splitlines()[-1].strip() if out.strip() else "unknown"


def firewall_rule():
    code, out = run(["netsh", "advfirewall", "firewall", "show", "rule", f"name={FIREWALL_RULE}"], 60)
    return code == 0 and FIREWALL_RULE in out


def firewall_remote():
    """The remote addresses of the firewall rule, sorted and joined, or '' when there is none. A lab node on
    another subnet often has a rule widened by hand (testing/LAB.md), which uninstall deletes with the rest."""
    code, out = ps("Get-NetFirewallRule -DisplayName '%s' -ErrorAction SilentlyContinue | Get-NetFirewallAddressFilter | "
                   "ForEach-Object { $_.RemoteAddress } | Sort-Object -Unique" % FIREWALL_RULE, 120)
    return ",".join(l.strip() for l in out.splitlines() if l.strip()) if code == 0 else ""


def defender_excluded(root):
    """True, False, or None when Defender is not there to ask."""
    code, out = ps("try { $p = Get-MpPreference -ErrorAction Stop; if ($p.ExclusionPath -contains '%s') { 'yes' } else { 'no' } } catch { 'none' }" % root, 120)
    word = out.strip().splitlines()[-1].strip() if out.strip() else "none"
    return {"yes": True, "no": False}.get(word)


def set_defender(root, on):
    verb = "Add-MpPreference" if on else "Remove-MpPreference"
    ps(f"try {{ {verb} -ExclusionPath '{root}' -ErrorAction Stop }} catch {{ }}", 120)


def stop_programs(root):
    """Ends every process started from root (a tray started by the installer holds outpost.exe open)."""
    ps("Get-CimInstance Win32_Process | Where-Object { $_.ExecutablePath -and $_.ExecutablePath.StartsWith('%s\\', "
       "[StringComparison]::OrdinalIgnoreCase) } | ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }" % root, 120)
    time.sleep(3)


def move(src, dst, lab):
    for _ in range(10):
        try:
            os.rename(src, dst)
            return True
        except OSError as e:
            err = e
            time.sleep(3)
    lab.fail(f"could not move {src} to {dst}: {err}")
    return False


def check_script(*args, timeout=900):
    return run(["powershell", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File",
                os.path.join(HERE, "windows", "check-windows.ps1"), "-NoPrompts", *args], timeout)


def plant(lab, root):
    """A standard account makes the Outpost folder its own before the install. True if it did."""
    code, out = check_script("-PlantFolder", timeout=300)
    print(out, flush=True)
    if code == 0:
        lab.say("ok", f"a throwaway standard account made {root} and planted a program and a rule in it")
        return True
    lab.fail("could not plant the folder (see above); going on with a plain clean install")
    check_script("-RemoveProbeAccount", timeout=120)
    if os.path.exists(root):
        shutil.rmtree(root, ignore_errors=True)
    return False


def per_user(lab, root, exe, rel):
    """Installs again, per user (--no-service), as a throwaway standard account. Leaves no Outpost behind."""
    public = root + "-lab-installer"  # every account may read it; the original folder is locked
    known, code, got = None, None, False
    try:
        shutil.rmtree(public, ignore_errors=True)
        os.makedirs(public)
        shutil.copy2(exe, os.path.join(public, "outpost.exe"))  # the release the one-paste command installed
        if not uninstall(lab, exe, "fresh install"):
            return
        stop_programs(root)
        shutil.rmtree(root)
        known = {n.get("id") for n in nodes(lab)}
        status, tok = lab.call("POST", "/api/tokens", {})
        join = (tok or {}).get("token") if status == 200 else None
        if not join:
            lab.fail(f"per-user install: POST /api/tokens returned {status} without a join code")
            return
        os.environ["OUTPOST_LAB_JOIN"] = join  # not on the command line, which lands in logs
        got = True
        code, out = check_script("-PerUserInstall", "-InstallerExe", os.path.join(public, "outpost.exe"))
        print(out.replace(join, "<join code>"), flush=True)
        if code == 0:
            lab.say("ok", "per-user install (--no-service) passed")
        else:
            lab.fail("per-user install (--no-service) failed (see above)")
    except OSError as e:
        lab.fail(f"per-user install: {e}")
    finally:
        os.environ.pop("OUTPOST_LAB_JOIN", None)
        if got:
            check_script("-RemoveProbeAccount", timeout=120)  # for a check that was cut off
            host = os.environ.get("COMPUTERNAME", "").lower()
            mine = [n for n in nodes(lab) if n.get("id") not in known
                    and ((n.get("hello") or {}).get("hostname") or n.get("name") or "").lower().startswith(host)]
            if code == 0 and not mine:
                lab.fail("per-user install: the controller lists no new node from this PC")
            for n in mine:
                v = (n.get("hello") or {}).get("agent_version")
                if v == rel:
                    lab.say("ok", f"the controller saw the per-user node {n['id']} on {v}")
                else:
                    lab.fail(f"the controller saw the per-user node {n['id']} on {v}, expected {rel}")
                status, res = lab.call("DELETE", f"/api/nodes/{n['id']}")
                if status != 200:
                    lab.fail(f"could not remove the per-user node {n['id']} ({status}: {res}); remove it on the Nodes page")
        shutil.rmtree(public, ignore_errors=True)


def nodes(lab):
    code, st = lab.call("GET", "/api/state")
    return (st.get("nodes") or []) if code == 200 and isinstance(st, dict) else []


def wait_node(lab, pred, timeout):
    deadline = time.time() + timeout
    while time.time() < deadline:
        for n in nodes(lab):
            if pred(n):
                return n
        time.sleep(5)
    return None


def uninstall(lab, exe, what):
    code, out = run([exe, "uninstall", "node"], 300)
    if code != 0:
        lab.fail(f"{what}: uninstall node exited {code}: {out.strip()[-300:]}")
        return False
    st = service_state()
    if st == "missing":
        lab.say("ok", f"{what}: uninstall removed the {SERVICE} service")
    else:
        lab.fail(f"{what}: {SERVICE} service still there after uninstall ({st})")
    if firewall_rule():
        lab.fail(f"{what}: firewall rule '{FIREWALL_RULE}' still there after uninstall")
    else:
        lab.say("ok", f"{what}: uninstall removed the firewall rule")
    if os.path.exists(START_MENU):
        if what == "original node":
            # web-UI updates do not replace the installed outpost.exe, so this may be one from before the entry existed
            lab.say("warn", f"{what}: its installed outpost.exe left the Start menu entry behind; removed it here")
            os.remove(START_MENU)
        else:
            lab.fail(f"{what}: the Start menu entry is still there after uninstall")
    return st == "missing"


def original(lab):
    """The node installed on this PC, checked and ready to be taken away for a while; None after a FAIL line."""
    import lab_update
    if os.name != "nt":
        lab.fail("this stage is written for the Windows lab runner only")
        return None
    pd = os.environ.get("ProgramData") or r"C:\ProgramData"
    root = os.path.join(pd, "outpost")
    keep = root + ".lab-keep"
    exe = os.path.join(root, "outpost.exe")
    if os.path.exists(keep):
        lab.fail(f"{keep} is left from an earlier run; put it back by hand first (see testing/LAB.md, Windows lab runner)")
        return None
    if not os.path.exists(os.path.join(root, "node", "node.json")) or not os.path.exists(exe):
        lab.fail(f"no installed node in {root}; install one first (Add node > Windows)")
        return None
    timeout = int(os.environ.get("OUTPOST_LAB_INSTALL_TIMEOUT", "600") or 600)
    name = os.environ.get("OUTPOST_LAB_UPDATE_NODE", "").strip() or os.environ.get("COMPUTERNAME", "")
    old, st = lab_update._node(lab, name)
    if not old:
        lab.fail(f"node '{name}' not found; set OUTPOST_LAB_UPDATE_NODE to this PC's node name")
        return None
    if not old.get("online"):
        lab.fail(f"{name}: offline, so there is nothing to put back afterwards; start it first")
        return None
    if old.get("running_jobs"):
        lab.fail(f"{name}: busy with jobs; try when it is idle")
        return None
    plat, rel = lab_update._release(st, old)
    if plat != PLATFORM or not rel:
        lab.fail(f"{name}: the controller holds no {PLATFORM} release (it has {plat}: {rel}); the install needs one")
        return None
    return types.SimpleNamespace(root=root, keep=keep, exe=exe, timeout=timeout, name=name, old=old, st=st, rel=rel,
                                 before=lab_update._snapshot(old))


def run_stage(lab):
    import lab_update
    o = original(lab)
    if not o:
        return
    root, keep, exe, timeout, name, old, before = o.root, o.keep, o.exe, o.timeout, o.name, o.old, o.before
    # Add node installs the controller's own version, which can be behind the newest release it holds.
    rel = (o.st or {}).get("version") or o.rel
    lab.say("info", f"{name}: {old['id']} on {before['version']}, {len(before['models'])} model file(s); "
                    f"the one-paste install will get {rel}")
    if not lab_update._wait_transfers(lab, lab_update.TRANSFER_WAIT):
        lab.fail("files were still moving, so the node was not removed; try again when the Models page shows none")
        return
    code, tok = lab.call("POST", "/api/tokens", {})
    paste = (tok or {}).get("curl_win") if code == 200 else None
    if not paste:
        lab.fail(f"POST /api/tokens returned {code} without a Windows command")
        return
    excluded = defender_excluded(root)
    remote = firewall_remote()

    removed, moved, fresh_id, planted = False, False, None, False
    try:
        # 3. uninstall
        removed = True  # set before it runs: a failed uninstall may still have taken the service away
        if not uninstall(lab, exe, "original node"):
            return
        if wait_node(lab, lambda n: n.get("id") == old["id"] and not n.get("online"), 120):
            lab.say("ok", f"{name}: offline in the controller after uninstall")
        else:
            lab.say("warn", f"{name}: still online in the controller 2 minutes after uninstall")
        # 4. a PC Outpost never touched
        stop_programs(root)
        if not move(root, keep, lab):
            return
        moved = True
        if excluded:
            set_defender(root, False)
        lab.say("ok", f"moved {root} aside; Defender exclusion {'removed' if excluded else 'was not set'}")
        # 4b. another account on this PC got to the folder first
        if os.environ.get("OUTPOST_LAB_INSTALL_PLANT", "1").strip() != "0":
            planted = plant(lab, root)
        # 5. the one-paste command from Add node, as a person pastes it
        known = {n.get("id") for n in nodes(lab)}
        code, out = ps(paste, 1800)
        tail = "\n".join(l for l in out.strip().splitlines()[-15:])
        lab.say("info", "one-paste install said:\n    " + tail.replace("\n", "\n    "))
        if code != 0:
            lab.fail(f"the one-paste Windows command exited {code}")
        # 6. the fresh install
        host = os.environ.get("COMPUTERNAME", "").lower()
        fresh = wait_node(lab, lambda n: n.get("id") not in known and n.get("online")
                          and ((n.get("hello") or {}).get("hostname") or n.get("name") or "").lower().startswith(host), timeout)
        if not fresh:
            lab.fail(f"no new node from this PC came online within {timeout} s of the one-paste install")
        else:
            fresh_id = fresh.get("id")
            v = (fresh.get("hello") or {}).get("agent_version")
            lab.say("ok", f"fresh install joined as {fresh.get('name')} ({fresh_id})")
            if v == rel:
                lab.say("ok", f"fresh node runs the release {v}")
            else:
                lab.fail(f"fresh node runs {v}, expected the controller's version {rel}")
        st_now = service_state()
        if st_now == "Running":
            lab.say("ok", f"fresh install: {SERVICE} service running")
        else:
            lab.fail(f"fresh install: {SERVICE} service is {st_now}")
        if firewall_rule():
            lab.say("ok", "fresh install: firewall rule added")
        else:
            lab.fail(f"fresh install: no firewall rule '{FIREWALL_RULE}'")
        ex = defender_excluded(root)
        if ex is None:
            lab.say("info", "Defender is not running here; exclusion not checked")
        elif ex:
            lab.say("ok", "fresh install: Defender exclusion added")
        else:
            lab.fail("fresh install: no Defender exclusion for " + root)
        report = os.path.join(os.getcwd(), "windows-report", "clean-install")
        os.makedirs(report, exist_ok=True)
        extra = ["-PlantedFolder"] if planted else []
        what = "check-windows.ps1 -NoPrompts" + (" -PlantedFolder" if planted else "")
        code, out = check_script("-ReportDir", report, *extra)
        print(out, flush=True)
        if code != 0:
            lab.fail(f"{what} failed on the fresh install (see above)")
        else:
            lab.say("ok", f"{what} passed on the fresh install")
        # 6b. the other kind of install, for one person without administrator rights
        if os.environ.get("OUTPOST_LAB_INSTALL_PERUSER", "1").strip() != "0":
            if fresh_id:
                per_user(lab, root, exe, rel)
            else:
                lab.fail("per-user install not tested: the one-paste install did not work")
    finally:
        if planted:  # the check removes the account; this is for a run that stopped before it
            code, out = check_script("-RemoveProbeAccount", timeout=120)
            if code != 0:
                lab.fail("RESTORE: a throwaway account (op-probe-...) is still on this PC; remove it by hand: " + out.strip()[-200:])
        if moved:
            restore(lab, root, keep, exe, excluded, remote, old, before, name, fresh_id, timeout)
        elif removed:  # stopped before the folder was moved: the node's data is where it was, only the service is gone
            reinstall(lab, root, exe, excluded, remote, old, before, name, None, timeout)


def restore(lab, root, keep, exe, excluded, remote, old, before, name, fresh_id, timeout):
    lab.say("info", "putting the original node back")
    if os.path.exists(exe):
        run([exe, "uninstall", "node"], 300)
    stop_programs(root)
    if os.path.exists(root):
        try:
            shutil.rmtree(root)
        except OSError as e:
            lab.fail(f"RESTORE: could not delete the fresh {root}: {e}. By hand: delete it, rename {keep} to {root}, "
                     f"run {exe} install node as administrator, or roll back the snapshot")
            return
    if not move(keep, root, lab):
        lab.fail(f"RESTORE: rename {keep} back to {root} by hand, then run {exe} install node as administrator")
        return
    reinstall(lab, root, exe, excluded, remote, old, before, name, fresh_id, timeout)


def reinstall(lab, root, exe, excluded, remote, old, before, name, fresh_id, timeout):
    """Installs the service again over the original data folder and checks the same node is back."""
    import lab_update
    if excluded:
        set_defender(root, True)
    marker = os.path.join(root, "node", ".start-menu-v1")
    if os.path.exists(marker) and not os.path.exists(START_MENU):
        os.remove(marker)  # the node adds the entry again at its start; an older outpost.exe does not
    code, out = run([exe, "install", "node"], 600)
    if code != 0:
        lab.fail(f"RESTORE: {exe} install node exited {code}: {out.strip()[-300:]}; run it by hand as administrator")
        return
    if remote and firewall_remote() != remote:
        addrs = ",".join("'%s'" % a.replace("'", "") for a in remote.split(","))
        ps("Get-NetFirewallRule -DisplayName '%s' | Set-NetFirewallRule -RemoteAddress %s" % (FIREWALL_RULE, addrs), 120)
        if firewall_remote() == remote:
            lab.say("ok", f"firewall rule's remote addresses put back to {remote}")
        else:
            lab.fail(f"RESTORE: the firewall rule '{FIREWALL_RULE}' allowed {remote} before; set that again by hand")
    n = wait_node(lab, lambda n: n.get("id") == old["id"] and n.get("online"), timeout)
    if not n:
        lab.fail(f"RESTORE: the original node {old['id']} did not come back online within {timeout} s")
        return
    v = (n.get("hello") or {}).get("agent_version")
    if v == before["version"]:
        lab.say("ok", f"{name}: original node back online on {v}")
    else:
        lab.fail(f"{name}: original node came back on {v}, was {before['version']}")
    lab_update._check_kept(lab, name, before, n)
    if fresh_id:
        code, res = lab.call("DELETE", f"/api/nodes/{fresh_id}")
        if code == 200:
            lab.say("ok", f"removed the fresh node {fresh_id} from the controller")
        else:
            lab.fail(f"could not remove the fresh node {fresh_id} ({code}: {res}); remove it on the Nodes page")


def main():
    import lab_smoke as lab
    if os.environ.get("GITHUB_EVENT_NAME", "") not in ("", "workflow_dispatch"):
        print("the install stage changes this machine and never runs on a schedule", file=sys.stderr)
        return 2
    lab.pin_certificate()
    run_stage(lab)
    lab.report()
    return 0


if __name__ == "__main__":
    sys.exit(main())
