---
title: Reboot survival and clean install on the Windows and macOS lab runners
status: Built; update passed on both runners, clean install and reboot passed on Windows (2026-12-22), Mac restart passed (2026-12-25)
size: M
stages: update
manual: The reboot and clean-install stages run only on the Gitea Windows and macOS runners that are also lab nodes (.gitea/workflows/lab-windows.yml, lab-macos.yml); proved by the first runs there
---
(2026-12-21, Mark: "do 1-4", item 3: test updates, reboots and clean installs on the Gitea Windows and Mac runners.) The `update` stage already existed on both runners; this adds the rest.

**Windows** (`.gitea/workflows/lab-windows.yml`, by hand only, snapshot the VM first): `reboot` notes this node through the controller (`testing/lab_reboot.py save`) and restarts Windows 60 s after the job ends (`check-windows.ps1 -Reboot`); `afterreboot`, run once Windows is back, checks that it really restarted, that the service came back before anyone signed in (`check-windows.ps1 -AfterReboot`) and that the same node id is online on the same version with its model files, settings and loaded model (`testing/lab_reboot.py check`). Two runs, because the runner goes down with the restart. `install` (`testing/lab_install.py`) uninstalls the node (service and firewall rule must go), moves `C:\ProgramData\outpost` aside and drops the Defender exclusion, runs the controller's own one-paste Windows command unchanged, checks the fresh node joins on the release version with service, firewall rule and Defender exclusion, runs `check-windows.ps1 -NoPrompts` on it, and then always puts the original folder and node back (reinstall from the kept `outpost.exe` without a join code, firewall remote addresses as they were) and deletes the fresh node from the controller.

**macOS** (`.gitea/workflows/lab-macos.yml`): the runner is a standard account on purpose and cannot restart the Mac or install as root. `prereboot` notes the node, a person restarts the Mac, `afterreboot` checks as above with `check_macos.py` failing unless the node's LaunchDaemon started at boot. The nightly node check now also reports whether the node started at the last boot, so any restart of the Mac (macOS update, power cut) is checked the next night. A clean install on the Mac stays a hand test.

First runs (2026-12-22, nodes 1.5.9-dev.250 to 1.5.11-dev.300, controller 1.5.10-dev.290): `update` passed on both runners (update, roll back, update again); on Windows `install` passed with the original node put back, and `reboot` then `afterreboot` brought the same node back by itself. Two script faults showed and were fixed after: Windows cuts the computer name to 15 characters, so the default node name was not found (`testing/lab_update.py` now matches the cut name when exactly one node fits), and "started before anyone signed in" counted Windows' own display accounts as a sign-in.

Mac restart (2026-12-25, 1.6.1-dev.556): the node started 6 seconds after the boot, was offline for 36 seconds and loaded its model again, about 1 hour 40 minutes before anyone signed in; version, 4 model files and settings unchanged.

Untested: model files and model reload on Windows (that node has no models). Not covered: tray, per-user (`--no-service`) node, Mac clean install.
