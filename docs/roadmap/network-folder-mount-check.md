---
title: No downloads into a network folder that is not mounted
status: Built (this PR); untested on a real NAS, real Windows and real Macs
size: S
release: 1.5
manual: On the lab controller, unmount the download share (`sudo umount /mnt/outpost/<name>`), start a download with Store on controller, and see it fail with the "does not look mounted" message and nothing written under the mount point; mount it again and click Retry.
---
From the 2026-12-17 bug hunt (note N-1, built at the owner's say-so). A share mounted by hand, with no automount, is an empty folder on the controller's own disk when it is not mounted. A download into the *Download here* folder then filled the controller's disk, and the files were hidden under the share once it mounted again.

- Ticking **Download here** writes `.outpost-download-folder` into the folder's root (`shareMarkRoot` in `cmd/outpost/model_share.go`), after the write check that was already there.
- A download into the folder starts only while that file is there (`downloadModel` in `cmd/outpost/controller_models.go`); otherwise the model turns *failed* with a message that names the folder and what to do, and no folder is made.
- A folder that was the download folder before this check gets the file at its next good scan if its root already holds a download of Outpost's (`adoptShareRootMark`). One that holds none fails its first download with the same message; unticking and ticking **Download here** writes the file.
- No new setting and no UI change. Loading and scanning are not affected.

Test: `TestShareDownloadRefusedWhenNotMounted`.

Untested: a real NAS (the mount going away for real), Windows UNC paths, macOS autofs, and the real cluster.
