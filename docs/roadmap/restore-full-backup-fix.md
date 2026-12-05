---
title: Restoring a full backup works again
status: Built (this PR); not tried with a real controller's backup
size: S
manual: Unit test TestRestoreStagedFullBackup restores a full backup into an empty folder and over an existing one; a restore of a real backup on the lab controller has not been run.
---
The staged restore (safety review S-3) treated every entry under `models/`, `releases/` and `runtime/` as a model folder. A full backup ("with downloads") holds plain files and deeper trees there, so restoring one stopped partway with "not a directory", into an empty folder as well as over an existing controller. The merge now walks whole trees (`internal/store/restore.go`, `mergeInto`): restored files replace the ones on disk, a replaced model record is moved to the before-restore folder like other state, and everything else in those folders stays. When a restore does stop partway, the message now names the folder that holds what was already replaced (`cmd/outpost/backup.go`). Normal backups (without downloads) were not affected.
