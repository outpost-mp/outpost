---
title: Reboot survival and clean install on the Windows and macOS lab runners
status: Built (this PR); not yet run on either runner
size: M
stages: update
manual: The reboot and clean-install stages run only on the Gitea Windows and macOS runners that are also lab nodes (.gitea/workflows/lab-windows.yml, lab-macos.yml); proved by the first runs there
---
(2026-12-21, Mark: "do 1-4", item 3: test updates, reboots and clean installs on the Gitea Windows and Mac runners.) The `update` stage already existed on both runners; this adds the rest.

**Windows** (`.gitea/workflows/lab-windows.yml`, by hand only, snapshot the VM first): `reboot` notes this node through the controller (`testing/lab_reboot.py save`) and restarts Windows 60 s after the job ends (`check-windows.ps1 -Reboot`); `afterreboot`, run once Windows is back, checks that it really restarted, that the service came back before anyone signed in (`check-windows.ps1 -AfterReboot`) and that the same node id is online on the same version with its model files, settings and loaded model (`testing/lab_reboot.py check`). Two runs, because the runner goes down with the restart. `install` (`testing/lab_install.py`) uninstalls the node (service and firewall rule must go), moves `C:\ProgramData\outpost` aside and drops the Defender exclusion, runs the controller's own one-paste Windows command unchanged, checks the fresh node joins on the release version with service, firewall rule and Defender exclusion, runs `check-windows.ps1 -NoPrompts` on it, and then always puts the original folder and node back (reinstall from the kept `outpost.exe` without a join code, firewall remote addresses as they were) and deletes the fresh node from the controller.

**macOS** (`.gitea/workflows/lab-macos.yml`): the runner is a standard account on purpose and cannot restart the Mac or install as root. `prereboot` notes the node, a person restarts the Mac, `afterreboot` checks as above with `check_macos.py` failing unless the node's LaunchDaemon started at boot. The nightly node check now also reports whether the node started at the last boot, so any restart of the Mac (macOS update, power cut) is checked the next night. A clean install on the Mac stays a hand test.

Untested: both workflows and scripts have only been through Python and YAML parsers on Linux; the Windows clean-install path (uninstall as SYSTEM, the paste run as SYSTEM, restore) and Gitea picking up the afterreboot run after a restart have not run on a real runner. Not covered: tray, per-user (`--no-service`) node, Mac clean install.
