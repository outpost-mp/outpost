# Installing and first run

Installing the controller and nodes, the tray icon, and the first run.

Part of the [Outpost user guide](USER-GUIDE.md).

## Install (starts at boot)

Copy the binary to each machine, then install it as a service. Re-running an install is safe: it
updates the service and keeps existing data and passwords.

### Before you start

| | Controller (one per cluster) | Node (as many as you like) |
| --- | --- | --- |
| Systems | Linux with systemd, amd64 or arm64. On macOS or Windows it only runs in the foreground (`outpost controller`), with no service. | Linux with systemd (amd64, arm64), Windows (amd64), macOS (Intel or Apple Silicon) |
| Rights | `sudo` | `sudo` on Linux and macOS, an **Administrator** PowerShell on Windows |
| Network | Port **8443** (web UI and nodes), reachable from your browser and every node | Port **8444** to the other machines (models are copied between nodes), and outbound access to the controller |
| Needs | `curl` for the one-paste install | Nothing else; the controller supplies llama.cpp, models and tools |

The installer opens port 8444 on nodes in ufw, firewalld or Windows Firewall when one is active. It
does **not** open 8443 on the controller: if the controller has a firewall, allow it yourself
(`sudo ufw allow 8443/tcp`). Nodes reach the controller by the address it advertises, so give the
controller a fixed address (a DHCP reservation or a DNS name). Outpost contacts
GitHub and Hugging Face for releases, llama.cpp and models, and Claude, OpenRouter or web search only if you
turn them on.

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

The controller's systemd service is confined, so a flaw in something it reads cannot easily become a change to the machine. It still runs as root, but the whole file system is read-only for it except its data folder, `/mnt`, `/media` and a private `/tmp`; it cannot mount, load kernel modules, take over other processes or become another account; and the password hashes (`/etc/shadow`), sudo rules and root's ssh keys are hidden from it. If you back up to a folder anywhere else (for example `/srv/backups` or a folder under `/home`), allow it with `sudo outpost install controller --allow-write /that/folder` (repeat `--allow-write` for more; see operations.md). Running the install command again keeps your data, passwords, address, port and allowed folders (give an option again to change it, for example `--advertise ""` to drop the address). A controller installed before the confinement existed rewrites its own unit and restarts once after it is updated from the web UI, unless the unit was edited by hand or has a drop-in (then it says so in the log and leaves it alone), and puts the old unit back by itself if the controller does not stay up under the new one; the old unit is kept beside it as `outpost-controller.service.before-confinement`. Put your own unit changes in a drop-in (`sudo systemctl edit outpost-controller`), not in the unit file. Some containers cannot set the confinement up (an unprivileged Proxmox LXC container without "nesting"): the installer checks first, says so and installs the service unconfined there.

The controller's address is detected automatically (its first LAN IP plus the listen port), so you do not need to type one. If nodes must reach it by a different address (a DNS name, a NAT or a different network), add `--advertise https://HOST:8443`.

A first install sets **no password** and prints or logs none. Open the web UI right away, accept the
self-signed certificate warning and choose your admin password on the "Set up Outpost" screen (8+
characters); you are signed in and that screen never appears again. Whoever opens it first sets the
password, so do it straight after installing. By default only private/LAN addresses (and loopback) are
accepted for this step; to allow others add `--setup-allow-from 203.0.113.0/24,10.0.0.5` (or `any`) to
`install controller` / `controller`. Setup is rate limited and only works while no password exists.

### Nodes

**One paste (easiest).** The controller needs the program for the node's system. Opening **Add node** makes it download all five from the latest signed release (a few seconds; the dialog lists any still missing), so a fresh controller needs nothing uploaded. If the controller is a few versions behind the newest release, Add node hands out the release that matches the controller's own version (kept in a separate folder, so updates still use the newest), because a node newer than its controller is a pairing nothing tests; if that release is no longer published it hands out the newest. With update checks off, or from a private fork, upload the binaries once in **Details** on the **Nodes** page (the update bar) instead. On the
**Nodes** tab click **Add node**: the dialog shows a ready-to-paste command with the controller
address and a join code already filled in, for the OS of the browser you are using (the **Linux / macOS** and **Windows** tabs switch). On Linux or macOS run

```bash
curl -fsSk --pinnedpubkey 'sha256//<controller key>' 'https://192.0.2.10:8443/install.sh?t=<code>' | sh
```

and on Windows (the other tab) paste the PowerShell command into an **Administrator PowerShell**
(Windows PowerShell 5.1 with .NET Framework 4.7.1 or later, which Windows 10 1709 and newer have, or PowerShell 7). On Linux and macOS the script works out the platform; both
then download the matching binary from the controller, check its SHA-256 against the uploaded
release and run `install node --join` (using `sudo` on Linux when needed). The connection is pinned
to the controller's own certificate, so no `-k` trust-on-first-use is involved. The downloads only
work with an unused, unexpired join code and only from private/LAN addresses (widen with
`--setup-allow-from`). **Untested on real Windows, macOS and the real cluster.**

The Windows command runs no script from the web: no `iex`, no `-ExecutionPolicy Bypass`, no
`DownloadString`. Those are what browser add-ons such as uBlock Origin look for to stop "ClickFix"
attacks (a web page that tricks you into pasting a command), and the older Windows command used them,
so copying it showed "uBlock Origin blocked a potential ClickFix attack". If a security add-on still
warns, open **Other ways** in the dialog, click **Download** beside Windows and run the short
`outpost-windows-amd64.exe install node --join` command shown there instead. The old script is still
served at `https://CONTROLLER:8443/install.ps1?t=CODE` for anyone who wants to read it first.

**Copying the binary yourself.** Put `outpost-linux-amd64` in the node's home folder (any way you like), then on the **Nodes** tab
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
it stops, and you pass the real folder with `--data DIR`. A `models`, `work` or `agent` folder that is
a link is left as it is.

**What a node keeps.** Task results, project files, build artifacts, screenshots and generated pictures
are stored on the controller only. A node runs each job in its own folder under `work/` in its data
folder and deletes it when the job ends. When a job collected a file over 1 MB, the folder stays only
until the controller has fetched that file; a cancelled, timed-out or failed-build job's folder is
deleted straight away, and anything left behind (for example after a controller restart) is deleted
after 30 minutes, at node start, or after a minute without the controller. What stays on a node is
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
  from Go is copied.
- **npm packages** from npm's cache whose content matches the hash in their file name. Each new task's
  npm cache starts as a copy, so `npm ci` with a lockfile installs them without downloading.

Nothing built from your code (Go's build cache, pip, Cargo or anything else) is kept. The package cache
is capped at 5 GB, oldest files first; its size shows on the node card under its tools, with **clear**
to empty it. This applies with the sandbox off too: commands are then pointed at the task cache instead
of the node user's own cache folders (except Cargo, which keeps using `~/.cargo` with the sandbox off).
Nodes from before this change kept one shared `sandbox-cache/` folder; it is deleted at their first start.

Nodes need nothing else installed. The controller fetches llama.cpp and models once and copies
them to nodes, and the Outpost binary carries the small system library llama.cpp needs that minimal
Linux installs lack (`libgomp`), dropping it next to llama.cpp and stable-diffusion.cpp (images and video) only when the machine is missing it.
The one exception is GPU drivers: GPU nodes use llama.cpp's Vulkan build, which needs the system's
Vulkan driver (`sudo apt install libvulkan1 mesa-vulkan-drivers`). The node card tells you if it is
missing.

**Older Linux (glibc), Jetson and arm64:** llama.cpp's Linux arm64 releases are built on Ubuntu 24.04 and need
glibc 2.38; Ubuntu 22.04 and JetPack 6 on Jetson have glibc 2.35. Nodes report their glibc, and for such a node the controller
uses Outpost's own **compatible build** (CPU only) instead: built from the same llama.cpp release on Ubuntu 22.04 by the
"llama.cpp compatible builds" workflow in Outpost's GitHub repository (weekly, or run by hand). Nothing to configure and no OS upgrade.
A node on an older Outpost that does not report its glibc switches to it after the first `glibc too old` failure. GPU use on such
a node still needs Ubuntu 24.04 or newer. Linux x64 nodes with an old glibc step back to older upstream releases as before.
If the workflow has not published a build yet, the node card says so and the node keeps the llama.cpp it already had.

**Intel Macs without AVX2 (Mac Pro 2013 and older):** the upstream macOS x64 llama.cpp crashes with "illegal instruction" on them.
Nodes report whether the CPU has AVX2; without it the controller installs Outpost's compatible build (AVX only), made by the same workflow.

**An update never leaves a node worse off:** a new llama.cpp build is started once as a check before the running one is stopped. If it cannot
be installed or does not run, the node keeps the llama.cpp it had and the load continues with it; the node card says what failed and what was kept
(pool members are the exception, since they must share one build). **Untested** on a real Jetson, a Mac Pro and any real run of the new workflow: covered by unit tests only.

**Freeing disk space automatically:** when a node is about to receive a model (copied from the controller or downloaded from Hugging Face) and its disk is too small, it deletes stored models to make room instead of failing. It removes models the controller also holds a copy of first, then, only if that is not enough, models it downloaded straight from Hugging Face (they download again when needed); within each group the least recently used goes first (last load or arrival), and it stops as soon as the new model fits with some headroom (the larger of 1 GB and 5%). It never touches the loaded model, the one it reloads after a restart, or one being copied or downloaded, and models the controller does not know are left alone. If deleting everything eligible would still not make room, nothing is deleted and the error says so (`not enough disk space: need 16.9 GB, have 15.4 GB; ... nothing was deleted`). Each cleanup is written to the node log and shown on the node card for a day ("Freed 12.0 GB by removing X"). Turn it off under Settings -> Free disk space. The "need" figure subtracts what a partly downloaded model already has on disk. **Untested** on real nodes, Windows and macOS: covered by unit tests with a simulated disk.

**Storage use and a limit per node.** Open a node's details (Nodes, List, Details) to see the **Storage** block: how much disk Outpost uses on that node, split into models, package cache (the package store and per-task build caches), toolchains and llama.cpp builds, and the agent with its logs and config. Job folders are not counted, because they are deleted after each job. The node measures its folders every five minutes and shortly after a model is added or removed. The collapsed list row shows the same figure as a DISK bar next to CPU and RAM: measured against the limit when one is set, otherwise against the disk.

Type a number of GB in **Limit** to cap what Outpost may use on that node (leave it empty for no limit; the minimum is 1 GB). **When full** says what happens when a model copy or download would go over it: **Remove old models** (the default) deletes stored models by the same rules as the disk-full cleanup above (controller-held copies first, least recently used first, never the loaded model, the one it reloads, or one being copied), only as many as needed, and works even when the Settings option is off; **Refuse download** deletes nothing. If removing every eligible model would still not be enough, nothing is deleted. A refused copy fails with a message that names the model and the sizes (`storage limit reached: X needs 42.5 GB, Outpost already uses 59.7 GB of this node's 60 GB limit ...`), and the node card shows it for a day with **Clean up…** and **Raise limit** buttons and an "At limit" chip. Lowering the limit below current use deletes nothing by itself; it only blocks new model copies until there is room. The limit is checked when a model arrives; package caches, toolchains and llama.cpp builds do not check it (the package store has its own 5 GB cap), so usage can pass the limit slightly. The real free disk space is still checked after the limit. Both checks count what model copies already in progress have still to write, so two copies that start together cannot pass the limit between them. Nodes older than this feature show a note instead of the block. **Untested** on the real cluster, Windows and macOS: covered by unit tests and checked in a browser against the local test rig, whose fake model is only a few hundred KB.

**Cleaning up old models:** a node's card lists the models stored on its disk, each with a **×** to delete just that one (after a confirmation; models in use have no ×, and the node refuses them anyway). **clean up…** opens a
list with sizes, everything ticked except the model that is loaded; the button shows how much space
the deletion frees. The node itself always keeps the model that is loaded, the one it reloads after a
restart (autoload), and any model being copied or downloaded right now, whatever the request says.
*Also delete interrupted downloads* removes model folders that never finished (no manifest). Only
folders directly inside the node's `models/` folder are deleted, and symlinks are skipped. Copies on
the controller and on other nodes are untouched, so a node that needs a model again fetches it again.
The **×** next to a model still deletes just that one.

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
`--no-defender-exclusion`). The tray icon starts when you sign in and talks to the service;
**Quit Outpost** there stops the service (it stays stopped until the next boot), and while it is
stopped the tray shows **Start Outpost**, which starts it again without an admin prompt (the
installer lets signed-in users start and stop this one service). The installer also makes `C:\ProgramData\outpost` writable by SYSTEM and administrators only, because the service runs the newest program in its `agent` folder as SYSTEM; other accounts can list the folder and run `outpost.exe`, and every signed-in account may read what the tray needs (the node folder's file list, the `agent` folder and `control.json`), never `node.json`, which holds the node's key. The tray's control token is in `control.json`, so any local account can pause, quit or re-point the node; on a PC shared with people you do not trust, do not install a node. A node installed earlier gets the same restriction the first time its service starts after an update. Remove it with
`outpost.exe uninstall node` (admin; data and models are kept).

`--no-service` installs the old per-user mode instead: a background process with a tray icon that
runs only while you are signed in. Run the install again from an admin PowerShell (without
`--no-service`) to switch an existing per-user node to the service; its `node.json` is kept, so no
join code is needed. Either way the exe lives in `C:\ProgramData\outpost\outpost.exe` and logs go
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

*Untested on real Windows:* the service, and whether llama.cpp's Vulkan backend can use the GPU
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
keeps the data. Because the node runs as root, commands run on it (when **Exec** is on for this node) also
run as root. *Untested on a real Mac*, including whether llama.cpp can use the GPU through Metal from a
system service. Running `outpost node --join <token>` in a terminal still works. A binary downloaded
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
a 16-token call to its loaded model, an `echo` command (if commands are on), a connection from the controller to
its file-sharing port, free disk on the models folder (warns under 10 GB), its clock against the controller's
(warns past 30 s), its version and its llama.cpp build (a node on a different build from the pinned one, or from the one most nodes run, gets a note). Each problem comes with a sentence on what it breaks and, where there is one,
a command to fix it (for example opening the firewall port or turning on time sync). Offline nodes are listed but
not tested. The check changes nothing and only the last run is kept, in memory.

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

  The same pause is on each node card in the web UI (**Nodes → List → click a node → Pause…**): finish current
  work then pause, pause now (running work moves to other nodes), or pause for 1 or 8 hours, after which the
  node takes work again on its own. **Resume** on the card ends any pause, including one set from the tray.
  Nodes older than this feature can only be paused from their tray icon; the web UI says to update them.
- **Unload model:** frees the model's memory (RAM and VRAM) now, the same way an idle unload does.
  The node keeps taking work and loads the model again when the next task needs it (pause
  it as well if nothing should load it). Greyed out while a job is running, while
  the model is still loading, and for a pooled model (unload that from the web UI). After a node
  restart the model loads again as usual.
- **Open controller web UI.**
- **Join a different controller…:** opens a small local page (the address carries a one-time code, never the node's control token) where you paste a join code from
  the other controller's **Add node** dialog. Models stay on disk; the old settings are kept as
  `node.json.prev`.
- **Quit Outpost:** stops the node and closes the icon. On Linux the service stays stopped until
  **Start Outpost** in the tray (asks for your password), `sudo systemctl start outpost-node`, or
  the next boot.
- **Close this icon only:** the node keeps running.

On Linux, `install node` adds the icon to your desktop login when the machine has a desktop. It is
started right away if you are logged in to the desktop, and at every login after that. GNOME needs the
AppIndicator extension (Ubuntu Desktop includes it; on other GNOME setups install
`gnome-shell-extension-appindicator` and enable it). If no icon shows, read `tray.log` in the node's
data folder: it says when nothing on the desktop is listening for tray icons. Linux servers without a
desktop get no icon. Untested on a real desktop.

On macOS the same menu appears in the menu bar. `install node` adds a per-user LaunchAgent for the user
who ran sudo (`io.outpost.tray`, logs in `~/Library/Logs/Outpost/tray.log`) that starts it at login; run
`/usr/local/bin/outpost tray --data "/Library/Application Support/outpost/node" &` from Terminal to start
it by hand. There is no cgo in Outpost's builds, so the item is drawn by a small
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

## First run

In order: open the controller's web UI and set the admin password (see above), add a node, load a model on it,
then use Chat.

**Setup steps.** On a fresh controller, right after the password, a short setup wizard walks through the rest. Every step after the password has **Skip**, and **Finish later** closes it from any step; it is shown once, to the admin, and never to a controller that was set up before it existed. Each step only changes a setting that already exists, so all of it can be changed later in Settings:

1. **Password** (the screen above).
2. **Name**: the name and color from Settings → Display and alerts → Name and color, and the address nodes will connect to (`--advertise`), so a wrong address is caught before the first paste.
3. **Where models live**: on the nodes (the default) or also keep a copy on the controller (Settings → Models → Model copies on the controller), plus an optional Hugging Face token for gated models. The controller's free disk is shown.
4. **First node**: the same one-paste join command as **Add node**, which turns into the node's name and hardware once it joins (a fresh code is ready for the next machine), and a box to run models on the controller itself.
5. **Starter model**: one row per online node with the best picks from **Pick best** and a **Load** button; download and load progress shows in the row and keeps going if you move on.
6. **Privacy and updates**: update checks (off, check, or check and install), blocking phoning home (off, on, per chat) and Local-only mode, with today's defaults, and the HTTPS certificate in use, with **Use my own certificate** to paste or choose a PEM certificate chain and key (the same upload as Settings → Security → Advanced → HTTPS certificate: connected nodes are re-pinned first, and the browser may ask you to accept the new certificate).

A summary follows, with **Start a chat**. **Settings → Storage and backup → Run setup again** opens the wizard again at any time.

Until a node has a model ready, the empty chat window (the page Outpost opens on) shows a short checklist in its centre: **Add a node** (opens the join command) or **Use this controller** (runs a node on the controller's own machine, see cluster.md), **Pick a model for <node>** (the same best-fit picker as on the Nodes page) and an optional cloud key (not needed, a node plans for free). Done steps are ticked. Each step you have not done has a ✕ to dismiss it (remembered in this browser). The card disappears once a node has a model ready or every step is dismissed.

**Which model to pick.** The **Models** page sizes every built-in model against your nodes and lists the ones
that fit first, so you rarely need this list. Roughly, by the memory a model can use (VRAM on a GPU, RAM on a
CPU node, unified memory on an Apple Silicon Mac):

- **2 GB:** *Qwen3.5 0.8B* (chat, reads images), *Qwen2.5-Coder 0.5B* (code), *Nomic Embed* or *Qwen3 Embedding 0.6B* (embeddings). Context is kept to 4096 so they fit.
- **4 GB:** *Qwen3.5 2B* (chat and small scripts; the suggested pick), *Qwen2.5-Coder 3B* (code; no longer suggested but still loadable).
- **6 to 8 GB:** *Qwen3.5 4B*, *Gemma 4 E2B*, *Gemma 4 E4B*.
- **8 to 12 GB:** *Qwen3.5 9B* (the default small worker; it fits an 8 GB card), *Gemma 4 12B*, *Qwen2.5-Coder 7B*.
- **12 to 16 GB:** *gpt-oss 20B* (fast, a good local planner), *Qwen3.5 9B Q8_0*, *Devstral Small 2 24B*, *Qwen2.5-Coder 14B*.
- **16 GB GPU with RAM offload, or 24 to 32 GB:** *Qwen3-Coder 30B-A3B*, *Qwen3.6 35B-A3B*, *Gemma 4 26B-A4B*,
  *Qwen3.6 27B*, *Qwen3.8 27B*, *Gemma 4 31B*.
- **64 GB and more** (large-RAM CPU servers): *Qwen3-Coder-Next 80B-A3B*, *gpt-oss 120B* (80 GB),
  *Qwen3.5 122B-A10B* (96 GB).

Mixture-of-experts models (names with A3B, A4B or A10B, and gpt-oss) read only a few billion weights per token,
so they run much faster on a CPU than their size suggests. Models marked **Vision** read images: their vision
projector file (`mmproj`) is downloaded with them and passed to llama-server automatically. Most of the newer
models (Qwen3.5, Qwen3.6, Qwen3.8, Gemma 4, gpt-oss) need a current llama.cpp build. When you add a model, choose where it lives:
- **Add · nodes download** (default): each node downloads it from Hugging Face when you load it.
  Uses no space on the controller; nodes need internet access.
- **Store on controller:** downloaded once to the controller and copied to nodes over your
  network. Uses controller space; nodes need no internet.

You can switch later: **Free controller space** or **Store on controller** on the library row.
**Store all on controller** (above the library, shown while any model is downloaded by nodes) does the same for every
such model at once, after a confirm that shows the total size and the controller's free space; with a network folder
marked *Download here* they go into that folder instead. vLLM folder models and models from a web address or an upload
are left as they are.

The library table fits a desktop window: the row buttons stack, and a model held by more than one node shows a
**N nodes** chip that opens the list. Drag the edge of a column heading to resize it; the widths are kept in this
browser, and double-clicking an edge goes back to automatic widths. On a narrow window the table scrolls sideways and
keeps its place when a download's progress updates or a **⋯** menu opens.

**Download models from.** Settings → Models → *Advanced: where models are downloaded from* replaces `huggingface.co` for the controller and every node (a mirror, a caching proxy, a copy inside your company). Empty keeps Hugging Face. The address must serve the same API and file paths as Hugging Face. Your Hugging Face token is only sent to huggingface.co, never to the address you set, so a gated model cannot be fetched through a mirror that does not serve it openly. Downloads are still checked against the SHA-256 the server publishes. The address is yours to trust: whatever it serves ends up on your nodes. ModelScope has a different API and is not supported. Nodes on an older version refuse a mirror address until updated. The model catalog needs no mirror: the controller keeps the last good catalog it verified in its data folder.

**Pause and resume.** A controller download has **Pause** on its library row; the partial file stays and **Resume** continues from it, also after the controller restarts (a download that was running then comes back as *paused*). A model a node is downloading for a load shows **Pause** on that node's progress line; **Resume** there loads the model again and the node continues from its partial files. A node on an older version ignores Pause and finishes the download.

**File checks.** Once a model is ready (downloaded, uploaded, added from a disk or a network folder) the controller reads its files' headers in the background. The model can be used right away; the check never blocks or removes it. If something looks odd, a **File warning** badge appears next to the model's name on the Models page; open it to read what was found: a GGUF header llama.cpp cannot read, a file shorter than its header says (cut short while copying), or a chat template that contains a web address, reaches into Python internals, hides text with invisible characters, gives the model orders such as "ignore previous instructions", or is unusually long. For Hugging Face folder models (vLLM) the template in `tokenizer_config.json`, `chat_template.json` or `chat_template.jinja` is checked. Models already in the library are checked once after an update, and again whenever their files change. Hugging Face downloads are also compared with the SHA-256 Hugging Face publishes while they download; a file that does not match is removed and the download fails, as before. A model found on a node's disk is not checked (its files are not on the controller). These are warnings: a template with a link can be harmless, so read it and decide.

**Add from a web address.** *Add from a web address* (Models page) takes a direct link to a `.gguf` file from any website. **Check** asks the server for the first bytes only and shows the file name, size and how it fits your nodes; for a split model give the link to part 1 and the other parts are found. An optional SHA-256 is checked after the download. Only `http://` and `https://` links without a password work. The controller refuses addresses on this machine or your local network (and redirects to them) unless you tick *Allow addresses on my local network*. The model is downloaded to the controller, and nodes copy it from there. It has no Hugging Face source, so *Free controller space* and *Release to a node* are not offered for it.

**Upload a model.** *Upload a model* (Models page) sends one or more `.gguf` files from your computer to the controller in 32 MB pieces. The controller keeps what has arrived, so after a dropped connection, a reload or a controller restart you choose the same files again and it continues. Choose all parts of a split model at once, and the `mmproj` file for a vision model. Each file must start with `GGUF`; its SHA-256 is recorded. An uploaded model behaves like any controller-stored model, except that it cannot be released or freed (the controller's copy is the only copy; remove the model to delete it). A reverse proxy in front of the controller must allow request bodies of at least 64 MB.

**Pinned models and models found on a disk.** A **pinned** model is never removed from a node by the automatic clean-up that frees disk space there (disk full, or a node's storage limit). Only you pin: **Pin** in a library row's ⋯ menu, or adopting files found on a disk (see below; those may be the only copy). The *Pinned* tag shows on the row and **Unpin** lets a node reclaim it again. Everything else, whether you added it from the catalog, Hugging Face, a web address or an upload, or Outpost placed it, is not pinned: when a node needs room it removes the copies of unpinned models it is not using, least recently used first, and only after those the oldest encrypted chat caches. A removed copy is fetched again the next time the model is loaded there; the library entry stays. (For one day of builds in December 2026 every model added by hand, and every older one, was pinned by rule. Those pins are dropped at the first start of a newer version; pin again the ones you want kept.) Above the library, *Found on a disk, not in the library* lists GGUF files that were copied by hand into the controller's `models` folder or a node's: **Add to library** checks their SHA-256 and keeps them (on a node, it writes the manifest there; nothing is copied or deleted). A model found on a node is held by that node only; other nodes copy it from there over the network. Loose files are moved into a folder named after the model. A folder with an unfinished download (`.part`) is not offered.

**Sampler settings.** A library row's **Sampler settings…** sets temperature, top-p, top-k and min-p for that model. They apply to chat and `/v1` requests that send no value of their own; anything a request sends wins, and an empty box keeps the model family's default. A row with settings shows *Custom sampling*. Nodes on an older version apply only temperature and top-p.
Library rows and Hugging Face file lists show a badge per node: **fits in VRAM**,
**split VRAM + RAM (slower)**, **runs on CPU** (node without a GPU) or **does not fit**. It is an
estimate: the weights plus a rough KV cache at the suggested context size, not read from the file.
With more than 6 nodes the badges become one per kind ("fits in VRAM on 5"; hover for the names), a model
held by more than 3 nodes shows "N nodes ▾" with the list, and a library row keeps **Load on…** and folds
the other buttons into **⋯**. Long help paragraphs show two lines with a **More** link.

**What would unlock more** (a closed card above Discover models) lists the next few built-in models that are bigger than anything your nodes already run well, and says what is missing: about N GB more RAM in a named node would let a model run (slowly, from memory), or about N GB of GPU memory would run it fully on a GPU. It is advice only, worked out from model sizes and node memory with the same estimates as the fit badges; it does not measure or promise speed. Apple Silicon nodes get no GPU hint because their memory is shared. It is hidden when there is nothing bigger to suggest.

**Discover models** lists the built-in models as compact rows, the ones suggested for your nodes first (the best ten show until **Show all N models**; a search or a filter always shows every match),
with a search box and filters (**Fits my nodes**, **Fits in VRAM**, **Vision**). Each row says how many
online nodes it fits (hover for each node); the per-node detail is in the **Add and load on…** picker,
and the **▾** next to it has **Add · nodes download** and **Store on controller**. **Store on controller** is also a
button of its own beside it, and beside **Load on…** for a model in the library that nodes download. On a ready model,
**Load on N nodes it fits** loads it on every online node where it fits fully in VRAM (this replaces
whatever those nodes had loaded). **Load on…** opens a node picker (fit per node, and which model it
would replace). A built-in model that is not in the library yet has **Add and load on…**, which adds it
(nodes download it) and loads it in one step. A **Recommended** tag shows which node a model is the pick for.
1. **Nodes** (sidebar): a one-line summary on top (online, models loaded, jobs, total speed, free VRAM,
nodes that need attention), then one row per node, grouped into Needs attention, Healthy and Offline:
name with an update chip when a newer version is available, OS and version, the loaded model, CPU, RAM,
VRAM and disk bars, speed, a fix button for the first problem (failed load, model error, paused, no Vulkan,
low disk under 10 GB) and **Details**. Click a row (or **Details**) and a details panel opens on the
right with the node's full card (every control: idle unload, benchmark, stored models, tools, exec and
sandbox, Pause, Restart, Logs, Rename, Remove, Run) and its recent jobs, while the list stays in view: click
another row to switch, use the arrows in the panel header to step through the nodes, and close it with the
cross, Esc, or a click on empty space. The panel floats over the page and the page underneath does not move; on a phone it fills the screen.
(The card Grid view and the Detailed list view were removed; a browser that had one saved opens on the List.)
**Many nodes.** From 8 nodes on, the page switches to a compact layout: a **filter bar** (search by name,
host, OS, GPU, loaded model or label; quick filters All, Online, Offline, Needs attention, Has GPU, No model
and Can update, each with a count; one chip per label; **Sort** by status, name or speed, remembered in this
browser) and one-line rows with a column header (offline rows keep **Wake** where it works). The update bar
above the list says how many nodes can update. **Recent jobs** shows the latest 8 with a node filter, a status filter and **Show more**. Housekeeping calls (chat titles, memory notes, summaries, benchmarks, update checks) are left out unless they failed; tick **Background** to see them. The **need attention** tile counts nodes with a warning and nodes that are offline (not ones asleep under Sleep when idle). The offer to install OpenSCAD shows only once someone in that browser has opened New 3D model.
**Pick best** (on every List row and the full card, next to **Load model…**) opens a short
list of the three best coding models for that node, best first, each with how it fits, the expected
speed on CPU machines, the reason and how much would be downloaded. Choose one and press **Load this
model** (the model loaded now is unloaded first), or **See all models…** for the full Load dialog. If
nothing fits, it says why. It uses the same ranking as **Recommended**.
**Pick best for all** (admins, in the Nodes header next to **Check cluster**) does the same for every node at
once. It first shows a proposal, one coding model per node with what it replaces and what would be
downloaded, and changes nothing until you press **Load these models**. Nodes are handled strongest first; when a
node's second or third pick is nearly as good (same fit, at least 60% the size) and no other node got it, the
node takes that one, so the cluster holds different models (useful for peer review) rather than copies of one.
Offline, paused, Manual, outside-hours and pooled nodes, and any node running a job or setting up a model, are
left alone and listed under "left alone"; the check is repeated when you confirm, so nothing running is
interrupted. Each change shows up in the Ready models log with **Undo**.
The full card shows **Recommended**: the biggest coding model that should still run fast on that
node, with the reason and a one-click **Load**. How it is chosen:
- A model that fits fully in GPU memory counts as fast.
- A model split between GPU memory and system RAM gets a speed estimate from the share that stays
  in VRAM. A mixture-of-experts model reads only a few percent of its weights per token, so a big
  one split this way can beat a smaller model that fits in VRAM; a dense model that would crawl
  cannot. This estimate is rough and has not been compared with real hardware.
- A CPU machine (including a Linux node with a GPU but no Vulkan driver, which runs the CPU build)
  is ranked by speed: the node times its own memory (about a second, at start-up) and the controller
  reads each model's GGUF header to see how many weights one token reads.
- An Apple Silicon Mac runs the model on its GPU from unified memory. Its estimate is the CPU one
  times 1.5, which is a guess until that Mac has a benchmark.
- **Speed floor.** A model expected to run slower than about 5 tok/s on that node (CPU, Apple Silicon
  or split) is not recommended while a faster one fits. If nothing reaches 5, the fastest model at
  3.5 tok/s or more is still recommended, with a note that it is under your target. Under 3.5 there is
  no pick; the models stay in the Load dialog with a slow warning. A target below 5 lowers both limits.
- **Target speed.** A slider beside *Context size* in the Load dialog (and one at the top of the Pick
  best dialog) sets the tok/s you want from this node, 2 to 32 or any number from 1 to 100. The
  default is 8. The pick is the biggest coding model estimated at or above the target; if none
  reaches it, the biggest at half the target or better, then the fastest. It is saved per node and
  applies to CPU machines, split GPU + RAM picks and Macs. A model that fits fully in VRAM has no speed
  estimate, so the target never rules it out. The estimates behind it (memory speed x 0.6 on CPU,
  x 0.7 more for mixture-of-experts, VRAM part 8x faster when split, x 1.5 on Apple Silicon) are
  untuned guesses until compared with real hardware.
- The pick shows **~N tok/s** where there is an estimate; under half the target (4 tok/s by default)
  it is marked slow in orange. At or above the target (8 by default) counts as fast. A benchmark of a model on the node replaces the estimate for that
  model (and, on CPU machines and Macs, rescales the others).
- Sizes are checked against the memory that is free now: what other programs hold (a game, a
  browser) is left alone and the reason says so. The node's own loaded model does not count,
  because loading another one frees it. On CPU machines this is cautious only when the system
  reports the memory as used.
- A model that is not on the node yet is skipped when the disk is too small, or when it would pass
  the node's storage limit. If the limit is set to remove old models, their space counts as room
  and the reason says older models will be removed.
- Nothing is picked when no llama.cpp build exists for the node.

   The estimates are conservative guesses until you compare them with real benchmarks; the full
   **Load model** list still offers every model.
   Otherwise click **Load model** on a node. **Context size** is a slider (powers of two from 2K up to the
   model's trained context, or 128K when that is not known) with a box beside it for an exact number. Under it,
   the dialog shows the context cache that size needs and the total with the weights, and turns amber when that
   is more than the GPU memory, more than the node can hold, or past the trained context. The controller reads
   the model's GGUF header (layers, KV heads, head size, sliding window) when the model is added, from its own
   copy or by streaming only the header from Hugging Face; until the header is read it falls back to the rough
   estimate above. **Largest that fits** sets the biggest context whose estimate stays within the node's VRAM
   (or RAM on a CPU node, or VRAM plus RAM when the weights alone do not fit the GPU), with 10% spare because the
   estimate is not exact.
   **Context cache** shrinks the context memory: 8-bit uses about half (answers are nearly identical), 4-bit about a
   quarter (a small loss in quality), so a longer context fits; the estimate follows the choice. It needs flash
   attention, which llama.cpp turns on by itself where it can (**Advanced → Flash attention** forces it on or off).
   **Experts in system RAM** appears for mixture-of-experts models (the controller reads the expert sizes from the
   model file): *All experts* passes `--cpu-moe` to llama.cpp, *First layers only* passes `--n-cpu-moe N`. The
   attention weights and the context cache stay on the GPU, so a model larger than the VRAM can run much faster than
   with a plain spill; the hint and **Largest that fits** count the experts against RAM instead of VRAM. If the extra
   arguments already contain `--cpu-moe` or `--n-cpu-moe`, those win. Needs a llama.cpp build new enough to know the
   flags; untested on real hardware.
   **Calls at once** (2 to 4) lets a big node run that many model calls in parallel, for example writing one subtask
   while reviewing another. Each call keeps the full context size, so the cache needs that many times the memory;
   the estimate includes it, and the dispatcher gives the node that many calls. **Advanced → Draft model** loads a
   small model of the same family (same tokenizer, under half the main model's size; a fifth or less works best)
   for speculative decoding: it guesses a few tokens ahead and the main model checks them, often 1.5 to 2 times
   faster for code on a GPU. A draft from a different family makes llama.cpp refuse to start, and the load fails
   with its message. Outpost does not measure the gain by itself: compare the tok/s on the node card with and
   without it. The node card lists these options next to the speed. Outpost installs llama.cpp on the node (Vulkan for
   GPUs, CPU otherwise), gets the model onto the node, and starts it. Downloads resume if
   interrupted and are checked against Hugging Face's SHA-256. Progress shows on the card. The node
   reloads the same model by itself after a reboot or update.
   **Integrity re-check:** after a node starts on a new Outpost version it hashes each stored model once in the
   background and compares it with the SHA-256 recorded when the model arrived (a model about to load is checked
   first). A mismatch means the file is corrupt on disk: the node deletes that model and reports it, and loading
   it again fetches a fresh copy. A model whose files have the same size and modification time as at a check in
   the last 7 days is not hashed again after an update, so a node that follows every build does not hold its
   first load for minutes each time; `node.log` says when a load waits for a check.
   **Node-to-node copies:** if another online node already holds the model, the new node copies it from up
   to 3 such nodes over the LAN (TCP port 8444, 64 MiB chunks, resumable) instead of downloading again or
   pulling it from the controller. The controller supplies the expected SHA-256, the peers' certificate
   fingerprints and a one-time token; the node pins each peer's certificate, checks every chunk and then the
   whole file, and only a match is stored. A peer that sends bad data is skipped for an hour. If no peer
   works, it falls back to Hugging Face or the controller as before. A model stored on the controller is freed
   there automatically once a node has been sent it and reports holding it (unless another node is still being sent
   it; **Settings → Models → Model copies on the controller → Advanced** keeps the copy as well, and it is always kept while Local-only mode is on, because it could not be downloaded again); **Release to a node** (Models tab) copies a stored model to the online node with
   the most free disk and then frees the controller's copy, so that node becomes the seed. `outpost install node` opens port 8444 in ufw, firewalld or (Windows, as
   administrator) Windows Firewall when one is active. Nodes started by hand may need that port opened.
2. Turn on **Allow commands** on at least one node so tasks can run their tests.
   Exec nodes list the tools they have (Go, Python, Node, gcc, git, zip, Chromium; rescanned hourly)
   on their card. The planner is told what each node has and which shell it uses, and each test or
   setup command goes to a node that has the tool it starts with. For Go, click **Install Go** on the
   node you choose: the controller downloads the official release once, checks its SHA-256 and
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
   **Command sandbox (Linux nodes).** Commands run in a sandbox, set in Settings → Security → *Command sandbox* and per
   node on its card (*default*, *off*, *basic*, *strict*). *Basic* (the default): a command can only
   change files in its own job folder, a private temporary folder and its task's build cache; it can read
   system folders (`/usr`, `/lib`, `/bin`, `/opt`, a few files in `/etc`) and Outpost's toolchains but not
   your home folder, SSH keys, Outpost's data or other jobs; the environment is cleaned (no tokens from
   the node; proxy and Go module settings are kept); it has no special rights and cannot write huge
   files. The network stays open. *Strict*: the same, with the network off except for steps that download
   packages (`go mod download`, `npm install`, `pip install`, `git clone`, …) and commands you type under
   **Run…**, plus a deny list for dangerous system calls. A failing command whose output looks like a
   blocked file or network access gets a note so the fixer does not rewrite working code. The node card
   shows *Sandboxed*, *Partly* or *Off*, and what is enforced when you hover. Needs Linux 5.13 or newer
   for file confinement; *strict* is refused on kernels that cannot do it, *basic* quietly does less.
   Tools installed in your home folder (`~/.cargo`, `nvm`) are hidden from commands: install them under `/usr/local`
   or `/opt`, or set `OUTPOST_SANDBOX_EXTRA_RO` (colon-separated folders) in the node's service environment.
   Of `/dev`, commands see only `/dev/null`, `/dev/zero`, `/dev/full`, `/dev/random`, `/dev/urandom`, `/dev/tty`,
   `/dev/ptmx`, `/dev/shm` and `/dev/pts`; disks, GPUs and other devices are out of reach. A test that needs the
   GPU (CUDA, ROCm, Vulkan) fails in the sandbox unless you list its devices in `OUTPOST_SANDBOX_EXTRA_RW`
   (colon-separated, for example `/dev/dri:/dev/kfd` or `/dev/nvidia0:/dev/nvidiactl:/dev/nvidia-uvm`).
   Test commands that start with a download step run with the network open for the whole step. If a build
   breaks and you suspect the sandbox, set the node to *off* and compare. Windows and macOS nodes run
   commands without a sandbox.
3. **Settings (optional):** add a Claude API key to use Claude as the planner, or an OpenRouter key to plan with any
   model OpenRouter offers. Without a key a local model on one of your nodes plans for free.
4. **New task:** in Chat, switch to **Task**, describe what to build and click **Start task**. See [Using tasks](using-tasks.md).


## Model folders on the network

If you already keep GGUF models on a NAS or file server, the controller can use that folder as part of its model library instead of keeping its own copy. The controller's operating system mounts the NFS or SMB share, and Outpost reads the mounted folder, which you add under **Settings → Models → Model folders on the network**. The running service never mounts anything itself (it is not allowed to) and never sees a share password. On Linux and macOS, **Mount a share** in that card does the mounting for you from a server and a path (see below); on Windows, enter the share as `\\server\share`. Nodes never need the share: they copy a model from the controller (which reads it from the share) or from another node that has it, as for any model stored on the controller.

Each folder in the list shows whether it answers, how many models it holds and how much space is free. The controller reads every folder at start, every two minutes and when you click **Rescan now**; it looks four folder levels deep and skips hidden folders, symbolic links and folders with an unfinished `.part` file. In each folder, every GGUF file (or complete set of split parts) is one model, and a vision projector (`mmproj`, F16 first) in the same folder goes with each of them.

- Models in the folder show on the Models page under *Found on a disk, not in the library*, with **Add to library** and **Add all N from (folder)**. Adding reads each file once to check its SHA-256 (one model at a time, so a large model over a 1 Gbit/s network takes a few minutes); nothing is copied to the controller. Such a model has a *Network folder* tag and is not pinned (the folder keeps the original).
- **Add new models** (per folder) adds every model that appears in the folder by itself, the same way.
- **Download here** (one folder at most) makes models you store on the controller (Hugging Face with *Store on controller*, or *Download from URL*) download into `<folder>/<model name>/` instead of the controller's disk. Uploads from the browser still go to the controller. Turning it on checks that the controller can write there first. It also puts a small file, `.outpost-download-folder`, in the folder's root, and a download starts only while that file is there: when the share is not mounted (a mount made by hand that did not come back after a restart), the path is an empty folder on the controller's own disk, and the download fails with a message that says so instead of filling that disk. Leave the file in place; unticking and ticking **Download here** writes it again. A folder that was already the download folder before this check gets the file by itself at the next scan if it holds an earlier download. **Remove** on the Models page deletes the files of a model Outpost downloaded into the folder; it never deletes a model it found there (that only leaves the library). Models in a network folder are never freed automatically and cannot be released to a node: the folder is the library.
- If the folder stops answering (the NAS is off, the mount is gone), the folder row says *Not found* or *Not responding*, its models get a *Folder offline* tag, and loading one on a node that does not have it yet fails at once with that reason. Nodes that already hold a copy keep running it. The tag clears by itself when the folder answers again.
- If a file in the folder changes size or disappears while the folder answers, the model turns failed; **Check again** reads and checks it again.
- Removing a folder from the list deletes nothing in it. Its library models stay listed but cannot be sent to nodes until you add the folder again.
- The controller does not check network folder files in its weekly integrity check (that would read the whole NAS every week); the two-minute scan checks their sizes, and a node checks the SHA-256 of every copy it receives.

**Mount a share (Linux and macOS).** Choose NFS or SMB, enter the share (`192.0.2.20:/volume1/models` or `//192.0.2.20/models`), the SMB user name and optionally a name, and click **Show the command**. Outpost adds the folder (`/mnt/outpost/<name>`, on macOS `/System/Volumes/Data/outpost-shares/<name>`) and shows one command to paste on the controller's machine, for example:
```
sudo outpost share mount nfs '192.0.2.20:/volume1/models' --name 'models'
sudo outpost share mount smb '//192.0.2.20/models' --user 'admin' --name 'models'
```
The command the page shows names the running Outpost by its full path (for example `sudo '/var/lib/outpost/controller/agent/outpost-1.4.2' share mount ...`), because plain `outpost` is the copy the first install put in `/usr/local/bin`, and updates from the web UI do not replace it. A copy from Outpost 1.x that knows `share` passes the command on to the version the service runs; an older one only prints its usage, so copy the command from the page.
It installs the mount helper if it is missing (`nfs-common`/`nfs-utils` or `cifs-utils`, with the system's package manager; `--no-install` refuses instead), asks for the SMB password at the terminal and keeps it in `/etc/outpost/shares/<name>.cred` (root only, mode 600), adds an entry marked `# outpost-share <name>` to `/etc/fstab` with the options below (the old file is kept as `/etc/fstab.outpost-bak`), and mounts the share. The folder row turns *Reachable* by itself within about 10 seconds of the mount (a folder that is not found is looked for again every 10 seconds; **Rescan now** does it at once). On macOS it writes an autofs map, `/etc/auto_outpost` (root only; the SMB password is in it), and adds it to `/etc/auto_master`. Then click **Rescan now**. `sudo outpost share list` shows the shares it added; `sudo outpost share unmount <name>` unmounts one and removes its entry and password file (nothing on the share is deleted). `/mnt` is writable for the confined Linux service, so **Download here** works on such a share if the share itself lets root write.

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

Windows: the controller service runs as Local System, which does not see drive letters mapped in a user's session. Use the UNC path (`\\nas.example.local\models`) and give the controller computer's account (`DOMAIN\COMPUTER$`, or on a workgroup NAS a share that allows it) read access, and write access for **Download here**; or run the Outpost service as a user who has access.

macOS: shares mounted in Finder belong to the signed-in user and disappear at log-out. Mount it for the system with autofs instead: add `/-  auto_nas` to `/etc/auto_master`, create `/etc/auto_nas` with a line such as `/System/Volumes/Data/nas/models  -fstype=smbfs  ://user:password@nas.example.local/models` (or `-fstype=nfs 192.0.2.20:/volume1/models`), make it readable by root only, and run `sudo automount -vc`. Then add `/System/Volumes/Data/nas/models` in Outpost.
