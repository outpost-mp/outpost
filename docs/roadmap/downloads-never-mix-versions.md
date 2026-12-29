---
title: Resumed downloads never join two versions of a file
status: Built; untested on the real cluster and against real download servers
size: S
manual: Needs a file that is replaced on its server during a download; unit tests cover it (cmd/outpost/download_versions_test.go)
---
A download keeps the ETag (or date) its server named beside the partial file, sends it as `If-Range` when it goes on, and starts again when the answer names another version, also from a server that ignores `If-Range` (`downloadAttempt` in `controller_models.go`, `MarkPartOf` in `internal/store`). The list of old partial files a re-added model must delete first is saved with the model record, so it survives a restart. A new model name that differs from one in the library only in capitals is refused; two that are there already both keep working. Untested: Windows and macOS controllers, and whether any server gives one unchanged file different ETags (it would then start again instead of going on).
