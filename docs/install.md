# Installing and first run

Installing the controller and nodes, the tray icon, the first run and letting nodes run commands. This is the
reference. For a first cluster, follow [Getting started](getting-started.md) instead: it goes step by step from
nothing to a first chat and a first task, and says what you should see after each step. When something does not
work, see [Troubleshooting](troubleshooting.md).

Part of the [Outpost user guide](USER-GUIDE.md).

## Install (starts at boot)

Copy the binary to each machine, then install it as a service. Re-running an install is safe: it
updates the service and keeps existing data and passwords.

To run it in Docker or on Unraid instead, see [Outpost in Docker, Compose and Unraid](containers.md); for machines made by a tool, [Installing at first boot](first-boot.md).

### Before you start

| | Controller (one per cluster) | Node (as many as you like) |
| --- | --- | --- |
| Systems | Linux with systemd, amd64 or arm64. On macOS or Windows it only runs in the foreground (`outpost controller`), with no service. | Linux with systemd (amd64, arm64), Windows (amd64), macOS (Intel or Apple Silicon) |
| Rights | `sudo` | `sudo` on Linux and macOS, an **Administrator** PowerShell on Windows |
| Network | Port **8443** (web UI and nodes), reachable from your browser and every node | Port **8444** to the other machines (models are copied between nodes), and outbound access to the controller |
| Needs | `curl` for the one-paste install | Nothing else; the controller supplies llama.cpp, models and tools |

The installer opens port 8444 on nodes: in ufw or firewalld when one is active, and with a Windows Firewall rule on Windows. It
does **not** open 8443 on the controller: if the controller has a firewall, allow it yourself
(`sudo ufw allow 8443/tcp`). The same goes for 8446 and 8447 if you later install
[Hermes or OpenClaw](integrations.md#hermes-in-outpost). Nodes reach the controller by the address it advertises, so give the
controller a fixed address (a DHCP reservation or a DNS name). Outpost contacts
GitHub and Hugging Face for releases, llama.cpp and models, and Claude, OpenRouter or web search only if you
turn them on.

### How small a machine can be

| RAM | As the controller | As a node (no GPU) | As both (**Use this controller**) |
| --- | --- | --- | --- |
| 512 MB | Yes, for a few people and about a year of chats and tasks | No model fits | No |
| 1 GB | Yes, for years of normal use | Only Qwen2.5-Coder 0.5B, which Outpost does not suggest there; the 0.8B loads and then runs out | No |
| 2 GB | Yes, also with five years of heavy use | Qwen3.5 0.8B | No model is suggested |
| 4 GB | More than enough | Qwen3.5 2B; the 4B loads but leaves almost nothing free | Qwen3.5 0.8B |
| 8 GB | More than enough | Qwen3.5 4B | Qwen3.5 4B |

- **The controller** needs about 32 MB for itself when empty, 128 MB with a year of work and 1 GB with five years of heavy use
  (8,000 chats, 5,000 tasks), plus what the system takes. It hardly uses the processor: half a core is plenty, and a
  tenth still works. A slow SD card shows mostly at the start and in backups: 30 seconds and a minute with a year of work.
- **A node** needs about 10 MB for itself; the model is the rest. More RAM makes bigger models possible, not faster ones: a
  board without a GPU writes slowly, so try a small model first and look at its speed on the Nodes page.
- The system must be 64-bit. A Raspberry Pi 3, 4, 5 or Zero 2 W with 64-bit Raspberry Pi OS is.
- When memory runs out anyway, Linux stops the model server first. The node stays online and says why.

These figures come from a cloud machine held to that much memory, with 150 MB set aside for the system. **No real board has
been tried**, so nothing here says how fast one is.

### Controller

On the controller machine, one paste downloads the latest release, checks it against the published
`SHA256SUMS` and installs it (the command picks the amd64 or arm64 file for the machine):

```bash
A=$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/'); B=https://github.com/outpost-mp/outpost/releases/latest/download; cd ~ && curl -fsSLO $B/outpost-linux-$A && curl -fsSL $B/SHA256SUMS | grep " outpost-linux-$A\$" | sha256sum -c - && sudo chmod +x ~/outpost-linux-$A && sudo ~/outpost-linux-$A install controller
```

Or copy a binary you already have to the machine and install it from your own computer:

```bash
scp outpost-linux-amd64 admin@controller.example.local:~/
ssh -t admin@controller.example.local 'sudo chmod +x ~/outpost-linux-amd64 && sudo ~/outpost-linux-amd64 install controller'
```

The controller's systemd service is confined, so a flaw in something it reads cannot easily become a change to the machine. It still runs as root, but the whole file system is read-only for it except its data folder, `/mnt`, `/media` and a private `/tmp`; it cannot mount, load kernel modules, take over other processes or become another account; and the password hashes (`/etc/shadow`), sudo rules and root's ssh keys are hidden from it. If you back up to a folder anywhere else (for example `/srv/backups` or a folder under `/home`), allow it with `sudo outpost install controller --allow-write /that/folder` (repeat `--allow-write` for more; see operations.md). When the machine runs out of memory and Linux stops the built-in node's model server, the controller keeps running (a controller installed by an older version restarts then; run the install command again to change that). Running the install command again keeps your data, passwords, address, port and allowed folders (give an option again to change it, for example `--advertise ""` to drop the address). A controller installed before the confinement existed rewrites its own unit and restarts once after it is updated from the web UI, unless the unit was edited by hand or has a drop-in (then it says so in the log and leaves it alone), and puts the old unit back by itself if the controller does not stay up under the new one; the old unit is kept beside it as `outpost-controller.service.before-confinement`. Put your own unit changes in a drop-in (`sudo systemctl edit outpost-controller`), not in the unit file. Some containers cannot set the confinement up (an unprivileged Proxmox LXC container without "nesting"): the installer checks first, says so and installs the service unconfined there.

The controller's address is detected automatically (its first LAN IP plus the listen port), so you do not need to type one. If nodes must reach it by a different address (a DNS name, a NAT or a different network), add `--advertise https://HOST:8443`.

A first install sets **no password** and prints or logs none. Open the web UI right away, accept the
self-signed certificate warning and choose your admin password on the "Set up Outpost" screen (8+
characters); you are signed in and that screen never appears again. Whoever opens it first sets the
password, so do it straight after installing. By default only private/LAN addresses (and loopback) are
accepted for this step; to allow others add `--setup-allow-from 203.0.113.0/24,10.0.0.5` (or `any`) to
`install controller` / `controller`. Setup is rate limited and only works while no password exists.

### Nodes

**One paste (easiest).** The controller needs the program for the node's system. Opening **Add node** makes it download all five (a few seconds; the dialog lists any still missing), so a fresh controller needs nothing uploaded. A new node gets the controller's own version, never a newer one, because a node newer than its controller is a pairing nothing tests. When the newest release is newer than the controller, Add node fetches the release that matches the controller instead (kept in a separate folder, so updates still use the newest); for the controller's own system it can always hand out the program it is running. If no matching program can be had, the dialog and the command say so: update the controller first, then add the node. That happens mostly with branch builds, which are deleted from the releases page after a few newer ones, and with a branch build on a controller set to **Stable**, where unsigned builds are not downloaded. With update checks off, or from a private fork, upload the binaries once in **Details** on the **Nodes** page (the update bar) instead. On the
**Nodes** page click **Add node**: the dialog shows a ready-to-paste command with the controller
address and a join code already filled in, for the OS of the browser you are using (the **Linux / macOS** and **Windows** tabs switch). On Linux or macOS run

```bash
curl -fsSk --pinnedpubkey 'sha256//<controller key>' 'https://192.0.2.10:8443/install.sh?t=<code>' | sh
```

and on Windows (the other tab) paste the PowerShell command into an **Administrator PowerShell**
(Windows PowerShell 5.1 with .NET Framework 4.7.1 or later, which Windows 10 1709 and newer have, or PowerShell 7). On Linux and macOS the script works out the platform; both
then download the matching binary from the controller, check its SHA-256 against the uploaded
release and run `install node --join` (using `sudo` on Linux when needed). The connection is pinned
to the controller's own certificate: `-k` only skips the check against public certificate authorities, and
`--pinnedpubkey` refuses any other server. The downloads only
work with an unused, unexpired join code and only from private/LAN addresses (widen with
`--setup-allow-from`). The `curl` line has been used on Linux and an Apple Silicon Mac, and the Windows command on
Windows Server 2022; a desktop Windows PC and Intel Macs are **untested**.

The Windows command runs no script from the web: no `iex`, no `-ExecutionPolicy Bypass`, no
`DownloadString`. Those are what browser add-ons such as uBlock Origin look for to stop "ClickFix"
attacks (a web page that tricks you into pasting a command), and the older Windows command used them,
so copying it showed "uBlock Origin blocked a potential ClickFix attack". If a security add-on still
warns, open **Other ways** in the dialog, click **Download** beside Windows and run the short
`outpost-windows-amd64.exe install node --join` command shown there instead. The same command is
served as a script at `https://CONTROLLER:8443/install.ps1?t=CODE` for anyone who wants to read it first.

**Copying the binary yourself.** Put `outpost-linux-amd64` in the node's home folder (any way you like), then on the **Nodes** page
click **Add node** and paste the one command it gives you. If you type the node's SSH target (for
example `admin@node1.example.local`) it wraps the command in `ssh -t` so you can run it from your own
computer:

```bash
ssh -t admin@node1.example.local 'sudo chmod +x ~/outpost-linux-amd64 && sudo ~/outpost-linux-amd64 install node --join <token>'
```

The node service runs as the user who ran `sudo`, keeps its data in `~/.outpost/node`, and runs jobs
as that user. A machine that already joined becomes a service with `sudo outpost install node`.
The installer runs as root but stays inside that user's home folder and the data folder: if
`~/.outpost` or `~/.outpost/node` is a link that leads out of the home folder (to another disk, say),
it stops, and you pass the real folder with `--data DIR`. A new data folder with a `%` or a `$` in its name is
refused, for a node and for a controller, because systemd reads both as something else. The folder must be the node's own: one that already
holds other files, such as the top of a shared disk, is refused on every system; name a new folder in it instead. A `models`, `work` or `agent` folder that is
a link is left as it is.

**Running the install again** is safe on every system. Without `--data` it keeps the folder the installed node uses, and
on Linux without `--user` the account (it prints both); if that folder is not there, say because its disk is not
connected, it stops before the join code is used. If an install failed after it had joined, paste the same command
again: the machine recognises its own code and goes on. `sudo outpost uninstall node` on Linux also removes the tray icon
from the desktop login and the app menu.

**What a node keeps.** Task results, project files, build artifacts, screenshots and generated pictures
are stored on the controller only. A node runs each job in its own folder under `work/` in its data
folder and deletes it when the job ends. When a job collected a file over 1 MB, the folder stays only
until the controller has fetched that file, which starts as soon as the job ends. The files of **Run command** on
the Nodes page are fetched the same way: the controller keeps those over 1 MB for a day, until it restarts, or until
newer ones need the room (8 GB for all commands together), and you download them from the command's dialog. A cancelled, timed-out or failed-build job's folder is
deleted straight away, and anything left behind (for example after a controller restart) is deleted
after 30 minutes, at node start, or after a minute without the controller. The folder of a command that
is still running is never deleted, however long it runs. The temporary files of a command (`TMPDIR`, on Windows
`TEMP`) are in a folder beside the job's and go with it, with the sandbox on or off. Without the sandbox, as on
Windows and macOS, a program that writes to `/tmp` or your home folder by name still leaves its files there. What stays on a node is
models, llama.cpp and stable-diffusion builds, toolchains Outpost installed, the Outpost binary, its
settings and logs, and the clean package cache described next.

**Build caches and the package cache.** Each task gets its own build cache (`cache/<task>` in the
node's data folder: Go's build and module cache, npm, pip and Cargo), shared by that task's builds,
tests and fix rounds and deleted when the task ends (or after an hour unused, or at node start). A
command run on its own gets a cache that goes when it ends. Before a task's cache is deleted, the
node copies third-party packages it can verify into its **package cache** (`package-store/`), so
later tasks do not download them again:
- **Go modules** whose hashes match Go's public checksum database (sum.golang.org). Later tasks read
  them as a local module source in front of the normal one, and the `go` command checks each module
  again against `go.sum` and the checksum database. Private modules (`GOPRIVATE`, `GONOSUMDB`) are
  never copied and their names are not sent anywhere; with `GOSUMDB` set to anything else, nothing
  from Go is copied. `go get x@latest` still asks the module proxy for the newest version; without the network it is the newest one kept.
- **npm packages** that npm fetched from the public registry (registry.npmjs.org), when the registry
  publishes the same hash for that version to anyone who asks. Private packages, packages from another
  registry or a git address, and anything else in npm's cache are never kept. Each new task's npm cache
  starts as a copy, so `npm ci` with a lockfile installs them without downloading. A command run on its
  own starts with an empty npm cache.

Nothing built from your code (Go's build cache, pip, Cargo or anything else) is kept. The package cache
is capped at 5 GB, oldest files first; its size shows in the node's details (**All settings…**, under Storage), with **clear**
to empty it. This applies with the sandbox off too: commands are then pointed at the task cache instead
of the node user's own cache folders (except Cargo, which keeps using `~/.cargo` with the sandbox off).
Nodes from before this change kept one shared `sandbox-cache/` folder; it is deleted at their first start. So are npm packages that an earlier version kept without asking the registry.

Nodes need nothing else installed. The controller fetches llama.cpp and models once and copies
them to nodes, and the Outpost binary carries the small system library llama.cpp needs that minimal
Linux installs lack (`libgomp`), dropping it next to llama.cpp and stable-diffusion.cpp (images and video) only when the machine is missing it. The same goes for `libatomic`, which Node.js needs.
The one exception is GPU drivers: GPU nodes use llama.cpp's Vulkan build, which needs the system's
Vulkan driver (`sudo apt install libvulkan1 mesa-vulkan-drivers`). The node's details tell you if it is
missing.

**Older Linux (glibc), Jetson and arm64:** llama.cpp's Linux arm64 releases are built on Ubuntu 24.04 and need
glibc 2.38; Ubuntu 22.04 and JetPack 6 on Jetson have glibc 2.35. Nodes report their glibc, and for such a node the controller
uses Outpost's own **compatible build** (CPU only) instead: built from the same llama.cpp release on Ubuntu 22.04 by the
"llama.cpp compatible builds" workflow in Outpost's GitHub repository (weekly, or run by hand). Nothing to configure and no OS upgrade.
A node on an older Outpost that does not report its glibc switches to it after the first `glibc too old` failure. GPU use on such
a node still needs Ubuntu 24.04 or newer. Linux x64 nodes with an old glibc step back to older upstream releases as before.
If the workflow has not published a build yet, the node's details say so and the node keeps the llama.cpp it already had.

**Intel Macs:** llama.cpp stopped publishing builds for Intel Macs after b13171, so the controller installs Outpost's compatible build, made
by the same workflow, on all of them. It needs only AVX, so it also runs on a Mac Pro 2013 or older, and may be slower than an AVX2 build on newer
Intel Macs. One that ran an upstream build moves over at the next model load. An Intel Mac can share a model only with other nodes on compatible builds.

**An update never leaves a node worse off:** a new llama.cpp build is started once as a check before the running one is stopped. If it cannot
be installed or does not run, the node keeps the llama.cpp it had and the load continues with it; the node's details say what failed and what was kept
(pool members are the exception, since they must share one build). The compatible builds have loaded models on a real glibc 2.35 Arm machine and on a 2013 Mac Pro; a node moving from one compatible build to the next has not been seen on real hardware yet.

**Freeing disk space automatically:** when a node is about to receive a model (copied from the controller or downloaded from Hugging Face) and its disk is too small, it deletes stored models to make room instead of failing. It removes models the controller also holds a copy of first, then, only if that is not enough, models it downloaded straight from Hugging Face (they download again when needed); within each group the least recently used goes first (last load or arrival), and it stops as soon as the new model fits with some headroom (the larger of 1 GB and 5%). It never touches the loaded model, the one it reloads after a restart, the one that goes back on the node after a task or a request borrowed it, or one being copied or downloaded, and models the controller does not know are left alone. So is a model that could not be had again right now: one kept in a network folder that does not respond, and in Local-only mode one that would have to come from Hugging Face. If deleting everything eligible would still not make room, nothing is deleted and the error says so (`not enough disk space: need 16.9 GB, have 15.4 GB; ... nothing was deleted`). Each cleanup is written to the node log and shown in the node's details for a day ("Freed 12.0 GB by removing X"). Turn it off under Settings → Nodes → Free disk space. The "need" figure subtracts what a partly downloaded model already has on disk. **Untested** on real nodes, Windows and macOS: covered by unit tests with a simulated disk.

**Storage use and a limit per node.** A node's details (click its row on the Nodes page) show how much disk Outpost uses there; **All settings…** at the bottom of the details opens the **Storage** block, which splits it into models, package cache (the package store and per-task build caches), toolchains and llama.cpp builds, chat caches, and the agent with its logs and config. Job folders are not counted, because they are deleted after each job. The node measures its folders every five minutes and shortly after a model is added or removed. The collapsed list row shows the same figure as a DISK bar next to CPU and RAM: measured against the limit when one is set, otherwise against the disk.

In the same block, type a number of GB in **Limit** to cap what Outpost may use on that node (leave it empty for no limit; the minimum is 1 GB). **When full** says what happens when a model copy or download would go over it: **Remove old models** (the default) deletes stored models by the same rules as the disk-full cleanup above (controller-held copies first, least recently used first, never the loaded model, the one it reloads, or one being copied), only as many as needed, and works even when the Settings option is off; **Refuse download** deletes nothing. If removing every eligible model would still not be enough, nothing is deleted. A refused copy fails with a message that names the model and the sizes (`storage limit reached: X needs 42.5 GB, Outpost already uses 59.7 GB of this node's 60 GB limit ...`), and the node's details show it for a day with **Clean up…** and **Raise limit** buttons and an "At limit" chip. Lowering the limit below current use deletes nothing by itself; it only blocks new model copies until there is room. The limit is checked when a model arrives; package caches, toolchains and llama.cpp builds do not check it (the package store has its own 5 GB cap), so usage can pass the limit slightly. The real free disk space is still checked after the limit. Both checks count what model copies already in progress have still to write, so two copies that start together cannot pass the limit between them. Nodes older than this feature show a note instead of the block. **Untested** on the real cluster, Windows and macOS: covered by unit tests and checked in a browser against the local test rig, whose fake model is only a few hundred KB.

**Cleaning up old models:** the node's **All settings…** window lists the models stored on its disk under Storage, each with a **×** to delete just that one (after a confirmation; models in use have no ×, and the node refuses them anyway). **Clean up…** opens a
list with sizes, everything ticked except the model that is loaded; the button shows how much space
the deletion frees. The node itself always keeps the model that is loaded, the one it reloads after a
restart (autoload), and any model being copied or downloaded right now, whatever the request says.
*Also delete interrupted downloads* removes model folders in which Outpost's own copy or download was cut off. A folder with
model files you copied there by hand is kept (so is, now and then, a download that an older version
of Outpost left between two files: delete that one with its ×, or by hand). Only
folders directly inside the node's `models/` folder are deleted, and symlinks are skipped. Copies on
the controller and on other nodes are untouched, so a node that needs a model again fetches it again.

**Windows:** open an **Administrator** PowerShell (right-click Start, *Terminal (Admin)*), go to the
folder with the exe and run the command from **Add node**:

```powershell
.\outpost-windows-amd64.exe install node --join <token>
```

This installs the **Outpost Node** Windows service: it runs as LocalSystem, starts at boot with no
one signed in, restarts if it stops, and updates and rollbacks from the web UI restart it by
themselves. From a normal (non-admin) PowerShell the install stops before using the join code and
says how to open an admin one, so the same code still works. The installer also adds the Microsoft
Defender exclusion for `C:\ProgramData\outpost` (and prints how to undo it; skip with
`--no-defender-exclusion`). With `--data` in a folder that is not inside one called `outpost` (`D:\ai\node`), `outpost.exe`, the
exclusion and the restriction below apply to that data folder itself. Installs from before 2026-12-25 put `outpost.exe` beside
such a folder, where other accounts may be able to change it: run the install command again as administrator to move it. The tray icon starts when you sign in and talks to the service;
**Quit Outpost** there stops the service (it stays stopped until the next boot), and while it is
stopped the tray shows **Start Outpost**, which starts it again without an admin prompt (the
installer lets signed-in users start and stop this one service). The installer also makes `C:\ProgramData\outpost` writable by SYSTEM and administrators only, because the service runs the newest program in its `agent` folder as SYSTEM; other accounts can list the folder and run `outpost.exe`, and every signed-in account may read what the tray needs (the node folder's file list, the `agent` folder and `control.json`), never `node.json`, which holds the node's key. The tray's control token is in `control.json`, so any local account can pause, quit or re-point the node; on a PC shared with people you do not trust, do not install a node. A node installed earlier gets the same restriction the first time its service starts after an update. Remove it with
`outpost.exe uninstall node` (admin; data and models are kept). That also ends the tray icons, and a node that was
installed with `--no-service`. Running the install again works while the tray icon is open, and if it fails, the node that was
running is started again. *These Windows changes are untested on a real PC.*

`--no-service` installs the old per-user mode instead: a background process with a tray icon that
runs only while you are signed in. Run the install again from an admin PowerShell (without
`--no-service`) to switch an existing per-user node to the service; its `node.json` is kept, so no
join code is needed. Either way, without `--data`, the exe lives in `C:\ProgramData\outpost\outpost.exe` and logs go
to `C:\ProgramData\outpost\node\node.log`.

**Windows Firewall prompts.** Each update runs a new exe (`node\agent\outpost-<version>.exe`), so a
firewall rule tied to one exe path stopped matching and Windows asked "allow this app on public and
private networks" after every update. The installer, when run as administrator, now adds one rule by
port instead: **Outpost model sharing**, inbound TCP 8444, private and domain networks only, local
subnet only, for every Outpost version. A service node also converts a rule from an older install by
itself at start. A per-user install from a non-admin shell cannot add the rule, so the prompts
continue there; run the install command once in an admin PowerShell to stop them. If Windows has the
network marked **Public**, set it to **Private** (Settings, Network, the connection's properties):
the rule deliberately does not apply on public networks. Pool helper ports (pooling, off by default)
still get no rule. *Untested on real Windows.*

**A Windows node on a different subnet than the controller.** The installer's rule only lets the node's own
subnet in, so a controller on another subnet or VLAN (for example controller `192.0.2.10`, node `198.51.100.20`)
gets a timeout on port 8444 and **Check cluster** reports the file-sharing port as failed. Check cluster then shows
a PowerShell command that also allows the controller's address; run it in an **Administrator PowerShell** on that
PC:

```
New-NetFirewallRule -DisplayName 'Outpost model sharing' -Direction Inbound -Action Allow -Protocol TCP -LocalPort 8444 -RemoteAddress LocalSubnet,192.0.2.10 -Profile Private,Domain
```

Use the controller's own address instead of `192.0.2.10`, and add any other subnet that other nodes copy from
this one (comma-separated, such as `198.51.100.0/24`). Use `New-NetFirewallRule` here, not `netsh ... name="..."`:
PowerShell drops the quotes around the rule name, so `netsh` fails without creating the rule. If a rule of that
name already exists, remove it first with `Remove-NetFirewallRule -DisplayName 'Outpost model sharing'`.

*Tried on Windows Server 2022* (the service only). *Untested:* a desktop Windows PC, and whether llama.cpp's Vulkan backend can use the GPU
when run by a service (session 0). If a GPU node shows no GPU after switching, reinstall with
`--no-service`.

**macOS:** run `chmod +x ./outpost-darwin-arm64 && sudo ./outpost-darwin-arm64 install node --join <token>`
(the one-paste `curl ... | sh` command asks for your password too). This installs a system service, a
LaunchDaemon (`/Library/LaunchDaemons/io.outpost.node.plist`), that runs as root, starts at boot without
anyone signed in and restarts if it stops, with the binary in `/usr/local/bin/outpost` and data and logs in
`/Library/Application Support/outpost/node` (`node.log`). It is a system service because macOS 15 and later
block per-user login items (LaunchAgents) from other machines on the local network (Local Network
privacy), and for a command-line program macOS never shows the prompt that would allow it: the node
joined but stayed "never connected", with `no route to host` in its log. System services are exempt.
Running `sudo outpost install node` without `--join` on a Mac set up by Outpost 0.14.13 or older moves
the node's config and models from `~/.outpost/node` into the new folder, keeps the same node in the
controller, and removes the old LaunchAgent. `sudo outpost uninstall node` removes the service and
keeps the data. Because the node runs as root, commands run on it (when **Allow commands** is on for this node) also
run as root. The install, the system service, Metal on the GPU from that service, update and rollback have been tried on an
Apple Silicon Mac; Intel Macs have not. Running `outpost node --join <token>` in a terminal still works. A binary downloaded
in a browser is blocked by Gatekeeper (unsigned); clear it with `xattr -d com.apple.quarantine <file>`. The one-paste
command downloads with `curl`, which sets no quarantine flag, so it needs nothing. A step-by-step hand test is in
`testing/README.md` (macOS hand test).

While the node runs it keeps the Mac from idle-sleeping (it runs `caffeinate -i` tied to the node's own
process, so it stops when the node stops). A sleeping Mac misses heartbeats and drops off the controller.
The display can still sleep, and a MacBook still sleeps when its lid is closed. *Untested on a real Mac.*

If a Mac node still reports `no route to host` (for example one started by hand from a login item), the
menu bar item says "blocked by macOS Local Network setting", the log says what to do, and the node asks
macOS to show its "find devices on local networks" prompt; click **Allow**, or turn on `outpost` under
System Settings > Privacy & Security > Local Network if it is listed.

**Check cluster.** Once nodes are added, **Check cluster** on the Nodes page tests every online node in one go:
a 16-token call to its loaded model, an `echo` command (if commands are on; skipped on the built-in node where no sandbox confines its commands, since it refuses them there), a connection from the controller to
its file-sharing port, free disk on the models folder (warns under 10 GB), its clock against the controller's
(warns past 30 s), its version and its llama.cpp build (a node on a different build from the pinned one, or from the one most nodes run, gets a note). Each problem comes with a sentence on what it breaks and, where there is one,
a command to fix it (for example opening the firewall port or turning on time sync). Offline nodes are listed but
not tested. A node that is paused, on battery or too hot shows that instead of the model call and the command, and one that makes room for a game or is still loading its model shows that instead of the model call. The check changes nothing and only the last run is kept, in memory.

### Checking a machine with `outpost doctor`

On the machine that will be (or already is) a node, `outpost doctor --controller https://192.0.2.10:8443`
checks, in plain words with a fix for each problem: that the data folder is writable and has room, that the
controller's address accepts connections and answers over HTTPS, its certificate fingerprint (add
`--fingerprint SHA256` to compare), the clock against the controller's, that the model-sharing port (8444) is free,
and the CPU, RAM, GPU and Vulkan loader it can see. On a machine that has already joined, `--controller` can be left
out. It only looks at the machine it runs on and changes nothing; after joining, use **Check cluster** on the Nodes
page. Tried on Linux only; the Windows and macOS fixes it suggests are untested.

### Tray icon (desktop machines)

Desktop nodes get a tent icon in the system tray (notification area): **green** while taking work,
**amber** while paused, **gray** while disconnected or stopped. Its menu:

- Status, the controller it is joined to, and the loaded model.
- **Work mode**, one of three (the ticked one is the current state):
  - **Accept new work:** the controller can send tasks and jobs here.
  - **Finish current work, then pause:** no new work; jobs already running here finish first. The
    status line says *finishing 2 jobs* until they are done, then the node is paused.
  - **Pause now (cancels running work):** stops running jobs at once. A subtask that was being
    written goes back in the queue for another node, and a test run starts again on another exec
    node (up to twice). Other steps running there (review, fix, agent or build runs) fail as they
    would if the node went offline. While paused with nothing running, this item is the ticked one.

  Paused is amber, and the node card in the web UI says who paused it. Pausing survives
  restarts. Pausing does **not** unload the model, and pools keep lending.

  The same pause is in each node's details in the web UI (**Nodes → click a node → Pause…**): finish current
  work then pause, pause now (running work moves to other nodes), or pause for 1 or 8 hours, after which the
  node takes work again on its own. **Resume** there ends any pause, including one set from the tray.
  Nodes older than this feature can only be paused from their tray icon; the web UI says to update them.
- **Unload model:** frees the model's memory (RAM and VRAM) now, the same way an idle unload does.
  The node keeps taking work and loads the model again when the next task needs it (pause
  it as well if nothing should load it). Greyed out while a job is running, while
  the model is still loading, and for a pooled model (unload that from the web UI). After a node
  restart the model loads again as usual.
- **Open controller web UI.**
- **Join a different controller…:** opens a small local page (the address carries a one-time code, never the node's control token) where you paste a join code from
  the other controller's **Add node** dialog. Models stay on disk. The settings for the old controller are not kept
  (to go back, join it again with a new code), and what the old cluster left on the machine is removed: task caches, saved chat caches, and a key
  typed in its web UI for an attached server.
- **Quit Outpost:** stops the node and closes the icon. On Linux the service stays stopped until
  **Start Outpost** in the tray (asks for your password), `sudo systemctl start outpost-node`, or
  the next boot.
- **Close this icon only:** the node keeps running.

A node stopped in another way (Ctrl+C in its terminal, a closed terminal, `kill`, or by the service manager) also stops
its running work, its model servers and the picture server before it ends, so none of them keeps graphics memory. That
usually takes a second or two; saving chat caches or a stuck server can take up to a minute (15 seconds on a Mac, 4 on Windows, 12 for the controller's built-in node). Press
Ctrl+C again to end everything at once. A node that crashes or is killed outright (`kill -9`)
can leave its model servers running on Linux and Macs when it does not run as a systemd service: start the node again, and it ends them before it
loads anything. It ends only programs it started itself, never a `llama-server` of your own or another node's. On Windows they end
together with the node. Untested on real Windows and Macs.

On Windows, open **Outpost** in the Start menu to bring the icon back; after **Quit Outpost** it starts the node
again too. The installer adds the entry (for every account with the service, for yours with `--no-service`), a
service node installed earlier adds it after its next update, and `outpost.exe uninstall node` removes it.

The installed `outpost.exe` starts the node's current version, which web-UI updates put into `node\agent`. When a
release needs a newer `outpost.exe` too, a service node replaces it by itself after the update has reached the
controller; Windows uses it from the next restart. A node installed with `--no-service` does not: run the install
command there again now and then.

On Linux, `install node` adds the icon to your desktop login when the machine has a desktop. It is
started right away if you are logged in to the desktop, and at every login after that. GNOME needs the
AppIndicator extension (Ubuntu Desktop includes it; on other GNOME setups install
`gnome-shell-extension-appindicator` and enable it). If no icon shows, read `tray.log` in the node's
data folder: it says when nothing on the desktop is listening for tray icons. Linux servers without a
desktop get no icon. Untested on a real desktop.

On macOS the same menu appears in the menu bar. `install node` adds a per-user LaunchAgent for the user
who ran sudo (`io.outpost.tray`, logs in `~/Library/Logs/Outpost/tray.log`) that starts it at login; run
`/usr/local/bin/outpost tray --data "/Library/Application Support/outpost/node" &` from Terminal to start
it by hand. After an update or a rollback of the node a running item changes to the same version by itself, as the Linux
tray icon does. There is no cgo in Outpost's builds, so the item is drawn by a small
script run through `/usr/bin/osascript` (AppKit via the JavaScript-for-Automation bridge) that the
binary embeds. The node hands its control file to that user, so the item works although the node runs
as root. **Start Outpost** there starts the system service and macOS asks for an administrator
password. *Untested on a real Mac:* the
menu code is unit-tested and the macOS binaries compile, but the menu bar item itself has never run.

**Windows and Microsoft Defender.** Defender sometimes flags Outpost (a false positive common for
unsigned Go programs that download and run new versions of themselves), which breaks updates from
the web UI. Exclude Outpost's folder once, in an admin PowerShell:

```powershell
Add-MpPreference -ExclusionPath 'C:\ProgramData\outpost'   # installed exe, updates, models, llama.cpp
```

Then click **Update** again. `outpost hwinfo` prints the CPU, RAM and GPUs a machine reports, so you
can check detection without joining.

## Removing Outpost

Uninstalling removes the service and keeps the data, so you can install again later and go on where you were.

**A node.** In the web UI, on the **Nodes** page, open the node's details and click **Remove**, so that it does not stay in the
list as offline. Then, on the machine:

| Node | Remove the service | Also delete the models, settings and program |
| --- | --- | --- |
| Linux | `sudo outpost uninstall node` | `rm -rf ~/.outpost` as the account the node ran as, and `sudo rm /usr/local/bin/outpost` |
| macOS | `sudo outpost uninstall node` | `sudo rm -rf "/Library/Application Support/outpost" /usr/local/bin/outpost` |
| Windows (Administrator PowerShell) | `C:\ProgramData\outpost\outpost.exe uninstall node` | `Remove-Item -Recurse C:\ProgramData\outpost`, then `Remove-MpPreference -ExclusionPath C:\ProgramData\outpost` |

**The controller.** Download a backup first if you may want anything back: everything people made is in its data folder.

```bash
sudo outpost uninstall controller
sudo rm -rf /var/lib/outpost /usr/local/bin/outpost   # deletes all chats, projects, accounts and settings for good
```

A node installed with `--data` has its files in that folder instead. Leave `/usr/local/bin/outpost` alone while the other
role still runs on the machine. The installer's firewall opening stays on Linux: close it with `sudo ufw delete allow 8444/tcp`, or
`sudo firewall-cmd --permanent --remove-port=8444/tcp && sudo firewall-cmd --reload`. A share that Outpost mounted is undone
with `sudo outpost share unmount NAME`, before you delete the program. For containers see
[Removing it](containers.md#removing-it). The Linux commands were tried on Ubuntu; the macOS and Windows ones for deleting the files were not.

## First run

In order: open the controller's web UI and set the admin password (see above), add a node, load a model on it,
then use Chat.

**Setup steps.** On a fresh controller, right after the password, a short setup wizard walks through the rest. Every step after the password has **Skip**, and **Finish later** closes it from any step; it is shown once, to the admin, and never to a controller that was set up before it existed. Each step only changes a setting that already exists, so all of it can be changed later in Settings:

1. **Password** (the screen above).
2. **Name**: the name and color from Settings → Display and alerts → Name and color, and the address nodes will connect to (`--advertise`), so a wrong address is caught before the first paste.
3. **Where models live**: on the nodes (the default), also a copy on the controller (Settings → Models → Model copies on the controller), or on a NAS or file server. For a share, choose NFS or SMB, enter the server and folder, and click **Show the command**: paste that one command on the controller's machine and the step turns green once the share is mounted ([details](#model-folders-on-the-network)). **Already mounted** takes a folder path instead, and is the only choice on a Windows controller (`\\server\share`). **Test connection** reads the folder, then writes and removes a small file, and says what to fix when either fails. **Download new models to this folder** and **Add the models in this folder to the library** start selected and are saved by **Next**. A share that has not connected yet does not hold you up, but if it is still not connected when setup ends, select **Download here** later under Settings → Models. The step also has an optional Hugging Face token for gated models. The controller's free disk is shown.
4. **First node**: the same one-paste join command as **Add node**, which turns into the node's name and hardware once it joins (a fresh code is ready for the next machine), and a box to run models on the controller itself.
5. **Starter model**: one row per online node with the best picks from **Pick best** and a **Load** button; download and load progress shows in the row and keeps going if you move on.
6. **Privacy and updates**: update checks (off, check, or check and install), blocking phoning home (off, on, per chat) and Local-only mode, with today's defaults, and the HTTPS certificate in use, with **Use my own certificate** to paste or choose a PEM certificate chain and key (the same upload as Settings → Security and tokens → Advanced → HTTPS certificate: connected nodes are re-pinned first, and the browser may ask you to accept the new certificate).

A summary follows, with **Start a chat** and **Advanced setup**. **Settings → Storage and backup → Run setup again** opens the wizard again at any time.

**Advanced setup.** An optional second wizard, offered in that summary and under **Settings → Storage and backup → Run advanced setup**. Its five steps also change only settings that already exist; **Skip** and **Close** leave the step on screen alone:

1. **Power and memory**: when an idle model is unloaded, waking sleeping nodes for waiting tasks, and memory pooling.
2. **Tasks**: which nodes allow commands (needed for tests and Run code), and the command sandbox.
3. **Cloud and web**: free web search for chats, a Claude or OpenRouter API key, and a monthly cap for both.
4. **Alerts**: an ntfy topic or a webhook, with a test button.
5. **Nightly backup**: a folder and a passphrase. When a network folder is connected, a folder on that share is filled in, so backing up to the NAS needs only the passphrase. A share that is not mounted at backup time makes the backup fail with that reason instead of filling the controller's own disk.

Until a node has a model ready, the empty chat window (the page Outpost opens on) shows a short checklist in its centre: **Add a node** (opens the join command) or **Use this controller** (runs a node on the controller's own machine, see cluster.md), **Pick a model for <node>** (the same best-fit picker as on the Nodes page) and an optional cloud key (not needed, a node plans for free). Done steps are ticked. Each step you have not done has a ✕ to dismiss it (remembered in this browser). The card disappears once a node has a model ready or every step is dismissed.

**Which model, and how to load it.** The setup wizard and **Pick best** choose for you. The full guide to
model sizes, the Models page, the Load dialog (context size, cache, experts in RAM, calls at once, draft model)
and how models travel to nodes is in [Models: picking, adding and loading](models.md).

**A cloud planner (optional).** Settings → API keys: add a Claude API key to use Claude as the planner (**Test** says whether it works), or an OpenRouter key to plan with any
model OpenRouter offers. Without a key a local model on one of your nodes plans for free.

**First task.** In Chat, switch the message box to **Task**, describe what to build and click **Start task**. See [Using tasks](using-tasks.md).

## Letting nodes run commands

Tasks run their tests, builds and setup steps on a node that allows commands. This is off on every node until you
turn it on: on the **Nodes** page, click a node and turn on **Allow commands**.
Nodes that allow commands list the tools they have (Go, Python, Node, gcc, git, zip, Chromium; rescanned hourly)
in **All settings…** under Commands. The planner is told what each node has and which shell it uses, and each test or
setup command goes to a node that has the tool it starts with. For Go, click **Install Go** in that tools
line of the node you choose: the controller downloads the official release once, checks its SHA-256 and
sends it; Outpost keeps it in its own data folder and puts it on the PATH of exec jobs. Windows exec nodes run commands in PowerShell, not `sh`.
**Chromium and OpenSCAD in one click.** When no node that runs commands has Chromium (screenshots and visual review) or OpenSCAD
(the New 3D model page), the Nodes page shows a notice with a recommended node (online, Linux before Windows,
always taking work, most free disk) and an **Install** button; a drop-down picks another node, **Not now** hides the notice on that browser.
Each exec node's tools line also has **Install**, **Reinstall** and **Remove** links for these tools; Remove deletes only the copy Outpost
installed, never one found on the system. Chromium is Google's Chrome for Testing build, OpenSCAD is the official 2021.01
release (a portable zip on Windows, an unpacked AppImage on Linux, so no FUSE is needed). Both go into the node's data folder, so
no admin rights are needed, and count toward its storage. The controller downloads once and the node checks the file's SHA-256 against the
controller's copy. **Neither Google nor openscad.org publishes checksums**, so that hash is recorded at the first download and the
publisher is trusted through HTTPS only. The node starts the tool once before swapping it in, so a broken download never replaces a working copy.
On a bare Linux install Chromium usually needs system libraries, and Install gets them itself: on a Debian or Ubuntu node it downloads the missing ones as .deb files (`apt-get download`, no root needed), unpacks them with `dpkg -x` into the tool's own folder (`toolchains/chromium/libs`) and starts Chromium through a small wrapper that points `LD_LIBRARY_PATH` there. Nothing is installed system-wide, and Remove deletes it all. If that cannot work (not Debian or Ubuntu, package lists out of date, no network to the mirror), the failure lists every missing library and one `apt-get install` command with all the packages (Ubuntu 24.04 `t64` names included), and on a node running as root an **Install libraries with apt** button runs it. Linux and Windows (64-bit Intel/AMD) only: on a Mac or an Arm
machine install the tool by hand and Outpost detects it. **Untested:** the live Chrome for Testing and openscad.org downloads, Windows, and the
apt step on a real machine; covered by unit tests with a stub download.
**Node.js on Linux nodes.** The tools line of a Linux exec node also has **Install** for Node.js (with npm), which [programs as connectors](chat-and-api.md#programs-as-connectors) from npm need. It comes from nodejs.org, checked against a hash that is part of Outpost. Node.js needs the library `libatomic.so.1`, which small Debian and Ubuntu installs lack; Outpost then puts its own copy in Node.js's folder (`toolchains/node/syslib`) and starts Node.js through a small wrapper. Tried on Debian 13 (x64); **untested** on Arm.
**A C compiler on Linux nodes.** Go's race detector (`go test -race`), cgo, and Python or Node.js packages that build C code need a C compiler. A Linux exec node without `gcc` has **Install** for one in its tools line, and a task whose command needs it installs it by itself. It is [Zig](https://ziglang.org), which works as `gcc`, `g++`, `cc`, `c++`, `ar` and `ranlib` without root and without any system headers. It comes from the Python package index, checked against a hash that is part of Outpost: a download of about 100 MB, 415 MB on the disk; the node must have 1 GB free. It is not GCC itself, so a project that depends on GCC's own extensions still needs a node with `gcc`; once the machine has one, commands use that. Tried on 64-bit Intel/AMD; **untested** on Arm.
**The browser for tests.** On a node with Chromium, commands find its path in `CHROME_BIN`, `PUPPETEER_EXECUTABLE_PATH` and `OUTPOST_CHROMIUM`, unless the job or the node's own environment sets them. Playwright reads none of these: pass one as `executable_path`. Playwright itself is not installed by Outpost, because it belongs to the project's versions: let the setup or test command fetch it, for example `uv venv && uv pip install playwright` (about 180 MB for each task, removed with it).

**Command sandbox (Linux nodes).** Commands run in a sandbox, set in Settings → Security and tokens → *Command sandbox* and per
node in its details under **All settings…** (*default*, *off*, *basic*, *strict*). *Basic* (the default): a command can only
change files in its own job folder, a private temporary folder beside it and its task's build cache; it can read
system folders (`/usr`, `/lib`, `/bin`, `/opt`, a few files in `/etc`) and Outpost's toolchains but not
your home folder, SSH keys, Outpost's data or other jobs; the environment is cleaned (no tokens from
the node; proxy and Go module settings are kept); it has no special rights and cannot write huge
files. Services on the node itself that work through a local socket (Docker, D-Bus, tmux) are out of reach, except for
looking up names; see [known limits](known-limits.md) for the systems where this does not work yet. When a command
ends, is cancelled or runs out of time, every program it started ends with it, also one started in the background or
as a daemon. On Linux 6.12 or newer it cannot stop programs outside its own (the node, a model server, another
job). The network stays open. *Strict*: the same, with the network off except for steps that download
packages (`go mod download`, `npm install`, `pip install`, `git clone`, `curl`, `wget`, `apt`, `npx`, `mvn`, `./mvnw`, `./gradlew`, …) and commands you type under
**Run…**, plus a deny list for dangerous system calls. A failing command whose output looks like a
blocked file or network access gets a note so the fixer does not rewrite working code. Java finds its folders
through `JAVA_TOOL_OPTIONS`, so it starts with a line "Picked up JAVA_TOOL_OPTIONS", which is no fault. The sandbox setting of the node
shows *Sandboxed*, *Partly* or *Off*, and what is enforced when you hover. Needs Linux 5.13 or newer
for file confinement; *strict* is refused on kernels that cannot do it, *basic* quietly does less.
Tools installed in your home folder (`~/.cargo`, `nvm`) are hidden from commands: install them under `/usr/local`
or `/opt`, or set `OUTPOST_SANDBOX_EXTRA_RO` (colon-separated folders) in the node's service environment.
Of `/dev`, commands see only `/dev/null`, `/dev/zero`, `/dev/full`, `/dev/random`, `/dev/urandom`, `/dev/tty`,
`/dev/ptmx`, and a `/dev/shm` and terminals (`/dev/pts`) of their own; disks, GPUs and other devices are out of reach. A test that needs the
GPU (CUDA, ROCm, Vulkan) fails in the sandbox unless you list its devices in `OUTPOST_SANDBOX_EXTRA_RW`
(colon-separated, for example `/dev/dri:/dev/kfd` or `/dev/nvidia0:/dev/nvidiactl:/dev/nvidia-uvm`).
A test that needs a local service can be given its socket the same way, for example
`OUTPOST_SANDBOX_EXTRA_RW=/run/docker.sock`; a command that can use Docker can do anything on that machine.
A path in that list that does not exist, such as a disk that is not mounted, is left out and not made.
Where the node cannot give a command its own (*sockets* missing from the badge's list), `/dev/shm` is the machine's,
and what Python, PyTorch, PostgreSQL or Chromium leave there is deleted once no command runs (other files stay until
the machine restarts); terminals are closed: a test that needs one
(`script`, `expect`) works only with `OUTPOST_SANDBOX_EXTRA_RW=/dev/pts`, which also opens the terminals that the node's
account has open on that machine.
Of the settings in `/etc`, a command sees those of Java, PHP's command line, R and Maven, but not the files that often hold a password or
token: Maven's `settings.xml`, R's `Renviron.site` and `Rprofile.site`, and PHP's settings for web servers. To show one, list it in
`OUTPOST_SANDBOX_EXTRA_RO`.
Folders that are not listed do not exist for a command, so if a tool is reached through a link, list the folder that
holds the link as well. Listing `/` in `OUTPOST_SANDBOX_EXTRA_RO` turns this hiding off.
Test commands that start with a download step run with the network open for the whole step. If a build
breaks and you suspect the sandbox, set the node to *off* and compare. Windows and macOS nodes run
commands without a sandbox. On Windows a command that is cancelled or runs out of time takes the programs it started
with it; one that ends by itself may leave programs running, as on Linux with the sandbox off and on macOS. There, what a
cancelled command started gets 3 seconds to end by itself and is then stopped.

### A Debian virtual machine for programs

[Programs as connectors](chat-and-api.md#programs-as-connectors) need a Linux node that may make private spaces. Debian 13 allows that as it comes; Ubuntu 24.04 and newer do not. A small virtual machine is enough: 2 cores, 4 GB of memory and 20 GB of disk (a guess; the three servers we tried used 35 to 75 MB each).

On a Proxmox host, in the host's shell as root (replace the number, the storage, the bridge and the key file with yours):

```sh
cd /var/lib/vz/template
wget https://cloud.debian.org/images/cloud/trixie/latest/debian-13-generic-amd64.qcow2
wget -qO- https://cloud.debian.org/images/cloud/trixie/latest/SHA512SUMS | grep debian-13-generic-amd64.qcow2 | sha512sum -c
qm create 9000 --name debian-programs --ostype l26 --cpu host --cores 2 --memory 4096 \
  --net0 virtio,bridge=vmbr0 --scsihw virtio-scsi-single \
  --scsi0 local-lvm:0,import-from=/var/lib/vz/template/debian-13-generic-amd64.qcow2,discard=on \
  --ide2 local-lvm:cloudinit --boot order=scsi0 --serial0 socket --agent enabled=1 \
  --ciuser admin --sshkeys /root/admin.pub --ipconfig0 ip=dhcp
qm disk resize 9000 scsi0 20G
qm start 9000
```

Then sign in as `admin` over SSH, run `sudo apt-get update && sudo apt-get install -y qemu-guest-agent`, copy the Outpost program over and paste the **Add node** command as on any other machine. In the web UI switch **Allow commands** on for the node, and install `uv` and Node.js from its tools line. Do not run the node as root (`--user root`): programs are only sealed off when it runs as an ordinary user. **Untested:** these Proxmox commands.

## Model folders on the network

If you already keep GGUF models on a NAS or file server, the controller can use that folder as part of its model library instead of keeping its own copy. The controller's operating system mounts the NFS or SMB share, and Outpost reads the mounted folder, which you add under **Settings → Models → Model folders on the network**. The running service never mounts anything itself (it is not allowed to) and never sees a share password. On Linux and macOS, **Mount a share** in that card does the mounting for you from a server and a path (see below); on Windows, enter the share as `\\server\share`. Nodes never need the share: they copy a model from the controller (which reads it from the share) or from another node that has it, as for any model stored on the controller.

Each folder in the list shows whether it answers, how many models it holds and how much space is free. The controller reads every folder at start, every two minutes and when you click **Rescan now**; it looks four folder levels deep and skips hidden folders, symbolic links and folders with an unfinished `.part` file. It also skips GGUF files whose names hold anything but English letters, digits, `.`, `-` and `_` (a space, for example): rename those; folder names may hold anything. In each folder, every GGUF file (or complete set of split parts) is one model, and a vision projector (`mmproj`, F16 first) in the same folder goes with each of them.

- Models in the folder show on the Models page under *Found on a disk, not in the library*, with **Add to library** and **Add all N from (folder)**. Adding reads each file once to check its SHA-256 (one model at a time, so a large model over a 1 Gbit/s network takes a few minutes); nothing is copied to the controller. Such a model has a *Network folder* tag and is not pinned (the folder keeps the original).
- **Add new models** (per folder) adds every model that appears in the folder by itself, the same way. A new file is added once two readings of the folder, two minutes apart, find it unchanged, so a model that is still being copied there is not added half. A model that you remove from the library is not added by itself again, and neither is another copy of it in that folder: it stays under *Found on a disk*. It comes back when you add it there, when you switch **Add new models** off and on, or when its file leaves the folder and returns.
- **Download here** (one folder at most) makes [picture and video models](images-generation.md#where-the-model-files-are-kept) and models you store on the controller (Hugging Face with *Store on controller*, or *Download from URL*) download into `<folder>/<model name>/` instead of the controller's disk. Uploads from the browser still go to the controller. Turning it on checks that the controller can write there first. It also puts a small file, `.outpost-download-folder`, in the folder's root, and a download starts only while that file is there: when the share is not mounted (a mount made by hand that did not come back after a restart), the path is an empty folder on the controller's own disk, and the download fails with a message that says so instead of filling that disk. Leave the file in place; unticking and ticking **Download here** writes it again. A folder that was already the download folder before this check gets the file by itself at the next scan if it holds an earlier download. **Remove** on the Models page deletes the files of a model Outpost downloaded into the folder; it never deletes a model it found there (that only leaves the library). Models in a network folder are never freed automatically and cannot be released to a node: the folder is the library.
- If the folder stops answering (the NAS is off, the mount is gone), the folder row says *Not found* or *Not responding*, its models get a *Folder offline* tag, and loading one on a node that does not have it yet fails at once with that reason. Nodes that already hold a copy keep running it. The tag clears by itself when the folder answers again.
- If a file in the folder changes size or disappears while the folder answers, the model turns failed; **Check again** reads and checks it again.
- Removing a folder from the list deletes nothing in it. Its library models stay listed but cannot be sent to nodes until you add the folder again, with the same path.
- The controller does not check network folder files in its weekly integrity check (that would read the whole NAS every week); the two-minute scan checks their sizes, and a node checks the SHA-256 of every copy it receives.

**Mount a share (Linux and macOS).** Choose NFS or SMB, enter the share (`192.0.2.20:/volume1/models` or `//192.0.2.20/models`), the SMB user name and optionally a name, and click **Show the command**. Outpost adds the folder (`/mnt/outpost/<name>`, on macOS `/System/Volumes/Data/outpost-shares/<name>`) and shows one command to paste on the controller's machine, for example:
```
sudo outpost share mount nfs '192.0.2.20:/volume1/models' --name 'models'
sudo outpost share mount smb '//192.0.2.20/models' --user 'admin' --name 'models'
```
The command runs the installed program, `/usr/local/bin/outpost` (the page writes the full path). Only root can replace that file. The newer copies that updates from the web UI keep in the controller's data folder are never run with `sudo`: the confined service can write there, so a flaw in the service could otherwise become root on the machine.

Updates from the web UI do not replace the installed program ([what typed commands do then](operations.md#commands-you-type-after-an-update)). When it is older than the controller, or missing, the page says so and shows a second command to paste **first**: it downloads the controller's version for that machine, checks it against the release's `SHA256SUMS` and puts it in `/usr/local/bin`. The controller keeps running. If a node runs on the same machine as a service of its own and is older, it starts this version at its next restart. If you skip it, an old program may print only its usage, and one that knows `share` may still pass the command on to the copy in the data folder, as releases before this change did. If the download answers 404 (GitHub keeps only the newest three builds of a branch), update the controller first and open the page again. If your updates come from another repository or server, the page asks you to put the file in your home folder yourself and gives the command that installs it. Do not reuse an older command that names a file under `/var/lib/outpost`.
It installs the mount helper if it is missing (`nfs-common`/`nfs-utils` or `cifs-utils`, with the system's package manager; `--no-install` refuses instead), asks for the SMB password at the terminal and keeps it in `/etc/outpost/shares/<name>.cred` (root only, mode 600), adds an entry marked `# outpost-share <name>` to `/etc/fstab` with the options below (the old file is kept as `/etc/fstab.outpost-bak`), and mounts the share. Until the share is mounted the row says *Not found*, also when only the empty mount point is there. The folder row turns *Reachable* by itself within about 10 seconds of the mount (a folder that is not found is looked for again every 10 seconds; **Rescan now** does it at once). On macOS it writes an autofs map, `/etc/auto_outpost` (root only; the SMB password is in it), and adds it to `/etc/auto_master`. Then click **Rescan now**. `sudo outpost share list` shows the shares it added; `sudo outpost share unmount <name>` unmounts one and removes its entry and password file (nothing on the share is deleted). `/mnt` is writable for the confined Linux service, so **Download here** works on such a share if the share itself lets root write.

**Mounting it yourself.** Mount it so that it comes back after a reboot and does not hang the controller when the NAS is away. Examples (replace the server, share and paths with yours):

Linux, NFS (`/etc/fstab`, needs the `nfs-common` package):
```
192.0.2.20:/volume1/models  /mnt/nas/models  nfs  soft,timeo=150,retrans=3,nofail,_netdev,x-systemd.automount  0  0
```
Linux, SMB (`/etc/fstab`, needs `cifs-utils`; the password goes in a file only root can read: `sudo install -m 600 /dev/null /root/.smb-models` and put `username=...` and `password=...` lines in it):
```
//192.0.2.20/models  /mnt/nas/models  cifs  credentials=/root/.smb-models,uid=0,gid=0,file_mode=0644,dir_mode=0755,soft,nofail,_netdev,x-systemd.automount  0  0
```
Then `sudo mkdir -p /mnt/nas/models && sudo mount -a`. `soft` lets a read fail instead of hanging forever when the NAS goes away (Outpost then marks the folder offline); `nofail` and `x-systemd.automount` keep a missing NAS from holding up boot.

The Linux controller service is confined: it can read any folder, but it can write only to its data folder, `/mnt`, `/media` and folders it was installed with. **Download here** therefore works for a share mounted under `/mnt` or `/media`; for another place, run `sudo outpost install controller --allow-write /srv/models` once (with your other install options). The share must also let root write: on NFS that means no `root_squash` for the controller (or `all_squash` to a user who owns the folder), on SMB the `uid=0` above.

Windows: a controller there runs as the user who started it (there is no controller service on Windows). Use the UNC path (`\\nas.example.local\models`) and give that user read access to the share, and write access for **Download here**. If you start the controller some other way, such as a scheduled task that runs as SYSTEM, drive letters mapped in your own session are not visible to it, and the share must allow the computer's account (`DOMAIN\COMPUTER$`).

macOS: shares mounted in Finder belong to the signed-in user and disappear at log-out. Mount it for the system with autofs instead: add `/-  auto_nas` to `/etc/auto_master`, create `/etc/auto_nas` with a line such as `/System/Volumes/Data/nas/models  -fstype=smbfs  ://user:password@nas.example.local/models` (or `-fstype=nfs 192.0.2.20:/volume1/models`), make it readable by root only, and run `sudo automount -vc`. Then add `/System/Volumes/Data/nas/models` in Outpost.
