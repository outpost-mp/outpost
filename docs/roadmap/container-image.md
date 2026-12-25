---
title: Container image for Docker and Unraid
status: Built (this PR); tried in Docker on Linux in the cloud; untested with graphics cards, on Unraid and in Kubernetes
size: M
manual: testing/container_test.py runs in the workflow "Container image test", nightly and before each image is published
---
One image, `ghcr.io/outpost-mp/outpost`, for the controller and for a node (beta), amd64 and arm64. User page: [containers.md](../containers.md). For machines made by a tool there is [first-boot.md](../first-boot.md) with cloud-init files, instead of a Terraform example.

## Decided by the owner (2026-12-25)

- The controller first; nodes in a container are marked beta.
- In a container the image alone decides the version. Installed copies keep their update and rollback buttons.
- No Helm chart until users ask for one.

## What a container broke, and what was done

- **An older image did nothing.** The program switches at its start to the newest copy in the data folder, and that folder outlives the container. With `OUTPOST_CONTAINER=1`, which the image sets, no copy is kept, started or offered (`container.go`), and the web UI says that the version comes with the image. A newer image copies the small state files before it writes to them, as an update does.
- **A used join code in the command stopped every later start.** The node keeps a hash of the code it joined with (`join_code` in `node.json`) and goes on with its config when it is started with the same one. This holds outside containers too.
- **Memory and processor limits were ignored**, so a node limited to 4 GB on a big machine was given models that the kernel then ended it for. Free and total memory follow the control group's limit (`hw_limits.go`, versions 1 and 2), and llama-server gets as many threads as the container may use.
- **The controller gave out the container's inner address.** In a container it stops without `--advertise` and says why.
- **Each new container looked like another machine** and raised the notice for a moved controller. Containers count as one place; moving from an install into a container still says so.

## The sandbox in a container

Docker's defaults leave Landlock, but no user namespaces: no network of its own for a command, and *strict* closes TCP only. `container/seccomp.json` is Docker's profile plus eight system calls, and gives both. `CAP_SYS_ADMIN` alone does not. Under Docker's AppArmor profile (GitHub's Ubuntu 24.04 machines, amd64 and arm64) `mount` is refused, so only the network is closed off, not local sockets; with `apparmor=unconfined` that is no better there. Programs as connectors need a cgroup of a systemd service and stay off.

## Publishing

`.github/workflows/container.yml` runs after "Build binaries" on main. It takes the release's programs, checks them against the release key, builds on a machine of each type, runs the test, and only then pushes. It is apart from `build.yml`, so a broken image never holds up a release, and it never sees the signing key.

## Not done

- No signature or attestation on the image itself.
- The processor load shown for a node is the machine's, not the container's.
- No template in Unraid's Community Applications.
