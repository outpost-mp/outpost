---
title: Getting started and troubleshooting guides
status: Built (this PR); checked against the v1.5.9 release (controller install output, first-run setup, joining a node, outpost doctor, install.sh errors) in a Linux container; Windows, macOS and a real multi-machine network untested
size: S
release: 1.5
manual: Documentation only; the doc-drift tests (docs_drift_test.go) check its links, named files and routes
---
(2026-12-21) A new user had to piece the path from nothing to a working cluster together from the README and a 600-line install page that mixed install steps with the full model reference. New `docs/getting-started.md` goes step by step (plan the machines and network, install the controller, first password, setup wizard, add nodes on Linux, Windows and macOS, load a model, first chat, first task, what to do before relying on it) and says what you should see after each step. New `docs/troubleshooting.md` lists where the logs are and the fix for each failure seen on the way (setup refused from a non-LAN address, curl errors from the one-paste command, a node that never connects, Vulkan, downloads, disk, glibc, chat with no model). The model reference (which model fits, the Models page, Pick best, the Load dialog, node-to-node copies) moved unchanged from `install.md` to `docs/models.md`; `install.md` keeps the install options, the wizard and a new "Letting nodes run commands" section. All three new pages are embedded for the about-outpost chat skill.
