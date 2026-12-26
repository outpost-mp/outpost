# Getting started

From nothing to a working cluster: one controller, one or more nodes, a model loaded, a first chat and a first
task. Each step says what you should see; if you see something else, the matching entry in
[Troubleshooting](troubleshooting.md) says what to do. Every command here works on any network: replace the
example addresses (`192.0.2.10`) with your own.

Part of the [Outpost user guide](USER-GUIDE.md). The full reference for every install option is
[Installing and first run](install.md).

## 1. Plan the machines

You need one **controller** and at least one **node**. They can be the same machine.

| Role | What it does | Runs on | Size |
| --- | --- | --- | --- |
| Controller (exactly one) | Web UI, plans, keeps your chats, tasks and files, hands out work | Linux with systemd, 64-bit Intel/AMD or Arm (as a service). macOS and Windows only in the foreground (`outpost controller`), with no service | A small machine or VM is enough (1 GB of RAM, see [How small a machine can be](install.md#how-small-a-machine-can-be)): it does not run models unless you ask it to. Give it disk for your work, and for models only if you choose to store them on it |
| Node (as many as you like) | Runs the models and, if you allow it, commands such as tests | Linux (amd64, arm64), Windows 10/11 (amd64), macOS (Apple Silicon or Intel) | The more memory the better: GPU memory on a GPU, RAM on a CPU machine, unified memory on an Apple Silicon Mac. Free disk for models (a small model is 1 to 5 GB, big ones 20 GB and more) |

**One machine only?** Install the controller and turn on **Use this controller** in step 4: the controller then
runs a node of its own, with no join step.

**Network checklist** (check these before you start; most first-run problems are one of them):

- Every node and your browser can reach the controller on **TCP 8443**. If the controller runs a firewall, open it
  there (`sudo ufw allow 8443/tcp`, or `sudo firewall-cmd --permanent --add-port=8443/tcp && sudo firewall-cmd --reload`).
  The installer does not open it for you.
- The controller can reach each node on **TCP 8444** (larger files and model copies). The node installer opens it
  in ufw, firewalld or Windows Firewall when one is active.
- The controller has an address that will not change: a DHCP reservation or a DNS name. Nodes remember it.
- The controller can reach `github.com` (Outpost and llama.cpp releases), and the controller or the nodes can
  reach `huggingface.co` (models). Without internet, see "No internet on the nodes" in
  [Troubleshooting](troubleshooting.md#models-do-not-download).
- The clocks are right (time sync on). Sign-in and certificates do not care much, but **Check cluster** warns
  past 30 seconds.

## 2. Install the controller

On the controller machine (Linux, with `sudo` and `curl`), paste this one line. It downloads the latest
release for this CPU, checks it against the published `SHA256SUMS` and installs the `outpost-controller`
service, which starts at boot:

```bash
A=$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/'); B=https://github.com/outpost-mp/outpost/releases/latest/download; cd ~ && curl -fsSLO $B/outpost-linux-$A && curl -fsSL $B/SHA256SUMS | grep " outpost-linux-$A\$" | sha256sum -c - && sudo chmod +x ~/outpost-linux-$A && sudo ~/outpost-linux-$A install controller
```

**You should see** `outpost-linux-amd64: OK` (or `arm64`), then `The outpost-controller service is running and
starts at boot.` and a line `Web UI: https://192.0.2.10:8443` with the controller's address.

- If the address shown is not the one your other machines use (a second network card, a VPN, NAT), run the
  install line again with `--advertise https://HOST:8443` added after `install controller`. Nodes connect to
  that address, so get it right before adding nodes.
- To use another port, add `--listen :9443` (and use that port everywhere below).
- The install is safe to run again: it keeps your data, password and settings.

## 3. Open the web UI and choose a password

Open the `Web UI` address in a browser **straight away**: the first person to open it chooses the admin
password.

1. The browser warns about the certificate, because the controller made its own. That is expected. In Chrome or
   Edge click **Advanced**, then **Proceed to 192.0.2.10 (unsafe)**; in Firefox **Advanced…**, then
   **Accept the Risk and Continue**; in Safari **Show Details**, then **visit this website**. You can install
   your own certificate later (Settings → Security and tokens, or the last setup step).
2. **You should see** "Set up Outpost". Type a password (8 or more characters) twice and click
   **Set password and sign in**.

Only addresses on your local network may do this step. If the page says "This address is not allowed to do
first-run setup", see [Troubleshooting](troubleshooting.md#the-web-ui).

## 4. Walk through the setup steps

Right after the password a short wizard opens. Every step can be skipped and changed later in Settings.

1. **Name**: a name and color for this controller, and the address nodes will connect to. Check that address now.
2. **Models**: keep models on the nodes only (the default, each node downloads from Hugging Face) or also keep a
   copy on the controller (download once, copy to nodes over your network; choose this when nodes have no
   internet), or on a NAS or file server: enter the NFS or SMB share and paste the one command it shows on the
   controller. A Hugging Face token is only needed for gated models.
3. **First node**: a ready-to-paste join command (step 5 below). Leave this page open while you run it. The
   **Run models on this controller** box makes the controller its own node instead.
4. **Starter model**: once a node has joined, one row per node with the best model for it and **Load**.
5. **Privacy and updates**: automatic update checks, blocking model programs from phoning home, Local-only
   mode, and the HTTPS certificate. The defaults are fine to start with.

The last page offers **Advanced setup**: optional steps for power and memory, tasks, cloud keys and web search,
alerts, and a nightly backup.

**Finish later** closes the wizard; the empty chat page then keeps a short checklist of what is left.
**Settings → Storage and backup → Run setup again** reopens it.

## 5. Add a node

Get a join command from the wizard's **First node** step, or later from **Nodes → Add node**. The dialog opens
on the tab for the system your browser runs on; use the **Linux / macOS** and **Windows** tabs to switch. The
code in the command works **once** and **for one hour**; the dialog makes a fresh one after each join.

The first time you open it, the controller downloads the five Outpost programs from the latest release so it
can hand them to nodes (a few seconds). If it cannot reach GitHub, the dialog says which ones are missing; upload
them under **Nodes → update bar → Details**, or copy the program to the node yourself (below).

**Linux and macOS.** Paste the `curl ... | sh` line from the dialog into a terminal on the new machine. It
downloads Outpost from your controller (pinned to its certificate), checks the SHA-256 and runs the installer with
`sudo`, so it asks for your password.

```bash
curl -fsSk --pinnedpubkey 'sha256//<controller key>' 'https://192.0.2.10:8443/install.sh?t=<code>' | sh
```

**Windows.** Open an **Administrator** PowerShell (right-click Start, **Terminal (Admin)**) and paste the
command from the **Windows** tab. It installs the **Outpost Node** service, which runs without anyone signed in.

**Copying the program yourself** (for example when the node cannot reach the controller's port yet, or a
browser add-on blocks copying the command): download the program for the node from the
[releases page](https://github.com/outpost-mp/outpost/releases) or from **Other ways** in the dialog, put it in
your home folder on the node and run:

| Node | Command (use the code from the dialog) |
| --- | --- |
| Linux | `sudo chmod +x ~/outpost-linux-amd64 && sudo ~/outpost-linux-amd64 install node --join <code>` |
| Windows (Administrator PowerShell, in the folder with the exe) | `.\outpost-windows-amd64.exe install node --join <code>` |
| macOS | `chmod +x ./outpost-darwin-arm64 && sudo ./outpost-darwin-arm64 install node --join <code>` |

Use `arm64` or `amd64` to match the machine. A program downloaded in a browser on a Mac is blocked by
Gatekeeper first; clear it with `xattr -d com.apple.quarantine ./outpost-darwin-arm64`.

**You should see**, within a few seconds, the node in the wizard ("joined") or on the **Nodes** page with a green
dot, its operating system, CPU, RAM and any GPU. The installer prints the service it set up and its log command.

**GPU on Linux.** Outpost uses llama.cpp's Vulkan build on Linux GPUs. If the node row says "GPU found, but no
Vulkan driver", install it and load the model again: `sudo apt install libvulkan1 mesa-vulkan-drivers` for AMD and
Intel, or the NVIDIA driver from your distribution for NVIDIA cards. Windows and macOS need nothing extra.

Repeat for every machine. **Check cluster** (Nodes page) then tests each node in one go: a short model call, the
file-sharing port, disk, clock and version, with a fix for each problem it finds.

## 6. Load a model

Use the wizard's **Starter model** step, the **Pick a model for…** button in the empty chat, or **Pick best**
on a node's row on the **Nodes** page. Each lists the best models that fit that machine, best first, with how
much it downloads. Pick one and click **Load** (**Load this model** in the **Pick a model for…** window).

**You should see** progress on the node: installing llama.cpp (once per node), downloading the model, then
"Loading model into memory". A small model takes a few minutes on a normal connection; a 20 GB one longer. When
the node shows the model as ready, it is done. Models that do not fit are not offered; the
[Models](models.md) page explains the choice and every option of the Load dialog.

Not sure what fits? Roughly: 4 GB of memory runs a 2B model, 8 GB a 7B to 9B model, 16 GB a 14B to 20B model, and
mixture-of-experts models (names with A3B and similar) run well on large-RAM CPU servers.

## 7. Your first chat

Click **Chat** in the sidebar, type a question and press Enter. **You should see** the answer stream in. If the page says no node is online with a model loaded, go back to step 6.

## 8. Your first task (optional)

Tasks split a programming job across nodes, write the files, run the tests and give you a zip.

1. Allow commands on one node so tests can run: **Nodes**, click the node, turn on **Allow commands**. On Linux
   commands run in a sandbox by default. For a Go project, open **All settings…** at the bottom of the node's
   details and click **Install Go** under Commands.
2. In **Chat**, switch the message box from **Ask** to **Task**, describe what to build, and click **Start task**.
3. Answer any questions, approve the plan, and download the result when it is done.

Tasks need more from a model than a chat does. A 2B model, the usual pick for a small machine without a GPU, answers
questions well enough but rarely gets a task right: load the biggest model your machines run at a bearable speed
([which one](models.md)). Without a GPU, planning alone can take ten minutes or more. The task shows what the model is
writing under **live output**, and **Stop** ends it.

A local model on your nodes plans for free. To plan with Claude or OpenRouter instead, add a key under
**Settings → API keys**. More in [Using tasks](using-tasks.md).

## 9. Before you rely on it

- **Back up.** Settings → Storage and backup: type a passphrase, click **Download backup** and keep the file off the
  controller, or set a nightly copy. Without the passphrase the file cannot be opened. See [Updating, security and operations](operations.md).
- **Updates.** The update bar on the Nodes page installs new Outpost versions on the controller and nodes, with
  rollback. Settings → Updates can install them by itself.
- **More people.** Add accounts with a one-time link: [Users and permissions](users.md).
- **Other tools.** Use the cluster from Open WebUI, editors, scripts or Claude Code through its OpenAI-compatible
  API: [Chat, the API and cloud planners](chat-and-api.md).
- **Changed your mind?** [Removing Outpost](install.md#removing-outpost) takes it off a machine again.
- **What is untested.** Read [Known limits](known-limits.md), especially if you run Windows or Mac nodes.
