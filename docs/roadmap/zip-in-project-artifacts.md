---
title: Project chats open zip files
status: Built (this PR); untested on the real cluster and with a real model
size: S
manual: Unit tests read, search and list real zip and tar.gz files; whether a given local model picks the tool up needs a try on the cluster.
---
A project chat opens a `.zip` or `.tar` archive in the project's Artifacts with `read_artifact`, without running code and without unpacking to disk: list, read one file (`entry`), search (`search`). Links are left out and what one call unpacks is bounded (`cmd/outpost/archive_read.go`). Tool limits per answer are unchanged (12 calls), so a large repository takes several messages. The model is also told where the Run code switch really is (`setting_offers.go`), after one named places that do not exist.
