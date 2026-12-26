---
title: Model file names and read-only folders checked more strictly
status: Built (this PR); tested on one Linux machine, untested on the real cluster and in a container
size: M
manual: Covered by unit tests in cmd/outpost (model_file_paths_test.go) and internal/sandbox (root_linux_test.go); no lab check yet
---
Two hardening fixes from the December 2026 security read.

- **Model file names.** The file names of a model are checked in one place (`modelFileInside`, `cmd/outpost/nodemsg_clean.go`) when a node reports its models, when a model found on a node is added to the library, when saved model records are loaded and when a file is sent to a node. A model whose list does not pass is left out, or stays listed as failed so it can be removed.
- **Read-only folders in the command sandbox.** In the private file tree the folders a command may only read are now read-only mounts (`readOnlyMounts`, `internal/sandbox/root_linux.go`), so the mode and times of their files stay as they are; a writable folder inside one is shown again on top. The node reports the layer *readonly* when it can do this. In every sandbox mode the setuid and setgid bits cannot be set on a file or folder (`internal/sandbox/modebits_linux.go`); `openat2` and `io_uring` answer "not there" to sandboxed commands, as Docker's default does for `io_uring`. The helper that builds the tree refuses to run outside a mount namespace of its own. `container/seccomp.json` allows one more call (`mount_setattr`); without it the older one-mount-at-a-time way is used.

Untested: arm64, 32-bit programs, kernels before 5.12, Docker with and without the profile, the real cluster.
