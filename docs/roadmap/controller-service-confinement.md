---
title: Linux controller service runs confined
status: Built (this PR); checked in a systemd container: start, built-in node, command job, scheduled backup; not run on the real controller
size: S
release: 1.0
manual: Go test of the unit text (install_unit_test.go) plus a hand run in an Ubuntu 24.04 systemd container
---
(2026-12-05 full review P2-17) The controller's systemd unit now sets NoNewPrivileges, ProtectSystem=full, ProtectHome=read-only, PrivateTmp, ProtectKernelTunables, ProtectControlGroups, RestrictSUIDSGID and LockPersonality, plus ReadWritePaths for the data folder. The review proposed ProtectSystem=strict; full was chosen so a backup folder on a mounted share (`/mnt`) keeps working, and a backup folder under `/home` needs a drop-in (documented in install.md). PrivateDevices and ProtectKernelModules are left out for the built-in node's GPU. Known cost: the one-click Chromium libraries install (apt) on the built-in node fails because /usr is read-only; use the manual command it shows. Existing installs keep their old unit until the install command is run again. The controller still runs as root; a dedicated account is a separate plan.
