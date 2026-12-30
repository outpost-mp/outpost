# Nodes working together

Peer review, routing, best of N, memory pooling, labels, working hours and Wake-on-LAN.

Part of the [Outpost user guide](USER-GUIDE.md).

## Running models on the controller itself

With one machine, or to use the controller's spare memory, turn on **Settings → Nodes → Run models on this controller**. The controller then starts a node of its own on its machine, with no join step. It shows in the Nodes list tagged **this controller** and works like any other node: load a model, run tasks, chat. In the first-run checklist in the empty chat, **Use this controller** does the same when no node exists yet. Once you pick a model there, the checklist row shows what the node is doing (download percent, loading into memory) with a bar, or the error if it fails, so you do not need the Nodes page to watch.

It is off by default. It reports 2 GB less RAM than the machine has, so model sizing leaves room for the controller, and it shares the CPU and disk with the web UI, so a small controller VM will be slow with a big model. It has no update button; it updates when the controller does. **Remove** on the Nodes page deletes it and turns the setting off. Its log is `local-node/node.log` in the controller's data folder.

## Nodes working together

There are two ways for nodes to share one task.

### Peer review (on by default)

When a node finishes a subtask, a *different* node checks it against the plan: names, signatures,
imports, file paths and obvious bugs. It answers "OK" or sends corrected files. Each subtask
on the task page shows who reviewed it and whether it was fixed. Reviews catch mistakes before
the test run, so fewer Claude fix rounds are needed. Turn it off per task under **Change options**
in Task mode.

A review never holds up or fails a task. It is skipped when only one node has a model loaded,
when no other node frees up within 2 minutes, or when the reviewer's answer looks broken (for
example, a rewrite much shorter than the original).

### Benchmarks and smart routing

When a model finishes loading, the controller runs a short benchmark on it (about 1,000 tokens in,
256 out) and the Nodes page shows the speed. Real subtasks then update that figure as a rolling average.
Each model also has a **tier**, Small, Medium or Large, guessed from the parameter count in its
name (under 9B, under 25B, larger); change it in the Tier column on the Models page.

The planner tags every subtask `easy`, `normal` or `hard`, and the plan card lets you change the tag
before you approve. Normal and hard subtasks wait up to 10 minutes for a busy large model when only small ones are free, and any subtask waits as long for a node with room for its files when they do not fit the context of the free ones. After two answers without the files a subtask moves to a stronger model. Hard subtasks go to the strongest free model and wait up to 2 minutes for it
before taking any free node. Easy ones go to the fastest free node. Models under 3B parameters write and review nothing while a medium or large one is ready, unless you choose their node with Redo or set their tier by hand. Normal ones take the best mix of
tier and speed: the fastest free node goes before one a tier higher when it is more than three times as fast, but no node goes before one two tiers higher. Reviews and best-of-N judging prefer a node at least as strong as the one that wrote the code, and among those the one that reads prompts fastest (writing speed decides while some have no reading speed measured). Reviews are skipped when only much weaker ones are left (a small model never reviews a large one's work).
Pooled models are not benchmarked: a pool reads prompts across the network, so a test there is slow and says little about one node, and it would keep chat waiting. The same goes for a node that is lending memory.

The benchmark runs once for each node and model, when the model is ready; it is not repeated on
restarts or updates. Use **Re-run benchmark** in the node's details to measure again. Small CPU-only nodes
(8 threads or fewer) get a shorter test, and so does a node whose benchmark failed; a failed or timed-out
run shows its reason in the node's details and is tried again after 10 minutes, then after 20, and so on up to once a day. Real subtasks blend into the speed
figure either way (70% old, 30% new).
To follow speeds over time, see [BENCHMARK.md](BENCHMARK.md).

### Best of N on spare nodes

When a hard subtask starts and two or more other nodes with a model are idle, with no ready subtask
waiting for them, up to two of them write the same subtask too. The copies are not written into the
task at first. Each one that has a quick syntax check is run through it on an exec node
(`python -m py_compile` for `.py`, `node --check` for `.js`, `gofmt -e` for `.go`, and a JSON
validity check; other file types have no check) and is dropped if it fails. If more than one
copy is left, a free node acts as judge (one that wrote none of the versions, when one at least as strong as
the writers and not much slower is free), compares them against the subtask's instructions and picks
one. The task log and the subtask line say which node won and why. If the judge is not available,
takes too long or gives no usable answer, the copy from the strongest node is kept. The usual peer review of the winner follows.

A spare node whose context is too small for the subtask's files writes no copy while a node at least as
strong has room for them.

Spare copies go to nodes whose version can win. A node whose model is two size classes below the main writer's
(a small model beside a large one) writes none. A node whose version was picked at most once in the last 8 to 12
comparisons sits out too, and the task log says so. After 10 missed chances it gets another try, one picked version
brings it back, and another model on the node starts with a clean record.

It never takes a node from other work: extra copies start only on nodes nothing is waiting for, and
they give up their node as soon as a ready subtask finds none free. The primary copy waits at most
3 minutes for the others. The judge gets three times as long as the primary copy took to write, and at
least 3 minutes; after that the strongest node's copy is kept. Only local nodes take part, so it adds no Claude cost, but the judge step
makes hard subtasks a little slower. Choose **Off**, **Hard subtasks** (default) or **All subtasks**
under **Best of N on local nodes** in Settings. Tested against stub nodes only, not on a real cluster; the syntax check
needs an exec-enabled node with the language installed and is skipped otherwise.

**Comparing the versions.** When two or more versions finished, the subtask line on the task page gets a
**Compare N** button. It shows the versions side by side, one column per node with its model and speed, and a tab
per file. The judge's pick and the version now in the project are marked, a version the syntax check dropped
says why, and lines that the version in use does not have are highlighted. Once the task has finished or been
stopped, **Use this version** writes that version's files into the task and runs the tests (and fixes) again. Undo
on the latest request puts the earlier files back. Subtasks that build on this one were written against the
earlier version, and later fixes to these files are replaced, so check the test result. The versions are kept with
the task on the controller (`tasks/<id>/rounds/<n>/bestof/`) and are deleted with it. Tasks that ran before this
change have no saved versions. Tested with stub nodes and a faked comparison in the UI, not on a real cluster.

### Pooling memory (experimental, off by default)

Pooling is **off by default**. Read the security model below before switching it on; it is meant for a
home or lab network where you trust every device. To enable it, open **Settings → Models → Memory pooling**,
tick **Allow memory pooling** and save. Only then does **Pool memory from other nodes** appear in
**Load model**.

For a model too big for any single machine, open **Load model** on the node that should run it
and pick helpers under **Pool memory from other nodes**. The size check counts the whole pool's
RAM and VRAM. Helpers lend memory through llama.cpp's RPC mode:

- Helpers stop their own model while lending. Their details say **Lending memory to X**. A helper that was
  offline when its pool was unloaded and starts lending again after a restart is told to stop when it reports in.
- Every machine in the pool runs the same llama.cpp build; Outpost installs it. A model that needs a newer llama.cpp
  than the pool would otherwise load on ([models.md](models.md#when-a-model-needs-a-newer-llamacpp)) makes every machine
  of the pool install a newer one first. When one of them cannot get a build that new, nothing is copied or started, and
  the message names the machine and the build the model needs.
- A helper keeps the parts of the model it was sent in a cache of its own (`llama/rpc-cache` in the node's data folder), so the next load of the same model starts sooner. The cache is removed when the pool ends, and emptied when the helper starts lending on another llama.cpp build than the one that filled it. It shows as *Pooling cache* in the node's storage bar and counts toward the node's storage limit.
- **At most 16 devices:** llama.cpp spreads a model over at most 16 graphics cards and processors. The main node's
  processor is one, each of its graphics cards is one (on a Mac main node Metal is one and Apple's Accelerate library one more), and a helper counts once per graphics card, built-in graphics included, or once if it has none.
  That makes at most 15 helpers with one device each; a bigger pool is refused with the number to leave out. Fewer
  is faster: with a tiny model on one test machine, 1 helper wrote 88 tokens a second, 4 wrote 20 and 15 wrote 7.
- **Over TLS:** the helper's RPC server listens on
  `127.0.0.1` only. The main node reaches it through the helper's model-transfer port (8444) over a TLS
  connection pinned to the helper's certificate, and must present a token the controller made for that
  pool. No extra port opens, so nothing needs a new firewall rule.
- **A pooled load may take long.** The time limit follows the model's size ([models.md](models.md#how-long-a-load-may-take)), and a pool gets twice the extra time, because the helpers' share also crosses the network.
- **Older nodes are refused:** pooling is TLS-only. If the main node or a helper is too old to do TLS,
  the load fails with "<node> runs an older Outpost that cannot pool memory" and nothing is started. Update that node first.
  A pool still opens no extra port, and with pooling off no node starts the RPC server.
- **A pooled model is tested before it is ready.** Once it has loaded, the main node asks it a short question, and the first time also one with a long text (*testing the pool* in the node's details). Only then does the model take questions. The long text takes about a minute on small machines, so it is asked again only when the model, its settings, the llama.cpp build or a helper changed, when the pool failed since, after a week, or after the main node was restarted; at other loads the short question takes seconds. When the test fails, the load fails and says why; a pool that hangs is given up after up to 20 minutes. A pool that reads fewer than about two tokens a second can fail the test because it is too slow to be told from one that hangs.
- **Every helper has to take part.** llama.cpp goes on without a helper that it cannot reach, and then the main node holds the whole model alone. Outpost lets such a load fail and names the helper. The usual cause is a firewall on the helper that does not let port 8444 in (see [install.md](install.md)).
- **A pooled model that loses its way is loaded again.** When an answer ends in one word or sign over and over (about 2,000 characters of it; five times that in a code block), the main node asks the model a short question of its own before anybody else may ask. After every second such answer in a row it also asks the question with a long text. Only when its own question goes wrong too does the node load the model again, and its History says so. Other questions wait meanwhile. This also covers answers for outside apps. It happens at most once in 30 minutes. A model that still repeats itself right after that is the cause itself, and is left alone until the next load.
- Pools come back on their own: if a helper or the main node restarts or reboots, the controller
  loads the pooled model again once everyone is online (usually within 15 seconds). A restart of the controller
  alone leaves the model loaded: the nodes of a pool are connected to each other directly. For the same reason a
  helper whose connection to the controller drops for a moment, while its program runs on, changes nothing (a helper
  on an older Outpost cannot say that its program ran on, so its pool is loaded again as before).
- **A pool that does not load is tried again by itself**, after about 90 seconds and then after twice as long each time, up to an hour; the error says when. When one of its nodes comes back, it is tried at once. While another model runs on the main node (one the node loaded again by itself after a restart, for example), that model stays and the pool is not tried. Only when something changed since the last try (a new Outpost or llama.cpp build, a setting of its nodes, a node that was restarted or away) is the pool tried once in its place, and during an update of the nodes not before the update has ended. A pool that failed because the main node did not reach a helper (a firewall, say) is the exception: it is tried in its turn although another model runs, because the main node looks for the helpers first and stops its model only when it reaches them, so the pool comes up by itself once the way is open (a main node on an Outpost from before 2026-12-26 is not tried this way). During such a try the model that runs goes on taking questions until the main node has reached its helpers. The same goes for your own **Load** with helpers, when the model that runs has no helpers itself; if questions come without a gap, the node gets no new ones after a while, so that your pool is loaded. Even then the model stays while a helper cannot be reached, and it is loaded again when the pool fails later on, also after your own **Load** with helpers. The model in the pool's place can be the pool's own model, loaded without helpers as you ran it before; the Nodes page then shows it without its pool at work, and the same rules hold (a main node older than this release cannot tell the two apart, and is taken to run the pool). You need not wait for any of this: **Load** on the main node stops such a try, for the pool or for another model. A model that you delete from the main node while its pool is not loaded is not copied there again: that ends the pool, as **Unload** does.
- **Unload** on the main node ends the pool and frees the helpers. Switching pooling off in Settings
  dissolves every pool, unloads the pooled models and tells all nodes to stop lending.
- **Upgrading:** if a pool was already configured when you upgraded, pooling is left on so it keeps
  working, and Settings shows a notice. Every other install starts with pooling off.

**Security model for pooling.** llama.cpp's RPC protocol has no authentication and no encryption of its
own, so Outpost never exposes it:

- **TLS pools** (both nodes updated): the connection is encrypted, the helper's certificate is pinned, and
  a pool token is required, so another device on the network can neither read the traffic nor use the
  helper. The token is made per helper when the pool starts, stops working when the pool ends, and is kept
  in memory (and in the helper's `rpc.json`, readable only by the node's account, so a helper that restarts
  can resume). A compromised node that is already in the pool still has full RPC power over the other one.
- **Plain pools are gone.** Older versions could pool through an open port that checked only the main
  node's address, in clear text. The controller stopped asking for that in 1.0, and a node now refuses
  such a request and does not resume a pool that was set up that way: update the controller and every
  node, then start the pool again.

Expect slower generation than a single machine. Every token crosses your network, so wired
gigabit or faster is best. Delay counts most: in a test with a very small model, 10 ms between the two machines halved
the speed and 50 ms left a fifth of it, and with 5% of the packets lost no answer came at all, so do not pool over Wi-Fi or a VPN.
A link that is silent for some seconds is waited out; one that is reset ends the answer, and the model loads again by itself.
The encryption did not slow answers down when it was measured on a two-machine pool. Use it for models that would not fit otherwise, not for speed.

## Model placement (hands-off models)

Outpost can keep the right models loaded by itself, so you (and anyone else who uses the cluster) never need to pick a node or load a model first. The setting lives under Models, **Ready models** (API: `GET/POST /api/placement`).

- **Automatic** (the default): chat and the API load, download and, when a node is short of space, remove models without a countdown prompt. A download up to the *download limit* (20 GB by default) starts at once; a bigger one still asks first. The removal rules are the ones in [Chat](chat-and-api.md): one model of each kind is always kept, nothing used in the last 24 hours is removed, at most 2 per message and 3 per node per day.
- **Ask first**: the earlier behaviour, with a countdown prompt before every download.
- **Loaded only**: nothing is switched; whatever is loaded answers.
- **Roles.** Coding, General, Vision, Embeddings and Images. A role marked *Always ready* is filled on an idle node that has no model loaded (never by replacing a model that is serving something); *On demand* roles load when something asks. A role can be Auto (the best fit for the cluster) or pinned to one model: any chat model for Coding and General, your own uploads too, and one that reads images for Vision. When a model fails to load on a node, keeping the role ready passes over that model on that node for 10 minutes, then twice as long after each failure, up to a day; another node or a fallback can still fill the role. It is tried again at once when the node restarts or gets another llama.cpp build, when the model is downloaded again, when you save a Hugging Face token, or when you change a role.
- **Fallbacks.** Coding, General and Vision can each list up to 3 more models (*+ fallback* under the role's model). When the role's model, pinned or Auto, can't be placed on any node (nothing it fits is free, or its download is over the limit) or fails to load, Outpost tries the fallbacks in order: when keeping an *Always ready* role filled, and when chat switches models for a message. Chat tries a pinned role model first, then the fallbacks, then the best fit as the last resort. A fallback is only used if it can go ahead without a prompt (already on a node's disk, or a download under the limit in Automatic mode). The answer's note says when a fallback was used and why the first choice was skipped, and so does Recent model changes. A loaded fallback counts as serving its role (State shows *On fallback*), so Outpost does not keep swapping models to reach the first choice; unload it, or load the first choice by hand, to go back. Embeddings and Images have no fallbacks: vectors from two embedding models can't be mixed in one index.
- **Manual nodes.** A node whose [*Model control*](#model-control-and-yielding-the-gpu) is Manual is never changed. Its model stays what you loaded.
- **Recent model changes** lists every automatic load, download and removal with the reason (a chat message, a task, "kept ready", an API request) and an **Undo** that puts the previous model back, or unloads the model when the node had none. A model you undid that way is not kept ready on that node again until you load it there yourself, change a role, or the controller restarts; a chat, a task or an API request that needs it can still load it. The same holds for a model you took off a node with **Unload**. To keep a node empty for good, set its Model control to Manual. Undo is refused when the node has been given another model since. The log keeps the last 200 changes in `placement_log.json` on the controller.
- **The API waits instead of failing.** A request on any of the APIs (OpenAI, Anthropic, Ollama) that names a library model no node has loaded loads it on an idle node (in Automatic mode), up to the download limit. See [Models by name](chat-and-api.md#models-by-name). When all nodes with a model stay busy, a request can also get [a second copy of it](chat-and-api.md#a-second-copy-of-a-busy-model) loaded on an idle node.
- **Transfer speed.** While a model is being downloaded from the internet or copied from the controller or a peer, the node's details panel shows the current speed in megabits per second after the byte count (for example "· 412 Mbps"). It is averaged over the last few seconds and appears after about two seconds of progress. The Nodes list does not show it.

## Labels, working hours and Wake-on-LAN

**Labels.** In a node's **All settings…** window (click the node on the Nodes page), under Identity, click *Edit* next to Labels and type up to 8 tags such as
`gpu, fast, office` (letters of any language, numbers and dashes, up to 24 characters each). The Nodes page then shows one filter button per label (in the filter bar once the cluster has 8 nodes or more). A task can ask for
a label (Change options → *nodes*), and a project can set one for all its tasks: writing, peer review and
best-of-N judging then use only nodes with that label. The planner node and the nodes that run tests are
not filtered.

**Working hours.** *Set hours* in the node's **All settings…** window, under Power and hours, picks days and a time window (22:00 to 07:00 runs past
midnight, on the controller's clock). Outside its hours a node takes no new model calls or test runs (a
call already running finishes) and its idle unload drops to 10 seconds, so its model stops soon and the
memory is free. The model loads again on the first call once the hours start. Chat and the `/v1` API
leave it alone too. The node shows *Off hours* while it is outside them.

**Last seen.** An offline node shows when it was last connected ("seen 3 hours ago"). The time is saved in
`nodes.json` (on disconnect, and every few minutes while the node is connected), so it survives controller
restarts and reboots. "Never connected" now means the node really has not connected since it joined.

**Wake-on-LAN.** Nodes report their network cards' MAC addresses. An offline node that has reported one
gets a **Wake** button. With *Settings → Nodes → Wake sleeping nodes* on, the controller also wakes offline nodes
(inside their hours, with the task's label if any, at most once per 10 minutes each) when a task is
waiting for a worker. A node that does not wake is reported once and tried again for as long as the task waits.
Wake-on-LAN must be on in the machine's firmware and OS, and the controller must be
on the same network segment: the packet is a broadcast (to `255.255.255.255` and the node's last /24) and
does not cross routers.

**Sleep when idle.** Off unless you turn it on for a node (Nodes page, the node's details, **All settings…**, **Sleeps when
idle**, for example `30m`; the least is `5m`, empty is never). The node then suspends its machine after it
has been idle that long, and Outpost wakes it with Wake-on-LAN when it is needed. Linux nodes only for now;
the built-in node on the controller never sleeps.

- *Idle* means all of: no job and no task files on the node, no model loading or answering, no download or
  update, no memory lent to a pool, the picture server stopped, no other program on the GPU, CPU under 20%,
  and nobody active on the machine (systemd's idle hint: a desktop that is in use, or a terminal or SSH
  session used in the last five minutes, keeps it awake). A program holding a sleep inhibitor (a package
  upgrade, a backup run under `systemd-inhibit`) keeps it awake too.
- The node only sleeps if it can be woken: Wake-on-LAN must be on for its network card (the node asks the
  driver), the machine must offer suspend, and the controller must be on another machine. If not, the
  node's details say why and it stays awake. Turn Wake-on-LAN on in the firmware setup and with
  `ethtool -s <card> wol g` (most systems need that made permanent in the network configuration).
- The controller has to agree, and stops sending the node work in the same step. It says no while it has a
  job, a call, an update, a speed test, a pool or a model copy on the node, while another node is copying a
  model from it, and while the node's
  model is the only one filling a role set to *Always ready* (set the role to *On demand* to let that node
  sleep). The last connected node with commands on also stays awake: tests, Run code and 3D renders need
  one, and nothing wakes a node for a command. To let every node sleep, turn commands off where you do not
  need them.
- The model is unloaded before the machine suspends and loads again on the first request, as with idle
  unload.
- A sleeping node is shown as **Asleep** and raises no offline notification. It is woken by a chat or API
  call for that node or its model (also when you start typing in a chat that would use it), by a task that
  has no worker, and by **Wake**. One sleeping node is woken per request. A request waits for it; expect about half a minute plus the model's load
  time. A node that does not connect within 3 minutes of the wake packet is shown as **Did not wake** and
  reported like an offline node.
- If the machine does not actually suspend, the node reconnects, shows why, and does not try again for an
  hour. Anything else running on the machine is suspended with it, so use this on machines that are for
  Outpost.

## Laptops on battery

A laptop that is a node pauses by itself when it runs on its battery: it finishes the work it has and takes no
new work. It takes work again as soon as it is plugged in. It does the same when it is very hot, until it has
been cool for three minutes. A plug that is out for less than half a minute does not count.

While it rests, the Nodes page says *On battery* or *Too hot*, which is not counted under *Needs attention*, and
the node's history notes when it began and ended. A loaded model stays loaded, and a laptop that lends memory to
a pool keeps lending it.

There are two ways around it:

- **Work anyway**, in the node's details, lets it work until it is plugged in, or has cooled. The next time on
  battery pauses it again. **Accept new work** in its tray icon does the same, and an update or a restart of
  Outpost does not end it; a restart of the machine does.
- **Pauses on battery**, under **Power and hours** in the node's **All settings…** window, turns it off for good.
  The setting shows on laptops only.

Desktops and servers never do this, also with a UPS: the machine itself must say that it is a portable one, in its
firmware on Linux and Windows, or by having a built-in battery on a Mac. A laptop whose firmware does not say so, or
a virtual machine on a laptop, is not recognised and works on. *Very hot* means that macOS holds the machine back
hard, or that a Linux laptop is within 3 °C of the point where it switches itself off. A laptop that is only warm and
a little slower from running a model works on. On Windows heat is not measured. None of this has been tried on a
real laptop yet.

## A node's details and All settings

Click a node's row on the Nodes page (or its › button) to open its **details panel** on the right. It shows the
model with Load, Change and Unload, why the last load failed if it did, the live numbers, the charts (one line until you
click **Charts**), three **quick settings** (Model control,
Allow commands, Pause), a list headed **Changed from the defaults** with *Edit* and *Reset* for each setting
that differs on this node, the storage bar, recent jobs and the node's history.

**All settings…** opens the node's settings window. Every setting is a row with its value, the default when it
differs (marked with a blue dot) and *Change* or *Reset*, in six sections: **Model** (model control, unload when
idle, memory kept free, yield the GPU, target speed, the speed checks), **Power and hours** (working hours, sleep
when idle, pauses on battery, pause), **Commands** (allow commands, sandbox, everyone's commands, tools), **Storage** (use, limit,
what happens when full, stored models, encrypted chat caches), **Engine** (llama.cpp, vLLM install, update and
idle unload, an attached model server) and **Identity** (name, labels, machine, remove). The box at the top
left searches setting names and their help text across all sections, and **Changed** shows only what differs
from the defaults. ‹ and › move to the previous or next node in the list's order without closing; Esc or ✕
closes it. On a phone the window fills the screen and the sections become a row of chips.

A node is named after its machine's host name when it joins. If the machine is renamed later, the node takes the
new host name the next time it connects (after the restart the rename needs) and its history notes the change. A
name typed under **Identity**, or given to `install node --name`, is kept: the name only follows the host name
while it still matches it.

Each node's window has an address, `#/nodes/<node id>/settings`, so it can be bookmarked or linked; adding
`?focus=<setting>` scrolls to one setting and marks it, for example `?focus=exec` for Allow commands (also
`idle`, `keepfree`, `yield`, `speed`, `hours`, `sleep`, `sandbox`, `usage`, `vllm`, `attach`, `labels`), or
`?focus=<section>` (`model`, `power`, `commands`, `storage`, `engine`, `identity`).

**Settings table.** The *Settings* switch at the top of the Nodes page (List | Settings) shows one row per node
and one column per common setting: model control, unload when idle, memory kept free, yield the GPU, allow
commands, sandbox, sleep when idle, working hours, storage limit, target speed, vLLM and an attached server.
Values changed from the default are bold. Clicking a value opens that node's **All settings…** window at that
setting. Tick nodes (or *Select all N shown*) and press **Set…** in the bar to change one setting on all of them
at once: pick the setting, type or choose the value (the dialog lists each ticked node's current value) and
press **Apply**, or **Reset to default**. Turning Allow commands on for several nodes asks first. Changes go
four nodes at a time and the bar reports any node that failed. The table has an address too:
`#/nodes?view=settings&focus=<column>` opens it with that column marked for a few seconds, for example
`focus=exec` (the chat's Run code alert links there when no node allows commands). The table is meant for
desktop widths; on a phone it scrolls sideways.

## Several nodes at once, and a node's history

**Select nodes.** Every row on the Nodes page has a tick box, and each group (Needs attention, Healthy, Offline) has a *select all* beside its title. Once something is ticked, a bar appears above the list: **Pause…**, **Resume**, **Wake**, **Unload model**, **Update** and **Restart**, each with the number of ticked nodes it applies to (for example Wake only counts offline nodes that can be woken). *Select all N shown* follows the filters, so "Offline" plus "Select all" plus Wake wakes every sleeping node. Unload and Restart ask once before they run; Pause now asks if work is running. The actions use the same routes as the buttons in a node's details, four nodes at a time, and a line under the bar says how many finished and names each node that failed and why. Only the nodes that fit an action are touched.

**Update** from the bar goes through the canary rollout: one node per platform first, the rest in waves after it passes its check, and a failed one is rolled back ([how it goes](operations.md#updating-in-waves)). Offline nodes and nodes already on the newest uploaded release are skipped and named in the result. Only one rollout runs at a time.

**History.** A node's details show a *History* list under Recent jobs: connected, connection lost, model loaded, load failed (with the error text, also when a restart of the controller cut it off), model unloaded, update sent, updated, update failed, rollback, restart, pause, resume, went to sleep, woke, did not wake, model server crashed, out of memory. A lost connection says how it ended (no heartbeat, or cut at once) and shows the node's last report before it: memory, swap, GPU memory, a hot GPU, a nearly full disk and what it was doing. When the node is back, the entry says how long it was gone and whether the machine restarted, only Outpost did, or neither, and how the node itself saw the break. [Troubleshooting](troubleshooting.md#a-node-keeps-dropping-out-or-misbehaves) says what each one points to. The controller keeps the last 200 events and 30 days per node in `node_events.json` in its data folder (backups include it); removing a node deletes its history. Nodes keep nothing, and the list holds only node events, never prompts or chat text. `GET /api/nodes/{id}/events` (admin only) returns it, newest first. It records what happens from this version on.

## Last-hour charts and GPU temperature

The node's details (click its row on the Nodes page, or its › button) have a **Charts** line that opens a box with one row per
value (it stays open or closed as you left it, per browser): the chart, the latest value and the range. Points are 30-second averages of the heartbeats; speed is the
measured benchmark speed of the loaded model, so it shows a gap while no model is loaded. All charts share one time axis, so a point lines up across rows. Hover a chart for a marker and a tooltip with the value and the local time of the nearest step (for example "55% · 10:49 PM").

The last hour (30-second points) is kept in the controller's memory only. Alongside it the controller keeps **seven days of 5-minute averages** and **90 days of daily averages** per node (about 60 KB a node in all), saved to `nodehist.json` in its data folder every ten minutes and when it stops, so a restart or update keeps them (the last few minutes before a hard crash are lost). Daily points follow UTC days. Nodes keep nothing. `GET /api/node-history?range=1h|24h|7d|90d` returns them; in the node details, the **1h / 24h / 7d / 90d** buttons above the charts switch between the last hour and the saved averages (the hover tooltip then shows the weekday and time, or the date for 90 days).

**First token and Prompt.** Two more rows come from real model calls on the node, not from heartbeats: *First token* is the wait in seconds from sending a request to the first token coming back (thinking, text or a tool call), and *Prompt* is how fast llama-server read the prompt, in tokens per second. Prompt speed is only counted when a call read at least 64 new prompt tokens, because a turn that reuses the chat cache reads a few tokens and its speed means nothing. The first-token wait includes reading the prompt, so long prompts raise it; compare like with like. Both rows show a gap while the node takes no calls, and a node older than this version reports neither. Use the 90-day view to see whether a node got slower after a llama.cpp or Outpost update.

**GPU temperature** is read on Linux from the GPU's hwmon sensor (AMD and Intel drivers). It shows next to the
GPU in the node's details and as a chart, and turns red at 85 °C. On Linux NVIDIA cards are read with `nvidia-smi` (installed with the driver). When it hangs, which
a driver in trouble makes it do, the node stays online without those readings and asks again every 5 minutes. Windows and
macOS report no temperature, and the row is left out. Untested on real GPUs so far.

**Apple Silicon GPU use.** Macs with Apple Silicon report how busy the GPU is and how much unified memory it
holds (from `ioreg`'s accelerator statistics, no sudo), so the GPU meter and chart work there as on other
nodes. If the figures are missing, nothing is shown rather than a false 0%. Intel Macs still report no GPU use.

**GPU speed check.** Some GPUs are slower than the CPU next to them (old or small cards, or a backend that lacks
the features llama.cpp's fast kernels need). Before the first model load on a new llama.cpp build, or after the GPUs
change, a node with a discrete GPU times the smallest model it has (one that fits in 60% of its biggest GPU) with
`llama-bench`: once all on the GPU and once all on the CPU. This takes about a minute, once per build, and the load shows
"checking GPU speed". A load that a chat is waiting for is not held up: until the next ordinary load, the speeds measured with
the build before it are used, as they are when the new build cannot be timed (that is tried again a day later).
If the GPU generates under 90% of the CPU's speed, loads on that node run on the CPU (an explicit
GPU layer count in the Load dialog is kept), Pick best stops counting its VRAM, and the node's details say
"GPU slower than CPU here". Otherwise the details show both speeds, and Pick best uses the measured ratio to estimate
models split between VRAM and RAM. **Re-check** measures again on the next load, for example after a driver update.
The check is skipped (and says why) when the build has no `llama-bench` or no stored model fits the GPU; then the node
behaves as before, and a later load runs the check once there is a model for it. When the timing on the CPU fails, it is
tried again a day later, or with another model. Picture, embedding, reranking and speech models are not used for it. Apple Silicon is not checked: its GPU shares memory with the CPU and is always the faster one.
On real hardware it has kept a 2013 Mac Pro on its CPU as intended; a slow graphics card in a PC has not been tried.

**CUDA on NVIDIA (Windows).** Outpost's GPU build is Vulkan, which runs on any card. A Windows node whose GPUs are all
NVIDIA, with a driver of 551.61 or newer (read from `nvidia-smi`), also tries llama.cpp's CUDA 12.4 build once: after
Vulkan has been timed by the speed check, the next load installs the CUDA build (the controller downloads it with its
`cudart` runtime libraries and sends them as one archive; a few hundred MB, once), times it the same way, and keeps
whichever generates faster. CUDA has to win by at least 5%; if it does not start, fails its timing or is not faster, the node goes
back to Vulkan. The timings are kept per GPU set and driver, so CUDA is tried once, and again only after a driver or
GPU change. A new llama.cpp build is timed again on the build kind in use, which can change the choice. If the CUDA build cannot be downloaded or installed, the node stays on Vulkan and does not retry for a
day. There is no setting. Machines with an NVIDIA and another make of card keep Vulkan, which drives every card, and
Linux keeps Vulkan (upstream publishes no Linux CUDA build). Untested on real NVIDIA hardware and on Windows.

**Integrated GPUs (Intel iGPU, AMD APU).** A node with no discrete GPU but an Intel or AMD integrated GPU (under 1 GB of
dedicated memory) used to be treated as a plain CPU machine. It is now detected, listed apart from the real GPUs, and
gets the Vulkan build (on Linux this needs the Vulkan loader and Mesa drivers, as for any GPU). The speed check times a
small model on it the same way, using a model up to a quarter of the node's RAM, since an iGPU works in system RAM. The
iGPU is used only when it generates at least as fast as 90% of the CPU: otherwise, and until it has been measured,
models run on the CPU, as before. Its shared memory is never counted as VRAM; when it wins, Pick best multiplies the
CPU speed estimate by the measured gain (capped at 3x, since it shares the CPU's memory bandwidth). A machine that also
has a discrete GPU does not use its integrated one (llama.cpp's Vulkan backend skips integrated GPUs when a discrete
one is present), but the node's details still list it as "Integrated GPU: ... not used". This includes a desktop Ryzen's
iGPU with a 2 GB carve-out next to a bigger card, which earlier versions did not list at all. A node that moves to the Vulkan build downloads it once. Untested on real
Intel or AMD integrated graphics and on Windows.

**Missing GPU drivers (Linux).** If a node has a GPU, discrete or integrated, that llama.cpp would use through Vulkan
but its maker has no Vulkan driver installed (no matching file in `/usr/share/vulkan/icd.d`), its row shows a "GPU
driver" warning and the details say which GPU is affected and what to install (`mesa-vulkan-drivers` for AMD and Intel,
the vendor driver for NVIDIA). An integrated GPU is named even when a discrete card exists, since Outpost ignores it
then but you may want it working. The check only reads the driver files: it does not prove Vulkan can use the GPU once
they are installed. Windows is not checked (its graphics drivers include Vulkan). Untested on real hardware.

**GPUs on Intel Macs** (for example the AMD FirePro cards in a 2013 Mac Pro) are read with `system_profiler` and
listed in the node's details. An Intel Mac with a discrete GPU gets a llama.cpp build with Metal (Outpost's own
`macos-x64-compat-metal` build), and the GPU speed check decides whether it is used. These compatible builds (and the Ubuntu 22.04 arm64 one) are made by this project's own CI and are signed like its releases: the controller refuses one whose `SHA256SUMS.sig` is missing or wrong, or whose archive is not listed in the signed `SHA256SUMS` (not checked when `OUTPOST_COMPAT_REPO` names another repository). llama.cpp's
Metal backend drives one GPU, so only the biggest card counts as VRAM. On a 2013 Mac Pro (FirePro D700, Metal 2) the
GPU measured about 6 times slower than the CPU, so such a Mac runs models on its CPU. If the Metal build keeps failing to
start, the node switches to the CPU-only build until it restarts. Untested on other Macs.

## Load settings, tuning and speed

**Saved settings.** In the Load dialog, *Save these settings…* stores the model, context size, GPU layers, cache
type, flash attention, draft model, calls at once, experts-in-RAM choice and extra arguments under a name for
that node (up to 20). A *Saved settings for this node* list then appears at the top of the dialog; picking one
fills the form, and *Delete* removes it. Pool helpers are not part of a saved setting.

### Automatic settings for big models and long contexts

**Automatic speed settings.** When you do not choose them, a node picks two settings itself while loading. If a much smaller model of the same family is already on its disk (for example Qwen3.5 4B for Qwen3.5 122B-A10B; the main model must be 4 GB or more and the draft under a quarter of its size), it is used as the draft model for speculative decoding, which gives the same answers faster. And when the KV cache for the chosen context would not fit half the GPU memory, an 8-bit cache (with flash attention) is tried before the cache is moved to RAM or the context is cut: it is close to lossless and about half the size. If llama-server will not start with either, the node repeats the load without them and logs why. **Big mixture-of-experts models** that do not fit the GPU (for example a 120B model with about 5B active per token on an 8 to 16 GB card and plenty of RAM) are loaded with just enough layers' experts kept in system RAM (`--n-cpu-moe`) for the shared parts to fit on the card. The count comes from the model's real per-layer expert sizes and the GPU memory that is free when the load starts, and no split is chosen if the experts would not fit in the machine's RAM. A token only reads a few experts, so this is much faster than letting llama.cpp spill whole layers. The first time such a model loads on a node, the node also times this split against llama.cpp's own placement (and, on llama.cpp builds that have them, an expert cache on the GPU: one Outpost sizes with `--moe-cache-mib`, and one llama.cpp sizes itself with `--moe-cache-fit`, which also picks the threads, batch and load mode it is not given) with a few short answers, and keeps whichever is at least 5% faster (the split is timed a second time before it is given up, because one other busy program can make it look several times slower than it is); the result shows in the node's details and is cleared by *Re-check*. A result from before the node's llama.cpp build had `--moe-cache-fit` is timed once more when it gets it. **Experts in RAM are read into RAM.** When a GPU load keeps experts in system RAM (Outpost's split or one you chose) and those experts fit the RAM that is free at load time with a fifth and 4 GB to spare, a Linux node adds `-lm none`: llama.cpp reads the weights into RAM instead of mapping the file, which on an 8 GB test card read a 2,600-token prompt about twice as fast (about 10 s instead of 18 to 21 s before the first word) at the same answer speed, for about 13.5 GB of real RAM and a few seconds more load time. It is skipped when the extra arguments already choose a load mode (`-lm`, `--mmap`, `--no-mmap`, `--mlock`), for pooled loads, and when llama.cpp's own expert cache fitting is used; if llama-server will not start with it, the load is repeated with the file mapped and everything else kept. The same loads also read prompts in batches of 2,048 tokens (`-b 2048 -ub 2048`; llama.cpp's own is 512), unless the extra arguments choose a batch size: on the same card that cut the wait before the first word of a 2,600-token prompt from about 10.5 s to about 5 s, for about 0.2 GB more GPU memory at the same answer speed. If llama-server will not start with it, the load is first repeated without the bigger batch. CPU-only nodes gained nothing from bigger batches, more prompt threads or an 8-bit cache, so they keep llama.cpp's defaults. Windows and macOS nodes do not report free RAM yet and keep the memory map and the smaller batch. In the Load dialog, *Experts in system RAM* is Automatic by default; Off, All experts and First layers only always win over the automatic choice. Pooled, tensor-split, CPU and explicit-layer loads are never checked. The model picker's *recommended* ranking estimates their speed the same way, so the rules follow the machine instead of a fixed list: a machine with far more RAM than VRAM is offered big mixture-of-experts models, a CPU-only machine is offered models with few active parameters, a single GPU gets the biggest model that fits its memory, and a Mac is sized to its unified memory. Settings you choose in the Load dialog always win. **Virtual machines:** in an x86 Linux virtual machine with 8 or more CPUs and no hyper-threads showing, llama.cpp would run on every CPU and one other busy program would stall it, so the node starts it with one thread fewer; a thread count in the Load dialog or the extra arguments wins. A virtual machine's CPU type matters too: a generic type such as QEMU's `x86-64-v2-AES` hides AVX2 and AVX-512 from llama.cpp, so use `host` where you can. **Split across GPUs (two or more GPUs only).** A node with two or more discrete GPUs shows *Split across GPUs* under Advanced in the Load dialog. The default divides the model by layers (llama.cpp's pipeline split, which moves little data between the cards). *Across each layer (experimental)* passes `-sm tensor`: every layer is split across the cards, which can generate faster when the GPUs are linked fast (NVLink, or NVIDIA cards with NCCL) and the model is one llama.cpp supports. It is opt-in and never chosen automatically. It needs flash attention on and the 16-bit context cache (the node sets both and skips the automatic 8-bit cache, draft model and drafting speed check), does not work in a pool or with experts in RAM, and the controller refuses it on a node with fewer than two GPUs. If llama-server will not start with it (an unsupported model, not enough memory because automatic fitting is off in this mode), the node loads by layers instead and logs why. **Tune this model** also times it on such nodes and says whether it wins. The setting is part of saved settings. Untested on real hardware: no machine with two GPUs that llama.cpp can use together was available.

While a node times such settings on the first load of a model, the model shows as loading and takes no questions: they go to another node that has it, or are told to try again in a few minutes.

**Keep memory free for other programs.** A node's **All settings…** window has a *Keep memory free for other programs* row (off by default, one click on *Change*): a number of GB of GPU memory, and optionally of RAM, that Outpost leaves alone, so a game on the same PC keeps its share. `4` keeps 4 GB of GPU memory free, `4, 8` also keeps 8 GB of RAM (a node without a GPU takes just the RAM figure). The controller sizes the node as that much smaller everywhere it fits a model: the model picker's ranking and Pick best, the fit marks, hands-off placement and chat and task model switching, image generation fit and the advice on what hardware would help. The reserve counts instead of, not on top of, memory another program is already using: with 4 GB kept free and a game using 3 GB, 4 GB is held back; if the game uses 8 GB, 8 GB is. On the node, a load with automatic GPU layers passes `--fit-target` to llama-server (the reserve plus its own 1 GB margin, split evenly over the cards) when the build has that flag, so a model that does not fit spills into RAM instead of taking the game's memory; the context cache and experts split are sized for what is left. A reserve as big as all the GPU memory loads the model on the CPU. Loads that choose their own layers or fitting arguments, and pooled loads, are not changed. The node remembers the reserve, so it also holds for the model a node loads again at its start, before it has reached the controller. The reserve applies only when a model loads: changing it never unloads a running model, and a model already loaded is not checked against it. The RAM figure only steers the controller's choices; the node does not enforce it. Pooling does not look at it: a node that lends its memory to a pool lends what the pool plan says, so do not pool a machine whose memory you are keeping for a game. Untested on real hardware (`--fit-target` against a running game).

**Link test and pool preview.** Pooling adds memory, not speed: every generated word crosses the network. **Check cluster** now ends with *Links between nodes*, and **Test links** measures each online pair over the file-sharing port (the same pinned-TLS port as model copies; the controller puts a one-minute grant on one node and the other downloads 32 MB from it, after five empty requests for the delay). The table shows speed and delay per pair; a link under 1 Gbit/s or over 2 ms is marked slow. In the Load dialog's pooling section, ticking helpers shows a preview: the share of the model each node holds (in proportion to the memory it lends: VRAM when it has a GPU, else RAM, the way llama.cpp divides layers over RPC servers), how much loading copies to each helper and about how long that takes over the measured link, and a plain warning when a link is slow. Test links there measures just the main node to each ticked helper; with no result it says "not tested" and never blocks the load. Results live in the controller's memory for a day. A test is skipped while a node serves or lends to a pooled model, a pooled load is being set up, or a model copy is running. A choice between pipeline and tensor split over the network is not offered: llama.cpp only splits tensors between GPUs in one machine.

**Tune this model.** In the Load dialog, **Tune this model…** times a short grid of llama.cpp settings for the chosen stored model on that node: flash attention on and off, batch sizes 1024 and 2048, an 8-bit cache (and the 8-bit floating point cache `f8_e4m3` on llama.cpp builds that have it, except Vulkan builds, where it does not start), and for a big mixture-of-experts model a smaller and bigger number of expert layers kept in RAM. A model without experts that is bigger than the graphics card is timed with as many layers on the card as fit. It changes one thing at a time from the defaults (about ten runs, from a few seconds each on a fast GPU to about 40 seconds on a slow machine, plus the model loads), times the best ones together, and keeps a setting only if it makes a typical turn (1,000 new prompt tokens read, 300 reply tokens written) at least 3% faster without costing more than 3% of the reply speed. The test prompt is up to 2,048 tokens, shorter on a slow machine, where batch sizes bigger than the prompt are left out. Then it times 1, 2, 4 and 8 calls at once and picks the largest count where the total speed still grows by 30% and each call keeps at least 5 tokens per second and half the single-call speed, limited by how many contexts' caches fit a third of the memory. The result shows the fastest settings and the calls at once, and is saved as the node's saved setting "Tuned: <model>" (replacing an earlier one; if the defaults were already best and one call is all the node serves well, nothing is saved). Only an admin can start it, and only on an idle node: it is refused while a task or chat answer runs, a pooled model is loaded, the node lends memory, or another benchmark runs. The node's loaded model is unloaded for the run (at most 15 minutes) and loaded again with its old settings afterwards; **Stop** ends it early. Results are measured on this node with this llama.cpp build and are not rechecked automatically. Needs the node on the same Outpost version and a llama.cpp build that has `llama-bench` (and `llama-batched-bench` for the calls-at-once step).

**Faster replies without a draft model.** The first time a model loads on a node (and only when you chose no draft model, no `--spec-type` in the extra arguments, the model is not pooled or a vision model, and its files are under 24 GB), the node tries llama.cpp's own drafting: multi-token prediction (`--spec-type draft-mtp`) when the model file carries MTP heads, otherwise the text-based `ngram-mod`, which helps most when an answer repeats the question, as in code rewrites. It times two fixed questions with and without it (this makes the first load of such a model take about three loads' time) and keeps drafting only when the average speed-up is at least 10% and neither question got slower than 95%. The result is kept per node, model and kind, shown on the node's details ("MTP drafting on for X (+62%)" or "not faster"), and used by every later load, including idle wake-ups. If a chat request arrives during the timing, nothing is recorded and the plain load stays. A build that does not list the type in `llama-server --help` is left alone, and if drafting fails to start the node loads plainly and tries again only on a newer llama.cpp build. **Re-check** on the node clears these results together with the GPU check. To turn it off for a model, add `--spec-type none` to its extra arguments.

**Big contexts on a GPU.** If the KV cache for the chosen context would take more than half the GPU memory (for example settings saved on a CPU-only run, then a GPU is added), the node keeps the cache in RAM (`--no-kv-offload`) when RAM can hold it, and otherwise lowers the context to fit; the node log says so. Choose `--no-kv-offload` yourself under extra arguments to skip this.

## Model control and yielding the GPU

**Model control** (per node, Automatic by default; in the node's details) says who chooses the node's model.

- **Automatic:** Outpost may load, download and remove models there. A task approved with *Pick models for each node*
  may load the node's best-fit model before work starts and put the previous one back afterwards (see
  [using-tasks.md](using-tasks.md)). With **Auto** in chat, the node may load a model for the message when none that
  is loaded suits it (see [chat-and-api.md](chat-and-api.md)). What it may download or remove without asking is set
  under [Ready models](#model-placement-hands-off-models).
- **Manual:** only you change the model. Tasks and chats use what you loaded. When Auto in chat finds a suitable model
  that it could load on a Manual node, the chat asks once (**Allow on X**, **Allow on every node** or **Not now**),
  and allowing lets chats switch models there from then on; tasks still leave the node's model alone.

**Memory other programs hold on Windows.** On Windows with an NVIDIA card, llama.cpp counts graphics memory that other programs
hold as free, and a model placed by that figure can run many times slower. At each load the node compares it with `nvidia-smi` and goes by the lower
figure; the node's log says so when it matters. With two or more NVIDIA cards this covers only the placing of experts
(mixture-of-experts models), and a number of GPU layers you set yourself is left as it is.

**Yield GPU to other programs** (per node, on by default; in the node's **All settings…** window). On a desktop that is also used
for games, the model makes room for them, and the controller sends the node no work meanwhile. Two things start it, both only while the node is not answering anything:

- **A game is running.** A program counts as a game when it runs from a folder where Steam, Epic, GOG, Xbox, EA,
  Ubisoft, Riot or Heroic install games. The model is unloaded at once, stays away while the game runs (in its
  menus too), and loads again a minute after the game ends. The node says *Game running*. Which game it is
  stays in the node's own log. Launchers and common tools from those stores (Wallpaper Engine, Blender, SteamVR
  and others) do not count. A program that leaves the GPU below 10% for half an hour is ignored until it uses the
  GPU again. A game installed elsewhere is noticed by the second rule.
- **The GPU is busy.** When it stays more than 35% busy for 30 seconds, whatever the program, the model is unloaded, and loaded again after five
  minutes below 10%. The node says *GPU in use by another program*. Image generation on the same node counts as another program.

A pooled model stays loaded in both cases. Outpost loads no other model on such a node by itself (one you load by hand still loads), and pictures wait until a game ends or go to another node. The GPU reading comes
from the hardware sample (amdgpu sysfs on Linux, performance counters on Windows, `ioreg` on Apple Silicon Macs, which needs no sudo). On Linux, NVIDIA cards are read with `nvidia-smi`, so the second rule works there only when that tool is installed. Neither rule has been tried with a real game.

## Using a model server you run yourself (vLLM, Strata and others)

llama.cpp is Outpost's engine and stays the default. A node can instead use a model server that you install
and run on that machine yourself, as long as it speaks the OpenAI chat API: [vLLM](https://docs.vllm.ai) for
a large GPU that serves several people at once, [Strata](https://github.com/Niko1221/Strata) for a gaming card
with a lot of RAM, or another server. Outpost does not install, start or update that server.

Start your server with an API key and bound to this machine only. Then, as an admin, open the node on the
**Nodes** page, choose **All settings…** and click **Attach…** beside *Attached model server* under Engine: give the address
(`http://127.0.0.1:8000`), the key, and the name Outpost should show. The node tries the server before it saves
anything, so a wrong address or key is reported in the dialog. The key is sent to the node once, kept there in
a file only the Outpost service can read (`engine.key` in the node's data folder), and is not kept by the
controller or shown again. Detaching the server, removing the node from the cluster, or joining the node to
another controller deletes that file.
**Change…** and **Detach** are in the node's details afterwards. From the web UI
the address must be the node's own machine.

The same from the node's machine (with the rights the node was installed with), which is also the only way
to attach a server on **another** machine:

```sh
sudo outpost engine attach --url http://127.0.0.1:8000 --key-file /etc/outpost-engine.key --label vLLM
outpost engine status
sudo outpost engine detach
```

- `outpost engine status` asks the server with the rights of the node's own account, also when it is run with
  `sudo`, so it shows what the node sees: a key file that only root can read shows as one that cannot be read.
- The node picks the change up within half a minute. It unloads its own llama.cpp model (after an answer
  in progress has finished, or after ten minutes) and loads no other while a server is attached. Tuning runs
  and lending memory to a pool are refused there too. After `detach` it has no model until one is loaded again.
- The node offers **one** of the server's models: the first it lists, or the one named with `--model`. It shows
  on the Nodes page as that node's model with the label after it ("vLLM, attached"), and chat, tasks and the
  API use it by name like any loaded model. It is not in the model library.
- Only an admin can attach or detach from the web UI. The address must be this machine (`127.0.0.1`, `::1`,
  `localhost`); `--allow-remote` exists only on the node's command line, and a server set up that way can
  only be changed or detached there. Redirects are not followed. With `--allow-remote` use `https`, or the prompts and the key cross the network in the clear.
- A server that checks a JSON answer only after writing it (Strata) may refuse it. The node then asks once
  more without the JSON form. A server that says it is too busy (429) is tried again like a lost node.
- Without `--key-file` anything on the machine can use the server, including commands Outpost runs for tasks.
- Not available on an attached server: Load, Change, Unload, Pick best and automatic model switching for that
  node, memory pooling, encrypted chat caches, idle unload, the reading-progress bar, context-fit estimates and
  the model maker's sampler defaults. Embeddings, reranking, speech and image generation still use the node's
  own llama.cpp and stable-diffusion.cpp servers, on whatever memory your server leaves free.
- **What your server logs or keeps is outside Outpost's control.** The rule that nodes keep no job data covers
  what Outpost writes, not a server you run.
- vLLM sends usage statistics unless started with `VLLM_NO_USAGE_STATS=1`.

Tried only against a stub server and the test rig. **Untested with a real vLLM or Strata server**, on Windows
and on macOS.

## vLLM installed by Outpost

On a node that can run it, Outpost can install [vLLM](https://docs.vllm.ai) itself and serve Hugging Face
folder models with it. vLLM suits a large NVIDIA card that answers many requests at once. llama.cpp stays the
default and nothing changes on a cluster that never installs vLLM.

- **Where:** Linux with an NVIDIA card of 16 GB or more and driver 580 or newer. Only such a node shows
  **Install vLLM…** in the Engine section of its **All settings…** window. Admins only.
- **Install vLLM…** downloads about 9 GB from PyPI into the node's Outpost folder (`engines/vllm/`), with `uv`
  (which the controller hands the node if it has none). Nothing else on the machine changes, and
  **Remove** beside it deletes it. A controller in local-only mode does not install or update it. The download may
  take up to 6 hours, and the node does not go to sleep meanwhile. If Outpost restarts on the node in the middle of
  it, the node deletes what the install left and says so: start it again.
- **Models:** on the Models page, type a repo name under **Add a model → Hugging Face** and choose
  **List files**. A repo with no GGUF files but a model folder (`config.json` and `.safetensors` weights) is
  offered as **Add for vLLM**. Only the config, tokenizer and safetensors files at the top of the repo are
  fetched: no pickle weights, no code. A model that needs code from its repo (`trust_remote_code`) is refused.
  The node downloads the folder itself; such models are not stored on the controller.
- **Loading:** in a node's **Change…** dialog the list is grouped by engine. The file type decides: folder
  models run on vLLM, GGUF files on llama.cpp. vLLM cannot put part of a model in system RAM, so a model that
  does not fit the GPU memory cannot be loaded. Several cards in one machine share a model (1, 2, 4 or 8
  cards). Outpost does not know which card vLLM takes first, so with unequal cards every card is counted as
  the smallest one. The context is never set above what the model's own config allows. Starting takes a few minutes. While a vLLM model is loaded it holds the node's GPU memory, so
  llama.cpp models, picture, embedding and speech servers do not run there.
- **By hand only:** Pick best, hands-off placement, chat's model switching and task models use llama.cpp
  models. A loaded vLLM model is used by chat, tasks and the API by name like any other.
- **Unload when idle** is off for vLLM models, because starting again takes minutes. Turn it on per node with
  *vLLM unloads when idle* in the Engine section; it then uses the node's usual wait, and the next request starts the model again.
- **Updates:** while the web UI is open, the controller asks PyPI at most twice a day whether a newer vLLM
  exists (only when a node has vLLM, and never in local-only mode; **Check for updates** in the Engine section asks at once). **Update** installs the new
  version beside the old one. If the new version stops or times out while starting a model on that node, Outpost
  tries the old one once: when that starts, it goes back to the old version and says so on the node; when
  that fails too, the model or the machine is the likelier cause and the new version stays. A version that is
  serving a model is never deleted under it. Outpost was checked against one version (0.35.0 now); a node
  refuses anything older, and newer versions are untried until you try them.
- **Not on vLLM:** memory pooling across machines, chat caches kept on the node (vLLM cannot save one; it
  reuses its cache by itself while the model is loaded), and the reading-progress bar: chat shows "Reading your
  message" with the seconds so far instead.
- **Usage reporting is off.** vLLM would otherwise send hardware and model details to its makers. Outpost
  starts it with that switched off and with downloads off, so it serves only the folder Outpost fetched.

**Untested on real hardware:** all of this was tried only with stand-in `uv` and `vllm` programs. A real
install, a real `vllm serve`, a real update and the split across cards have never been run. The design notes
are in [plans/optional-engines.md](plans/optional-engines.md).
