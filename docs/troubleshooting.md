# Troubleshooting

What to do when installing, joining a node, loading a model or a first chat does not work. Find the step or the
message you see; each entry says the likely cause and the fix. For the normal path, see
[Getting started](getting-started.md).

Part of the [Outpost user guide](USER-GUIDE.md).

## Index

Find what you see, then follow the link.

| What you see | Go to |
| --- | --- |
| The install line fails, or the controller does not start | [Installing the controller](#installing-the-controller) |
| The web page does not open, or you cannot sign in | [The web UI](#the-web-ui) |
| The Add node command fails | [Adding a node](#adding-a-node) |
| A node shows offline or "never connected", or a firewall is in the way | [A node will not connect](#a-node-will-not-connect), [Ports and firewalls](#ports-and-firewalls) |
| A node drops out again and again, or its model server keeps crashing | [A node keeps dropping out](#a-node-keeps-dropping-out-or-misbehaves) |
| Certificate warnings, "fingerprint mismatch", a tool that rejects the certificate | [Certificates](#certificates-tls) |
| A model will not download or load, or is slow | [Models do not download](#models-do-not-download), [Models do not load](#models-do-not-load) |
| Your internet connection is down | [The internet is down](#the-internet-is-down) |
| An update fails, waits or was rolled back | [Updates and rollback](#updates-and-rollback) |
| A test or command is blocked, or does not run at all | [Commands and the sandbox](#commands-and-the-sandbox) |
| Chat or a task says no node is ready | [Chat and tasks](#chat-and-tasks) |
| Hermes, OpenClaw, Telegram or Discord does not work | [Integrations](#integrations) |

## Where to look first

| What | Where |
| --- | --- |
| Controller log | `journalctl -u outpost-controller -f` on the controller |
| Node log, Linux | `journalctl -u outpost-node -f` on the node, or **Logs** in the node's details on the Nodes page |
| Node log, Windows | `C:\ProgramData\outpost\node\node.log`, or **Logs** in the node's details |
| Node log, macOS | `/Library/Application Support/outpost/node/node.log`, or **Logs** in the node's details |
| Node run by the controller itself | `local-node/node.log` in the controller's data folder (`/var/lib/outpost/controller`) |
| Check one machine | `outpost doctor --controller https://192.0.2.10:8443` on that machine: data folder, disk, whether the controller answers, its certificate, the clock, port 8444, CPU, RAM, GPU and Vulkan. On a Linux node that has joined, run it without `sudo` (or pass `--data ~/.outpost/node`) so it reads the node's own folder |
| Check every node | **Check cluster** on the Nodes page: a short model call, a command (if allowed), the file-sharing port, disk, clock, version and llama.cpp build of every online node, with a fix for each problem |
| A clock that is wrong | *Clock off* on the Nodes page names a node; a red line at the top of the page means the controller's own clock ([what it does then](operations.md#where-things-live)) |
| Version | The Nodes page for each node, the account menu at the bottom of the sidebar for the controller. `outpost version` on a machine shows the program that was installed there, which can be older than what runs; it then says so ([more](operations.md#commands-you-type-after-an-update)) |

## Installing the controller

**`sha256sum: WARNING: 1 computed checksum did NOT match`, or `curl: (22) ... 404`.** The download was cut short, or
the release was replaced while you downloaded it. Run the line again. A mismatch that stays is worth a bug report:
do not install that file.

**`install currently supports Linux with systemd`** or **`systemctl not found`.** The controller installs as a
service only on Linux with systemd. On macOS, Windows or Linux without systemd, run it in the foreground with
`outpost controller` (add `--data DIR` to choose its folder) and start it however that system starts programs.

**`install needs root`.** Run the command with `sudo`.

**`sudo: ./outpost-linux-amd64: command not found`.** The downloaded file may not be run yet: `chmod +x outpost-linux-amd64`,
in the folder it is in.

**`manifest unknown` from Docker.** That version has no image. Images start with 1.6.0 and are named without a `v`
([Docker](containers.md#updating-and-going-back)).

**`This machine cannot confine the service`.** Some containers cannot set up the service's file-system
confinement (an unprivileged Proxmox LXC container without "nesting"). The controller is installed anyway,
without confinement. To have it confined, turn on nesting for the container and run the install line again.

**The controller does not start and the log names `secret.key`, or `tls.crt` and `tls.key`.** The file is there but
damaged or unreadable, and so is its second copy (`.bak`), which is otherwise used by itself. The controller no longer replaces it with a new one, because a new `secret.key` cannot read the
stored keys and passwords and a new certificate cuts every node off. Restore the file from a backup. With no backup:
delete `secret.key` and `secret.key.bak` and enter the keys again in Settings, or delete `tls.crt`, `tls.key` and their `.bak` copies and run
`outpost repin --fingerprint ...` on each node.

**`another Outpost controller is already running with the data folder ...`.** Two controllers must not share one data
folder: the second would remove files the first is using. The controller that starts second waits up to 20 seconds
(an update or a restart hands over in that time) and then ends with this message, without changing anything in the
folder (on Windows a copy started by hand may first check the key files and its list of installed versions). Stop the other one first (`sudo systemctl stop outpost-controller`, or end the copy started by hand), or give
this one its own folder with `--data`. A crash or a power cut leaves nothing that blocks the next start; the file
`controller.lock` in the data folder may stay and means nothing by itself. On a network folder without file locks the
controller starts anyway and its log says `could not be locked`: then make sure yourself that only one uses the folder.
`outpost reset-password` and the other commands work beside a running controller as before.

**The `Web UI:` address is wrong** (another network card, a VPN address, `<this-machine's-IP>`). Run the install
again with `--advertise https://HOST:8443`, using an address or DNS name every node can reach. Do this before adding
nodes: a node remembers the address it joined with.

## The web UI

**The page does not open at all.** In order:
1. Use `https://`, not `http://`, and the port the install printed (8443 unless you passed `--listen`).
2. On the controller, `systemctl status outpost-controller` should say `active (running)`. If not, read the end of
   `journalctl -u outpost-controller`.
3. If the controller has a firewall, open the port: `sudo ufw allow 8443/tcp`, or
   `sudo firewall-cmd --permanent --add-port=8443/tcp && sudo firewall-cmd --reload`. The installer does not open it.
4. From the browser's machine, `curl -k https://192.0.2.10:8443/` should print HTML. If it times out, something
   between the two machines (a router, a VLAN rule, a cloud security group) blocks the port.

**"Your connection is not private" or "Potential Security Risk Ahead".** Expected: the controller makes its own
certificate. Continue past the warning (Advanced, then proceed or accept). To stop the warning, install a
certificate your browsers trust under Settings → Security and tokens, or in the last setup step.

**"This address is not allowed to do first-run setup".** Only private and local network addresses may choose the
first password, so a controller on a public server is not taken over by whoever finds it first. Open the web UI
from your local network, or run the install line again with `--setup-allow-from 203.0.113.7` (your address; a
range such as `203.0.113.0/24` works, or `any`). This applies only until a password exists.

**Someone else set the password, or you forgot it.** On the controller run `sudo outpost reset-password`. Type a
new password, or leave it blank to choose one in the web UI again (open it right away). It restarts the service and
signs everyone out. `--user NAME` resets one person's password when there are several accounts.

**"Too many failed sign-ins" when signing in.** After 10 wrong passwords for one name from one address in 15 minutes, that name is
blocked at that address for 15 minutes. Wait, or use `sudo outpost reset-password`.

## Adding a node

**The copy button does nothing, or a browser add-on says it blocked a "ClickFix" attack.** Some add-ons block copying
commands that look like web-to-shell attacks. Open **Other ways** in the Add node dialog: **Download** the program
for the node and run the short `install node --join` command shown there instead.

**The `curl ... | sh` line prints nothing and nothing is installed.** The script was not served. Run the `curl` part
on its own without `| sh` to see why:
- `curl: (22) The requested URL returned error: 401`: the code was already used or is older than an hour. Codes work
  once. Open **Add node** again (or click **New code**) and paste the new command.
- `curl: (22) ... 403`: the node's address is not a private or local network address. Run the controller install
  again with `--setup-allow-from` naming the node's address or range, or copy the program to the node yourself (see
  [Getting started](getting-started.md#5-add-a-node)).
- `curl: (7) Failed to connect` or `curl: (28) ... timed out`: the node cannot reach the controller. Check the
  address in the command (it is the controller's advertised address, see above) and port 8443 on the controller's
  firewall. `outpost doctor --controller https://192.0.2.10:8443`, run on the node with a copied program, says which
  part fails.
- `curl: (90) SSL: public key does not match pinned public key`: the controller's certificate changed after the
  command was made. Open **Add node** again for a fresh command.

**"The controller has no Outpost program for linux-arm64"** (or another system). The controller could not download that
program from GitHub. Upload the five programs from the [releases page](https://github.com/outpost-mp/outpost/releases)
under **Nodes → update bar → Details**, or copy the program to the node yourself.

**"A new node must not be newer than its controller".** The controller could not get the program of its own version
for that system, only a newer one. Update the controller on the **Nodes** page, then copy a new command from
**Add node**.

**Windows: "Open PowerShell as Administrator and paste the command again".** Right-click Start, choose
**Terminal (Admin)** (or Windows PowerShell (Admin)), and paste again. The code was not used, so it still works.

**Windows: Defender or SmartScreen blocks the program.** Outpost's programs are not code-signed. The installer adds
a Defender exclusion for `C:\ProgramData\outpost`; for a program you downloaded yourself, right-click it,
**Properties**, tick **Unblock**. See [BUILDING.md](BUILDING.md) to check a download's signed checksum first.

**macOS: "cannot be opened because the developer cannot be verified".** A program downloaded in a browser carries
a quarantine flag. Clear it with `xattr -d com.apple.quarantine ./outpost-darwin-arm64` and run the command again.
The `curl ... | sh` command does not need this.

## A node will not connect

**The node joined but shows as offline, or "never connected".**
1. Read the node's log (table above). `connected to https://...` means it reached the controller; anything else
   names the problem.
2. `no route to host` on a Mac: macOS blocks programs from the local network until allowed. The installed system
   service is exempt; a node started by hand needs **System Settings → Privacy & Security → Local Network** turned on
   for `outpost`.
3. `controller certificate fingerprint mismatch`: see [Certificates](#certificates-tls).
4. Run `outpost doctor` on the node: it checks the connection, certificate and clock.

**A small node goes offline in the middle of an answer and comes back minutes later.**
It may be running out of memory: look at its RAM on the Nodes page while it answers. llama-server keeps earlier
prompts in RAM so it can pick them up again; Outpost limits that to a sixteenth of the machine's RAM (512 MB on an
8 GB machine) unless that would be more than llama-server's own limit of 8 GB. To set it yourself, add
`--cache-ram` and a size in MiB (0 turns it off) to the model's extra arguments. If the RAM is still nearly full,
use a smaller model or context length.

**A node on a slow or shaky connection (Wi-Fi, a VPN, another building).**
Outpost puts up with a lot: seconds of delay, a third of the packets lost, or a line as slow as an old modem only make it
slower. When the connection breaks for less than a minute, the node goes on with its work and hands in the results
once it is back; copies and updates go on where they stopped. After a minute it stops its commands. A pool is the
exception: it needs a wired connection ([Pooling](cluster.md#pooling-memory-experimental-off-by-default)).

## A node keeps dropping out or misbehaves

Open the node on the Nodes page and read **History**: it is kept on the controller, so it is there while the node is
offline. Under the time it happened you see:

| History says | It points to |
| --- | --- |
| **Connection lost: no heartbeat for ...** | The machine froze, lost power or lost its network. Nothing closed the connection |
| **Connection lost: it was cut** | It ended at once: Outpost or the machine stopped, or a device in between closed it |
| **... nearly out of memory** | The last report had 95% or more of the RAM in use. Use a smaller model or context length |
| **back after ...: the machine restarted** | A crash, a power cut or an update of its system. Look at its system log from before the restart (`journalctl -b -1 -e` on Linux) |
| **back after ...: Outpost restarted there** | Outpost stopped and its service started it again. The node log says why; with an *out of memory* entry beside it, the system stopped it |
| **back after ...: Outpost kept running there** | The network between them, or a machine that froze or slept for a while. The line below it says how the node saw the break |
| **The machine ran out of memory ...** | Linux stopped a program to free memory. In a container this counts for the whole host. The model server is the first to go, so the node itself stays online; load a smaller model, or this one with a smaller context ([what fits on which machine](install.md#how-small-a-machine-can-be)) |
| **... the connection to X, which lends this model memory, was lost** | The link between two pooled nodes broke, or the helper stopped. The model is loaded again by itself |
| **The model server crashed** | llama-server, vLLM or the memory-lending server ended by itself; for llama-server the text is the end of its output. **Logs** has the rest. It is started again by itself; when that does not work, the node shows the load as failed with the reason (*could not be started again*): load the model again |

**Several restarts within a few minutes, early in the morning, on Ubuntu or Debian:** the system's automatic package
upgrades. When a library that llama-server uses is replaced, `needrestart` restarts the whole Outpost node service, once per
batch of packages. The model is loaded again within seconds, but an answer that was being written at that moment is cut off.
`/var/log/unattended-upgrades/unattended-upgrades-dpkg.log` names `outpost-node.service` if this was it. To keep the node
running through upgrades, put this line in `/etc/needrestart/conf.d/outpost.conf`:

```perl
$nrconf{override_rc}{qr(^outpost-node\.service$)} = 0;
```

The model server then keeps using the old libraries, without their security fixes, until you restart the node yourself.

The line under a lost connection is the node's last report before it: memory, swap, a hot GPU, a nearly full disk and
what it was doing. The controller's log has the same words, and so does the *Node offline* notification in short.
Nodes on an older Outpost report no restarts or crashes. To watch for this, use
[Prometheus](operations.md#notifications) with the alert rules in `docs/grafana/outpost-alerts.yml`; for a bug
report, **Download diagnostics** includes every node's History as `node-history.txt`.

## Ports and firewalls

| Port | On | Who connects to it | If it is closed |
| --- | --- | --- | --- |
| TCP 8443 (or your `--listen` port) | Controller | Browsers, every node, API tools | The page does not open and nodes cannot join. The installer does **not** open it |
| TCP 8444 | Every node | The controller (files over 1 MiB) and other nodes (model copies, pooling) | Model copies and large files fail. The node installer opens it in ufw, firewalld or Windows Firewall when one is active |
| TCP 8446 and 8447 | Controller, only with [Hermes or OpenClaw](integrations.md#hermes-in-outpost) installed | Browsers | The app's page does not open. The installer does **not** open them |

Nothing else has to be open, and nothing should be forwarded from your router. The controller also needs outbound
HTTPS to `github.com` for releases and llama.cpp, and nodes (or the controller) to `huggingface.co` for models. If you use them, it also needs Docker Hub (Hermes) or
GitHub's container registry `ghcr.io` (OpenClaw) to install and update, `api.telegram.org` for Telegram, and `discord.com`
with `gateway.discord.gg` for Discord.

**Check cluster says the file-sharing port failed.** The controller cannot reach the node on TCP 8444, so files over
1 MB from that node and model copies between nodes fail. Open 8444 on the node's firewall. A Windows node on a
different subnet from the controller needs a wider rule; Check cluster shows the exact PowerShell command, and
[install.md](install.md) explains it. If Windows calls the network **Public**, set it to **Private**.

## Certificates (TLS)

The controller makes its own certificate. Nodes remember (pin) its fingerprint when they join and refuse any other.

**The browser warns that the connection is not private.** Expected, see [The web UI](#the-web-ui). To end the warning, have Outpost
[make a certificate other apps trust](operations.md#a-certificate-other-apps-trust) and add `outpost-ca.crt` to the browser or the system.

**A node logs `controller certificate fingerprint mismatch`.** The controller's certificate changed. If you changed it,
run the `outpost repin --fingerprint ...` command that the log shows, on that node. (Changing it under **Settings →
Security and tokens → HTTPS certificate** tells connected nodes by itself, and nodes that were offline pick it up
when they return.) If the controller was reinstalled with a fresh data folder, it is a new controller: join the node
again with a new command from **Add node**. If you did neither, do not repin until you know why the certificate is
different. If an older backup of the controller was restored, see [Moving the controller](moving.md).

**Every node is offline after the controller got a new address or port, or moved to another machine.** Nodes look for
the controller at the address they were joined with. On each node run `outpost repin --controller https://NEW-ADDRESS:PORT`
(it saves the address only if the controller the node trusts answers there), or the **Add node** command again; the node
keeps its name, settings and pools either way. If `repin` answers `flag provided but not defined: -controller`, the program
installed there is older than the running node ([why](operations.md#commands-you-type-after-an-update)): use the **Add node** command. [Moving the controller](moving.md) has the rest.

**A tool or script rejects the certificate.** Either have Outpost make a certificate other apps trust and add its
`outpost-ca.crt` to the tool, or install a certificate of your own (both under **Settings → Security and tokens
→ HTTPS certificate**, [more](operations.md#a-certificate-other-apps-trust)), or tell that one tool to trust the controller's: `NODE_EXTRA_CA_CERTS` for Node-based editors,
`curl -k` for a quick test, `--trust` or `--fingerprint` for the `outpost` command line. See
[Integration recipes](integrations.md).

**Saving or signing in through a reverse proxy gives 403, "this request came from another web page".** The proxy must
pass the address you typed, as `Host` or `X-Forwarded-Host`. See
[Behind a reverse proxy](operations.md#sign-in-security-api-tokens-certificate-and-backups).

## Models do not download

By default each node downloads its models from `huggingface.co`, so nodes need
internet access to it.

- **No internet on the nodes:** choose **Store on controller** for the model on the Models page. The controller
  downloads it once and copies it to the nodes over your network.
- **A gated model** (the download fails with 401 or 403 from Hugging Face): accept the model's terms on Hugging
  Face and add your Hugging Face token under Settings → API keys → Hugging Face (or in the setup wizard's Models step).
- **A mirror or proxy:** Settings → Models → Model copies on the controller → *Advanced: keep the controller's copy, download address*.
- **No internet anywhere:** download the `.gguf` file elsewhere and use **Add a model → Upload** on the Models page, or
  a model folder on a NAS ([install.md](install.md#model-folders-on-the-network)).

## The internet is down

A cluster that is set up keeps working on your own network. You can start the controller and nodes, join a node with a
join code, load and unload models that are on a node or on the controller, copy them between machines, chat, search
Artifacts, run tasks on local models and make backups.

- **The first model load can take about 10 seconds longer** (up to 30 with some connection faults), once every few
  minutes, because Outpost checks the list of llama.cpp releases first. A node then stays on the build it runs.
- **What needs the internet says so.** The message names the service, such as "Hugging Face could not be reached (its name
  could not be looked up)". That covers new models, web search, the update check, Claude and OpenRouter.
- **What comes back by itself:** a model whose look-up or download to the controller failed for want of a connection starts
  again, usually within a minute, or within 30 minutes when it has failed several times; the update check runs again
  within 15 minutes; notifications to ntfy or a webhook are sent late, marked with their time (the last 50, up to a day
  old, and not after a controller restart).
- **What you start again yourself:** installing a tool, a model load whose files the node itself had to
  download, a build or test that fetches packages, and a web search.
- **Only one service is named, and everything else works?** Then that service is down, or a firewall or DNS filter blocks
  it. Test it on the controller: `curl -I https://huggingface.co`.

To keep the cluster off the internet on purpose, use **Local-only mode** (Settings → Security and tokens).

## Models do not load

**The node row says "GPU found, but no Vulkan driver"** and models run slowly on the CPU. On the node, install the
driver and load the model again: `sudo apt install libvulkan1 mesa-vulkan-drivers` for AMD and Intel, the NVIDIA
driver from your distribution for NVIDIA cards (other distributions: the package that provides Vulkan drivers, such
as `vulkan-radeon`). `outpost doctor` shows whether the Vulkan loader is found.

**`not enough disk space: need ... have ...`.** The node frees old models it can download again before it gives up;
this message means even that was not enough. Free space on the node, pick a smaller model, or raise the node's
storage limit if one is set (the node's details, **Storage**).

**`the controller cannot save` at the top of the page, or `cannot be saved now: The disk is full there`.** The controller's disk
is full. Free space first and restart later: what could not be saved is kept in memory and is written within seconds of
there being room, but a restart before that loses it. *Settings → Storage and backup → Storage* shows what can go. See
[When the controller's disk is full](operations.md#where-things-live).

**`stopped before the disk was full`.** A download or copy would have used the last 2% of that machine's disk
(at most 512 MB). Free space and start it again; a model download goes on from where it stopped.

**`the machine ran out of memory and its system killed the model server`.** The model needs more RAM than is free on that
node. Load a smaller model, or this one with a smaller context; what fits on which machine is in
[How small a machine can be](install.md#how-small-a-machine-can-be).

**The load fails with `glibc too old`, or on a Jetson or Ubuntu 22.04 Arm machine.** Nothing to do: the controller
switches that node to Outpost's compatible llama.cpp build (CPU only) by itself. GPU use on such a node needs Ubuntu
24.04 or newer. Intel Macs always get a compatible build.

**The load fails with "signal: illegal instruction".** The processor lacks an instruction set that the program needs,
usually AVX2. In a virtual machine, set the processor type to `host`. On a real machine that is too old, use another node
(Intel Macs get a compatible build by themselves).

**A picture fails with "sd-server does not run here".** The processor or system of that node is too old for
stable-diffusion.cpp, or a library is missing, which the message then names. Outpost sends no more pictures to that node
until it is restarted or updated, or for a day, and other nodes make them. You see the message only when no other node
can. After installing what was missing, press **Retry**.
The same goes for "sd-server crashed", for the model it crashed with. If it keeps crashing after a new build, use another
picture model on that node.
A picture server that hangs is replaced by the next picture after 30 seconds without an answer.

**The model runs on the processor although the node has a graphics card.** A node that misses its card, for example right
after an update, looks for it again by itself, and Outpost loads the model again on the card once nothing uses the node.
The node's History says "Graphics card not found" and "Graphics card found again", and on Windows the node's log says what
Windows listed instead. If the card stays missing for more than a few minutes, check its driver and restart the machine.
A model loaded with 0 GPU layers stays on the processor, as asked.

**A node says its graphics card is not used, or "The NVIDIA driver was updated".** Most often a package manager
updated the NVIDIA driver while the old driver was still running. Nothing can use the card until the computer is
restarted (restarting Outpost is not enough). Outpost does not count such a card, does not let a software renderer such
as llvmpipe stand in for it, and gives the node work only when no other node is ready. The node keeps looking, and once
the card works its model is loaded on it again. The same goes for a driver that is not running, a card that stopped
answering, and a driver that does not work with Vulkan; the message says which. `outpost hwinfo` on the machine shows
what Outpost finds.

**The model loads but is very slow.** It does not fit in GPU memory, or the node has no GPU. Use **Pick best** on
the node, which only suggests models expected to reach your target speed (8 tokens a second by default), or see
[Models](models.md) for context size and the other ways to make a model fit.

**The first answer after a load takes long, later ones are quick.** The node reads Outpost's own instructions once and
then keeps them in memory until the model unloads. On a node without a GPU that first read can take from half a minute
to a few minutes. A longer idle unload time (Settings → Models → Idle unload) makes it happen less often, and web search, Run code,
connectors and past-chat lookups each add to what is read.

**The load fails with a llama.cpp message about an unknown model architecture.** That model family needs a newer
llama.cpp than the node has. **Update llama.cpp** in the update bar's **Details** on the Nodes page moves nodes to the
newest build.

## Updates and rollback

The update bar on the **Nodes** page does updates; **Details** on it has the per-machine table, **Roll back** and
uploads. The full behavior is in [Updating](operations.md#updating).

**The update check finds nothing, or "repository found, but no usable release".** The controller needs outbound
HTTPS to the repository (nothing is checked in Local-only mode). If you set your own repository, its release needs
the five binaries and `SHA256SUMS`; use **Test connection** under **Settings → Updates**. You can always drop the
binaries on the Nodes page by hand.

**A download is discarded: `the download does not match SHA256SUMS and was discarded`, or the signature is missing or wrong.** The file is
not what the release says it is. Do not install it by hand. Check again later; if it stays, report it.

**"the node has running jobs, or files of one are being copied from it", or the node is skipped.** Updates wait for idle nodes, and offline nodes update when they
are back.

**The controller does not restart and the bar says it is waiting.** It waits for running tasks (up to an hour; not for
one that only waits for your answer) and for downloads, uploads and model copies to finish. **Restart now** cuts them off; **Cancel** keeps the old version.

**A node's update failed or was rolled back.** One node of each system updates first; if it does not come back or
fails its check it returns to its previous version and the others are left alone. A node that cannot connect for 10
minutes after an update rolls itself back, and the reason shows in **Details**. Read that node's log, then try the next
release; automatic install skips the failed one. If the reason says the version **could not be started on this machine**, a
Windows node found its program blocked or damaged: check the antivirus history on that PC, then update the node again.

**A new version misbehaves.** **Details → Roll back** puts the controller or a node on its previous version.

**The controller refuses to start after a rollback and names a `state-before-<version>` folder.** Newer data must not
be rewritten by an older version. Either install the newer version again, or stop the controller, copy the files from
that folder over the data folder and start it.

**The banner says safe mode.** The controller started three times within five minutes (updates and rollbacks do not count), so scheduled and resumed tasks
are off. Fix the cause (see the controller log) and restart it once it has been up for five minutes.

**Windows: the update from the web UI fails.** Defender may be blocking the unsigned program. In an Administrator
PowerShell: `Add-MpPreference -ExclusionPath 'C:\ProgramData\outpost'`, then update again.

## Commands and the sandbox

On Linux nodes, commands for tasks and chats run in a sandbox. See
[Letting nodes run commands](install.md#letting-nodes-run-commands).

**A task never runs its tests.** No online node allows commands. On the Nodes page click a node and turn on
**Allow commands**. If the tests need a tool such as Go, use **Install** under **Tools** in the node's **All settings…** (Commands).

**A test fails with a "permission denied" or "not found" for a tool in your home folder.** Linux commands run in a
sandbox that hides your home folder. Install the tool under `/usr/local` or `/opt`, or see the sandbox section in
[install.md](install.md#letting-nodes-run-commands).

**A download step fails with no network.** The node's sandbox is **strict**, which only opens the network for commands
that name an installer (`pip install`, `npm install`, `go mod download`, `git clone`, `curl`, `wget`, `apt`, `npx`, `mvn`, `./mvnw`, `./gradlew` and the like). Put the installer
in the task's setup command itself, not inside a script it calls.

**A test that needs the GPU fails.** The sandbox hides devices. List them in `OUTPOST_SANDBOX_EXTRA_RW` for the node
service (`sudo systemctl edit outpost-node`, then `Environment=OUTPOST_SANDBOX_EXTRA_RW=/dev/dri:/dev/kfd` under
`[Service]`, then restart it). `OUTPOST_SANDBOX_EXTRA_RO` does the same for folders of tools to read.

**A test cannot connect to Docker or another local service.** The sandbox hides local sockets on purpose. If you trust
everything that runs on that node, list the socket in `OUTPOST_SANDBOX_EXTRA_RW`, for example `/run/docker.sock`.

**Strict is refused on a node.** Its kernel is too old to enforce it. Use **basic** there, or a newer kernel.

**Another account's tasks skip their tests on a Windows or Mac node.** Those nodes cannot confine files, so only
admins' commands run there unless an admin ticks **everyone's commands** on the node.

**Not sure the sandbox is the cause.** Set that node's sandbox to **off** (its details, **All settings…** → **Commands**), try again, and set it back.

## Chat and tasks

**"No node has a model loaded, so nothing can answer".** Load a model on a node ([Getting started](getting-started.md#6-load-a-model))
and wait until the node shows it as ready. While its first model is still downloading or loading, the message says that instead.

**"GitHub answers only 60 requests an hour from one internet address".** GitHub's limit for lookups without an account; every
machine behind your router counts as one address. Nothing is wrong with the cluster: the message says when to try again.

**A task says Paused: no credit, or Paused: not answering.** Claude or OpenRouter could not do the next call.
Nothing is lost. See [When Claude is unavailable](using-tasks.md#working-with-tasks).

**A task is paused at the cap.** A Claude or OpenRouter task reached its spending cap, or this month's cap. Raise it,
or finish with a local planner. See [Claude usage and the spending cap](chat-and-api.md#claude-usage-and-the-spending-cap).

**A task says "Waiting for project".** Only one task works in a project's shared files at a time. It starts when the first finishes. In a project linked to a git repository, turn on *give each task its own branch* (the project's settings, **Repository**) and tasks work at the same time.

## Integrations

**The Hermes or OpenClaw page does not open.** Open the controller's TCP port 8446 (Hermes) or 8447 (OpenClaw) in its
firewall, beside 8443. If the card under **Settings → Integrations** says the port is not free, another program on the
controller holds it. With the certificate Outpost made itself, the browser asks you to accept it once more for that port.

**The Install button for Hermes or OpenClaw is greyed out.** The card says why: the controller has to run on Linux, be
installed as a service (not in a container) and not be in Local-only mode.

**Hermes or OpenClaw cannot get an answer, or says the context is too small.** Both need a loaded model with a context of
64,000 tokens or more. Load one on the **Nodes** page.

**Hermes or OpenClaw shows "Did not start" or stops.** It is stopped when it keeps more than 20 GB of files, and all
of them when the controller has less than 2 GB of free disk. Its last lines are in
`journalctl -u outpost-hermes-1` (or `-u outpost-openclaw-1`, with the number of that copy) on the controller.

**The Telegram or Discord bot does not answer.** Look at its card under **Settings → Integrations**, which shows why
when the controller cannot reach the app. Local-only mode stops both. A bot can serve only one program: "another program
is using this bot" means stop the other one, or make a new bot. An account that has not been linked gets no answer at
all, and a password change or **Sign out everywhere** ends the link, so link it again.

## Still stuck

Open an issue on [GitHub](https://github.com/outpost-mp/outpost/issues) with `outpost version` from the controller
and the node, what you did, what you saw, and the end of the logs listed above. Remove addresses, names and tokens
you do not want public first. For a security problem, follow [SECURITY.md](../SECURITY.md) instead.
