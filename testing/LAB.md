# Lab checks on your own network: a from-scratch guide

This sets up an automatic check of a **real Outpost cluster** on a private network, with no cloud service involved.
Every N hours, or when you press a button, a small runner machine on your network asks your controller to run
**Check cluster** on every online node, lists the models and sends one tiny chat message. If anything fails you see
which node and which step. It does not need to know how many nodes you have, what they run on or how your network
is laid out. All addresses below (`192.0.2.x`, `gitea.example.local`) are placeholders: use your own.

**Status: not yet followed end to end by anyone but the author, and the Gitea screens are described from memory of
Gitea 1.2x.** Menu names may differ a little on your version; the ideas do not. If a step is wrong, please fix this page.

## What you need
- A running Outpost controller and at least one node (see `docs/install.md`).
- A Gitea instance you control, reachable from the runner machine. It can be new (Gitea's own manual covers
  installing it). Forgejo should work for the Gitea parts but is untested here, and its runner is a different program,
  so `scripts/lab-runner-setup.sh` does not set it up.
- One extra machine to be the **runner**: Debian or Ubuntu (it needs `apt`), x86-64 or arm64, with network access to
  your Gitea, to your controller (port 8443) and to the internet during setup (to download the runner and Node.js).
  A small VM is plenty. Ideally it is not a machine you care about, because jobs run on it **without isolation**.
- The runner must be able to open TCP connections to the controller's port (default 8443), and the **controller**
  must be able to reach each node's port 8444 (that is what Check cluster tests). They may be on different subnets.

## 1. Mirror the repository into Gitea
The lab workflow lives in this repository (`.gitea/workflows/lab.yml`). Gitea needs a copy of it:
1. In Gitea: **+ → New Migration → GitHub** (or **Git**), clone address `https://github.com/outpost-mp/outpost.git`
   (or your own fork's address), tick **This repository will be a mirror**, and create it.
2. Open the mirror's **Settings → Repository → Mirror Settings** and set the **sync interval**, for example `10m`
   (Gitea has a lowest allowed value; use the lowest it accepts). Syncing is one small fetch and never starts a run.
3. Make sure Actions are on: for the instance (`[actions] ENABLED = true` in `app.ini` on versions where it is not the
   default) and for the repository (**Settings → Repository → Enable Repository Actions**).

## 2. Set up the runner machine
1. In the mirror: **Settings → Actions → Runners → Create new runner**, and copy the registration token. Save it in a
   file on the runner machine, for example `~/token` (mode 600).
2. On the runner machine, get `scripts/lab-runner-setup.sh` (clone the repository or download that one file) and read it.
3. Run it (see `--help` for all options):
   `sudo sh scripts/lab-runner-setup.sh --instance https://gitea.example.local --token-file ~/token`
   It sets the hostname to `gitea-runner` (`--keep-hostname` to leave it), installs git, Python 3 and Node.js, installs
   the gitea-runner program (checksum checked), creates a `gitea-runner` user and a systemd service, and registers with the
   single label `lab-runner:host`. The token is never stored. Running it again skips what is done.
   Behind a proxy use `sudo -E`. Use `http://` in `--instance` only on a network you trust.
4. After a few seconds the runner shows as **Idle** under **Settings → Actions → Runners**.
**The script is untested on a real machine** (it was syntax-checked only). If the download or the config step fails,
`--version` and `GITEA_RUNNER_BASE_URL` change where it downloads from.

## 3. Add the secrets
In the mirror: **Settings → Actions → Secrets** (no value goes into the repository):
- `OUTPOST_LAB_URL`: your controller **with `https://`**, for example `https://192.0.2.10:8443`. The controller only
  answers HTTPS; plain `http://` returns a bare 400 and no scheme at all fails with "unknown url type".
- `OUTPOST_LAB_TOKEN`: in the controller's web UI, **Settings → Security and tokens**, create one (not "chat only") and copy it.
- `OUTPOST_LAB_FINGERPRINT` (required): the controller's certificate is self-signed, so this pin is the only proof that
  the token and password go to your controller. Without it a run stops before sending anything and its log prints the
  fingerprint it saw; check that it is yours (Settings shows it) and save it here. A fingerprint is public, unlike the token.
  (`OUTPOST_LAB_INSECURE=1` skips the requirement for a throwaway rig on 127.0.0.1; never use it on a real cluster.)
Optional: `OUTPOST_LAB_REQUIRE` (comma-separated node names that must be online) and `OUTPOST_LAB_SKIP_CHAT=1`
can be added to the workflow's `env:` if you want them; see the top of `testing/lab_smoke.py`.

**A second test cluster (optional).** If you keep a separate, throwaway cluster for disruptive runs (update drills,
chaos tests), add its own `OUTPOST_LAB2_URL`, `OUTPOST_LAB2_TOKEN`, `OUTPOST_LAB2_FINGERPRINT` and optionally
`OUTPOST_LAB2_PASSWORD`, and pick **cluster: lab2** when you start the workflow. A lab2 run uses only those secrets
(it stops if one of the first three is missing, and never borrows the main cluster's), and it posts no GitHub
statuses. Scheduled runs always test the main cluster. Give its nodes their own join to its own controller,
so they never join the main cluster.

## 4. Keep Gitea from running the GitHub-only workflows
Gitea also lists the mirror's `.github/workflows/` files. They ask for runners labelled `ubuntu-24.04`, which yours
does not have, so they just queue. **Never give your runner that label**, or it would try to run the release build.
To tidy the list, open the mirror's **Actions** tab, cancel queued runs, and disable those workflows from the **⋯** menu
next to each one if your version has it. Leaving them queued is harmless.

## 5. Run it
**Actions → Lab → Run workflow.** The workflow starts only by hand and on a nightly schedule (edit the `cron` line in
`.gitea/workflows/lab.yml` in your own fork to change that), never on a sync. A healthy run ends with every step `[ok]`.
You can also run the same check by hand from any machine with Python 3:
`OUTPOST_LAB_URL=https://192.0.2.10:8443 OUTPOST_LAB_TOKEN=... python3 testing/lab_smoke.py`.

## Full feature test
**Actions → Lab → Run workflow** has a `stages` input (default `smoke,inspect,features`) and a `tiers` input for the `features`
stage: `read` (the default, also the nightly run), `write` (creates and deletes throwaway `lab-test-` chats, projects and saved
tasks, and one disabled test user, `lab-test-user`), `cluster` (loads `load_model` on `load_node` and puts back what was
there; snapshot that node first) and `live` (drives real chats through the features with the models already loaded: reading and
editing Word, Excel, PDF, JSON, CSV and other files, 3D models, skills, past-chat recall, tasks; the test chats show in Outpost while
it runs and are deleted at the end; 1 to 2 hours; snapshot first). The `rows` input limits the run to some roadmap rows or items,
for example `lab-live-feature-runs` for only the live checks. Add the optional secret `OUTPOST_LAB_PASSWORD` (the admin password) so the checks for users,
sessions, TLS and backup can sign in; without it they are skipped. The run ends with a table of every roadmap row: passed, failed,
skipped, covered only by the local rig or another stage, or **NO CHECK**. Details and how to add a check: `testing/README.md`.

## Pull requests on your Gitea
The `live` tier has two checks that open, check and merge pull requests on your own Gitea (or Forgejo) from a project chat
(`rows` `lab-gitea-checks` runs them with the project chat conversation). Each run makes private repositories named
`lab-test-...` and deletes them; it touches no other repository. Without the token they are skipped. To set up once:
1. In Gitea, make a **separate account** for this, such as `outpost-lab`, with no other repositories and no access to any.
   The token is given to the controller (in a test project and a saved API, both deleted at the end), so it should reach nothing else.
2. Signed in as that account: **Settings → Applications → Generate New Token**, with **repository: Read and Write** and
   **user: Read and Write**.
3. In the mirror: **Settings → Actions → Secrets**, add `OUTPOST_LAB_GITEA_TOKEN`. The server is the one the workflow runs
   on; set the variable `OUTPOST_LAB_GITEA_URL` if the controller reaches it under another address.

The address must be `https://` with a certificate the controller's machine trusts (Outpost takes a project's repository
over https only); otherwise the checks say so and are skipped. `OUTPOST_LAB_PASSWORD` is needed too. The second check also
needs Actions on for new repositories: its workflow asks for a runner nobody has, so it waits and runs nothing.

## Long fix rounds
Start by hand: stages `features`, tiers `tasks`, rows `lab-long-fix-rounds`. One harder task that usually needs several fix
rounds; up to 90 minutes. It fails when answers cut off at the length limit kept it from finishing.

## Project task grades
Tier `tasks` runs 32 realistic project tasks on the models already loaded and grades the results with hidden checks
(`testing/task_grade/README.md`). Start it by hand on an idle cluster: stages `features`, tiers `tasks`, rows `project-task-grades`. It
makes tasks, runs their commands on nodes that allow it and deletes them again. Three tasks run side by side. A whole set takes 3 to 8 hours, so it stops before the
runner's limit and prints the tasks that are left: paste them into `grade_tasks` for the next part. `grade_planner` is the name of
the node that plans (empty: Outpost chooses). The grades are printed at the end of the log, one line per task: keep them in a file for
`python3 testing/grade_tasks.py report`.

## Speed benchmark
Stage `benchmark` times model loads and answers on your nodes and fails when one got slower than in the committed history.
It loads and unloads models, so start it by hand on an idle cluster; `docs/BENCHMARK.md` has the inputs, how to save a
result and how to read the trend.

## Soak
`.gitea/workflows/lab-soak.yml` (the **Lab soak** workflow) keeps the **second, throwaway cluster** busy for days: chats, API
streams, files, commands and tasks around the clock, and from 00:00 to 06:00 UTC also node restarts, model unloads (also while the node is away), updates and
rollbacks. It looks for memory, goroutines and open files that keep rising, work that never ends, lost chats, crashes and
restarts nobody asked for. It uses only the `OUTPOST_LAB2_*` secrets and refuses any other cluster. Snapshot both machines
of that cluster first.
- **Start:** make the repository variable `OUTPOST_SOAK` with the value `on` (**Settings → Actions → Variables**). A 20-minute
  slice then starts every 30 minutes. Scheduled workflows run from the mirror's default branch.
- **Pause, to use the cluster for something else:** set `OUTPOST_SOAK` to `off`. The running slice ends by itself within 30
  minutes; cancel its run to have the cluster at once (the next slice removes
  what it left, and finishes a rollback that was cut off). Set it to `on` to go on where it was.
- **Other lab jobs** need no pause: the runner does one job at a time, and a slice looks for waiting jobs every 30 seconds and
  ends early for them. An answer that is being written is finished first, and so is a rollback that has begun, so allow up to about 10
  minutes. A slice that finds a job waiting when it starts does nothing; if that goes on for a day, the runs turn red.
- **A task that failed:** the slice's log has lines starting `task <id>:` with the task's error, its parts and its last 15
  steps, written before the script deletes the task. Addresses, logins and tokens are replaced.
- **Results:** every slice's log ends with the totals so far, how the memory numbers moved, and `SOAK OK` or the findings; a run
  with a finding is red. The history is one line per slice in `~/.cache/outpost-soak/lab2.jsonl` in the runner's home folder;
  `OUTPOST_LAB_CLUSTER=lab2 python3 testing/lab_soak.py --report` there lists every finding so far.
- **After rolling the cluster back to a snapshot** the next slice reports the chats it had kept as gone, once. That is expected.

A leak is only judged after 8 hours without a restart, so leave it on for at least a day. For the update and rollback breaks
the controller and node need an older version to go back to (update them once first); without one they are skipped. The breaks
take turns, but a release newer than the one that runs is installed first.

**Follow the stable releases:** `OUTPOST_SOAK` = `releases` does this by itself. Twice an hour it looks for a new stable release (the
second cluster's update source must be this repository, on the stable channel). A new one is installed with **Update everything**, gets
the `smoke`, `inspect` and `features` checks (tiers `read`, `account` and `write`), and is then soaked for one day. After that the
cluster stays idle until the next release; those runs end within a minute or two. An update that failed is tried again after 6 hours, a
newer release at once. Runs started by hand are always an ordinary slice.

## Main cluster round
Stage `round` does a whole update round on the **main** cluster, by hand only: it waits until no files move, snapshots the machines
you name in Proxmox, presses **Update everything**, checks the steps, the versions and that every node has its model again, then runs
`smoke`, `inspect` and `features` with the `live` tier, about 2 hours in all. The log ends with a short report. It never rolls back: the
report names the snapshots. A machine to snapshot that is switched off is left out and named in the
report; the round never starts one. When a setting is missing, the first machine (the controller) is not running, or an update is already under way, it
stops **before changing anything**. Set up once:
1. In Proxmox, **Datacenter → Permissions → Roles → Create**: name `LabSnapshot`, privileges `VM.Audit` and `VM.Snapshot`. Proxmox has no
   smaller right: `VM.Snapshot` also allows deleting snapshots and rolling back, but not changing, starting or deleting a machine.
2. **Permissions → Users → Add**: a user such as `lab-round` in the realm **Proxmox VE authentication server** (it needs no password you
   keep). **Permissions → API Tokens → Add**: that user, a name such as `gitea`, **Privilege Separation** ticked. Copy the secret; it is shown once.
3. **Permissions → Add**, once as **User Permission** and once as **API Token Permission**, both with role `LabSnapshot`: the path `/vms/<id>` of each machine, or
   `/pool/<name>` when just those machines are in one pool. A token with privilege separation has only what both the user and the token have.
4. In the mirror, **Settings → Actions → Secrets**: `OUTPOST_LAB_PROXMOX_URL` (such as `https://192.0.2.2:8006`),
   `OUTPOST_LAB_PROXMOX_TOKEN` (`lab-round@pve!gitea=<secret>`), and `OUTPOST_LAB_PROXMOX_FINGERPRINT`, the SHA-256 fingerprint of
   `pveproxy-ssl.pem` (or `pve-ssl.pem` if there is no such file) under **your Proxmox node → System → Certificates**. One server of a Proxmox cluster is enough.
   `OUTPOST_LAB_PASSWORD` must be there too, for the live checks.
5. **Settings → Actions → Variables**: `OUTPOST_LAB_SNAPSHOT_VMS`, the ids of the machines, such as `101,102,103`, controller first.
6. **Actions → Lab → Run workflow** with stages `round` and nothing else changed.
Snapshots are named like `pre-v1-6-5-1227-1310` (month, day and UTC time) and their description ends with "Auto delete enabled".

## Failed runs as GitHub issues
Gitea tells nobody about a red run. With the secret `OUTPOST_GITHUB_ISSUE_TOKEN` the last step of each lab workflow keeps one issue in
the GitHub repository, "Lab failure: ...", while its runs fail (`testing/lab_issue.py`): the first failed run opens it, later ones change
its text, and it closes when everything that had failed has passed. The issue is public, so it holds only names of stages, tiers and
checks, run numbers and times, and nothing from the log. A run that never reached the runner, or was cancelled, says nothing.
Make the token on GitHub: **Settings → Developer settings → Personal access tokens → Fine-grained tokens → Generate new token**, resource owner
the owner of the repository, **Only select repositories** with just this one, **Repository permissions → Issues: Read and write**. When it
expires, the last step of each run turns red and says so.

## Windows lab runner
A second runner on a **Windows PC or VM that is also an Outpost node** runs `.gitea/workflows/lab-windows.yml` (the
**Lab (Windows)** workflow, nightly and by hand). It checks the node service on that same machine, so prefer a VM you
can snapshot over a PC you use: jobs run as SYSTEM without isolation.
1. Install Windows 10 or 11 (x86-64), or Windows Server 2022 or 2025 with the Desktop Experience, set its network to **Private**, and make it a node: **Add node → Windows** in an
   Administrator PowerShell.
2. In the mirror: **Settings → Actions → Runners → Create new runner**, copy the token into a file on the machine.
3. In an Administrator PowerShell, from a checkout or a download of `scripts/lab-runner-setup-windows.ps1`:
   `powershell -ExecutionPolicy Bypass -File lab-runner-setup-windows.ps1 -Instance https://gitea.example.local -TokenFile $HOME\token.txt`
   It installs Git, Node.js, Python 3 and Go with winget, or where winget is missing (Server 2022) straight from each publisher
   with the checksum and signature checked (`-SkipTools` if you install them yourself), installs gitea-runner
   (checksum checked) in `C:\ProgramData\gitea-runner`, registers with the label `lab-windows:host` and starts it as SYSTEM
   at boot from a scheduled task. **Restart Windows once** afterwards so the runner sees the new tools. Delete the token file.
4. It uses the same secrets as the Lab workflow; nothing more to add. Take a snapshot.
5. **Actions → Lab (Windows) → Run workflow.** Stages: `node` (the Windows node check without prompts: service, folder
   locks, firewall, Defender, `node.log`), `gotest` (`go vet` and all Go tests on Windows, those of `cmd/outpost` in several processes with `testing/split_test.sh`, which needs Git for Windows in its usual folder), and by hand only `update`
   (update, roll back and update this node, then the node check again; restarts the node three times, so snapshot
   first; the controller needs two releases, as for the Linux update stage). `update_node` defaults to the computer name.
On **Windows Server** the results differ from a desktop Windows a user runs: Defender has server defaults (no
SmartScreen, no tamper protection by default, different cloud protection), there is no Microsoft Store or consumer
Defender UI, and a desktop session is rarer, so a Server runner says little about SmartScreen prompts or what a home PC's
Defender does to a fresh update. Windows 10 or 11 is the closer match when one is available.
   Also by hand only, each after a snapshot of the VM:
   - `install` (`testing/lab_install.py`): a clean install. It uninstalls this node, moves `C:\ProgramData\outpost` aside to
     `C:\ProgramData\outpost.lab-keep` and removes the Defender exclusion, has a throwaway standard account make
     `C:\ProgramData\outpost` first (it owns the folder, gives itself full control of everything in it, and leaves a file
     named like a newer agent program; `OUTPOST_LAB_INSTALL_PLANT=0` skips this), runs the controller's own one-paste Windows
     command as a new user would, checks the fresh node (joins on the release version, service, firewall rule, Defender
     exclusion, the node check, and that the planted program, rule and ownership are gone and that same account cannot
     write to the folders or open `node.json`), then removes it again and installs per user: a throwaway standard account runs
     the same release with `install node --no-service`, the node must run and connect as that account, a second standard
     account must be kept out, and Quit and a new start must work (`OUTPOST_LAB_INSTALL_PERUSER=0` skips this), then always puts the original folder and node back and deletes the fresh node from the
     controller. If it says **RESTORE** failed: delete the fresh `C:\ProgramData\outpost`, rename `outpost.lab-keep` back,
     run `C:\ProgramData\outpost\outpost.exe install node` as administrator, remove the extra node on the Nodes page; or roll
     back the snapshot. A left-over `outpost.lab-keep` stops the next run before it changes anything.
   - `account`: the second-account part of the folder-lock hand test, with nobody at the PC. `check-windows.ps1
     -ThrowawayAccount` makes a standard local account (member of Users only, random password that is never printed or
     stored), signs in as it inside the script and tries to create files in `C:\ProgramData\outpost`, `node\` and
     `node\agent` and to open `node.json`, which must all fail, while `control.json` must stay readable; then it removes
     the account. A control check first proves that account can create a folder in `C:\ProgramData` itself. An account
     left behind by a run that was cut off is named `op-probe-...` and is removed by the next run.
   - `datadir` (`testing/lab_datadir.py`): a node whose data folder is not in a folder called `outpost`, and the first update
     after an install. It takes this PC's node away as `install` does and works in `C:\outpost-lab-data`, which every account
     may change. It installs a release from before the fix there (`OUTPOST_LAB_OLD_RELEASE`, default `v1.6.0`, from GitHub),
     shows that a throwaway standard account can replace its program, updates it, looks for the note in `node.log`, runs the
     install again and checks that such an account can change nothing any more; then runs the install with the folder missing,
     which must stop; then installs fresh and gives it an update that ends right after each start, which must go back by
     itself, a real update and a rollback. The node must run the controller's newest release: run `update` first. The original
     node always comes back; if it says **RESTORE** failed, do as for `install`, and delete `C:\outpost-lab-data`.
   - `reboot`: notes this node and restarts Windows 60 s after the job ends (it runs after every other stage). When Windows
     is back, run the workflow again with `afterreboot`: Windows restarted, the service came back before anyone signed in,
     and the same node is online on the same version with its model files, settings and loaded model. Two runs, because the
     runner goes down with the restart.
Never give this runner `ubuntu-24.04` or `windows-latest` as a label. The tray icon and its menu stay
by hand (`testing/windows/check-windows.ps1` with prompts).

## macOS lab runner
A third runner on a **Mac that is also an Outpost node** runs `.gitea/workflows/lab-macos.yml` (the **Lab (macOS)**
workflow, nightly and by hand). It checks the node service on that same Mac and runs the Go tests on macOS (on Apple
Silicon that is darwin/arm64 and Metal, which no CI job covers). Unlike the Windows runner, jobs do **not** run as an
administrator: the setup script gives the runner its own hidden **standard** account, so a job cannot read files your
own account keeps (tokens, keys) or change the system. It still runs code from your mirror, so point it only at a mirror you control.
1. Make the Mac a node (**Add node → macOS**) and turn system sleep off (**System Settings → Energy → Prevent automatic
   sleeping**, or `sudo pmset -a sleep 0`); a sleeping runner misses its jobs. Install Apple's Command Line Tools
   (`xcode-select --install`) if `git --version` asks for them.
2. Get a registration token: **Site Administration → Actions → Runners → Create new runner** for a runner every
   repository can use, or the mirror's **Settings → Actions → Runners** for that repository only. Save it in a file, for example `~/token`.
3. From your own (admin) account, with a checkout or a download of `scripts/lab-runner-setup-macos.sh`:
   `sudo sh lab-runner-setup-macos.sh --instance https://gitea.example.local --token-file ~/token`
   It creates the account `gitea-runner` if missing (standard, hidden, no password, so nobody can sign in to it; `--user` picks
   another), **checks that this account cannot read your Documents folder** (`--protect DIR` for other folders; it stops if one is
   readable), downloads Go and Node.js into that account's home with their checksums checked (nothing installed system-wide),
   installs gitea-runner (checksum checked; `--binary FILE` for one you downloaded yourself), registers with the label
   `lab-macos:host` and starts it as the LaunchDaemon `local.gitea-runner`, which runs as that account at boot without anyone
   signed in. A daemon, not a LaunchAgent, because macOS 15's Local Network privacy blocks agents from reaching Gitea on the LAN.
   Delete the token file afterwards. The runner log is `/Users/gitea-runner/runner/runner.log`.
4. It uses the same secrets as the Lab workflow; nothing more to add.
5. **Actions → Lab (macOS) → Run workflow.** Stages: `node` (`testing/macos/check_macos.py`: the node's LaunchDaemon and process,
   installed version, Apple GPU and Metal, sleep, that the runner is not an admin and cannot read other accounts' Documents, and
   the controller's view of this node: online, version, Metal build, no Local Network block), `gotest` (`go vet` and
   `go test ./...` on macOS, as a standard account), and by hand only `update` (update, roll back and update this node, then the
   node check again; restarts the node three times; the controller needs two releases). `update_node` is this Mac's node name in
   Outpost; leave it empty when it is the Mac's hostname.
   Reboot survival: run `prereboot` (notes this node), restart the Mac yourself (the runner is a standard account and cannot),
   then run `afterreboot`: the Mac restarted, the node's LaunchDaemon started at boot without anyone signing in, and the same
   node is online on the same version with its model files, settings and loaded model. The nightly `node` check also says
   whether the node started at the last boot, so any restart (a macOS update, a power cut) is checked the next night.
   A clean install needs root, which this runner never gets: do it by hand (`sudo outpost uninstall node`, move
   `/Library/Application Support/outpost` aside, paste the macOS command from **Add node**, then put the folder back and run
   `sudo outpost install node`).
To remove it: `sudo launchctl bootout system/local.gitea-runner`, delete `/Library/LaunchDaemons/local.gitea-runner.plist` and
`/usr/local/bin/gitea-runner`, delete the account in **System Settings → Users & Groups** (or `sudo sysadminctl -deleteUser gitea-runner`), and delete the runner in Gitea.
Never give this runner `ubuntu-24.04` or `macos-latest` as a label. **Untested: no Mac runner has run it yet.**

## Troubleshooting
- **`unknown url type` / `400` with no body:** `OUTPOST_LAB_URL` lacks `https://` or says `http://`.
- **`Cannot find: node in PATH`:** Node.js is missing on the runner; re-run the setup script (or `sudo apt-get install nodejs`).
- **A token error (401/403) on `/api/state`:** the token is revoked, mistyped or "chat only".
- **The job never starts:** no runner is Idle with the label `lab-runner`, Actions are off for the repository, or the
  workflow file is not in the mirror yet (sync it).
- **One node reports a port 8444 timeout in Check cluster.** The runner and the lab are fine; that node's firewall (or
  a router between subnets) blocks the **controller** from reaching it. Test from the controller's machine, not only from
  the runner: `nc -vz -w 5 NODE-ADDRESS 8444`. Do not trust `ping`; Windows and many firewalls drop it.
  - **Windows:** the network must be **Private** (`Get-NetConnectionProfile`). Outpost's installer opens the port only when
    run as administrator, and only for the local subnet. In an Administrator PowerShell, allow the range your controller
    is in (`192.0.2.0/24` is only an example), using PowerShell's own command (a quoted `netsh` name can fail silently there):
    `New-NetFirewallRule -DisplayName 'Outpost model sharing' -Direction Inbound -Action Allow -Protocol TCP -LocalPort 8444 -RemoteAddress 192.0.2.0/24 -Profile Private,Domain`
    then `Get-NetFirewallRule -DisplayName 'Outpost model sharing'` should show it enabled.
  - **Linux:** `sudo ufw allow from 192.0.2.0/24 to any port 8444 proto tcp`, or with firewalld
    `sudo firewall-cmd --permanent --add-rich-rule='rule family=ipv4 source address=192.0.2.0/24 port port=8444 protocol=tcp accept' && sudo firewall-cmd --reload`.
  - **macOS:** allow incoming connections for the `outpost` program in System Settings → Network → Firewall.
  - A node and controller on different subnets also need your router or VLAN rules to permit that traffic.
- **A step fails only on one node's model call or command:** that is a real finding about that node, not about the lab setup.
