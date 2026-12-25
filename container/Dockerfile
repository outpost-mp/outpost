# The Outpost container image: one image for the controller and for a node (docs/containers.md).
# The build folder holds the programs of one release: outpost-linux-amd64 and outpost-linux-arm64.
#   docker build -t outpost -f container/Dockerfile dist/outpost-<version>/bin
#
# The base has no pinned digest on purpose: every release builds the image again and gets Debian's current fixes.
FROM debian:13-slim

# git: projects. libgomp1: llama.cpp. The Vulkan loader with Mesa: AMD and Intel graphics cards; libegl1 and libxext6:
# NVIDIA's own Vulkan driver, which the NVIDIA container toolkit brings in. tini: PID 1, which clears up after programs
# whose parent is gone.
RUN apt-get update \
 && apt-get upgrade -y \
 && apt-get install -y --no-install-recommends ca-certificates git libegl1 libgomp1 libvulkan1 libxext6 mesa-vulkan-drivers tini \
 && rm -rf /var/lib/apt/lists/* \
 && mkdir -m 1777 /var/lib/outpost

ARG TARGETARCH
COPY --chmod=755 outpost-linux-${TARGETARCH} /usr/local/bin/outpost

# OUTPOST_CONTAINER: the image alone decides the version (cmd/outpost/container.go).
# NVIDIA_DRIVER_CAPABILITIES: without "graphics" the toolkit leaves the Vulkan driver out, and models run on the CPU.
ENV OUTPOST_CONTAINER=1 NVIDIA_DRIVER_CAPABILITIES=compute,utility,graphics

EXPOSE 8443 8444
WORKDIR /var/lib/outpost
ENTRYPOINT ["tini", "--", "outpost"]
