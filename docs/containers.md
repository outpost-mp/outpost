# Outpost in Docker, Compose and Unraid

Part of the [Outpost user guide](USER-GUIDE.md). One image, `ghcr.io/outpost-mp/outpost`, runs the controller or a node, on 64-bit Intel/AMD and Arm. It is meant for machines where everything runs in containers already, such as an Unraid server or a NAS. On an ordinary Linux machine the [usual install](install.md) is simpler: it updates from the web UI and needs none of the settings below.

**The controller** in a container does what the installed one does. **A node in a container is beta**: joining, limits, commands and the sandbox are tested on every release, models on graphics cards inside a container are not. See [what is untested](#what-is-untested).

## The controller

Put the address or name of the machine that runs Docker in place of `192.0.2.10`:

```bash
docker run -d --name outpost --restart unless-stopped -p 8443:8443 -v outpost-controller:/var/lib/outpost \
  ghcr.io/outpost-mp/outpost:latest controller --advertise https://192.0.2.10:8443
```

Then open `https://192.0.2.10:8443` and choose the admin password.

- **Do that right away.** Whoever opens the page first chooses the password. An ordinary install accepts only visitors from the local network for that step; Docker can make every visitor look like one, so do not open the port to the internet before the password is set.
- **`--advertise` is needed.** It is the address in every join code, and a container cannot see the address of its machine. Without it the controller stops and says so. If you publish another port (`-p 9443:8443`), name that one: `--advertise https://192.0.2.10:9443`.
- **Everything is in the volume** at `/var/lib/outpost`: accounts, chats, projects, settings, the certificate, models. Lose it and the nodes no longer know this controller. [Backups](operations.md) work as usual; a backup folder needs a volume of its own (`-v /mnt/backup:/backup`). [Restoring one](#commands-in-the-container) takes a command.
- Settings an ordinary install has in its service go after `controller`, for example `--setup-allow-from 203.0.113.0/24`.

## A node

On the **Nodes** page click **Add node** and copy the code: the long text after `--join` in the Linux command.

```bash
docker run -d --name outpost-node --restart unless-stopped -p 8444:8444 -v outpost-node:/var/lib/outpost \
  ghcr.io/outpost-mp/outpost:latest node --name docker-node --join CODE
```

- **The code can stay in the command.** It works once; after that the node uses what it got for it, which is in the volume. To move the node to another controller, start it with a new code.
- **Port 8444 has to keep its number.** Other nodes copy models from this one, and borrow its memory in a [pool](cluster.md), at the address the controller sees and port 8444. If the controller runs on the same machine it sees the container's inner address, which other machines cannot reach: use `--network host` instead of `-p` for a node that shares models or pools with other machines. A container network that gives the node its own address on your network (macvlan, or `br0` on Unraid) works too.
- **`--name`** is what the Nodes page shows; without it that is the container's random id.
- **Limits count.** With `--memory 16g --cpus 8` the node reports 16 GB and 8 processors, and Outpost picks models that fit. The processor load on the Nodes page is still that of the whole machine.
- **A removed node** (Nodes page, Remove) stops. With `--restart unless-stopped` Docker keeps starting it and its log keeps saying that it was removed: remove the container too.

### Graphics cards

- **AMD and Intel:** add `--device /dev/dri`. The drivers are in the image.
- **NVIDIA:** install the [NVIDIA Container Toolkit](https://docs.nvidia.com/datacenter/cloud-native/container-toolkit/latest/install-guide.html) on the machine and add `--gpus all`. The card is used through Vulkan, as in an ordinary Linux install; the image asks the toolkit for that part of the driver.

If the Nodes page says that a card was found without a driver, the container does not have it: see `docker exec outpost-node outpost hwinfo`.

### Commands on the node

A node runs commands only after you allow it on the Nodes page, as always. Three things are different in a container:

- **The sandbox needs one more option** to give a command its own network and its own view of the files. Docker blocks the system calls for that. Download the list with `curl -fsSLO https://raw.githubusercontent.com/outpost-mp/outpost/main/container/seccomp.json` and add `--security-opt seccomp=seccomp.json` to the `docker run` line, started from the same folder. It is Docker's own list with nine more calls ([what it holds](../container/seccomp.json)). Without it commands are still confined to their folders, and with the network off they still cannot open connections of any kind (32-bit programs get no sockets at all there), but local sockets are not closed.
- **On Ubuntu and Debian** Docker also puts containers under AppArmor. There, with the option above, a command gets a network of its own, but still sees the local sockets inside the container. Switching AppArmor off for the container did not help on Ubuntu 24.04. A node's details list what its sandbox really enforces: `netns` is the network, `sockets` the rest.
- **What you install by hand is gone** with the next image. Tools that Outpost installs itself (Go, Node.js, `uv`) go to the volume and stay.

[Connectors that are programs](chat-and-api.md#programs-as-connectors) do not run on a node in a container. Do not use `--privileged` or mount `/var/run/docker.sock` to get there: a command that breaks out of the sandbox would then own the machine.

## Updating and going back

**The image decides the version.** The web UI shows when a newer version is out, but has no Update or Roll back button for a machine in a container, and *Update everything* and automatic updates leave it out.

```bash
docker pull ghcr.io/outpost-mp/outpost:latest
docker rm -f outpost        # the data is in the volume
docker run …                # the same command as before
```

With Compose: `docker compose pull && docker compose up -d`. Update nodes first and the controller last, as Outpost does by itself elsewhere; a short time on two versions does no harm.

To stay on one version, or to go back, name it, without a `v`: `ghcr.io/outpost-mp/outpost:1.6.0`. Every stable release from 1.6.0 on has an image. Older releases and branch builds have none: Docker then says `manifest unknown`. When a newer image starts on older data, the controller first copies its settings, accounts and node list to `agent/state-before-<version>` in its data folder. If a newer version changed how data is stored, an older image refuses to start and says which files to put back.

Restarting the controller cuts off downloads and copies that are running, so look at the Nodes and Models pages first. The hold that protects them elsewhere cannot work when Docker stops the container.

## Compose

[`container/compose.yaml`](../container/compose.yaml) has a controller and a node, with the graphics card and sandbox lines to uncomment.

1. In an empty folder: `curl -fsSLO https://raw.githubusercontent.com/outpost-mp/outpost/main/container/compose.yaml`
2. In the file, put the address or name of this machine in place of `192.0.2.10`.
3. `docker compose up -d controller`, then open `https://ADDRESS:8443` and choose the admin password.
4. For a node on the same machine, copy the code from **Add node** and run `OUTPOST_JOIN=CODE docker compose up -d node`. Later starts need no code.

## Unraid

Add a container (Docker tab, **Add Container**) with these fields. There is no template in Community Applications.

| Field | Controller | Node |
| --- | --- | --- |
| Repository | `ghcr.io/outpost-mp/outpost:latest` | the same |
| Network type | Bridge | Host, or `br0` with an address of its own |
| Post Arguments | `controller --advertise https://TOWER-ADDRESS:8443` | `node --name tower --join CODE` |
| Port | 8443 to 8443 | none with Host |
| Path | `/var/lib/outpost` to `/mnt/user/appdata/outpost` | `/var/lib/outpost` to `/mnt/user/appdata/outpost-node` |
| Extra Parameters | | AMD or Intel: `--device /dev/dri`. NVIDIA: `--runtime=nvidia`, and a variable `NVIDIA_VISIBLE_DEVICES` = `all` |

*Post Arguments* shows with **Advanced View** on. Models are big: give the node's path a disk with room. Unraid's **Update** for a container pulls the new image and starts it with the same settings, which is all an Outpost update needs.

## Not as root

The container runs as root by default, which with Docker's limits is much less than root on the machine. To run it as another account add `--user 1000:1000` before the image's name. A new named volume then works as is. A folder of the machine must belong to that account (`sudo chown -R 1000:1000 FOLDER`), and so must a volume that was used as root before; otherwise the log says *permission denied*. Use the same `--user` when you restore a backup.

## Kubernetes

There is no Helm chart. The image keeps the rules a cluster expects: all state is in one volume, the version is the image's, the join code can stay in the arguments, and limits are respected. For the controller use one replica with the *Recreate* strategy, because two controllers must never use the same data. It has not been tried.

## Commands in the container

```bash
docker logs -f outpost
docker exec -it outpost outpost reset-password && docker restart outpost
docker exec outpost-node outpost doctor
```

Restoring a backup (`backup.opb` in the current folder) into an empty volume, before the controller is started there:

```bash
docker run -it --rm -v outpost-controller:/var/lib/outpost -v "$PWD:/in:ro" ghcr.io/outpost-mp/outpost:latest \
  install controller --restore /in/backup.opb --no-service
```

It asks for the backup's passphrase. Then start the controller with the usual command.

Moving an installed controller into a container: stop it for good (`sudo systemctl disable --now outpost-controller`), copy `/var/lib/outpost/controller` into the volume as `controller`, and start the container with the old `--advertise` address. [Moving the controller](moving.md) has the rest.

## Removing it

First remove the node on the **Nodes** page, so that it does not stay in the list. Then, for the containers above:

```bash
docker rm -f outpost-node && docker volume rm outpost-node
docker rm -f outpost && docker volume rm outpost-controller   # deletes all chats, projects, accounts and settings for good
```

With Compose: `docker compose down` keeps the data, `docker compose down -v` deletes it.

## What is in the image

Debian 13 (slim) with git, the Vulkan loader, Mesa's drivers and `tini`, about 170 MB to download, and the signed Linux program of the release, checked against its signature when the image is built. The Debian packages keep their own licences; their source is available from Debian.

## What is untested

Models on a graphics card inside a container, Unraid, Kubernetes, Podman, a pool between containers on several machines, and a real Arm board.
