---
title: Add node never installs a node newer than its controller
status: Built (this PR); checked with a real branch build against the real releases page on Linux; Windows and macOS installs untested
size: S
release: 1.5
manual: Go tests (controller_addnode_test.go) plus a hand run of a branch-build controller against GitHub
---
A controller on a branch build (1.5.10-dev.288) gave a new node the stable 1.5.10, which is newer. Add node already fetched the release matching the controller, but not when the update channel was a branch; on Stable the unsigned branch build was refused; and in both cases the newest stored program was handed out instead, as it also was in the seconds before the matching one arrived.

Now a new node gets the controller's own version or an older one, never a newer one. For the controller's own system the running program is served. A stored program of the controller's version is kept when a newer one replaces it, since branch builds are deleted from the releases page after a few newer ones. While a branch is followed, the matching branch build is fetched by its tag; on Stable every download must still be signed. When nothing fits, the dialog and the install command say why and what to do. Code: `controller_addnode.go`, `controller_install.go`, `web/dialogs.js`.
