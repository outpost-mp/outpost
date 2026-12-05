---
title: Leftover release temp files are removed at start
status: Built (this PR)
size: S
manual: Unit test TestLoadReleasesRemovesLeftoverTempFiles; a real interrupted upload on the lab controller has not been tried.
---
An upload of a binary or a download from GitHub writes a temporary file into `releases/` and removes it when done. A crash or power cut in between left it there for good, and each can be as large as a binary. The controller now removes `.upload-*` and `.github-*` files in `releases/` when it starts (`cmd/outpost/controller_update.go`, `loadReleases`). Partly downloaded model files (`.part`) are kept on purpose: a retry resumes them. From the polish list (B2 item 9).
