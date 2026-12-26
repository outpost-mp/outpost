# Container image

How to run Outpost in Docker or on Unraid is in [docs/containers.md](../docs/containers.md). This folder holds:

- `Dockerfile`: one image for the controller and for a node. `.github/workflows/container.yml` builds it from the signed programs of a stable release, tries it with `testing/container_test.py` and publishes it as `ghcr.io/outpost-mp/outpost`.
- `compose.yaml`: a controller and a node for Docker Compose.
- `seccomp.json`: the system calls a node's container may use. It is Docker's default profile (from [moby/profiles](https://github.com/moby/profiles), Apache License 2.0) with one entry added at the end: `clone`, `clone3`, `unshare`, `mount`, `umount2`, `pivot_root`, `setns`, `sethostname` and `mount_setattr`, which the command sandbox needs to give each command a network and a file tree of its own.
