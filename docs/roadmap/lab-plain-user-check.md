---
title: Nightly lab check of the plain-user sandbox rule
status: Built (this PR); passes on the local rig, not yet run on the real cluster
size: S
release: 1.0
checks: security.plain-user-render-nodes
manual: Needs an online exec node with OpenSCAD and OUTPOST_LAB_PASSWORD, otherwise it skips; Windows and macOS nodes still need a real machine
---
A new lab tier, **account**, runs on the nightly schedule. `security.plain-user-render-nodes` creates or reuses the test user `lab-test-user`, sets a fresh random password through an invite link (no extra secret: only the existing optional `OUTPOST_LAB_PASSWORD`), signs in as that plain account and checks that the 3D page offers it only the OpenSCAD nodes that confine files or were opened with "everyone's commands" (rows 70 and 73). It disables the user again at the end. The Gitea workflow now defaults to tiers `read,account`.
