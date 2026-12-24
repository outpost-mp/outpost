---
title: Read of the node code that the reviews skipped
status: Built (this PR); untested on the real cluster, Windows and macOS
size: S
manual: Faults found by reading; unit tests cover them (`hw_follow_test.go`, `node_leave_test.go`, `node_engine_root_test.go`, which needs root and so is skipped on GitHub), no lab check does
---
The design review and the timing review of the node (2026-12-24) named the files they had not read closely. They were
read line by line the same day, about 9,000 lines: the chats' saved caches (`node_kvcache.go`, `kvcrypt.go`,
`node_kvcache_linux.go`, with the controller's half `controller_kvcache.go` for the rules), programs as connectors on the
node (`node_mcp.go`, for timing this time), attached model servers (`node_engine.go`), tuning (`node_tune.go`), the tray
icon and its control server (`tray*.go`, `node_control.go`), the macOS and Windows installs (`install_launchd.go`,
`install_windows.go`) and the hardware files (`hw*.go`).

**Result.** The saved chat caches, the programs as connectors and tuning held up: nothing to fix. Five faults elsewhere:

- **Readings shown on the wrong GPU (Linux).** The controller matches a heartbeat's GPU load, memory and temperature to
  the GPUs of the node's last hello by their place in the list. The hello detects the GPUs each time; the heartbeats read
  a list made once when the node started. An NVIDIA card has no known memory size until `nvidia-smi` answers, which at
  boot can be after the node starts, and the list is ordered and cut by size. So on a machine with an NVIDIA card and AMD
  graphics in the CPU, the card was shown with the readings of the graphics in the CPU until the node restarted, and two
  NVIDIA cards of different sizes swapped theirs. Those readings also decide whether "another program uses the GPU". Now
  every hello that is sent hands its list to the sampler (`statSampler.follow`); one that is only built to read the
  hardware, as a load does, changes nothing, because the controller does not have it.
- **CPU use far below zero for one heartbeat (Linux).** The kernel's count of time spent waiting for a disk can step
  back; the difference was taken as an unsigned number (`cpuBusyPct`).
- **`sudo outpost engine status` read a file with root's rights for the node's account.** The command reads
  `engine.json`, then the key file it names, and sends the key to the address it names. The node's account can write
  that file, and installed nodes run as an ordinary account. The command now gives up root for the node's account first
  (`asNodeAccount`), which also makes its answer the true one: a key file the node cannot read shows as that. The
  account is the owner of the data folder, or else of `node.json` or `engine.json`; the review of this change showed
  that `node.json` alone would not do, because the folder's owner can give any file of root's that name.
- **`sudo outpost repin` left `node.json` root's** on a node that runs as an ordinary account, which then could not
  read its own config at the next start. The guide says to run it without `sudo`, but nothing stopped it. The command
  now gives the file and its second copy the folder's owner (`ownLikeFolder`).
- **Joining another controller left the old cluster's things on the node.** Only a node that is removed was wiped. One
  that joined another controller (the tray's "Join a different controller", or a new join code given to the install
  command) kept the key an admin of the old cluster had typed for an attached server and went on using it, kept the
  sealed chat caches nobody can open any more for up to a month, and after an install also the model and the lending the
  old controller had set up. The node now notes which join its kept things belong to (`joined-as` in its data folder)
  and wipes them at the first start under another id (`leaveOldCluster`); models stay. A node that last ran a
  release without this note has none, so its first join after the update is not covered. The join page and the install
  guide also said the old settings are kept as `node.json.prev`, which stopped being true when that file was found to
  hold the old controller's key.

**Found and left.**

- An admin command on a Linux controller (`sudo outpost share ...`) passes itself on to the newest copy in the
  controller's data folder, and the Models page gives the command with that copy's path. That is root, outside the
  service's confinement, running a file the confined service can write, which the service lockdown rules say must not
  happen. Closing it needs a decision (check the copy's signature first, which branch builds do not have, or keep admin
  commands in the root-owned `/usr/local/bin/outpost` and update that copy too), so it is left for the owner.
- A node rolled back to a release without the `joined-as` note, joined to another controller there and then updated
  again is wiped at that start, although it changed controller a while ago: the note still names the earlier join.
- The wipe after a join runs before the node connects; with many GB of task caches that start takes longer.
- A chat cache file that cannot be read for a moment (a disk error, not damage) is deleted like a damaged one. It is
  only a speed-up, so it was left.
- Windows: graphics in the CPU that have 1 GB or more set aside as their own memory are listed as a GPU beside a real
  card (Linux drops them when a card of 4 GB or more exists). Not changed without a Windows machine to try it on.
- Linux CPU use counts time given to virtual machines twice in the total, so a machine that hosts them reads a little
  low.
- A tuning run's benchmark program is not waited for when the node restarts; it is stopped, and ends within seconds.

**Untested.** The GPU fix on a real machine with two GPUs (the unit test builds the kernel's folders by hand); the
`engine status` change on macOS (the node runs as root there, so nothing changes) and with accounts from a directory
service, where the node's extra groups may not all be found, or on a Mac with a user-owned node folder and an
account in more than 16 groups, where the command would refuse; everything on the real cluster.
