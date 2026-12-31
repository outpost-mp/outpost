# Updating, security and operations

Updating and rollback, passwords, sign-in security, backups, notifications, where files live, logs and diagnostics.

Part of the [Outpost user guide](USER-GUIDE.md).

## Updating

**In short:** when a new version is out, the update bar at the top of the **Nodes** page says so. Click **Update everything** and confirm. The nodes go first, the controller last, and the page reloads by itself. A version that does not work is rolled back, and **Details** on the bar has **Roll back** for each machine. In a container, [pull the new image](containers.md#updating-and-going-back) instead. The rest of this section is how it works and what you can change.

Every merge to `main` is built by GitHub Actions as the next patch version (0.8.1, 0.8.2, ...; after patch 19 the minor rolls, so 0.8.19 is followed by 0.9.0) and published as a release `v<version>` with the five binaries, a zip and `SHA256SUMS`, so each build shows up as a newer version in the update bar on the Nodes page. Major versions (1.0) are set by hand in `cmd/outpost/proto.go`, and versions compare numerically (0.8.10 is newer than 0.8.9).

**From GitHub, GitLab or Gitea (on by default).** The controller checks the update repository's latest release (this project's GitHub repository unless you set another, see below) every 6 hours
(and when you click **Check now** in the Nodes page's update Details) and downloads the binaries for its own platform
and for the platforms of the nodes it knows. Each file must match the release's `SHA256SUMS` and be an
Outpost binary of that version, or it is discarded; accepted ones are kept exactly like a manual upload (listed under *Upload your own builds*), so **Update everything** and rollback work unchanged. `SHA256SUMS` catches
corrupt downloads. **Signed checksums:** the build workflow also signs `SHA256SUMS` with an Ed25519 key that is kept
in the `release` environment of the repository (limited to `main`, so a workflow on another branch cannot read it) and publishes the signature as `SHA256SUMS.sig`. Once the matching public key is built into
Outpost (`releaseSigningKey` in `cmd/outpost/release_sign.go`; the update bar's Details then say "Releases must carry a valid
signature"), a controller that follows the default repository refuses a release whose signature is missing or wrong, so
changing a release's files is not enough to get a binary installed. It does not protect against someone who can push
to `main` (the workflow signs what `main` builds), it is not code signing (Windows and macOS still see an unsigned
program), and it is not checked for a repository you chose yourself or for a branch build. If you build your own
releases from a fork, make your own key with the three lines at the top of `.github/sign-sums.sh`, or leave the key
empty to keep unsigned releases. Under
**Settings → Updates → Updates from a git host** you can switch the checks off, or switch on **Install them
automatically**: idle nodes update first (busy ones are retried at the next check), then the
controller in the same run once the first nodes have passed their check (if one fails, the controller is left alone), only when no task is planning, running or testing and no files are moving (see *Transfers hold the controller restart* below); otherwise it waits for the next check. **Update everything** on the Nodes
page does the same once, on request. After a rollback, automatic install skips the version you left
(and older ones) until a newer release appears. Nothing but the version check and the downloads goes to
that server. Checks and updates from GitHub are in daily use on a real cluster (Linux, macOS and Windows nodes); GitLab and Gitea have only been tested against stub servers.

**Open pages follow the update.** Every open Outpost page, in any tab or browser, reloads itself once the controller reports a new version, so nobody keeps using the old interface. It waits while you are typing, have unsent text or a picture, have unsaved changes or have a dialog open, and reloads as soon as that is over; until then a bar at the top says which version the page is from, with a **Reload** button. This also covers a page that a browser brought back from its cache.

**Update everything.** The Nodes page has an update bar under the cluster summary: it says what is available and has one primary button (there is no separate Updates tab any more; old `#/updates` links open Nodes). **Details** on the bar unfolds the controller and machine table, where updates come from, and uploads. A node that can update shows a small chip by its name; in the node's details that chip is a button that updates just this node. The button is **Update everything**. It updates one node of each system first and checks it (a model
reload and a test command where the node has them, run side by side); if that node fails it is rolled back and nothing else is touched,
the controller included. While it runs, the bar fills with the share of machines finished (the nodes still waiting for their turn and the controller count as not done, and a node that is downloading or installing counts partly), and a light band moves across the filled part so you can see it is alive. Once it passes, the other nodes update in waves ([below](#updating-in-waves)), then the controller restarts last, after the
nodes' downloads have finished and once no task is planning, running or testing (one that only waits for your answer to a question or a
command does not count: [it goes on after the restart](using-tasks.md) when you answer; it waits up to an hour for running
tasks, then stops and says so) and no transfer is running (below). It does not restart the controller while an update of nodes that somebody else started still runs: press it again when that has ended. The page shows each step and a failure sends the usual "Update stopped" notification.
Offline nodes are skipped and update when they are back. **Choose individually…** brings back an Update button per
machine and per platform group (when a machine has nothing newer, its button is greyed out as **Up to date**, or as **No update** when it is older than the controller and nothing newer is stored for it, so the
column never empties), and **Roll back** stays on every row. The sidebar badge and the button count the same
things: online nodes that can update now, plus the controller. Your own binaries go under **Upload your own builds**
(folded away; dropping files anywhere on the page opens it). The chain is not saved across a controller restart, which
is fine because the restart is its last step. Tried on a real cluster; a Windows node as the first node is untested.

**Transfers hold the controller restart.** A controller restart cuts off whatever it is moving, so the controller's own **Update** button and **Update everything** first wait until none of these is running: model downloads to the controller or to a network folder (Hugging Face, Download from URL, Store all on controller), uploads from the Models page or of release files, files nodes are copying from the controller (models, update binaries, llama.cpp builds, task inputs), model downloads or copies running on nodes (the load that waits for them would be lost), and an installation or update of Hermes or OpenClaw. While it waits, the update bar says what it is waiting for and has **Restart now** (cuts them off) and **Cancel** (the controller keeps its version). There is no time limit: a transfer that receives nothing for 2 minutes already stops by itself (also an upload whose browser stopped sending: choose the file again), and a file the controller is sending is given up when its reader has taken nothing for ten minutes (a node whose own disk hangs, a download paused in a browser, a frozen tab). Automatic install never waits and never cuts anything off: it skips the controller and tries again at the next check. A **Roll back** of the controller does not wait, since it is the way out of a broken version; its confirm box names what it would cut off. Downloads to the controller that a planned restart cuts off (Restart now, a rollback, a service stop) continue by themselves once it is back; after a crash they wait for **Resume**, as before. An upload continues when you choose the same file again, and a copy to a node continues from its partial file the next time the model is loaded. `GET /api/state` lists the running transfers under `transfers` and the waiting restart under `restart_hold`; `POST /api/controller/restart-hold` with `{"action":"now"}` or `{"action":"cancel"}` is the two buttons.

**Dev builds and the nightly promotion.** Pull requests merge into the `dev` branch, and every push to `dev` is built as a prerelease (below). Once a night (planned for about 6 PM Indianapolis, with a spare start four hours later; GitHub often starts both hours late) the *Promote dev to main* workflow moves `main` up to the newest `dev` commit whose CI passed (`check`, `race` and `staticcheck`) and started at least three hours ago, even while newer commits are still being tested; a commit a later dev commit reverted is held back; that is what publishes the stable release the install command and automatic updates follow. A promotion that changes only documentation publishes nothing, and a commit that changes files under `.github/` waits for a person (older commits before it still go through). It does not run the lab update test, which only the owner's network can reach: run it against the dev build the day before a release you care about. To follow dev yourself, pick it under **Update channel** below.

**Following a branch.** In Details, under *Where updates come from*, there is an **Update channel** dropdown. *Stable*
is the normal behaviour above. The other entries are branches that have a build on GitHub; the list is read
from the update repository each time you open the dropdown. Picking one makes the controller follow that branch's newest
build (shown as a version like `0.12.19-dev.7`) instead of the latest release. The build goes through the same
SHA-256 check, preflight, one-node-first rollout, trial and rollback as any update, but automatic install is off
while a branch is selected, so nothing installs until you click Update. Branch builds are made by the
`Build branch` workflow as GitHub *prereleases* (never "latest"), for `dev` on every push and for any other
branch when you run the workflow by hand; the newest three per branch are kept. A branch build counts as
older than the same number without a suffix, so the next merge to `main` offers you Stable again. Between two branches with the same version number the later build is the newer one (`-dev.244` is newer than `-premium-feel.241`), whatever the branches are called, so you can move from one branch to another; a branch whose newest build is older than what is running offers nothing until its next build. Switching
back to Stable replaces a stored branch build with the latest release, and **Roll back** returns to the
previous version if the stable release is not newer than what is running.

**Which repository, and private repositories.** *Settings → Updates → Updates from a git host* has a **Repository
to trust for updates** field. It takes a repository on **GitHub** (github.com or GitHub Enterprise),
**GitLab** (gitlab.com or self-hosted) or **Gitea / Forgejo** (Codeberg or self-hosted): paste its web
address (`https://github.com/outpost-mp/outpost`, `https://gitlab.example.local/team/tools/outpost`,
`https://gitea.example.local:3000/me/outpost`; pages after it such as `/releases` or `/-/releases` are
ignored), its clone address (`git@host:owner/repo.git`), or plain `owner/repo` for github.com. Empty means
the default. **Server type** is worked out from the name for github.com, gitlab.com and codeberg.org; for
your own server Outpost asks it once (Gitea/Forgejo `/api/v1/version`, GitLab `/api/v4/version`, GitHub
Enterprise `/api/v3/meta`, without the token), or you pick the type yourself. Whoever controls that
repository can ship code that runs on the controller and every node, so only enter one you own or fully
trust.

The release must look like this project's own: a release tagged `v<version>` with the binaries named
`outpost-<os>-<arch>[.exe]` and a `SHA256SUMS` file as release files (on GitLab, release *links*, for
example into the generic package registry). Prereleases and drafts are skipped; on GitLab, which has no
prerelease flag, a tag with a suffix (`v0.12.19-dev.3`) counts as one, and that is also how branch builds
are found there. On GitHub the newest release is the one GitHub marks latest; on GitLab and Gitea the
highest version number wins.

`https://` is expected. Plain `http://` is accepted for a server on your own network, with a warning:
the token and the binaries then travel unencrypted, and anyone on the path could replace a binary and its
`SHA256SUMS` together. A redirect from `https://` to `http://` is refused. Self-signed certificates are not
accepted; the controller trusts the system's certificate authorities, so add your own CA to the controller
machine's trust store if your server uses one.

For a **private** repository add a read-only access token:

- **GitHub:** *Settings → Developer settings → Personal access tokens → Fine-grained tokens → Generate new
  token*, *Only select repositories* with that repository, **Contents: Read-only** (Metadata is added
  automatically).
- **GitLab:** a personal, group or project access token with the **read_api** scope (Reporter role or
  higher for a project token).
- **Gitea / Forgejo:** *Settings → Applications → Generate token* with **read:repository**.

Paste it into **Access token for a private repository**, press **Test connection**, then **Save**. An
expired token shows up as "<host> rejected the access token".

The token is stored encrypted on the controller, is never sent to nodes, is not shown again after saving
(the page only says *token set*; **Clear** removes it) and is sent only to the repository's own server
(`api.github.com` for github.com), never to another host or port, and is dropped from any redirect that
leaves that server. Moving the repository to another server removes a saved token unless you paste a new
one in the same save, and **Test connection** never sends the saved token to a different server. Public
repositories need no token. Changing the repository clears the rollback hold. If you roll back to a
version from before other hosts were supported while a non-GitHub repository is set, that version falls
back to the default GitHub repository.

GitLab and Gitea/Forgejo support has been tested only against stub servers in the unit tests, not against
a real GitLab, Gitea or Forgejo instance; the private GitHub path likewise only against a stub.

Or by hand:

1. **Nodes page:** drop the new binaries anywhere on the page (or click the box to choose them), one per platform you use (`outpost-linux-amd64`, …).
2. Click **Update everything** in the update bar: one node of each system first, then the other nodes in waves, then the
   controller (the web UI is part of it; you stay signed in). Under **Details** each row shows the machine's status, its version and a live progress bar.
   From 8 nodes the table groups them by platform (offline nodes in their own group): click a group row to
   open or close it. **Choose individually…** adds an **Update** button to each machine and an **Update these N** button
   to each group; those update at once, with no check first. A group with an update in progress stays open, and one with a failure opens by itself.

Nodes verify the download's SHA-256, run it once to confirm the version, and restart into it.
Updates need no root and survive reboots. Nodes with running jobs wait until they are idle.

**One node first per system.** *Update everything* (and automatic install from the update repository) updates a single idle node of each
operating system and architecture first (one Linux amd64, one Windows, one Mac Apple Silicon and so on, because a build that works on
Linux can still be broken on Windows or macOS), side by side. It waits up to 15 minutes for each to reconnect on the new version, then checks it: a short model call if it had
a model loaded (after a status report from the restarted node says its model is loaded again, so a model still reloading is not mistaken for a failure; it waits 20 minutes for that, and longer for a big or pooled model that is still loading) and an `echo` command if commands are on. A paused node takes no work, so it is a first node only when no other node of its system can be, and then it passes by coming back on the new version (its two checks are skipped). Only
when every first node has passed are the other nodes updated, in waves ([below](#updating-in-waves)). If a first node does not come back, or fails its check, it is rolled
back to its previous version (the ones that passed stay updated), the rest are left alone, automatic install skips that version from then on,
and an *Update failed* notification says why. The other nodes get exactly the build that was tested: when a newer one arrives meanwhile, they are left as they are and the line says so; press Update again to test that one first. A line above the table shows how far it got. Automatic install updates the controller only after that: when no node could try the new version (all were busy), or when nodes with the controller's own system are connected and none of them could or already runs it, the controller keeps its version and the next check tries again.

### Commands you type, after an update

`outpost …` in a terminal starts the program that the install put on the machine (`/usr/local/bin/outpost`; `outpost.exe` on Windows). Updates from the web UI put the new version in the service's own folder instead, so that rollback works and the service needs no right to change a program that root runs. What a typed command does when the two differ:

| Machine | Without `sudo` | With `sudo` |
| --- | --- | --- |
| Linux node | Runs the version the node runs | Runs the installed program, says that it is old, and prints the one command that updates it |
| Mac node, or a Linux node that runs as root | Runs the version the node runs | The same: once a new version has connected to the controller, the node replaces the installed program itself |
| Linux controller | Runs the installed program | Runs the installed program, says that it is old, and prints the command |
| Windows node (service) | Runs the version the node runs | The same, as administrator |
| Windows node installed with `--no-service` | As a service node, once you have run the install command again with this release; until then `outpost.exe` stays the version you installed | The same |

- `install`, `uninstall`, `reset-password`, `share` and `version` always run the installed program.
- A newer copy is used only if nobody but you and root can change it (the file and every folder above it), and never while it is still on trial after an update.
- A Linux machine that also has the controller installed keeps its installed program, whatever the node runs as: the controller's service starts from the same file.
- **An installed program from before this change** can neither pass a command on nor say that it is old. The Nodes page then shows **Old command** on that node, in the list and in its details, where the command to paste there once is; for the controller it is in the update bar's **Details**. The command downloads that version, checks it against `SHA256SUMS` and installs it; nothing restarts.

### Updating in waves

After the first nodes, the others follow in waves, so that the cluster keeps working while it updates:

- **Size.** Each wave is twice as big as the one before, and at most a third of the nodes being updated (but at least two). Three nodes take two steps, ten take four, five hundred about ten. With several systems the first step has one node of each.
- **Every wave is checked.** The next wave starts when each node of this one is back on the new version and has passed the same check as a first node. If one does not come back, or fails its check, it is rolled back when it can be reached (jobs that are running on it get two minutes to finish first), automatic install skips that version, and the nodes that have not had their turn, and the controller, stay as they are. The nodes that passed stay updated.
- **Loaded models stay available.** When several nodes serve the same model, the last one waits until another has it loaded again. If that takes longer than 20 minutes (more for a big or pooled model), the last one is left on its version and named; press Update again later. A model that only one node serves still pauses while that node restarts. This counts for first nodes too: two systems with one node each and the same model go one after the other.
- **Pools go together.** Any node of a pool that restarts stops the pooled model, so its nodes update in the same wave, and wait together when one of them has running jobs. A node that is in no pool goes first when its system has one. If a pool node has to go first, the rest of its pool follows as soon as it has passed, without waiting for the first nodes of other systems, and a new version with which the pooled model no longer loads stops the update there. The update ends, and the controller restarts, only when the pooled models it stopped are loaded again. A pool that does not come back in the time a load may take, or that has a node offline, is named in the result and holds nothing up any longer.
- **What does not stop the others:** a node with running jobs (once the others are done, the update waits up to 10 minutes for them to finish), one that is offline, switched off or removed before it got to the new version, a download that broke off, and one that is removed during its check. They are left as they are and named in the controller's log. A paused node, one where a game has taken the GPU, or one that is busy answering other calls passes by coming back. So does a laptop that was unplugged while it updated. A *first* node that is removed during its check does stop the update, because nothing has tried the version then, but automatic install does not skip the version for it. A node that goes offline during its check and stays away for two minutes stops the update like a failed one, because the new version may be what took it down.
- **A newer release waits.** The check for updates does not replace the stored release while nodes are being updated. If you upload one by hand meanwhile, the update stops after the current wave, because nothing has tried the new build.
- **A rollback stops it.** When you roll a node back from the version, or a node cannot connect on it and goes back by itself, no further wave starts.

The controller itself is updated last, and only when a node with its system runs the new version, unless no node with its system was due.

While nodes are being updated, the controller's own **Update** button is refused. A controller that restarts in the middle all the same forgets the update: the nodes that are left show as able to update, and you press Update again. **Choose individually…** still updates what you pick at once, without waves.

### Suggested models between releases

Each release also carries `catalog.json`, the list of suggested models (checked against `SHA256SUMS`
like the binaries). When the controller checks GitHub for updates it fetches that list from the newest
release and uses it on top of the one built into its own version: entries are updated and new models
are added, none are removed. So new good models show up on the Models page without updating Outpost.
The update Details say which list is in use. Every entry is still checked against each node's memory
before it is suggested. Turning off GitHub checks (Settings) turns this off too. A list fetched by an
older Outpost version is not used after an update: the newer version's built-in list wins until a newer
list is fetched.

**In a container** the image decides the version: there is no update or rollback button for such a machine, and *Update everything* and automatic install leave it out. See [Updating and going back](containers.md#updating-and-going-back).

### Rolling back

Every machine keeps the last few Outpost versions it has run in its data folder (`agent/`). On the
**Details** of the update bar on the Nodes page, **Roll back to vX** restarts the controller or a node on the previous version, and it
stays there across reboots until you install an update. Each node also keeps its previous llama.cpp
build on disk.

**What a newer version added stays on the disk.** An older version leaves it alone and it works again after the
next update: a Telegram or Discord bot and its linked accounts are silent in the meantime, and a certificate from the
controller's own authority is still served but not renewed. With Hermes or OpenClaw installed, a controller rolled
back to 1.6.7 or older puts their files (several GB) in its backups and reports each backup as made without the links
among them. Remove the app under **Settings → Integrations** before such a rollback if that matters; removing it
deletes what its accounts keep there.

**Projects and tasks after a rollback to 1.6.9 or older.** A project's own setup command, Claude model and
spending cap do nothing until the next update, so paid work in it is held only by the other caps. Do not save that
project's settings in the meantime: the old version drops them. In a project with a branch for each task, a task's
own files are not shown, and approving or continuing such a task there runs it in the project's shared files and
takes it off its branch for good. Update again before you go on with these tasks.

**Automatic rollback.** A freshly installed update is on trial for its first 90 seconds. If it starts more
than three times without staying up that long (it crashes on start), it rolls back to the version that
installed it by itself, as if you had pressed Roll back: automatic install skips that version, and you get an
**Update rolled back** notification. A hang does not trigger it, and stopping the controller by hand does not count.

A **node** has a second rule, because the usual bad update does not crash: it starts and then cannot talk to
the controller, and the node would stay offline until someone logged in to it. A node's trial therefore ends
on its first accepted connection, not after 90 seconds. If the new version has gone 10 minutes without one
while the controller answered the whole time, the node goes back to the version before, reconnects, and the
update bar's Details show the reason on that node ("could not connect to the controller for 10 minutes ..."). You
also get an **Update rolled back** notification, and that version is held back from automatic installs, as
after a failed rollout. A controller that is switched off, restarting or unreachable is never a reason to
roll back: the node just keeps waiting. Before updating a node the controller also checks that the node has about three times
the release size free, and refuses with the reason if not. The node's OS version and C library are not
reported, so they are not checked.

**On Windows, a version that cannot be started at all** (antivirus blocked the program, or the file was damaged by a power
cut) is given up after three tries, about 15 seconds, and the node runs the next older version it has. It reports this
like a failed update: the reason shows in the update bar's Details, and automatic installs skip that version. It tries
the newest version again after the next update or restart.

**Safe mode.** If the controller starts three times within five minutes it comes up with automatic resume
and scheduled tasks switched off and says so in the banner at the top of the web UI, so one damaged task
cannot keep it crash-looping. Updates and rollbacks do not count, nor do the starts of an update that kept crashing and was taken back. Restart it after fixing the cause (see the controller log) to leave safe mode, once
it has been up for five minutes.

## Nodes and controllers on different versions

A cluster need not be on one version. While you update node by node, or leave a machine behind for a while, the rest goes on working. A node on a newer version than the controller works too; update the controller all the same.

| What | Oldest version it works with |
| --- | --- |
| Loading a model, chats, commands, copying models between nodes and from the controller, updating from the Nodes page | Nodes from 0.8.8, the oldest release still published |
| Service logs of a node | Nodes from 0.11.0 |
| Memory pooling | Nodes from 1.3.0, and a controller from 1.3.0. Members may be on different Outpost versions; llama.cpp must be the same build |
| Embeddings, and with them searching by meaning | Nodes from 0.19.6 (an older one is passed over) |
| A chat or command that goes on after the connection was away for longer than a moment | Nodes newer than 1.5.15; an older one loses the work it had |

An old node ignores a setting it does not know. The Nodes page then marks it **Old version** and names what is set and not obeyed there: the sandbox (nodes before 0.9.12 run commands without one), Local-only mode (before 1.5.0), the memory to keep free (before 1.5.2), the storage limit, and the top-k and min-p of the loaded model. Things it cannot do at all, such as a tensor split or pausing a download, are refused with the reason. An old node that has nothing to ignore shows **Older version** when no newer version is stored for it, and **Update** when one is.

`testing/e2e/mixed_drill.py` runs such clusters every night, on Linux and with a stand-in for llama.cpp. Windows and macOS nodes on old versions have not been tried.

## Passwords

- More than one person? See [Users and permissions](users.md). `outpost reset-password --user NAME` resets one user.
- Change it in **Settings → Security and tokens → Password** (8+ characters; other browsers are signed out).
- Locked out: on the controller run `sudo outpost reset-password`. It asks for a new password, or
  you leave it blank (or pass `--clear`) to remove the password so you choose a new one in the web UI
  (open it right away, as on first install). It restarts the service and signs everyone out (so does starting the controller by hand with
  `--reset-password`). API tokens are not removed by a reset: delete any you do not recognise in
  **Settings → Security and tokens → API tokens**. Outpost never generates a password.
- The password is stored as a PBKDF2 hash in `/var/lib/outpost/controller/admin.json` and persists
  across restarts, reboots and updates.

## Sign-in security, API tokens, certificate and backups

**Settings → Security and tokens → Sign-in security.** After 10 wrong passwords for one name from one address in 15 minutes,
that name is blocked at that address for 15 minutes; other people behind the same address can still sign in, and the
same person can still sign in from elsewhere. After 30 failed sign-ins from one address, whatever the names, the whole
address is blocked for 15 minutes (the page shows the failure count and who is blocked, as "name at address"). It lists every signed-in browser (as "Firefox on Windows"; hover for the full browser string) with
Sign out, and **Sign out everywhere**. Sign-ins are stored hashed, like API tokens, so a copy of the data folder does not let
anyone in as you. Older versions (1.5.10 and before) stored them as they are: the first start after the update converts them, so you stay
signed in, but **rolling the controller back to such a version signs everyone out**, also when a failed update rolls back by itself (passwords and API tokens keep working).
Backups you made with the older version still hold sign-ins that work for up to 7 days after they were made; **Sign out
everywhere** ends yours at once. **API tokens** are named, shown once, stored hashed, and sent
as `Authorization: Bearer opt_…`. When you create one you choose what it can do: **Chat only** (the
default), **Chat and images**, **MCP only**, **Run saved tasks** (starts a Headless saved task and reads its status, nothing else;
see [using tasks](using-tasks.md)), or **Full access**, which reaches any `/api/` endpoint a
script needs (state, tasks and so on). Full-access tokens carry an amber **full access** label in the list.
A plan that is **held for your click** (text from outside, such as a web page, was involved) is not approved by a token, not even a Full access one, unless you tick **May approve held plans** when you create the token (it appears once Full access is chosen; such tokens carry an **approves held plans** label). Tokens made before this option cannot approve held plans; make a new one if a script of yours needs to. The MCP server never approves a held plan.
Tokens cannot manage tokens, sessions, the certificate or backups; only a browser sign-in can. A token
made with **Chat only** works only on the OpenAI-compatible `/v1/` API (see [Chat and the API](chat-and-api.md)).

**Away from home.** Reach the controller over a VPN rather than forwarding its port: see [Using your cluster away from home](remote-access.md).

**Behind a reverse proxy.** Every sign-in then looks like it comes from the proxy, so ten mistakes by anyone lock everyone out. Under **Reverse proxies to trust** list the proxy's address (or a range, one per line): a request from a listed proxy is counted against the address it reports in `X-Forwarded-For` (the right-most entry that is not itself a listed proxy, since the client can write the rest). With the list empty, the default, the header is ignored. An entry that is neither an address nor a range is refused with a message. Have the proxy pass the address people typed, as `Host` or as `X-Forwarded-Host`: a browser too old to send `Sec-Fetch-Site` is checked by its `Origin` header against those, and its sign-in and saves are refused (403, "this request came from another web page") when neither matches. The controller also closes connections that sit idle for 2 minutes and clears expired sign-ins and old failure records on its own, and task files (attachments, files, rounds, 3D models) are stored readable by the Outpost account only. When GitHub publishes a SHA-256 for a llama.cpp or stable-diffusion.cpp download, the controller checks the file against it and refuses a mismatch (releases without a published digest are used as before).

**Browser hardening.** Every controller response carries `Content-Security-Policy` (scripts, styles and
images only from the controller itself, no inline code), `X-Frame-Options: SAMEORIGIN` (no other site can show Outpost in a frame),
`X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`, `Cross-Origin-Opener-Policy` and a
`Permissions-Policy` that turns off camera and location and lets only Outpost itself use the microphone (dictation). There is deliberately no
`Strict-Transport-Security`: the controller's certificate is self-signed, and HSTS would take away the
browser's "continue anyway" button after a certificate change. The web UI therefore has no `style=`
attributes or inline handlers; new UI code must use CSS classes and `addEventListener`.

**Settings → Security and tokens → HTTPS certificate** (under Advanced). Paste a certificate chain and key (PEM) from your own CA or a
Let's Encrypt DNS-01 certificate. The controller saves it, switches without a restart, and then tells
the connected nodes the new fingerprint, which each confirms. No node has to be online for this: the
controller signs a small handoff certificate with the old key that names the new certificate, and
sends it along (`tls_handoff.pem` in the data folder) until every node has the new fingerprint. A node
that was offline connects with its old fingerprint, checks the handoff, is told the new fingerprint
and saves it. The page lists the nodes still waiting; the handoff covers the last 4 swaps and stops
being sent when the list is empty. A node on a version without the handoff that was offline during the
swap stays on the list: on it run `outpost repin --fingerprint <sha256>` (add `--data DIR` if needed),
and it picks that up on its next connection attempt. Because the old key vouches for the new
certificate, replace a certificate whose key may have leaked while every node is connected, or re-pin
the offline ones by hand.

### A certificate other apps trust

The certificate a controller starts with is signed by itself. Browsers warn about it, and some apps, Home Assistant
among them, refuse it outright. On the same card, **Make a certificate other apps can trust** has the controller make a
small certificate authority of its own and issue its HTTPS certificate from it. You then download the authority's
certificate, `outpost-ca.crt`, from that card and add it once to each app, phone or browser that should trust the
controller. Nothing changes on a controller where the button is never pressed.

- **Names and addresses.** The certificate holds the names and addresses in the list above the button: what other apps
  and browsers type to reach the controller. The list starts with the address in your browser, the machine's name and
  its addresses. To add one later, change the list and press **Issue again with these names**. The card says so when the
  machine has an address the certificate does not name. When an authority was made earlier and another certificate is in
  use now, names the authority may not vouch for are left out of the list, and the card says which.
- **Nodes** are handed over as after a pasted certificate (above): connected ones are told the new fingerprint, and one
  that was off gets in with its old one. A node never trusts the authority, only the one certificate in use. The
  certificate keeps the controller's key, so an **Add node** command that was copied earlier still works.
- **Your browser** asks once more to accept the certificate, until `outpost-ca.crt` is added to it or to the system.
  The command line client asks for `--trust` again if it did not connect while the handover was still being sent.
- **Renewal.** An issued certificate lasts 825 days, the longest Apple devices accept. Outpost issues the next one by
  itself 60 days before the end, from the same authority, so apps that have `outpost-ca.crt` notice nothing. Each
  renewal is in `audit.log`. A certificate you paste yourself is never renewed or replaced by Outpost.
- **What the authority may vouch for** is limited, and written into its certificate: private network addresses
  (`10.x`, `172.16` to `172.31`, `192.168.x`, `100.64.0.0/10`, link-local and loopback, and the IPv6 ranges `fc00::/7`
  and `fe80::/10`), names ending in `.local`, `.lan`, `.home.arpa` and `.internal`, the machine's own name (unless a listed name is under it), and the
  names and addresses that were in the list when the authority was made. A listed name covers the names under it (`example.com` also allows `nas.example.com`); a one-word name, such as
  the machine's, covers only itself. So a one-word name and a name under it (`nas` and `media.nas`) do not fit in one certificate: list one of the two. A device that has `outpost-ca.crt` refuses a server certificate from it for
  anything else, so a copy of the authority's key is of little use for posing as a website. A name
  outside the limits needs **Make a new authority…**, and the new file on every device that had the old one. Use that
  too if the key may have been copied; whoever could copy it could copy the controller's own key (`tls.key`) as
  well, which a new authority does not replace, so in that case also paste a certificate with a new key or set the
  controller up anew.
- **The files.** `ca.crt` and `ca.key` in the controller's data folder, each with a second copy (`.bak`), and in the
  encrypted backup. The key never leaves the controller: it needs it to renew. If both copies are damaged the controller
  runs as before and the card asks for a new authority.
- **To keep the authority's key off the controller**, make the authority yourself and paste its certificate
  ([how](integrations.md#home-assistant-uses-your-models)); Outpost then renews nothing.

Checked by tests with Go, OpenSSL, Python and Chromium. Not tried: adding the file on real iPhones, Macs, Android phones
and Windows, and whether each of those enforces the limits.

**Settings → Storage and backup → Backup.** *Download backup* gives one encrypted `.opb` file (AES-256-GCM, key from your
passphrase with PBKDF2) holding everything in the controller's data folder: accounts, settings, the encrypted
Claude key and `secret.key`, node keys, the TLS certificate, API tokens, the spending ledger, all chats, tasks,
projects, Artifacts (documents and indexes), groups, templates, memory, generated pictures and 3D models.
Downloads that can be fetched again (models, llama.cpp builds, toolchains, releases) are left out unless you tick
the box; program copies and the built-in node's own folder are never included. The passphrase cannot be recovered. On a fresh Linux machine, in the folder with the
backup file (`arm64` in place of `amd64` on an Arm machine):

```sh
curl -fsSLO https://github.com/outpost-mp/outpost/releases/latest/download/outpost-linux-amd64
chmod +x outpost-linux-amd64
sudo ./outpost-linux-amd64 install controller --restore outpost-backup-….opb
```

(On a machine that already has Outpost, `sudo outpost install controller --restore …` does the same. It keeps the data folder, address and port of the installed service unless you give others.)

Add `--force` to overwrite an existing controller's data, or `--no-service` to only unpack the data into `--data DIR` without installing the program or the service, for example to inspect it or to test a backup, or on Windows, macOS and machines without systemd, where it needs no administrator rights; if that stops a running controller service it starts it again afterwards, or prints the command; set `OUTPOST_BACKUP_PASSPHRASE` to skip the
prompt.

**A backup holds what was there when it was made, also what you deleted since.** Deleting a chat, a project or an account does not reach
into backups: a downloaded `.opb` file holds it until you delete the file, and a nightly copy until seven newer ones have replaced it
(a week, when the controller runs every day). Restoring a backup brings back what was deleted after it was made. To be rid of something
for good, also delete the backups made while it existed, or make a new one and remove the older files.

**A damaged backup** is refused, and the message tells a wrong passphrase from a file that is damaged or cut off (a backup under about
1 MB cannot tell the two apart). Try another copy first. Without one, add `--partial`: it restores everything before the
damage and names the last file it could read. Accounts, keys, the certificate, nodes and settings come first in a backup, then chats, projects and tasks,
so a cut-off one usually still brings back the cluster itself. A backup made before this version has them in alphabetical order.

The backup is unpacked beside the data folder first and only put in place once all of it has been read,
so a wrong passphrase or a damaged file changes nothing. With `--force` the running controller service is stopped
first, and whatever was there (including files that were deleted after the backup) is moved to
`.before-restore-<time>/` inside the data folder, not deleted; remove it once you are happy. A normal backup keeps
each model's record (which repository, which files) but not the model files: after a restore those models show as
failed with "click Retry" and download again. A backup is not a point-in-time snapshot: something written while it
runs (a chat being answered) can be in it half old, half new. Nodes reconnect on their own when the new machine has the old one's address, or the DNS name they were joined with, because the node keys and certificate come back unchanged. If the address is different, run `outpost repin --controller https://NEW-ADDRESS:PORT` on each node, or the **Add node** command again; either way the node stays the node it was. The restore prints the port and address the old controller had. A file that could be run (a script in a project) can be run after the restore too. [Moving the controller](moving.md) has every step, and what to do with the old controller.

**Before each controller update** the controller copies its small state files (settings, accounts, tokens, node
list...) to `agent/state-before-<version>/` in the data folder, keeping the last two, and refuses to start the update
if that copy fails. *Rollback* does not put them back by itself, because that would also undo changes made since
(new users, new tokens). To undo by hand after a rollback: stop the controller, copy the files from the newest
`state-before-<version>` over the data folder, start it. (Browsers may have to sign in again: the first version that
stores sign-ins hashed removes the older ones from these copies.)
The data folder also holds `state-schema.json`: the state format number and the version that last wrote it. A
controller that finds a **higher** format than it reads refuses to start (it would rewrite newer data in the older
shape) and the message names the `state-before-<version>` copy to put back, or says to install the newer version
again. A restore refuses a backup made with a higher format before it changes anything. The number rises only when
an older version would misread what a newer one wrote, which has not happened yet (it is 1).
A nightly drill (`testing/e2e/upgrade_drill.py`, workflow *Upgrade drill*) updates the published releases 1.0.0,
1.0.19, 1.3.18, 1.5.0 and the newest one to a build of `dev`, rolls them back and updates again, and checks that
settings, accounts, API tokens, saved keys and secrets, chats, saved servers, the node and the TLS certificate come
through each step, including data written by the newer version before the rollback. (Rolling back to a version from before
sign-ins were stored hashed signs browsers out; see *Sign-in security*.) It then runs clusters of mixed versions (*Nodes and controllers on different versions*).
*Nightly backup* writes a copy to a folder on the controller (for example an NFS mount) about every
24 hours and keeps the last 7. Two controllers may share the folder: each names its copies after itself and
removes only its own, once both run a version that does this: an older one still removes any copy there. (A controller set up from another one's backup counts as the same controller, so give it its own
folder.) Copies from earlier versions have no name of their own; one is removed only when it opens with the current
passphrase and was made by this controller, so older ones with another passphrase stay until you delete them.
Its passphrase is stored encrypted with `secret.key`. Each copy is read back
right after it is written (decrypted and unpacked in memory, nothing restored), and the Backup card says
"read back and verified (N files)" or why it failed. Older copies are removed only after the new one has been read back;
one that cannot be is renamed `….opb.failed` (the latest one is kept) and another is made within the hour. A failed or unreadable copy also sends a *Backup failed*
notification (once per distinct failure). A file that cannot be read does not stop the backup: the card and the
notification name what is missing from it, and up to 14 copies are kept while that lasts. Saving the schedule makes the first copy straight away, and saving another passphrase makes a new copy with it;
the older copies still open only with the passphrase they were made with.

**Links in the data folder are not followed.** If you moved a folder such as `chats` or `projects` to another disk and left a symbolic link
in its place, Outpost works with it, but what is behind the link is not in any backup. The Backup card (after a download, the
notice at the top of the page) names such links, and you get one *Backup failed* notification about them, not one every night. Move the folder back, or back up the other disk yourself.

## What deleting removes

Delete means gone from the controller and the nodes, not hidden. `testing/e2e/gone.py` puts a marker text into every place a person
can type or upload something, deletes it each way the app offers, and then reads every file of the controller and the node (also inside
compressed files) and everything the app still serves; it runs nightly and fails when a marker is left.

- **A chat**: its messages and their earlier versions, pictures, documents, files a run made, its search index, its title, the key of its
  cache on the nodes (the nodes delete the cache file itself), and in the controller's memory the kept model calls and job records of its answers.
  **Clear project chat…** removes the same for the messages it empties; the chat itself stays, and its threads and tasks too.
- **A task**: its folder (request, plan, files, attachments, rounds, screenshots, outputs, zip), its share links and its notifications. Its
  cost stays on the Spending page as "Deleted task", without the title.
- **A project**: all of the above for every task and conversation in it (also other people's), its files, uploads, instructions, git
  token and its searchable files. **Keep in archive** is the one way to keep something: the uploads and task outputs move to
  `archive/projects/<name>-<id>/` in the controller's data folder and the searchable files stay under Artifacts as "Archived: name".
  Nothing in the web UI deletes that archive folder later: remove it by hand.
- **Artifacts, memories, skills, saved tasks, groups, pictures, 3D models**: the item and its files.
- **An SSH server, an HTTP API, a connector, an API token, a cloud key**: the record with its encrypted secret. Clearing a key in Settings
  also removes it from the second copy of the settings file.
- **A messaging app**: disconnecting the bot removes its token and every link; unlinking removes that person's. What was already sent stays
  in the app.
- **Hermes and OpenClaw data**: **Delete data…** beside an account under Settings → Integrations removes the whole folder its copy keeps; **Remove Hermes…** and **Remove OpenClaw…** the program and everybody's folders.
- **An account**: everything it owns ([Users](users.md)), its Hermes and OpenClaw included.

**What stays, on purpose.** The Usage page keeps the name of a revoked API token beside its counts until its owner's account is deleted. The audit log (`audit.log`, 5 MB and one older file) keeps its lines: who added or removed which server,
API, connector, token or account, by name, and the commands run on SSH servers. It never holds a chat, a file, a prompt or a secret.
Backups made earlier (above). A node that was offline when a chat was deleted still has that chat's cache file, which nothing can read
any more because its key is gone, and deletes it when it is next told to or after 30 days unused. What a model answered may have gone
into things you kept: a memory you accepted, a file a task wrote into a project, a quote from a searchable file in another chat. The
controller's log (journald on Linux) names items only by id; with **Keep exact prompts** on, the calls of a chat are dropped with the chat.
Commands an admin ran on a node from the Nodes page stay listed, with their output, until the controller restarts.

**What this does not do.** Files are deleted, not overwritten: on a disk that is not encrypted, forensic tools may recover deleted
data until the space is reused, as with any program. Use an encrypted disk for the controller if that matters to you.

## Notifications

**Settings → Display and alerts → Notifications** sends a message when the planner or a thread asks a question, a plan is ready to approve,
a task finishes or fails, the spending cap (the task's or the monthly one) pauses a task, a task makes no progress for 15 minutes (it is flagged in its log, not stopped), a node has been offline for 5 minutes (with what was seen as it went), a nightly
backup fails its check, the controller's disk is nearly full, a node update or rollback fails, or a model
download, copy or load fails. Each event can be switched off. A **weekly report** (off until ticked; Mondays at the
morning-summary hour) lists the week's finished and failed tasks, cloud planner cost, the busiest nodes by subtasks
written, offline nodes and the controller's free disk. The **morning summary** (off until ticked, at
08:00 controller time by default) sends one message a day listing tasks that finished or failed since the
last one, tasks waiting for you and offline nodes; on a quiet day it sends nothing. With several accounts it lists
only the admin's own tasks. Every message links to the task (or the Nodes page).

- **Browser:** desktop notifications while an Outpost tab is open (the browser asks permission when you save).
- **ntfy:** paste the topic URL (`https://ntfy.sh/my-topic` or your own server). Add an access token only for
  protected topics; it is removed when you clear the address or change it to another server, so type the new server's token with it. Tapping the push opens the task.
  - **Approve and answer from the notification** (off until ticked): the ntfy message for a plan that is ready gets an
    **Approve** button, and the one for the planner's questions gets an **Answer** button, next to **Open**. The button
    opens a small page on the controller that needs no sign-in. It shows the plan's steps and the commands the nodes
    will run (or the questions with their options) and one button to confirm; opening the page changes nothing. The
    link works once, for 2 hours, only for the plan or questions it was made for (a re-plan, an answer or approval
    in the web UI, a new message in the task, a cancel or a newer notification ends it), and a controller restart ends every link. A plan that
    is **held for a click** never gets a button; approve those in the web UI. Approving this way keeps the task's
    spending cap and model choices as they are. The answer page offers only the planner's own options (to write
    your own answer, open the task), and a plan that follows answers given this way always waits for approval,
    even where it would otherwise start on its own. Buttons are added only when *Address used in links* is filled
    in and starts with `https://`, the ntfy address is `https://` (or on the controller itself), and the task is
    the admin's own; they never go to the webhook. Switching the option off, or changing the ntfy address, its
    token or the link address, ends every link already sent. Each use is written to the audit log
    (`task.approve`, `task.answer`, "from a notification link"). **Know before you tick it:** the link passes
    through the ntfy server, and anyone who can read your topic can use it while it is live. Use a topic nobody
    can guess, better a protected topic or your own ntfy server. Your phone must be able to reach the controller at
    the link address (home Wi-Fi or a VPN). **Untested:** with the real ntfy apps on Android and iOS.
- **Webhook:** a JSON `POST` with `event`, `title`, `message`, `task_id`, `url` and `time`, plus `content`
  and `text` (the same sentence) so Discord and Slack style endpoints accept it. Home Assistant can read it with a webhook trigger.
- **Heartbeat address (optional):** the controller requests this address every 5 minutes (a plain `GET`, nothing
  in it), and the box shows whether the last request worked. Point it at a free outside monitor that alerts you
  when the pings stop (Healthchecks, an Uptime Kuma push monitor): that is the only way to hear about a controller
  that is down, since it cannot send a notification itself. Local-only mode blocks it like any outside address.

Links use the address an admin was last browsing (other people's browsers do not change it), or the *Address used in links* box if
you fill it in (set it if you reach the controller by a name or IP different from the one nodes use).
*Send test* checks the channels. An address that redirects (`http://` typed for a server that moved to `https://`) is reported instead of counted as sent; a long message is shortened (to 1,500 bytes, which is 1,500 plain letters), because Discord and ntfy refuse longer ones. To get alerts on a phone and answer them there, see [Telegram](#telegram) below. Notifications are not stored: the controller keeps only the last 50 in memory for browsers.

## Config file, store check and node health

- **Config file** (Settings → Storage and backup → Config file): downloads settings, saved and scheduled tasks and node labels as one
  readable JSON file with no keys, tokens or passwords. Import merges a file back in and keeps the secrets
  already on that controller. An import never changes where updates and llama.cpp builds come from or whether they
  install by themselves (set those on each controller), and it can make the command sandbox stricter but not weaker.
  A switch that is off in the file is turned off here too, with four exceptions that a file only ever turns on: *Local-only mode*, the built-in
  node, *Pause all* for schedules, and keeping the controller's copies of models. What is on unless somebody switches it off (such as memory,
  update checks, and removing unused models from a full disk) stays off here when the file has it on: switch it on by hand. (Files exported by older versions leave out what is off.)
  The switches that let MCP approve plans or use paid planners, let web lookups reach internal addresses, and the lists
  of trusted proxies and of sites allowed to call the API are not taken from a file either: set them by hand.
  A schedule that is paused in the file or here stays paused. A saved task planned by a node this controller does not have is planned by a node here (*Auto*). What a saved task starts next and its *Start when* events are not taken over: set them again.
  It is not a backup: tasks, models and node keys are not in it.
- **Model store check:** about five minutes after start and then weekly, the controller hashes every stored
  model file again and compares it with the checksum recorded at download. A damaged or missing file raises a
  banner and a *model download/load failed* notification; **Retry** on the Models page downloads it again.
  It finds damage after the download, not a bad download. A model whose controller copy was freed, released,
  removed or downloaded again while the check ran is not reported.
- **Stalled downloads:** a download that receives nothing for two minutes is dropped instead of waiting for
  ever. Downloads from Hugging Face and GitHub (models, llama.cpp builds, the Go toolchain) then resume by
  themselves from where they stopped; a refusal such as a gated model is reported at once. A node fetching a
  file from the controller reports the failure and keeps the partial file, so trying again continues it.
- **Node health:** the Nodes page shows a node as *Shaky* (amber) or *Unreliable* (red) when, in the last 7 days, it
  disconnected or could not take or finish work often (1 point per disconnect, 2 per refused or lost call;
  5 points amber, 15 red; **Settings → Nodes → Advanced → Node health colors** changes the two numbers). Red nodes are handed work after all others. Planned restarts do not count as disconnects: an Outpost update or rollback, **Restart** from the web UI, and a restart from the controller or the tray icon. A machine that reboots or loses its network still counts. The record is `health.json` in the
  controller's data folder. The node's details then have a **Reset health** button that forgets its recent events.

### Backing up to a folder outside /mnt and /media

The controller's systemd service is confined (see install.md): it may write only its data folder, `/mnt` and `/media`. A backup folder on a mount such as `/mnt/backups` works as is. Any other folder (`/srv/backups`, `/home/me/backups`) needs permission, and Settings says so when you save it. On the controller run

```
sudo outpost install controller --allow-write /srv/backups
```

It makes the folder if it is missing and restarts the service; your data, passwords, address and port are kept, and so are folders allowed earlier. System folders and the whole of `/`, `/var`, `/home`, `/srv` or `/opt` are refused. When an update confines an older install by itself, the folder scheduled backups already go to is allowed then; the install command never takes a folder from the saved settings (the confined service can write those), it only tells you when the backup folder is not allowed. Without it the backup folder is refused with "read-only file system". The one-click Chromium libraries install on the built-in node also fails (it runs `apt-get`); run the command it shows by hand.

Two minutes after an update has confined an older install, a check run by systemd looks at the service: if the controller is not running, or systemd had to restart it, the old unit is put back, the service restarted and a note left as `unit-confinement-failed` in the data folder (the controller then stays unconfined until you run the install command). To undo the confinement by hand on one machine, restore the unit kept as `/etc/systemd/system/outpost-controller.service.before-confinement` (only present where an update rewrote the unit) or add a drop-in with `sudo systemctl edit outpost-controller`. An NVIDIA GPU used by the built-in node: the unit runs `nvidia-modprobe` before the controller starts, because the confined controller may not load the driver's kernel modules itself.

## Telegram

**Settings → Integrations → Telegram** connects Outpost to a Telegram bot of your own, so your phone gets the alerts and can answer
them, also away from home. The controller only connects out to `api.telegram.org`; nothing connects in, so it needs no VPN, open port or
public address.

**Setting it up.** An admin makes a bot (in the Telegram app, search for [**@BotFather**](https://t.me/BotFather), the chat with the blue check mark, send it `/newbot`, choose a name and a username ending in `bot`, and copy the token) and pastes the token. Then each
person selects **Link my account**, sends the code to the bot (the **Open Telegram** button does it), and confirms in Outpost that the name
shown is theirs. A code works once, for 10 minutes. Ordinary accounts can link too. One bot serves one controller: a second program using
the same bot takes its messages away, and Outpost then says so.

**What the phone gets.** Replies to what you send always come. What else is sent is your own choice, **Send me** under **Your account** on the
card:

- **Replies plus what needs me** (the default, also for links made earlier): everything about tasks you start on the phone (`/task`, or a task
  a phone chat starts) or act on there (approve or change a plan, answer a question). For your other tasks only questions, plans to approve, pauses, stalls and failures. Finished tasks and summaries are
  left out. Linked admins also get the failures about nodes, models, backups and updates.
- **Only replies:** answers to what you send, and everything about tasks you start or act on there. Nothing else.
- **Everything:** every event selected under Notifications, about your own tasks; admins also get the ones about nodes, models, backups and updates.

Only events selected under Notifications are ever sent.

- **A plan** comes with its steps, files, commands, deletions and spending cap, and **Approve** and **Change it**. Approving works for exactly
  the plan that was shown and keeps the task's cap and models. A plan **held for a click** is announced but can only be approved in Outpost;
  so is one too long to show.
- **The planner's questions** come one at a time with a button for each option, **Write my own answer** and **Let the planner decide**. The
  plan that follows always waits for approval.
- **A finished task** has a **Send the zip** button. Files are sent only when asked for, up to Telegram's 50 MB for bots.

**What the phone can send.** A plain message is a chat with your models, in one chat that is also in Outpost, until `/new`. A reply to a plan
or a question goes to the planner. `/task` and a request starts a task with your defaults; `/tasks` lists the newest and shows again what
waits for you; `/status` shows the nodes; `/stop` stops the answer or a task; `/unlink` ends the link. Pictures and files are not read. A chat that asks for
a decision (loading a model, a change to the cluster) says so; the decision is made in Outpost, as are settings, model loads and SSH.

**If Outpost was off.** Telegram keeps messages for a day. A request older than 10 minutes is not started: the bot asks first. A button pressed while
Outpost was off does nothing either; the bot asks you to press it again. Alerts that
could not be sent go out when the connection is back, for up to a day, unless the controller restarted in between. A message that was being handled when the controller crashed is not run again.

**Know before you connect it.** Task titles, plans, questions, messages, answers and requested files pass through Telegram's servers and stay
in that chat; bot chats are not end-to-end encrypted, and deleting something in Outpost does not delete them there. Whoever holds the
unlocked phone can do what is listed above as that person: if a phone is lost, select **Unlink…** (an admin can, for anyone) or switch the account off.
Changing your password, **Sign out everywhere** and a reset link from an admin end the link too, and so does blocking the bot in Telegram.
Whoever has the bot's token can read and write as the bot, so revoke it at @BotFather if it leaks. Link previews are switched off, so Telegram does not open
addresses in an answer. The **Open in Outpost** button appears only when *Address used in links* is filled in, because the button gives that address to Telegram.
Local-only mode stops the bot. Links, codes and their use are in the audit log (`messaging.link`, `task.approve` "from Telegram: …").

**Tested:** connecting and basic use with the real Telegram. Everything else was tried against a stand-in only.

## Discord

**Settings → Integrations → Discord** does the same with a Discord bot of your own. What the phone gets, what it can send, who may link and
what ends a link are as under [Telegram](#telegram); both can be connected at once. The controller connects out to `discord.com` and
`gateway.discord.gg` and keeps that connection open.

**Setting it up.**

1. In a web browser (not the Discord app), an admin opens the [Discord developer portal](https://discord.com/developers/applications), selects **New Application**, opens its **Bot** page,
   selects **Reset Token**, copies the token and pastes it into Outpost. No "privileged intent" is needed.
2. Discord lets people write to a bot only when they share a server with it. Select **Add the bot to a server** in Outpost; a private server
   of your own is enough. The bot asks for no rights there and reads nothing but its direct messages.
3. Each person selects **Link my account**, opens the bot with **Open the bot in Discord**, sends it the code alone, and confirms in Outpost.

**What differs from Telegram.**

- Outpost's commands (`/task`, `/tasks` and the rest) are in Discord's own `/` menu, in the chat with the bot. They replace any other commands the
  application had, so use an application made for Outpost.
- Messages hold 2,000 characters, so long plans and answers come in more parts. Files are sent up to the size Discord names for that chat, 10 MB until it has named one.
- After a break in the connection Outpost reads what linked people wrote in the last 24 hours, and tries again if it cannot; requests older than 10
  minutes ask first, as with Telegram. Buttons and `/` commands used while Outpost was off are lost, and Discord says so at once.
- Blocking the bot, or leaving the last server shared with it, stops what it sends but does not end the link. Select **Unlink…** for that.
- If the bot's token leaks, select **Reset Token** in the developer portal and connect the bot again. Discord allows a bot 1,000 sign-ins a day;
  if another program uses them up, Outpost waits instead of losing the token, and says so.

**Know before you connect it.** The same text passes through Discord's servers and stays in that chat, and messages to bots are not end-to-end
encrypted.

**Tested:** connecting and basic use with the real Discord. Everything else was tried against a stand-in only.

## Where things live

| | Controller (`/var/lib/outpost/controller`) | Node (`~/.outpost/node`) |
| --- | --- | --- |
| Config | `tls.crt/key`, `tls_handoff.pem` (only after a certificate swap, until every node has the new fingerprint), `ca.crt/key` (only after you had Outpost [make a certificate other apps trust](#a-certificate-other-apps-trust)), `admin.json`, `api_tokens.json`, `settings.json` (secrets encrypted with `secret.key`), `nodes.json`, `spend.json` (cloud spending ledger), `messaging.json` (the Telegram and Discord bots, their tokens encrypted, and who is linked) | `node.json` (node key) |
| Models | `models/<name>/` (only for models stored on the controller) | `models/<name>/` (from Hugging Face or the controller) |
| llama.cpp | `runtime/<variant>/` (from GitHub releases) | `llama/<build>-<variant>/` |
| Work | `tasks/<id>/` (conversation, `result.zip`, `artifacts/`, attachments; `repo/` unless the task is in a project), `projects/<id>/` (`project.json`, `repo/`) | `work/` — deleted after every job |
| [Hermes](integrations.md#hermes-in-outpost) | `hermes/`: `versions/` (the program, this version and the one before), `home/<number>/` (what one account's Hermes keeps; not in backups), `box/`, `state.json` | none |
| [OpenClaw](integrations.md#openclaw-in-outpost) | `openclaw/`, laid out as `hermes/` | none |
| Updates | `releases/`, `agent/` | `agent/` |
| Logs | journald on Linux (`journalctl -u outpost-controller`; one Hermes or OpenClaw: `journalctl -u outpost-hermes-1`, `-u outpost-openclaw-1`) | journald on Linux; `node.log` on Windows and macOS, and when a tray started the node |

**Choosing the llama.cpp build and where it comes from.** llama.cpp is not part of Outpost's binary, so it updates without an Outpost release: the controller keeps one **settled build** for every node and moves it about once a week. Once the settled build is 7 days old (or you click **Update llama.cpp** in the update bar's **Details** on the Nodes page), the next node that loads a model on its own installs the newest release of `ggml-org/llama.cpp` (the list is cached for an hour) as a trial. When that node has loaded a model and answered a short check call, the build waits a day more and then becomes the settled one; the other nodes install it at their next load (**Move all now** skips the wait). If the trial node cannot install it, will not load a model on it or fails the check (an idle node that leaves three check calls unanswered counts too), the node goes back, the cluster stays on the settled build and that build is not tried again (a notification says so). A trial that never got its chance (the download failed, or the node was off or idle for 48 hours) is dropped without a mark; the next node that loads a model starts a new one. Pooled models use the settled build, one for all members so that they speak the same protocol (see *A new build and pools* below), and a model marked as needing a special build still gets the newest release. A node already on a newer build is not moved back. The first time, the settled build is the newest one any node already runs. Machines on Outpost's compatible builds (see install.md) follow a settled build of their own, moved the same way: those builds exist only for llama.cpp's version tags such as `v1.2.0`, which have no files for other machines. The controller keeps the newest three archives per system, so a trial node and the others do not download over each other. That is the default. **Settings → Updates → Advanced → llama.cpp builds** has two optional fields. *Hold every node to this build* takes a release tag such as `b6789`; nodes then keep that build instead of following the settled one (a node that cannot run it keeps the older build it can run, a tag older than the recent list is fetched by name, and a machine on a compatible build stays on the build it has when the tag has no compatible one). *Download builds from* takes a GitHub `owner/name` instead of `ggml-org/llama.cpp`; its release files must be named like llama.cpp's (`llama-<tag>-bin-ubuntu-x64.tar.gz`, `…-win-vulkan-x64.zip` and so on), and whatever it publishes runs on your nodes, so enter only a repository you trust. Leave both empty for the default.

A build that cannot start on a machine is refused by the node's own check and leaves the node on the build it had; the controller then does not fetch that build again for that node for an hour. A model that will not load (llama-server exits or gets stuck) on a build installed just for that load sends the node back to its previous build, loads the model again, and sends an *Update failed* notification; the newer build is not tried there again for an hour. If the older build fails too, the model is the likely cause and the node returns to the newer build. The same happens when the model loads and its server then crashes, or freezes and is restarted, over one of the first five answers (memory that ran out does not count): after a load that brought a new build, the controller asks one short question itself before the load counts as done. If the older build cannot run the model, the node returns to the newer one and loads the model there again. Untested on a real node.

**A new build and pools.** All nodes of a pool run one build, so a pool changes builds on all its nodes at once. Each pool remembers the last build it passed its test on. When a newer one is due, one pool tries it and the others load on the build they know until it has passed. When the pooled model does not load on the newer build, or loads and fails its test, the pool goes back to the build before it on every node and loads the model again. If that works, you get an *Update failed* notification, and for a week only pools that passed on the newer build before that use it (single nodes still do). A model that does not load on the older build is tried on the newer one again. A build held in Settings is always used, and the pool does not leave it. If it fails too, the build is not the cause: the first error stands and the pool does not swap builds again for an hour.

**Old llama.cpp builds clean themselves up.** A node keeps the llama.cpp build it is using plus the one before it (so a switch back, such as to a compatible or CPU build, needs no download). After each runtime install, and once when the node starts, it deletes the older `llama/<build>-<variant>/` folders and leftover download files. A build that a running llama-server or RPC server was started from is never deleted, and models are never touched. There is nothing to configure.

**Safe saves.** Settings, nodes, sessions, tokens, projects, model records and each task's `task.json` are written to a
temporary file, flushed to disk and renamed into place, so a power cut or a full disk leaves the old file or the new one,
never half of each. 
**Damaged files.** Every file that holds something you made has a second copy beside it, ending in `.bak`: the previous save for settings, nodes,
chats, projects, tasks and models, and the same contents for lists you remove things from (accounts, API tokens, share links, memories, skills,
connectors, SSH servers, HTTP APIs, Artifacts), so that something you removed is in neither. `secret.key` and the certificate have one too, and so do the node's
`node.json` and its record of the installed llama.cpp. A file that is damaged, missing or unreadable at the start is put back from its copy.

- **What a notice at the top of the web UI means.** It names the file, whether its copy was used, and what is missing. It stays until you dismiss it.
- **A chat whose file is missing** while its second copy is still there is not taken back by itself: a version before
  1.5.16 leaves that when it deletes a chat. A notice at the top lists these chats with **Restore** and **Delete**
  buttons, and **Restore all** and **Delete all** when there are several. Each person is asked about their own chats.
  An admin is also asked about ones nobody else can be (the account is gone, or the copy cannot be read), which can
  only be deleted. A restored chat whose project has been deleted comes back as a plain chat. **Not now** hides the
  notice in that browser tab. No restart is needed.
- **The damaged file is kept** beside the new one: as `<name>.damaged` when the copy was used, as `<name>.bad` when nothing could be. Delete it once you do not need it.
- **When both copies are damaged,** only what that file held is lost: a chat is left out and its file stays where it is; a project is listed as *Recovered project* with its files, tasks and chats and default settings;
  a task is moved to `tasks/_damaged/`; a list starts empty. Take the file from a backup and restart the controller to get it back.
- **Four things stop the start,** because going on would do harm: accounts, `secret.key` or the certificate with both copies damaged, and a `chats`, `projects` or `tasks` folder that cannot be listed.
- **What cannot be noticed:** a changed letter that still leaves a readable file (a word in a chat, a number in a setting), and damage inside your own project files and Artifacts. Model files are checked against their SHA-256.
- **After an update from an older version** chats, projects, tasks and models get their second copy the next time they are saved; everything else gets it at the first start.
- **Roll back on the controller, to a version before 1.5.16,** deletes the second copies of the chats first, because those versions do not know them and would leave the text of a chat you delete on the disk.

A new password, sign-in, API token, share link or node setting is answered only once it is on the disk, so what the web UI
says is saved survives a crash or a power cut one moment later, and a token you revoked stays revoked. Uploads, models and
programs are flushed before they get their final name. This relies on the disk telling the truth about flushing, which some
cheap USB sticks and network shares do not. Leftovers of a save that was cut off are deleted at the next start. If Outpost was cut off in the middle of a deletion,
start the same version once more before you go back to an older one, which would show the deleted item again.
A damaged list of connectors is kept as `connectors.json.bad`. While that file is there, the nodes keep every connector
program they have installed: repair it and put it back as `connectors.json`, or delete it, then restart the controller.

**Request log.** The controller logs one line per API call when the call ends, with its status and how long it took:
`POST /api/chats/c1/send 200 1840ms from 192.0.2.7:51234`. Quick successful reads (a GET answered in under 50 ms) are left
out, because the pages make many of them; start the controller with `OUTPOST_DEBUG=1` to log those too. A line that ends in
a 4xx or 5xx status, or a large number of milliseconds, is the first thing to look for in a bug report.

**Log size.** `node.log` and `tray.log` stay under 10 MB each; the previous 10 MB is kept as `node.log.old` /
`tray.log.old`. Crash output from a node started by the tray or the macOS system service goes to `node-console.log`.

**Stopping and updating.** A stop from systemd (or Ctrl+C), an update and a rollback first save every task, then the
controller exits. Tasks that were running resume when it is back (local planners on their own, Claude and OpenRouter
tasks with Resume, as before).

**Controller disk.** *Settings → Storage and backup → Storage* shows what uses the controller's disk (tasks,
models, releases, llama.cpp builds, projects) and how much is free. Below 10% or 5 GB free, a red line at
the top of every page says so and a *disk low* notification is sent once (it clears above 15%). If the controller cannot save its data at all (a full or read-only disk), the same line says so with the error and the free space, and the *disk low* notification is sent.

**When the controller's disk is full** it keeps running, and it still starts. What you can do again later is refused with the reason: a changed setting, a new account, invite, password or API token, a new task, an upload, a download (a setting that was refused stays as it was). What would be lost is kept in memory instead and written as soon as there is room, tried every 5 seconds: chats, tasks that are running, model records, spending, switched-off accounts and the audit log. So **free space before you restart the controller**: what waits in memory is lost with it (the log lists the files). A chat message with an attachment is refused, and a task that hits the full disk pauses or fails with that reason instead of paying a cloud model to try again; press *Resume* once there is room. The red line goes away by itself.

**When a clock is wrong.** Nodes do not need the right time: one that is hours or years off still joins, stays online and works, and is marked *Clock off* on the Nodes page from two minutes on. The controller's own clock matters more, because saved tasks, clean-ups and sign-ins go by it. When it shows a date from before this version existed (a machine without a battery clock, until time sync answers), or when most nodes agree on another time, a red line at the top of every page says so. It protects itself in these ways:
- After its clock jumps by 12 hours or more, or when it was off for more than three days, nothing is deleted because of its age for a day, or until a connected node confirms the time: task clean-up, pictures and 3D models, charts, usage, spending, node history and sign-ins. **Clean up now** in Settings still works at once, except while at least two nodes, and most of them, say that the controller's clock is 12 hours or more ahead: then everything would look old, so it is refused, as are clearing the files of old chats and cleaning up unused models.
- A saved task whose time was skipped by more than an hour (the clock was set forward, or the controller slept) is listed as missed, not started. One planned while the clock was ahead is planned again ten minutes after the clock was put right, and a run is not repeated when the clock goes back a little.
- A day after a clock that was ahead is put right, usage and spending noted under a future date count for today, chats and tasks from the future are dated that day, and chart points and history from the future are removed.

A sign-in, an invite link and a new certificate do not outlive their time because the clock was ahead when they were made. A sleep is not taken for a wrong clock. To put a clock right: `sudo timedatectl set-ntp true` on Linux, `w32tm /resync` on Windows, *Set time automatically* on a Mac.

**Room that is always left.** Downloads, uploads, model copies and llama.cpp builds, on the controller and on nodes, stop or are refused before the last 2% of the disk (at most 512 MB) is used, so that a big file cannot fill the disk completely. Outpost's own updates, which are small, only need their size and 16 MB. A model download that was stopped this way goes on from where it was when you start it again.

Optionally,
**Clean up tasks that finished more than N days ago** removes, once a day, their per-round copies (those
rounds can then no longer be undone), screenshots and the cached result zip (rebuilt when you download it),
and, if ticked, their build outputs. Conversations, the task's files and attachments always stay, and the
task's event log notes what was removed. **Clean up now** runs it at once, also when the disk is so full that the settings themselves cannot be saved.

Chats are listed separately in the bar: chat text, images, documents, and the files code wrote (*Chat code
files*). **Chats by size** lists each chat with what it uses, largest first, with **Clear code files**
(removes only the files its code wrote; the conversation, the code and the output text stay, and the
download links for those files go) and **Delete** (the whole chat, after a confirmation). **Clear files made by
code in chats not used for N days** does the same for every older chat in one go. A chat that is answering
is skipped.

**Work a node never reports.** A node ends each piece of work at its time limit by itself and reports that. If no
report of the end has come 10 minutes after the limit while the node is still connected (its program for that work is
stuck where no limit reaches), the controller stops waiting: the work shows as **lost** under Recent jobs, the node
is told to stop it, and a task tries again or goes to another node as it does when a node drops out. Before, a task waited
until somebody pressed Stop, and an Artifacts folder stayed on "indexing". If it happens again on the same node, restart
that node.

**Hung model watchdog.** While a node runs a model call, it watches llama-server: if nothing has come back
for 3 minutes and llama-server's health check then fails twice, the call is stopped, llama-server is
restarted, and the subtask goes back in the queue for another node. A model that is merely slow (a long
prompt on a CPU) keeps answering its health check and is left alone. Two more cases end sooner than the time limit: an answer
that stops halfway and brings no new word for 5 minutes is ended (the server stays up; a server that cannot say whether it still works gets 10, and requests that offer tools are then left alone), and a llama-server whose health
check still answers while the part that runs the model has been stuck for 10 minutes is restarted. A llama-server that lost its
graphics card (a driver update or reset, a laptop that slept) answers every question with "Compute error." from then on: it is
restarted at the first one, and another node may answer. The same goes for a server that gives any other internal error (500) to
everything: after the same error twice in a row the node asks a tiny question of its own, and restarts the server when that fails
in the same way too. A request that fails while the tiny question is answered keeps its error, and the server stays up. When someone presses
**Stop** on an answer that had gone quiet, the node checks its server right away and restarts it if it is frozen, so the next
person does not run into it. An answer that ignores its length limit is cut off there.

**A model server that crashes.** The node starts it again by itself, up to 3 times (5 for the memory-lending server);
after the next crash the model stays unloaded, with a notification (lending just stops), so a model that cannot run does not crash for
ever. Once it has worked for 30 minutes, earlier crashes no longer count. A crash while it was working is in the node's History.

**Reading a node's log from the browser.** **Logs** in a node's details (Nodes page, click the node) shows the end of
that node's Outpost log, its llama-server output or its tray log, and follows new lines while it is open. It
works on every platform, including Linux nodes whose log otherwise only goes to journald. Nodes older than
this feature cannot answer; update them first.

**If the controller stops answering.** A watchdog inside the controller checks every 30 seconds that its
internal locks can still be taken. If one cannot for 3 minutes, the controller writes what it was doing to
`freeze-<date>-<time>.txt` in its data folder (the last 3 are kept), exits, and the service starts it again;
running tasks pick up where they were. You get a notification (the *A node update or rollback failed* kind), and *Download
diagnostics* includes the report. Please attach it to a bug report: it shows exactly where the controller was
stuck. `OUTPOST_NO_WATCHDOG=1` in the service's environment switches the watchdog off.

**If the controller hits an internal error.** A fault in Outpost's own code ends the controller at once instead of
letting it run on in an unknown state, and the service starts it again within seconds. Tasks pick up where they were;
answers that were being written are cut and can be asked again. What went wrong is saved as
`crash-<date>-<time>.txt` in the data folder (the last 3 are kept), the owner gets a notification, and
*Download diagnostics* includes the file: please attach it to a bug report. Work on a single item usually ends alone
instead, marked as failed: a task's run, one subtask, and the indexing of one Artifacts file. If the controller restarts
this way 3 times within 10 minutes, a request that fails ends alone for that run, so one page that fails every time
cannot keep the cluster restarting; after a second crash within an hour, interrupted tasks wait for **Resume** instead
of resuming by themselves. A controller that does not run as the Linux service (started by hand, or on Windows or
macOS) is not started again by anything, so there a request that fails only ends that request, unless it left the
controller unable to go on.

**Diagnostics for a bug report.** *Settings → Storage and backup → Download diagnostics* builds one zip in your
browser: `summary.txt` (versions, nodes, uptime, the controller's `git` and `ssh` versions), the controller's recent log, settings, nodes and models,
each node's History (`node-history.txt`) and the current metrics (`metrics.txt`)
(in settings, nodes and models every key, token, password, hash, web, network and hardware address is replaced by `(removed)`,
and so are your default instructions and personas; machine and model names stay), the event log of the 20 newest tasks and,
if ticked, the node, llama-server and tray logs of every online node. Task prompts are left out unless you tick
that box. The logs, each node's History and the task files are as they were written and can name addresses of your network: look
through them before you post the file in public. Nothing is sent anywhere.

**Nothing phones home on its own.** Outpost downloads models, engines and packages itself, when someone asks. The programs it starts are told not to contact anyone by themselves, on every platform and with no setting: llama-server and its tools, the picture, speech and embedding servers and vLLM start with `DO_NOT_TRACK=1`, `LLAMA_ARG_OFFLINE=1` (llama.cpp's offline switch; older builds ignore it), and the Hugging Face Hub, Ray and OpenTelemetry reporting off (vLLM's usage statistics and Hub downloads were already off). A node refuses a model whose extra arguments would make llama-server download a model (`-hf`, `--model-url`, `--docker-repo`, the `-default` presets) or open its own tool runner or web proxy (`--tools`, `--webui-mcp-proxy`), with a message naming the argument: download the model on the Models page instead. It also refuses extra arguments that would make llama-server write prompts to the node's log or disk, or replace the key Outpost gives it (`--verbose`, `-v`, `--log-file`, `--log-prompts-dir`, `--cache-disk`, `--lookup-cache-dynamic`, `--kv-offload-dir`, `--api-key`, `--api-key-file`, and a `--verbosity` above 3). Commands that tasks and chats run get the published opt-outs of common tools (npm, pip, Go, .NET, Next.js and others: no usage reporting, no update checks); a task that sets one of those variables itself keeps its own value. The agent's browser starts without component updates, sync and metrics. None of this stops a download a command asks for, web search, connectors or anything else you start. What it does not cover: a model server you attached yourself (Outpost does not start it, so check that program's own settings), and code that deliberately opens a connection (see the sandbox modes and Local-only mode). **Untested:** against a real llama-server, vLLM and Chromium with a packet capture.

**Phoning home.** Settings → Security and tokens has one choice on top of those opt-outs, **Off**, **On** or **Per chat** (the default):

| | Off | On | Per chat |
| --- | --- | --- | --- |
| Model programs (llama-server, the picture, speech and embedding servers, the pooling helper) | may connect out | cannot connect outside their own machine | same as On: one model server serves every chat |
| A program the model runs in a chat (Run code) | no network | no network | no network, unless you open that chat |
| Commands that tasks run (builds, tests, installs) | as the node's sandbox mode says | as the node's sandbox mode says | as the node's sandbox mode says |
| Web search, pages, connectors, downloads you start, Claude and OpenRouter, pooling, copying models | work | work | work |

Those last things are done by Outpost itself, not by the model program, which is why blocking does not take them away. With **Per chat**, the **Internet for code** switch in a chat's ＋ menu (shown once Run code is on, off at first) lets programs in that one chat use the internet, for example a script that fetches a feed; it never changes the setting or another chat, and an answer that holds text from outside (a web page, a search result) still runs its programs without a network. How it is enforced: on Linux nodes with kernel 6.7 or newer a model program starts behind a network lock: Landlock rules let it connect only to the pooling ports, and a filter allows only unix, netlink and plain TCP sockets (no UDP, so it cannot look up a name; no raw sockets, MPTCP, SCTP or io_uring). It can still listen on 127.0.0.1, and files, devices and the GPU are untouched. When the choice changes, or a node that restarted hears it for the first time, a loaded chat model is loaded again with the new choice at the first moment no answer is running (the node log says "reloading … the network lock"); the embedding, speech and picture servers follow it when they next start, and a pooling helper that is lending memory when it next starts lending. A node that cannot do this (Windows, macOS, an older kernel, an older Outpost) runs model programs as before and is named in the settings card with the reason; the setting never stops a model from loading. Commands that tasks run are deliberately left alone: builds and tests fetch dependencies as they go (`go test`, `cargo check`, `npm install` in a setup line), so closing their network by default would break tasks. To keep them off the internet, set the node's sandbox to **strict**, which opens the network only for download commands. Limits, plainly: the lock is a guard against programs that report or fetch on their own, not a jail for a hostile program (it keeps its user's file access and may listen); the rules go by port, so with unencrypted pooling a model program could reach that port number on another address; vLLM is not locked, because its worker processes talk to each other over ports a port rule cannot tell from outside ones (its reporting and downloads stay switched off); a model server you attached yourself is not started by Outpost and is not covered. **Untested:** with a real llama-server and a real GPU driver behind the lock, pooling behind the lock, a node service that is not root, and the real cluster.

**Local-only mode.** Settings → Security and tokens → *Local-only mode* is one switch for people who want the cluster to stay off the internet. While it is on, the controller and every node on this version refuse any connection to an address outside your network: loopback, private (10.x, 172.16-31.x, 192.168.x, IPv6 fc00::/7), link-local and Tailscale-style 100.64.0.0/10 addresses count as inside. A name is resolved first and only local answers are used; no proxy is used. What stops: Hugging Face and llama.cpp downloads, the GitHub update check (upload releases by hand under Updates instead), Claude and OpenRouter, web search and web pages, remote connectors outside the network, git remotes outside the network, ntfy and webhook notifications to outside addresses, and package downloads (the node's Go checksum lookup and `apt-get`). What keeps working: chat, tasks, local models you already have, models copied between nodes, uploaded releases, node updates from the controller and rollback. Connectors that are programs cannot be installed, and reach only allowed sites inside your network. Commands that tasks run (tests, installs) are only cut off from the internet on nodes whose sandbox is **strict**; on *basic* or *off* a test script can still open its own connection. Nodes on an older version do not get the switch. `OUTPOST_LOCAL_ONLY=1` in the service's environment forces it on, whatever Settings says; a node that restarts is open until it reconnects to the controller and hears the setting, unless it has that variable too. Looking up a name still asks your normal DNS server, which may be outside your network, but nothing is sent to the address it returns. Importing a config file that carries the switch applies it at once. A blocked call fails with "local-only mode is on: <host> is outside your network". A new program-wide check, `TestOutboundClientsReviewed`, fails when code adds a network client that has not been reviewed against this mode. **Untested:** on a real cluster, Windows and macOS nodes, and against a real proxy.

**Uptime monitors.** `GET /healthz` needs no login and returns `{"ok":true,"nodes_online":N,"tasks_active":M}`
(503 while the controller is shutting down). It shows counts only: no names, versions or addresses.

**Prometheus and Grafana.** `GET /metrics` returns cluster state in the Prometheus text format: nodes known and online, tasks by status, and for each node whether it is up, its CPU, RAM, GPU use, GPU memory and temperature, running jobs, requests in flight, whether it is paused and which model is loaded, plus the signs of trouble listed below. Unlike `/healthz` it needs a login, because node and model names are in it: use an admin account's full-access API token (Settings → Security and tokens). A token limited to chat, images, MCP or run commands, or a plain user, is refused. It holds no text of chats or tasks and nothing about people. Example scrape config:

```yaml
scrape_configs:
  - job_name: outpost
    scheme: https
    tls_config: { insecure_skip_verify: true }   # self-signed certificate; or pin your own
    authorization: { credentials: "paste-the-token-here" }
    static_configs: [{ targets: ["outpost.example.local:8443"] }]
```

[`docs/grafana/outpost-dashboard.json`](grafana/outpost-dashboard.json) is a ready dashboard (Grafana: Dashboards → New → Import, then pick your Prometheus), and [`docs/grafana/outpost-alerts.yml`](grafana/outpost-alerts.yml) has alert rules to list under `rule_files` in your Prometheus configuration. The page and the rules were checked with a real Prometheus; the dashboard has not been tried in a real Grafana.

What to look at when a node misbehaves (all names start with `outpost_node_`; counts ending in `_total` start at 0 when the controller starts):

| Metric | Tells you |
| --- | --- |
| `disconnects_total{reason}` | Lost connections: `timeout` (no heartbeat), `closed` (cut at once), `replaced` (back before that was noticed), `planned`, `sleep` |
| `last_seen_timestamp_seconds`, `heartbeat_age_seconds` | How long it has been silent; also for nodes that are offline now |
| `boot_time_seconds`, `process_start_time_seconds` | Whether the machine or only Outpost restarted |
| `out_of_memory_total`, `swap_used_bytes`, `ram_used_bytes` | Memory trouble (the count is Linux only) |
| `model_server_crashes_total`, `model_error`, `load_failures_total` | Trouble with the model server |
| `jobs_total{kind,result}` | Work that failed, timed out or was lost, per node |
| `first_token_seconds_total` ÷ `model_calls_total` | Average wait for the first token; divide their rates |
| `disk_free_bytes`, `gpu_temp_celsius`, `clock_skew_seconds`, `health_points` | Disk, heat, clock and the node's health score |

For the controller itself: `outpost_controller_start_time_seconds`, `_goroutines`, `_heap_bytes`, `_resident_bytes` (memory held), `_open_files`, `_lock_wait_seconds` and `_disk_free_bytes`. Each node reports the same about its own Outpost process: `outpost_node_agent_goroutines`, `_heap_bytes`, `_resident_bytes`, `_open_files` and `_start_time_seconds` (nodes on an older version send none). Memory held and open files are read on Linux only. A line that only climbs over days is a leak: please report it.

