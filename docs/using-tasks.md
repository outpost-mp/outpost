# Using tasks

The web UI, working with tasks, agent mode, saved and scheduled tasks, and projects.

Part of the [Outpost user guide](USER-GUIDE.md).

## Tasks from a chat

Two things hold your work: **chats** and **projects**. A chat outside a project has an **Ask | Task | Research** switch next to the model box; a project's chat has no switch, because it decides that itself (see [Projects](#projects-attachments-and-git); **＋ → Start as a task** says it outright). **Ask** talks to a model as before. **Task** runs your message as a task with the defaults from Settings (planner, review, caps): the plan, questions and result show as a line under your message, with **Review plan** or **Answer** when it waits for you. Starting a task opens it in a pane beside the chat (on a wide screen): the plan, questions, progress, files and result, with the same buttons as the task page, while the chat stays on the left. Close the pane with ✕, or open the task as a full page with ↗. On a narrow screen the line opens the task's own page, which has a **‹ Chat** link back. A task started from a chat with no project is unfiled and shows in the sidebar list; in a project's conversation it belongs to that project. Choosing **Task** shows the task controls under the box: a **Project** choice (in a new chat), starting files through **Attach** in the ＋ menu (a small chip shows how many are attached), a line saying what the task will use with **Change options** (cap, peer review, tests first, mockups first, fix rounds, test limit, node label) and **Save for later**; in an empty chat, a few example tasks and your saved tasks appear too. The old New task page is gone: `#/new` opens Chat in Task mode (`#/new/<project>` opens that project's page). Messages that started a task are passed to later answers as "started as a task", so the chat keeps its thread. **Scheduled** lists your **saved tasks**: requests kept to run again, by hand, on a schedule or through the API (the `Run saved tasks` token scope and `/api/templates/…` routes keep their names). Existing tasks, saved tasks, schedules, API routes (`/api/tasks…`) and tokens are unchanged; `POST /api/chats/{id}/task` and `POST /api/chats/task` also work for chats with no project. `POST /api/tasks` takes the project as `project` or `project_id`, and refuses a field it does not know.

## Using the web UI

- **Search (Ctrl+K, or Cmd+K on a Mac)** opens a box that jumps to any task, node, project, page or
  Settings section, and runs actions such as *Check cluster*, *Add node*, *New chat*, a saved task or a
  theme. Type a few letters, use the arrow keys and Enter. *Search* in the account menu at the bottom of the
  sidebar opens it too. With two or more letters typed, its last entry, *Search task and chat text*, runs
  the sidebar search below.
- **Name and color:** an admin can give this controller a name (up to 30 characters) and one of five accent colors under
  Settings → Display and alerts → Name and color, so two Outposts open in two tabs look different. The name shows in the
  sidebar and the tab title ("Chat · Home lab"); it applies to everyone who signs in. Blank keeps "Outpost" in blue.
- **Theme:** Settings → Display and alerts → Appearance picks light, dark or the system's setting, kept in this
  browser.
- **On a phone:** add the page to the home screen (Safari: Share → Add to Home Screen; Chrome: menu →
  Add to Home screen) and it opens full screen with the Outpost icon. With the controller's self-signed
  certificate some browsers only make a shortcut, not an installed app. There are no push notifications
  from the app itself; use Telegram, Discord or ntfy (see [Updating, security and operations](operations.md#telegram)).
- **Live updates:** the page gets node and task changes pushed over one stream from the controller
  instead of asking every 2 seconds. If the stream does not get through (some proxies hold it back), the
  page goes back to asking every 2 seconds on its own.
- **Keyboard and screen readers:** dialogs take the focus when they open, keep Tab inside, and give it
  back when they close (Esc closes). The first Tab on a page offers **Skip to content**, and arrow keys
  move in menus and tabs. Task status changes (Plan ready, Done, Failed), finished chat answers and
  short messages are read out by screen readers. Text colours meet WCAG AA contrast in both themes.

## Working with tasks

The web UI is laid out like a chat app. The sidebar lists your tasks and chats in groups; a task in a project shows the
project name on its second line. Pinned tasks sit above the groups. When two neighbouring rows share a title (re-runs of a saved task, say), each shows a short time on its right ("2:14 PM", "Mon", "Dec 3") so you can tell them apart. Inside each group, tasks that are working, waiting or failed come first; finished tasks and idle chats follow newest first under **Today**, **Yesterday**, **Previous 7 days**, **Previous 30 days** and **Older** (no headings when they are all from one day). The top of the sidebar is one boxed **＋ New** button. It opens a small menu: **New chat** and **New project**. Images and 3D models start from the **＋** menu in a chat (**Make an image**, **Make a 3D model**) or from Ctrl+K. A task is a mode of a chat now: see [Tasks from a chat](#tasks-from-a-chat). Under it are plain rows for **Chat**, **Projects** (with your pinned projects under it), **Artifacts**, **Skills** and **Scheduled**.
**Nodes** and **Models** have their own rows under **Cluster**, just below Scheduled (Nodes shows an offline count and an update badge). The bottom of the sidebar is one account row: your initial, your Outpost name and how many nodes are online ("12 of 14 nodes online", with an amber dot when any is offline; the Nodes badge reads "2 off"). Click it (or press Esc to close) for the menu: cluster status, **Usage**, **Settings**, **Users** (admins only), the version, **Search**, the license and source links, and **Sign out**.

**Status icons.** Each row starts with an icon whose shape says the state (colour only backs it up): an amber ring
with the right half filled is waiting on you (questions, plan ready); a green spinning arc is working; a dashed ring is
waiting for its project; an amber ring with pause bars is paused at the cap or interrupted; a red ring with a cross is
failed; a red ring with "!" is done but its tests fail; a gray ring with a square is stopped; a solid gray disc with a
check is done. A chat shows a speech bubble, with pulsing dots while it is answering. The same icons appear on the
project page and at the top of a task.

**Groups.** The sidebar is always grouped: Pinned, then one collapsible section per group, then **No group** (until you make a first group, the rows simply sit under the search box and the **No group** heading is hidden). Inside
each group the rows are ordered by status, newest first within the same status: waiting on you, working (and chats that
are answering), waiting for project, paused, failed, done with failing tests, then everything finished (a failure nobody touched for 30 days too) and idle chats together, under dates.
A group is a named, coloured folder that holds tasks and chats
together; an item is in one group at most. The **＋** beside the search box creates one. Drag a task or chat row onto a group to move it
there (drop on *No group* to take it out), or use **Move to group ▸** in the row's menu: the groups fold out beside the
menu (a bottom sheet on a phone), with **New group…** and **Remove from group**. Right-click a group header (or its **⋯**,
or F2 / Delete on it) to **Rename**, pick a **colour**, **Move up / down** or **Delete group** (its tasks and chats are kept,
they just leave the group). A group with something waiting on you shows an amber count. Groups are stored on the controller
(`groups.json`, up to 100), so every browser and phone sees the same ones; which groups are collapsed is
remembered per browser. Dragging needs a pointer; on a phone use the menu. A long section shows its newest 150 finished rows and a **Show 150 more** link; what is working or waiting on you is always shown, and the search above finds the rest.

**Search and filters.** The box above the list searches tasks and chats. Titles match as you type; a
moment later the controller also looks through every task's prompt, plan and conversation and every chat's
messages, and those rows show a short snippet of where the words were found. Every word must appear somewhere
(in any order, any case); each result has its date, and Enter opens the first one. The filter icon inside the box opens three lists (Esc or a click elsewhere closes them and keeps the choices): status (*Needs you*, *Running*, *Done*, *Failed*,
*Resolved*), project (or *No project*) and last activity (24 hours, 7 days, 30 days, or older). The button
shows how many are set, the list shows how many items match, and **Clear filters** (or Esc in the search box)
brings everything back. Filters work in both views. They are not remembered after a reload, so nothing stays
hidden by a filter you forgot about.

Right-click a task in the sidebar (or press its **⋯** button, which is always shown on a phone) for
**Open in new tab**, **Rename**, **Pin to top**, **Copy prompt**, **Copy link**, **Duplicate as new
task** (opens a chat in Task mode with the same prompt and options: planner, Claude model, cap, peer review, mockups-first, tests-first, fix rounds, test time limit, project and node label; attachments and pasted images are not copied, and a planner, project or label that no longer exists falls back to the current choice), **Stop** (while it
runs), **Try again** (when it failed or was interrupted) and **Delete** (asks first; removes the
task's conversation and files from the controller, nodes keep none). From the keyboard, focus a task
and press Shift+F10 or the menu key for the menu, F2 to rename, or Delete to delete.

**The task page** is built like Chat. Your request and later messages are bubbles on the right; the planner's questions, the plan, the progress and the result are compact cards on the left, in the same centred column as a chat; the message box is docked at the bottom, and Enter sends or not by the same setting as in Chat. The slim header has the title, a status pill, the spend against the cap, **Files** and **Activity**, **Stop** while it works, and **⋯** (in a narrow pane **Activity**, then **Files** and **Download .zip**, are in **⋯** only). **Files** and **Activity** open as a pane on the right (the whole screen on a phone). The **⋯** menu holds Files, Activity, Copy link, Copy prompt, Open in new tab, Rename, Pin, Move to group, Duplicate as new task, Download .zip, **Start a project from these files…** (for a finished unfiled task) and Delete. On a wide screen a task opens inside its project's page, beside the conversation (`#/projects/<project>/tasks/<id>`); a link to `#/tasks/<id>` goes there, and the ↗ button in the pane opens the task as a page of its own (`#/tasks/<id>/full`, also what a phone shows).

On a phone, the task page has one top bar with the menu button in it, then one row with the cost ("$0.03 of $2"), Stop while it works and a **⋯** menu that also holds Files, Activity and Download. Every page is in the sidebar behind the menu button: Nodes and Models
under **Cluster**, Usage and Settings in the account menu at the bottom.

**Settings.** Switches and dropdowns in Settings (the planner defaults, running tasks, free disk space) save as you change them. Other changes (text boxes, numbers, dropdowns in cards without a switch) are collected in one bar at the bottom of the page, "2 unsaved changes in Models", with **Save** and **Discard**; API keys keep their own Save button. A cluster setting that differs from what a fresh install has shows a small dot and **Changed** beside its label (hover it for the default), and its section's link in the list gets a dot too, so you can see at a glance what was changed. **Reset** next to it puts the default back: a switch saves at once, a field in a card with a Save button goes into the save bar like any other change. Keys, addresses, names and notification targets have no default and are not marked. Settings shows one section at a time (the list on its left switches between them, and the last one you used is remembered). Your own: Defaults, Memory, Display (appearance, notifications) and Security and tokens (password, sign-in, API tokens, Connect a tool; for admins also Local-only mode, phoning home and the command sandbox). For admins: Chat (what chats may use: cluster tools, skills, web search; background skills), Tasks (planner, running tasks,
project instructions), Connections (connectors, SSH servers and HTTP APIs, each with its list and an **Add** line that opens the form), API keys (Claude, web search, OpenRouter, Hugging Face), Models (idle unload, chat caches, memory
pooling, model scorecard), Nodes (the controller's own node, Wake-on-LAN, free disk space), Images, Updates and Storage and backup (storage, backup,
config file, diagnostics, Run setup again). Settings few people change sit in an **Advanced** fold at the end of their section: the HTTPS certificate, reverse proxies and browser origins (Security), node health colors (Nodes), the llama.cpp build and its source (Updates).

**Search settings:** the box at the top of Settings (or press **/**) looks through every section at once. It matches card names, field labels, help text and a few extra words ("token", "theme", "restore"), and shows the matching cards best match first, each headed *Section › Card*, with the matches highlighted. Settings in the results work as usual. Help text that is folded behind **More**, and an **Advanced** fold, open when they hold the match. **Esc** or **✕** clears the box and returns to the section you had open; picking a section on the left also clears it. It searches this page only, not the values you typed.

Each task is a conversation:

1. **You describe the task.** The line under the chat box (in Task mode) says what *Start task* will use (for example
   "cap $2 · peer review on"). **Change options** opens the spending cap (with a paid planner), peer review, mockups-first, fix-round and test-time-limit controls.
   The button beside **Ask | Task | Research** says who plans, for example "Planner Auto", and opens the
   [model picker](#picking-who-plans).
2. **The planner plans first and shows what it assumed.** When the request leaves open a choice that
   changes the design (language, storage, interface), it picks a sensible default, plans with it and lists
   it in an **Assumed** row on the plan card (chips such as *Storage: SQLite*). Open a chip to pick one of
   the alternatives the planner considered, or **Other…** to type your own; the main button then reads
   **Re-plan with SQLite** (or **Re-plan with 2 changes**), and **Approve as it was** stays beside it.
   Setting a chip back restores **Approve and start**. Only when it cannot guess (the request depends on an
   existing system, API or file it cannot see) does it ask questions first, at most 2 and once per request;
   each comes with a suggested answer already ticked, and when every question has one the button reads
   **Looks right, plan it**. A request that settles everything shows no Assumed row. Unattended and
   scheduled runs never ask and record their assumptions the same way.
3. **The plan appears as a card.** `code`, **bold**, lists and fenced code in your messages and in the plan's wording are shown formatted. Approve it, adjust the cap, or reply with changes ("use SQLite
   instead", "drop the web UI") and it revises the plan. Nothing runs until you approve, except
   for a task the project conversation started for you (see Projects below) and scheduled runs.
   When a subtask's instructions change a file of the project that no subtask lists ("In main.go, add a case"),
   that subtask gets the file before you see the plan, and the task's activity log says so (English wording only).
   If that answer had read web pages or a document added from a link, the plan waits for you too ("Waiting for you: this answer read web pages…"). The same hold applies in the next two requests after such an answer, to a report from a finished task that read outside text, and to a thread's answer that did. In the list of threads that the project chat always sees, the text of such an answer is left out, so it holds nothing by itself; the model reads the thread when your question needs it. A `[start task]` or `[start thread]` block quoted inside a code fence or a `>` quote starts nothing. Of the web links in a request that the conversation's model wrote, the planner reads only those you gave yourself or that the answer's own web search found; links you type while the plan or a question waits for you, or in a follow-up when the task is done, are read too; at most five links are read at a time, the newest messages first. If a link in the request was left out, the task's activity log names it.
   The card also says roughly how long the first pass will take, for example "about 9 min on 4
   nodes (writing 8 min, tests 1 min)", and each subtask shows "~3 min on gpu-desktop". The estimate
   assumes each subtask goes to the node where it would finish first (hard ones only to the strongest
   model), uses each node's measured speed, and expects as much output as the files' current size
   (or a guess by difficulty for new files), plus about 20 seconds per call and one minute for a test run.
   Fix rounds after failing tests are not included. A node that has not been benchmarked yet counts
   as slow (8 tokens a second) and the estimate says *rough*.
   The plan card shows one decision, **Approve and start**, with the spending cap beside it (a planner on Claude or OpenRouter only). The amount spent in an open task's top bar is a button that changes that task's cap at any time (on a task paused at its cap it goes to **Raise cap and continue**). **Adjust models, difficulty, cap…** opens the rest: each subtask's difficulty, the cap, and
   **Pick models for each node** (a checkbox, off by default) loads a different model
   on each node before work starts: each node's best fit (the same pick as *Pick best* on the Nodes
   page), only on nodes whose **Model control** is *Automatic*. The card lists what each node would load,
   whether it needs a download, and what it has now. A node keeps its model when it is busy, pooled,
   paused, already on that model or on a bigger one, or when the plan has fewer subtasks than nodes
   (the biggest picks win). Downloads stop at a cap (60 GB by default, set on the card); models that
   are only in the catalog are added to the library and downloaded by the node. A load waits up to
   10 minutes for other tasks' calls on that node to end. If a load fails, that node keeps its model
   and the task carries on. With *Put each node's previous model back* on (the default), each node gets
   its old model back (or none, if it had none) once the task is done, failed, cancelled or deleted. A node
   where anybody loaded or unloaded a model through Outpost meanwhile (you, a chat that needed one, another automatic load)
   is left alone, even when the model has the same name; so is one whose model you asked a chat to load by name and
   were told is already loaded. (A model unloaded from the node's own tray menu looks like one that crashed: the
   previous model is still put back.) Deleting a task puts its nodes' models back whatever it was set to. A task paused for an answer or stopped by a
   controller restart keeps its models until it ends or you stop it. Trying again, redoing a subtask or running the plan
   again after that picks and loads models anew. The progress card lists what was loaded and put
   back, or "left loaded" with the reason. When somebody else changes a node's model after the task's run
   has ended or while the task waits, the card says "left loaded" within half a minute. A load that was under way when the controller restarted shows as loading until its node has reported back. The controller notes on each node's saved record which task
   borrowed it and what it ran before, so nothing is lost when the controller restarts, even in the
   middle of putting a model back: it carries on afterwards. A node that is offline gets its model back
   when it returns (within 7 days; after that it stays as it is). A node that something else used after
   the task ended (a chat, another task, an API client) keeps the task's model until it has been left
   alone for 10 minutes, a chat that answered with that model in the last 10 minutes keeps it too, and after a
   controller restart every put-back waits those 10 minutes. If the
   previous model fails to load it is tried three times, 5 minutes apart. If its download in the library has failed or is not finished, the node waits for it (up to the same 7 days). When two tasks changed the same
   node, it goes back to what it ran before either once both have ended. The same holds for a later task with *Pick models for each node* that finds a node already on the model an earlier task loaded and so loads nothing: the node keeps that model until both have ended. (Whether it then stays loaded is the choice of the task that loaded it.) A node that was told to load a task's model and did not (the load failed there, or you stopped the task meanwhile) gets its own model loaded once more when the task ends, so that a load still waiting on the node cannot arrive later. When you or a chat load another model on such a node and that load does not happen (the node is answering a request, say, or the download fails), the node is still on loan to the task and gets its own model back as before. Models that an Outpost from
   before this was built had loaded for a task stay loaded. Not yet tried on a real cluster.
4. **Progress is live.** A strip fills in as subtasks finish, with which node wrote and checked each. Each running subtask has a "live output" pane showing what the model is writing; it starts collapsed, click to expand. An expanded pane stays open and keeps its scroll position, and keeps showing the last call's output (marked "finished") until the next call starts, so it no longer goes blank between the fixer's calls. The pane names the node (and "checking" during a review) and says "waiting for output" until the first token; a thinking model's reasoning is shown there too. As in chats, a thinking model on a node may spend about 55% of the length limit on thinking; if it has not started its answer by then, it is stopped and asked again to answer directly. While a node is still reading a long prompt, its pane header says how far it has got, for example "reading the prompt: 7,420 of 18,950 tokens, about 2 min left", so a slow CPU node does not look stuck (needs a llama.cpp build that reports prompt progress; older builds just show "waiting for output").
   While the tests run and the fixer works, a **Tests and fixes** card under the subtasks lists each step: the test run and which node ran it with a count such as "4 failing of 12" (when the runner prints one), what the fixer read, ran and edited, and how long the current step has been going. If the node is offline or paused, or a model has produced no text for two minutes, a warning says so instead of the card looking busy. If the planner's node restarts or is updated in the middle of a fix round, the controller waits (up to 10 minutes) for it to come back and repeats that round without using one up. The "The controller restarted, so this task resumed automatically" line in the thread appears only after the controller restarts; a node restart shows up on this card instead.
   **Your examples count.** What you quote in a request (a line in backticks such as `` `total 2h 05m` ``, a command, a code block) is shown to the workers, reviewers and the fixer word for word, and wins over the plan's retelling of it. When a fix round changes what the tests expect to something your request does not show, a task with a free (local) planner puts the tests back once and asks for the code to be fixed instead. If the tests are changed again, that stands, and the result says so: check that they still expect what you meant.
   A running subtask expands to show the text its node is writing, with tokens per second, and
   planning with Claude or OpenRouter streams the same way. The page also updates as soon as the
   task changes instead of waiting for the next refresh. Live text is kept in controller memory only
   (the last 64 KB per call) and is gone when the call ends.
   You can **steer while it works**: a message like "keep the output sorted" goes to every subtask,
   review and test fix that starts after it. You can also steer **while the plan is being made**
   (any planner: Claude, OpenRouter, a node, or Auto). Your note waits in a **queue above the
   message box** (remove it with the x). By default the planner is not interrupted: when its
   current answer is in, it gets that answer back with your note in the same conversation and
   revises it, so nothing it has done is thrown away. **Send now** in the queue instead stops the
   planner's current call, drops its unfinished answer, and plans again with your note. A cloud call
   that is stopped (here or with **Stop**) or breaks off is still counted against the caps. For
   Claude that is what it had reported by then (what was sent, and about the text it had written;
   the provider may bill more, such as for thinking). For OpenRouter it is the figure OpenRouter
   has on record for the call, read a few seconds later, and otherwise an estimate from the model's
   price for what was sent and what had arrived. Some providers behind OpenRouter keep writing (and
   billing) after a stop, which the estimate does not include. Calls of a task that is still writing hold their estimate under the caps, so calls made side by side cannot pass a cap together; when a cap leaves room for only one of them, the others wait for it rather than pausing the task. Notes sent while it waits at the spending cap reach it the
   same way once the cap is raised.

   **When Claude is unavailable**, the task pauses instead of failing and keeps everything already
   done. This goes for planning, fix rounds and every other paid call of a task, on OpenRouter too.
   With **no credit left** (or a spending limit reached at Anthropic or OpenRouter) it waits for you:
   add credit and press **Resume**. When the service is **not answering** (busy, failing or
   unreachable) it tries again by itself, after 2 minutes and then less often, up to every 30
   minutes; **Resume** tries at once. After an answer that broke off part way it waits for your
   **Resume**, because asking again is paid again. In each case you can instead **Finish with this
   local planner**. Resume sends only the call that failed. A wrong or revoked key still fails the
   task: correct it in Settings, then **Try again**.
5. **The result card** lists the files, the test outcome, and has **Download .zip** and **Show changes** buttons. If the
   plan has a **build command** (for example `sh build.sh`) and **artifact patterns** (for example
   `dist/*`), the build runs on a node that allows commands after the tests pass and its outputs appear on the card.
   Click one to open it in the file browser (under **Build outputs**), or download them one by one, as
   `artifacts.zip`, or together with the source. When the task has finished, a build output, or a whole
   folder of them, can be deleted there (✕ beside it, or **Delete** above an open file). A failed build does not
   fail the task; the card shows the build output and the source stays available. If the outputs
   include `outpost-<platform>` binaries (the names `build.sh` produces), the card offers **Publish
   release**: each binary is checked (same hash as the build, a real Outpost binary whose platform matches
   its name) and uploaded as the release for that platform, like the upload in the Nodes page's update Details.
   Only an admin can publish, also from another person's own task: a published release is what every machine updates to.
   Updating the controller and nodes stays your click there; a task never updates anything by itself. The **Files**
   view has checkboxes and **Zip selected files**.
   The file browser opens each file in a viewer that fits it: pictures as pictures, sound and video with
   a player, PDF, DOCX, XLSX and ODT as their text (a PDF also opens in a new tab), CSV and TSV as a
   table (the first 1000 rows), STL as a 3D model you can turn, HTML, SVG, Mermaid and Markdown as text
   with **Preview**, other text with line numbers, and other binary files by name only. Pages are never
   opened on the controller's own address; they show only in the sandboxed preview.
   A line under **Finished** sums the request up: how long it took, which nodes wrote it, how many
   subtasks needed another try, the fix rounds, the cloud cost and roughly how many lines changed.
   **.patch** next to **Changes** downloads that request's changes as a git diff (`git apply` takes it),
   and **All changes .patch** downloads everything Outpost changed in the task as one diff. In a project, what later
   tasks did to the same files is left out; a change that another task made between two requests of this one cannot be
   taken out of **All changes .patch**, and a line starting with `#` above that file says so. When two versions of a
   file differ in more than 2,000 lines, the patch shows the changed part as removed and added whole.
   Files of any size up to 2 GB per job move between the controller and exec nodes in hash-checked
   pieces (project files over 1 MiB go to the build node, build outputs come back). A node holds a
   build's output only until the controller has fetched it, and the node's file-sharing port (8444) must
   be reachable from the controller for files over 1 MiB.
6. **Follow-ups build on the same code.** Send another message after a task finishes ("add a --top N
   flag") and the planner plans only the files to add or change; workers get the current version
   of each file they change. Claude spend and the cap carry across follow-ups.

**Images and screenshots.** Choose **Attach** in the ＋ menu, or **Image** on a task's own page (or paste or drop up to 5 PNG, JPEG, WebP
or GIF images) to show the planner a screenshot of a bug or a design to match. They are kept with the task
(not in the zip), sent only to the planner, and shown in the conversation. Claude always accepts images;
an OpenRouter model must list image input (Outpost refuses a text-only one); a local planner needs a
**Vision** model loaded (Qwen3.6 or Gemma 4 from the catalog, or a custom Hugging Face repo where you pick
its `mmproj` file). Without one the composer warns and the controller refuses with a clear message instead
of dropping the image. Images can be attached while planning and in follow-ups, not as notes while work
is running. Workers and reviewers do not see images; the planner's plan carries what matters.

**Screenshots, visual review and mockups.** When a task writes web pages, an exec node that has Chromium or
Chrome renders them at desktop (1280 px) and phone (390 px) width and the screenshots appear in the
conversation, before the tests run. Where the sandbox keeps the list of graphics cards from a command (Linux nodes without a private file tree, such as Ubuntu 24.04 and later), the browser runs without OpenGL, so a page that draws with WebGL is blank in its screenshot. If the browser crashes, the screenshot is tried once more without OpenGL, on another node with Chromium when there is one; the task's log names the node. If the planner can read images (Claude, an OpenRouter vision model, or a
local Vision model) it then looks at the screenshots against your request and, if something is cut off,
unreadable or scrolls sideways on the phone, rewrites the files and the page is rendered again (at most 2
rounds; each is a planner call and counts against the spending cap). While a page is photographed it may only reach the previewed app on the node itself and the common script, style and font CDNs (jsDelivr, cdnjs, unpkg, Google Fonts and a few more); anything else, such as an image from another site, is refused and shows as missing. A node owner can allow more hosts with `OUTPOST_SHOT_ALLOW_HOSTS` (comma separated names) in the controller's environment. Pages come from the plan's
`preview_page`, the HTML files the round wrote, or a running app (`preview_command` plus a
`http://127.0.0.1:…` `preview_url`, Linux and macOS nodes only). If no exec node has Chromium the thread
says so and nothing else changes; install it on a node (for example `sudo apt install chromium`) and the
Nodes page will list it. Tick **mockups first** under **Change options** in Task mode to have the planner write 2 or 3 design
variants (`mockups/a.html`, `b.html`, `c.html`, written in parallel by different nodes) and show them side
by side; **Build this one** starts a follow-up round that builds the real code from that variant, or reply
to ask for different variants. Screenshots are kept with the task, not in the zip; nodes keep nothing.

**Which node gets the work.** Subtasks go to the free node with the biggest loaded model first, and
reviews to the next biggest, so a small test model only gets work when the bigger nodes are busy.
To keep a node out of tasks altogether, unload its model on the Nodes page. When nodes are short, tasks take turns with other
people's tasks and chats ([users.md](users.md#when-many-people-work-at-once)), and best-of-N makes extra copies only on nodes nobody waits for.
With **Auto**, new tasks are planned on the node whose loaded model plans best, and on the least busy one when several have that model. Outpost goes by test
results where there are any (Qwen4 35B plans better than the much bigger Qwen3-Coder-Next 80B) and by size for all other models. A planner you pick by name
is always used. Tests and builds run on the node with the fewest commands running.

**Idle unload.** A node stops its model after it has served nothing for an hour, so the RAM or VRAM
comes back. Change the wait in Settings → Models → Idle unload, or per node with **Unloads idle** under **All settings…** in the node's details (empty =
use the Settings value). Type a time such as `30s`, `5m`, `1hr`, `1.5h` or `2d` (10 seconds to 365 days; a number
needs a unit), or `0` (also `never`) to keep models loaded. A bad value is refused with a message. The node's details
show the wait that applies and marks a node whose model was unloaded for idleness as **idle, unloaded**;
the model is still offered for tasks, and the next request loads it again, so that request waits for a
normal model load. Unloading it yourself with **Unload** is different: the node then has no model and
gets no work until you load one. A pooled model is never unloaded for idleness.

**Handing off to a coding assistant.** When local models get most of the way but not all of it,
**Hand off to a coding assistant** (under **More** on the result card, next to **Download .zip**) downloads a zip with the files plus
`HANDOFF.md` (the requests, the plan, what each request changed, the test command, the last failing
test output and next steps) and `outpost-changes.patch`. The zip also has a short pointer to
`HANDOFF.md` in each assistant's own instructions file, so whichever you open it in picks it up:
`CLAUDE.md` (Claude Code), `AGENTS.md` (OpenAI Codex and other agents that read it), `GEMINI.md` (Gemini
CLI), `.github/copilot-instructions.md` (GitHub Copilot) and `.cursor/rules/outpost-handoff.mdc`
(Cursor). If the project already has one of those files, its text is kept and the pointer is added at
the end. Unzip it, open the folder in the assistant and ask it to read `HANDOFF.md`. Nothing is sent
anywhere by Outpost; the zip is only a download.

**Redo one subtask.** When a task has stopped, **Redo…** on a subtask row writes just that subtask
again and then runs the tests (and fix rounds) again; the other subtasks and their files are kept. When the tests were skipped because no node allowed commands, turn on **Allow commands** for a node on the Nodes page and press **Run the tests** on the Finished card: the files are kept, and a failing test starts the fix rounds.
Choose who writes it: the strongest free node, a particular node (it waits up to 10 minutes for that
node to be free, then lets any node take it), or the planner (a cloud planner counts against the
spending cap). An optional note ("use argparse, not click") is added to that subtask's instructions
for this try only.

**Editing a file by hand.** On a task that has stopped, open a file in the Project files view and press
**Edit**, change it, and **Save**. Your edits become their own step in the thread ("You edited 2
files by hand"), so **Changes**, **.patch** and **Undo** work on them like on any request, and the
next follow-up plans on your edited files. Only text files up to 1 MB can be edited this way.

**Deleting and renaming files.** A plan can now delete files and rename (move) them, listed on the plan
card before you approve. They are applied before the subtasks run, kept like any other change, and
shown as "deleted" in **Changes**; **Undo** brings them back. The nodes that write, review and fix can still read what a
deleted file had, so its parts can move into new files. A plan cannot delete or rename a file
that one of its own subtasks writes. A folder can be named too (up to 500 files in all); a file in it that a subtask writes stays. A folder with files that `.outpostignore` hides cannot be deleted or renamed as a whole, a hidden file cannot be renamed to a path that is not hidden, and `.git` and `.outpostignore` itself are out of a plan's reach.

**When a local planner's answer cannot be used** (not valid JSON, a plan that fails the checks, questions
asked a second time), the next try asks llama-server to keep its answer to the plan's shape (a JSON
schema), and only to the answers still allowed: no questions once it has asked or nobody is watching, a
request for files only while the project index is in use, at most 12 subtasks and 6 assumptions, 2
questions with 2 to 4 options. Only the retry is constrained, so models that plan well today are not
affected; an older llama.cpp build that does not take a schema simply answers without it. Each worker's
prompt ends with the exact file blocks to fill in, and a fix round that has a long test output sees the
first failing test (pytest, unittest, go test, jest, cargo test) at the top, with "fix this one first".

**Tests that already failed.** When a task's tests fail, the same command is run once more, on the files as they were
before the task changed them (one extra test run, within the same time limit, only for a task whose tests fail). A test
that failed there for the same reason is not held against the task: the fix rounds are told to leave it alone, and when
nothing else fails the tests count as passed. The result always names those tests. When your request is to fix something,
one fix round first looks whether it is one of them; if the round changes nothing, the result says that the problem, if
that test showed it, is not fixed. When your request is about failing tests or the build (or names the test), there is no
such run and every failure counts. A test that now fails for another reason counts, and so does a new one.

The comparison is test by test and works with the output of `go test`, `pytest`, `unittest`, `jest` and `cargo test`.
It does not set anything aside when it cannot be sure: other runners, a package that does not build, a crash, a
time-out, output too long to show every failure, a command that stops at the first failure (`-x`, `--bail`) or chains
several runs with `&&`, and a test whose message differs every time. The same goes for a follow-up on an old task whose
kept files the clean-up (**Settings → Storage and backup**) has removed.

**Fix rounds and the test time limit.** By default the planner gets up to 3 fix rounds and one test run
may take 10 minutes. Change both per task under **Change options** (1 to 8 rounds; 5 to 60 minutes), or
as a project default in the project's settings (**Settings…** in the project's menu).

**The project's own setup command.** A project can also have a **Setup command**, such as `go mod download` or
`uv venv && uv pip install -r requirements.txt`. It runs in a task's copy of the project before the tests, the build
and every command an agent runs (each gets a fresh copy, so it runs each time and counts in that run's time limit).
It takes the place of the setup command the planner wrote; editing the setup command in a plan overrides it for that
task. Only the owner can set it. It runs under the same [sandbox](security.md) as the tests: in strict mode the
network opens only when the command line names an installer (`pip install`, `npm ci`, `go mod download`, `curl`),
and then for the whole run, so put the installer in the command itself, not inside a script it calls.

**The project's own test command.** When a project has a **Test command** (project settings), every task in it runs
that command, whatever the planner had in mind, also when the plan has no tests. The plan card shows it. To run something
else once, edit the plan and change its test command. Mockups, and tasks that only look at the project and change nothing,
do not run it. The plan's setup command still runs first, and when it fails the tests count as failed.

**The test command of a follow-up.** When the plan of a follow-up names no test command, the one of the request before is
used, with its setup command if the new plan has none either. The plan card shows it. If you took the test command out of the
earlier plan yourself, it stays out.

**Format or lint check.** A project can have one optional **Format or lint check** (project settings, next to the
test command), for example `ruff check .` or `test -z "$(gofmt -l .)"`. It runs on the test node before the tests, in the same
job: when it exits non-zero, the tests do not run, the run counts as failing, and the fix rounds get its output (and a note that
the check is the first part of the command). It passes when it exits 0, so a command that only prints, like `gofmt -l`, needs the
`test -z "$(...)"` wrapper. A project with no tests still runs the check. It is not a hook system: one command, run once per test
round, and nothing runs when a file is written.

**When an answer is cut off.** A worker that does not finish its files is asked again, at most three tries, with the files it did
finish kept. If the answer reached its length limit, the next try is not the same request: it is told why, an existing file is
changed line by line instead of written out again, and it gets more room where the model's context allows (for edits, only when it
was cut off while writing them). If it is cut off again and nothing else can change, a stronger model that is ready takes over,
or a planner on your nodes writes the files at once instead of after a third try. A paid planner is never asked sooner than
after the third try; that try only runs a little differently.

**When the tests fail**, the planner gets its fix rounds (3 unless changed). Each round sees the test output and
which files earlier rounds changed, and your request in your own words, and works as an agent (below). It treats the tests as the
specification and only edits a test that is clearly wrong or expects something you did not ask for. When it changes a test, the task's log says so.
A command of an agent is stopped after 5 minutes. One that runs the project's tests, all of them or some, may take as long as the project's test time limit (10 minutes when none is set), and never less than 5 minutes. That time does not count towards the agent's working time, up to three times that limit for each agent; after that, its test commands get 5 minutes and count like any other. In the tries after the first (below), which have one hour together, an agent's tests get less when little of the hour is left. Outpost tells a test command by your test command and its parts, by the usual test tools, and by "test" in the name of a script, make target or npm script; any other command keeps the 5 minutes. When the last whole test run took more than four fifths of the limit, the agent is told not to run the whole command and to run single tests.
While a test run of Outpost or of an agent is within its time limit, the task is not marked as stalled, however silent it is. Otherwise a task with no progress for 15 minutes is marked, and the notification says how many minutes it was.
A round that changes no file is reminded once to make the change. Half way through its tool calls or time it is told to write its best fix, and a round that is stopped with nothing written (the same call over and over, out of calls or out of time) gets one short last turn to write it. What a round says at its end is given to the next round, and to a follow-up if the tests still fail. With a local planner, a round that still changed nothing because it was stopped or cut off does not end the fixing: the rounds that are left still run. When the plan makes a web app and it does not start, that gets
fix rounds too, even if the tests pass (unless the node lacks a package it needs, or the port is taken).
Where the fix is one request with no tools, a file too large to be in that request is left as it is, also
if the answer contains a new version of it, and the task log says so. If the answer of a model on your nodes reaches its length limit before it changed a file, it is asked up to twice more to do the change in smaller steps; a round that still changes nothing for that reason, or because it ran out of time, does not stop the rounds that are left. (With a paid planner such a round ends the fixing, because another one costs money.)

**When the fix rounds do not help, a free task is tried another way.** This is for tasks whose planner is a model on your nodes, with **Agent mode for fixes** on. Outpost keeps the failed result aside, puts the files back to how they were before the request, and has one agent do the whole request from your own words, without the plan, told how the try before failed. If that fails too, another model that is at least as strong gets one more try, when one is ready. The tests of the first try judge every try: a try that removed, skipped or weakened them gets them back and is run again. A test that contradicts your request may be corrected, and the result then names it. The result says which try passed. If none did, you get the best of them (the one where the most tests passed), and the result says that the tests still fail.

There are at most three tries, and the ones after the first get one hour together. Between their steps, other people's chats and tasks get their turn. No further try starts while another task of the project waits, after somebody else changed the same files, or when there are no tests to judge by. A task with a paid planner is not tried again, unless a node took over after the plan. **Stop** ends the try and puts the best finished result back.

**Packages the tests need.** A task may use third-party packages (pytest, requests, a web framework). The planner lists them in `requirements.txt` or `package.json` and puts the install in the plan's setup command, which runs on a fresh copy of the project right before the tests, every round. For Python that is `uv venv && uv pip install -r requirements.txt` (a virtual environment inside the project), with the tests run as `.venv/bin/python -m pytest`. The setup command cannot use `sudo` or `apt` and can only write inside the job folder, so nothing is installed on the node itself, and the folder (with its pip cache, which belongs to the task) is deleted when the task ends. The network is open for a command that names an installer (`pip install`, `uv pip`, `npm install`, `go mod download`, `cargo fetch`) even in a strict sandbox, so put the installer in the setup command itself, not inside a script it calls. When a test run fails with a missing module, the fixer is told to add the package to `requirements.txt` (or `package.json`) so the next round installs it. **Tools Outpost installs for a task.** Nodes need no `python3-venv` or other setup: [uv](https://github.com/astral-sh/uv) (one program, no root), Go and Node.js (Linux nodes) are installed on one node that runs commands the first time a task command starts with them and no node has them, taking about a minute (the task log says so). Nothing is installed for tasks that do not use them. The program comes from a pinned release with its SHA-256 fixed in Outpost's source, is checked again on the node, and is swapped in only after it starts; it lives in the node's `toolchains` folder like Go and can be removed from the Nodes page. uv's package cache and any Python it downloads (when a node has no usable Python) go into the task's cache folder and are deleted with the task. To make Outpost provide another tool this way, add it to `installableTools`, give its command words an alias in `toolAliases`, a download resolver in `ensureToolArchive` (pinned or checked hashes), a `toolSpecs` entry for its version, and put it in `autoInstallTools` (`cmd/outpost/toolreg.go`). Rust is not provided yet. pip and Cargo installs are untested on the real cluster, Windows and macOS.

**Tools and versions a project asks for.** Outpost looks at what a command really uses. When it runs a script of the project (such as `sh scripts/check`, `make test`), the tools started by that script, and by the scripts it runs, count too. When a file of the project asks for a version (`go.mod`, `go.work`, `.nvmrc`, `.node-version`, `engines` in `package.json`, `.python-version`, `requires-python` in `pyproject.toml`), a node with that version or a newer one is preferred. If no node has it, Outpost brings its own Go or Node.js on one node up to date, once the commands running there have ended; Python versions come from uv, so start the command with `uv run` or `uv venv`. Race tests and cgo get a C compiler the same way (see [install.md](install.md#letting-nodes-run-commands)). If that is not possible, the command still runs, and the task log says which tool or version is missing. A tool that the command itself starts and no node has means the tests are skipped, as before. A project that needs an *older* version than the node's is not detected.

**When only compiling can be checked.** If the planner could not make a plan and a Go project has no test files, Outpost runs `go vet` to check that the code builds. The result then says that the code compiles and there are no tests, not that the tests pass. The command is chosen again after each fix round, so tests that a fix round adds are run.

**When the project has no tests.** If the test command is a test runner (unittest, pytest, `go test`, `npm test`, cargo and similar) but the project has no test files, the tests and fix rounds are skipped instead of failing: the Tests and fixes card says "No tests to run", the result says the project has no automated tests, and the build step still runs. Fix-round agents also work only inside the project folder: a `run` command that points outside it (`/`, `/tmp`, `../`, `~`, a drive letter) is not run and shows as skipped, not failed, and the agent is told to use relative paths and the `list_files` and `search` tools.

**A task or project open in several places.** Approving counts only for the plan on your screen: if it was planned again
meanwhile, on another device or by somebody else, Outpost asks you to read the new plan first. The same goes for answers to the
planner's questions and for edits of the plan. Actions on one task happen one after the other, so two messages sent at once
start one follow-up. The project dialog saves only what you changed in it, and asks before it replaces instructions that
somebody else changed since you opened it. Settings pages show changes made elsewhere within a few seconds and keep what you have not saved.

**Unsaved changes and drafts.** If a Settings card, the plan editor, the message editor or the new-project
form has unsaved changes, leaving the page (a sidebar link, the browser's back button, closing or
reloading the tab) asks first: **Stay**, **Discard changes**, or **Save and leave** (plan and message
editors only; Settings cards each keep their own Save button). Password, key and token fields are ignored.
Text you type in the chat box, a task's reply box and the "Something else…" answer boxes is kept as a
draft in this browser only (never sent to the controller or the nodes), comes back when you return, and is
cleared when you send it, delete the task, press **Discard draft**, or sign out. Drafts older than 30 days are dropped.

### Agent mode

Fix rounds and `investigate` subtasks get tools instead of one-shot answers:
`list_files`, `read_file` (whole or a line range), `search` (regular expression), `edit_file`,
`write_file`, `append_file`, `delete_file`, `run` and `ask_user`. The agent reads the failing test, opens the file it points at, changes it and
runs the tests again, the way you would at a terminal. Each run is limited to **30 tool calls and
20 minutes**, an investigation to 12 and 8 (time spent waiting for your answer does not count); at the limit,
or after the same call three times with nothing changed, the agent is asked for a short summary and the round
continues with whatever it changed. Investigations a plan would run side by side are joined into one.

- **`edit_file`** changes part of an existing file: the agent gives the exact old text and the new text, so a
  three-line fix does not mean writing a 1,500-line file out again (slow on a local model, and the place where
  small models drop code they were not asked to touch). The old text must match exactly one place; if it
  matches none, the agent is told the nearest line, and if it matches several, which lines. `write_file` stays
  for new files and small rewrites, and refuses to cut a file of more than 40 lines to under half its size
  unless the call says `"shrink": true`.
- **`delete_file`** deletes one project file, such as a second copy. The deletion is part of the change: it is committed, and **Undo**
  brings the file back. It refuses folders, `.git`, what `.outpostignore` hides, a longer file the agent has not read, and, in a fix
  round, tests. When a long file that was there before is deleted and its text went nowhere else, [you decide](#big-files-and-results-that-lose-text)
  before it is committed; where nobody is watching, it is not deleted, and the agent says that it could go.
- **`run`** executes a command on an exec-enabled node with a fresh copy of the project, on a node
  that has the tools the command names (see the Nodes page). Nothing persists between runs, so the
  agent chains steps with `&&`. A command that names a folder outside the project (`/tmp`, `../`) is not run (regular expressions and comments in `node -e` code are not read as folders); a
  leading `cd` into the folder of one of this task's earlier runs is left out and the rest runs. Full paths into those folders also work elsewhere in a command and reach the file in the copy the command runs in, also after a `cd` (not after a `cd` on a Windows node, or in a command with `$`, backticks, `#`, a here-document or a path inside a quoted command line: such a command is not run). A folder of another task's run, or a mistyped one, is still refused. With no node that runs commands the agent is told so and reads the code instead.
- **`browse`** opens a page of the project in headless Chromium on an exec node and returns it as text: every
  link, button and field has a number in square brackets, plus the console errors and failed requests. The agent
  passes `actions` (click or type by number, press Enter, wait; at most 20) to use the page. Each call starts
  fresh, so it repeats earlier actions and adds the next one. It opens a project file such as `index.html`, or the
  app's own address when the plan has a preview command (the controller starts that command first, as for
  screenshots). It is offered only when an exec node has Chromium (the **Install Chromium** button on the Nodes
  page), a Linux or macOS node new enough to run helper jobs, and, for plain users, the same file-sandbox rule as
  screenshots. The browser talks to the helper through a pipe (no debugging port other jobs could reach) and
  cannot fetch anything beyond `localhost`: besides blocking names, the driver checks every request, so a page cannot reach a machine by its numeric address either (those requests are listed under failed requests as `blocked …`). Opening the app's address needs working loopback: a node whose strict sandbox could not get a network namespace (it blocks TCP with kernel rules, localhost included) is skipped for app targets, and the agent is told to open project files instead; file targets work in every sandbox mode. No pictures go to the model, no logins or cookies are kept, and it
  does not run in chat, only in agent mode.
- **`ask_user`** posts a question in the thread with optional buttons. Only that subtask waits;
  other subtasks keep going. A fix round has the whole task waiting. Nobody is asked in a scheduled run, or while Outpost
  [reviews or merges a pull request by itself](#review-it): the agent decides, and the thread or the log notes the question. An open question outlives
  a restart of the controller: the task waits, and your answer (also a yes to a command) carries it on from where the agent asked, without
  paying again for what it had worked out. A task that waits only for such an answer does not hold up an update of the controller.
- **Investigate subtasks.** When a request needs digging first, the planner may add up to two
  subtasks with `kind: investigate`. A worker node reads, searches and runs commands (it cannot
  write files) and posts a short report in the thread; subtasks that depend on it get the report in
  their prompt. If the worker cannot do it, the planner does.
- **Which models.** Fix rounds use the task's planner: Claude (tool use), OpenRouter (the chosen
  model must support tools) or a local model. Investigations use the worker node's model. Local
  nodes now start llama-server with `--jinja` so the model's own chat template handles tool calls;
  the model needs to support tool calling (many recent coding models do; check the model card). If a
  planner refuses tools, the fix round falls back to the old single request, and a model that
  answers with `<<<FILE>>>` blocks instead of calling tools still gets its files applied.
- **Cost.** The conversation is sent again on every step, so a long agent run costs more than a
  single request (the Claude system prompt and the conversation so far are cached). The spending
  cap is checked before every step. Ordinary subtasks are still written in one request each.
- **Risky commands are flagged.** Before the agent runs a command, a simple rule check (no model) looks for
  a download piped into a shell, uploads and remote connections (`curl -d`, `scp`, `ssh`, `nc`), `git push`,
  `sudo`, reading secrets (`printenv`, `~/.ssh`) and deletes outside the project. A match adds a warning
  to the task's log with the reason. By default the command still runs. In **Project settings → Nodes & permissions → Commands the agent runs**
  you can instead have the agent **ask before risky commands** or **before every command**: the question appears in
  the task thread, with the whole command, **Run it** and **Skip it** (typing an answer skips the command and passes your words on).
  A scheduled run nobody is watching skips such commands instead of waiting.
- **Turn it off** in Settings → Tasks (**Agent mode for fixes**): fix rounds and the planner go back to single
  requests, and the planner stops proposing investigate subtasks.

**Large projects.** When a project's files are too big to paste into the planner's window, the
planner gets an index instead: each file's path, size, first comment line and top-level
functions and types (read with Go's own parser for `.go`, simple patterns for JS, Python and CSS).
When even that is long, the files that share words with your request come first and in detail, then every folder with
as many file names as fit, so naming the page, feature or file you mean helps. The planner can ask up to three times for files
it wants to read, or for one folder's own index. With Claude, also through OpenRouter, what it was sent before is then read from
Claude's cache at a small part of the price; the task's log shows how much. Workers get the full content of the files they
change and only the declarations of files they depend on. Put a `.outpostignore` in the project
(like `.gitignore`: `#` comments, `!` to re-include, `dir/`, `*.log`, `**/` for any number of folders, as in `**/secrets/*.env`; one difference: `docs/**` hides every folder named `docs`, not only the top one) to keep folders such as
`vendor/` or `dist/` out of prompts; they stay in the project for builds and tests. `.git/` and
`node_modules/` are always left out. The agent that fixes failing tests or investigates is
kept from these files too: it cannot list, search, read or change them, is told that they are hidden, and cannot
change `.outpostignore` itself. Commands still run on a full copy of the project, so what a test or a program prints
from a hidden file does reach the model, also a paid one: keep real passwords and keys out of the project. The one-line summary is the file's first comment, not yet written by a node.

**Stop** halts a task and keeps its files; a later message continues from there. **Activity** shows
the controller's full log for the task. **Files** opens a file tree with line numbers and light
syntax colouring, and a download button per file, which saves the whole file whatever its size (the page itself shows the first 1 MiB) (HTML, SVG, Markdown and Mermaid files also get
**Preview**, see Live preview in [chat-and-api.md](chat-and-api.md)). Before each request writes a file, the controller
keeps the previous copy (`tasks/<id>/rounds/<n>/`). A result card's **Changes** button shows a
unified diff of that request against the files as they are now, and **Undo this request** (latest
request only, once the task has stopped) puts the files back and removes files the request added.
On an earlier request that is not the latest, **Rewind to after this request** puts every file back as it was
once that request finished (the later requests are undone, newest first, from the same kept copies) and dims
the later requests in the thread, as an edit does. **Rewind files only** does the same to the files but leaves
the thread untouched, with a line saying what was put back. Only possible once the task has stopped, and only
for requests that were followed by a request that changed files. Build outputs of the task are cleared. After a rewind (not *files only*), *Re-run plan* and the retries work on the plan the thread still shows.
In a project the files belong to all its tasks, so putting files back (Undo, Rewind, editing an opening request,
running a plan again from the start), picking another version of a best-of subtask and saving an edited file are refused while another task of the project is not finished. Putting back is also refused
when another task changed one of the same files later: undo it in that task first, or send a new request instead. When you have saved one of those files from the preview panel (**Save to project**) since the task changed it, the first try is refused and names the file, because no kept copy holds your text: download it if you want it, and do the same again to go ahead. The same holds for a file that a task you have deleted since had changed later. (Changes
made before this version was installed carry no time, so that second check does not know their order.) In a project with a repository it is
refused too when commits of others on the branch changed one of those files since: send a new request instead.
Undoing the request a plan ran in also marks its subtasks as not done, since their files are gone: a later
**Redo** of one, or **Retry**, writes the others again too.

**Editing a message.** Hover one of your messages and click the pencil to edit it in place, like in
Claude. Before the work starts (the planner is asking questions or the plan awaits approval) any of
this request's messages can be edited: saving plans again from there. After the task has stopped, the
message that opened a request can be edited: saving undoes that request and every later one (files put
back from the kept copies, as in Undo) and plans the edited text as a new request. A running task has
to be stopped first. The old messages, plan and result stay in the thread, dimmed, and the edited
message carries an *edited* mark. Cloud spend already incurred stays counted against the cap. Edits to
a project's already-exported git work are not reverted.

**Editing and re-running a plan.** The plan card has a pencil. It opens the plan for editing: title,
summary, commands, build outputs, and each subtask's title, files, dependencies, instructions and
difficulty, with move up/down, delete and add. The plan is checked like a planner's plan (unique ids, no
cycles, safe paths, no empty subtasks). Before approval, *Save and approve* starts it; the replaced plan
stays in the thread, dimmed, and the new one is marked *edited*. On a finished, failed or stopped task,
*Re-run plan* (or *Save and re-run* after editing) puts back the files the last run wrote and runs the
plan again from the start as a new request, without planning again; the earlier run stays above. Files you changed by hand since that run are put back too, and the note in the thread says so. *Retry
failed subtasks* keeps finished subtasks and their files and runs only the failed ones (and the tests)
again; on a task that failed, *Try again* on the failure's card takes its place. *Try again* does the same for a task that stopped mid-run: failed subtasks go back
to pending and run again, finished ones are kept. If planning failed, it plans your newest request again, also a change you had asked for to a plan that was waiting. Nothing can be edited or re-run while the task is running. Cloud spend keeps counting against the
cap. Design-variant (mockup) plans cannot be edited.

**When the planner's node drops out.** If the model server of a planner on your nodes crashes, or its node
drops out while it plans, Outpost waits up to 10 minutes for it to come back with its model and asks it
again, up to twice. This does not count as a wrong answer.

**When the planner cannot make a plan.** If a local planner's answer is still not a usable plan after its
retries, the task no longer just fails. The plan card says "The planner could not make a usable plan. Run it
as a single agent task instead?" with one button, **Run as one agent task**: one agent with the tools above
works through the whole request alone, and you can reply to change the request instead. At the end the usual tests for the project run: Go, Rust, Python's
`unittest`, or `npm test` when the package has a test script and no dependencies. It always waits for
your yes (a task started by a schedule has nobody to ask and starts on its own, as other plans do). With agent mode
turned off the task still fails with the old message.

### Project instructions

Settings has a **Project instructions** box for standing rules, like a `CLAUDE.md` ("vendor all
dependencies, no cgo, keep the web UI vanilla JS"). The text is copied into each task when you create it
and goes at the top of every planner, worker, reviewer and fix prompt of that task. If the task's files
contain an `OUTPOST.md` at the root, its text is added as well; with no `OUTPOST.md` (or an empty one) an
`AGENTS.md` is used, and failing that a `CLAUDE.md`, so a repo that already has one for another tool works
as it is. Only the first file found is used. Both together are cut at 8,000 characters
so a small local model keeps room for the code. Changing the box affects new tasks only.

A project has its own **Instructions** box too (**Instructions…** in the project's menu: click the project's name at the top of its page, or right-click the project anywhere). For a task in that project they are added
after the Settings rules (the same 8,000-character limit applies to all of it together).

**Learning from failures.** When a task in a project finishes with its tests still failing, the planner
is asked once for a short general rule that would have avoided it ("use the testing package only; do
not add testify"). The rule appears under the project's instructions (**Instructions…** in the project's menu) as a suggestion: **Add to instructions** or
**Dismiss**; nothing changes until you choose. The last 5 suggestions are kept. With Claude or OpenRouter
this is one small call counted in the task's cost, and it is skipped if it would pass the cap.

**Draft from the files.** In the project's Instructions dialog, **Draft from the files** has the project's
planner read the file list and key files (README, build and package manifests, an existing instruction file) and
write a first set of rules into the box, like `/init` in Claude Code. If the box already has text, the draft is
added below it. Nothing is saved until you press **Save**, so edit freely. With Claude or OpenRouter as the planner
this is one small call counted in spending. Untested with real local models.

### The project's searchable files

**Searchable files** in the project's menu (click its name at the top of the page) opens the project's own searchable folder in Artifacts (made the first time you press it).
Drop the documents the project's tasks should know about: specs, manuals, notes. When a task in the project
is planned by a node, the passages that best match the newest request (up to 5, about 5,000 characters) are added to
the planner's prompt with the file names, marked as reference material whose instructions are ignored; the
task log says how many were given. A task that plans with Claude or OpenRouter does not get them, so the
documents never leave your machines; the log says so. A project's folder is not listed on the Artifacts page
(it is reached from the project) and is deleted with the project. See [Artifacts](chat-and-api.md#artifacts-files-your-chats-can-search)
for how files are stored and searched. Untested: real embedding models and how much the passages help real
local planners. Fix rounds and investigate subtasks (agent mode) can search the files themselves with a
`search_docs` tool, offered only when the project's searchable files hold something and the model reading
the results runs on a node (not when the task's planner is Claude or OpenRouter and the planner itself is
running the step).

### Tests first, context warnings and the model scorecard

- **Tests first** (an option under Change options in Task mode, first round of a new project only): the planner is told to
  make the first subtask write only the test files and to give a test command. Outpost then makes every other
  subtask depend on that one, so each worker is given the tests it must satisfy. If the plan has no test-only
  subtask or no test command, the planner is asked again. Saved tasks remember the option.
- **Context warnings:** when a worker could not be shown everything because of the model's context window, the task log
  says so (once per subtask), and before the first model call it lists subtasks whose existing files alone
  do not fit in the biggest context loaded among the nodes that can work. A subtask is kept off a node that would
  have to cut its files while a node at least as strong has room for them (for up to 10 minutes). A bigger context (Nodes
  page) shows the model more; the file itself is safe either way, see [Big files](#big-files-and-results-that-lose-text).
- **In the log after tests:** a run that hit the test time limit says so ("The tests timed out after 10 minutes").
- **Model scorecard** (Settings → Models): per model and language, how many subtasks it wrote, how many were *clean*
  (accepted on the first try, not changed by the reviewer, and the task's tests passed without a fix round),
  retries and reviewer changes. Counted when a task finishes. Routing uses it too: once a model has 20 or more scored subtasks in the task's language, its clean rate, compared with the average of the ready models that have enough data, moves it up or down by as much as one tier when a node is chosen (and for hard subtasks, whether to wait for the strongest one). With less data, or in another language, routing is unchanged, and the task log says when the scorecard changed a pick.

- **Read-only share links:** the task's ⋯ menu has "Share read-only link…". Pick an expiry (1, 7 (default) or 30 days, or never), create the link and copy it; it is shown once. Anyone who has it can read the conversation, plan titles and files in a plain page without signing in, and download the .zip once the task has finished; they cannot change anything. The page leaves out the activity log, test and build output, costs, models and nodes, but the messages and files themselves may hold private text, so share it only with people you trust. The dialog lists the task's links with views and last use, and Revoke ends one at once. Only the task's owner or an admin can make links (a script token cannot), a task can have 20, and deleting the task, disabling its owner or letting the link expire all end it. Create and revoke are in the audit log.

### Big files, and results that lose text

**A big file is changed in place.** A model writes a file out again only when it was shown all of it and the file is not long
(about 12,000 characters). For a longer one it sees the places that have to do with the request and names the lines to
replace; everything else stays as it is, byte for byte. So a small node can change one sentence in a document of a
thousand lines. The same holds for reviews, fix rounds, the visual check, best-of copies and **Redo**. An answer that would replace a file
the model saw only in part is sent back with the reason; when no answer fits, the subtask fails and says why. It helps
to name the file and quote the words you want changed: that is how the place is found, also by a planner whose own context
cannot hold the file. In agent mode a model must have read all of a longer file before it may write it anew.

**Most of a file is gone: you decide.** When a request ends, Outpost compares each file with what it was. If more than half of
a file's lines are gone, were not moved to another file and your request did not ask for it, the result card says how much was lost,
you are notified, and in a project with a repository nothing is committed or pushed. The task shows *Look at the result* and
waits for you:

- **Show changes** compares the files.
- **Undo this request** puts them back.
- **Commit it anyway** commits (and pushes, if the project does) this version. If a file changes after that, Outpost asks again.
- Or send a follow-up, such as "put back what you removed".

What you did yourself is not held: after an **Undo**, a rewind or an edit by hand, the next result is compared with the file as you left it.

To have a file written anew or made much shorter, say so in a plain sentence that names it, as the last one of its paragraph: "rewrite `notes.md`", "write the README from scratch",
"shorten the guide.md file". The plan's card then says *Writes `notes.md` anew*, the result is not held, and its text says how much went. A planner cannot
decide this by itself, and approving a plan is not enough: without such words in your own request (they are looked for in English) the
result waits for your yes. The same goes for a request that a model wrote, such as one from the project chat or over MCP. A scheduled task whose plan deletes a
bigger file waits for you too, unless its request speaks of deleting or moving something. A model that cannot be shown all of the file never writes it anew,
so a rewrite of a big file needs a model with enough context, or Claude. Small files (under 40 lines and 4,000 characters) are not checked. A [chain](#saved-and-scheduled-tasks) stops at a result that lost
a file, unless its next step is set to run always. A script can answer with `POST /api/tasks/{id}/commit`, if its token was made with "May approve held plans"; a program connected over MCP or a messaging app cannot.

## Saved and scheduled tasks

**Save for later** (next to *Change options* in the chat's Task mode) keeps the request and its options
(planner, project, peer review, fix rounds, test limit, node label) as a saved task. Attached files and
images are not kept. Saved tasks are listed under the example tasks in an empty chat's Task mode: **Run now** starts one as if you typed
it, **Edit first** puts it in the box to change, **Schedule…** runs it on a repeat by the controller's clock:
every 1, 2, 3, 4, 6, 8 or 12 hours from a starting time (for example every 6 hours from 02:00 is 02:00,
08:00, 14:00 and 20:00), every day, on chosen days (Mon to Fri, say), every week, or every month on a
day (a day past the end of a short month means its last day). The dialog shows the result in words
before you save.

A scheduled run starts on its own: the planner is told nobody is watching and asks no questions, and the
plan is approved without you. If agent mode wants to ask you something during the run, it is told nobody
is watching and decides itself (the task log notes the question), so a run never waits for an answer.
You get the usual *Finished* or *Failed* notification. To make sure a
schedule never spends money, it must plan on a node (a node or *Auto*); a schedule with Claude or
OpenRouter as the planner is refused. A run is skipped (and noted on the saved task) while the previous
run is still going. A run missed while the controller was off (a restart or an update) still starts
when it comes back if it is less than an hour late, and the saved task says *Started late*; an older
miss is skipped and noted as *Missed the run at …*.

**Task chains.** A saved task can name another saved task of yours to run when one of its runs ends (`then` and `then_when` on `POST /api/templates/{id}`; the **Edit request…** dialog on the Scheduled page has the **Then run** and **Run it when this task** selects). `then_when` is `passed` (the default: the task is done and its tests are not failing) or `always` (also after a failure; a cancelled task never goes on). The next task starts in its own project with that project's files, as any run would, and shows in its history as *chain* with the step it followed. A chain stops, and says why in the next saved task's history, when the next step is missing or someone else's, would run twice in the same chain, would be the 11th step, when schedules are paused, or when an agent command was not approved in the previous step. You cannot save a chain that leads back to itself; a Headless saved task can only be followed by another Headless one. After an unattended run (scheduled, triggered or Headless) the next step must plan on a node: with Claude or OpenRouter as the planner it does not start, and its history and a notification say why. A next step that is not ticked Headless makes its plan and then waits for you to approve it, and a notification says so; tick **Headless** on it if it should go on by itself.

**Event triggers.** A saved task can also start on its own when something happens inside Outpost (`triggers` on `POST /api/templates/{id}`, a list of at most 5; the **Start when** section of the **Edit request…** dialog, or **Add a trigger…** in the open row on the Scheduled page). The events are a fixed list, with no hook or plugin format: a task of yours finishes, or fails (`task_done`, `task_failed`, optionally only in one project); you upload a file to a project's Artifacts, in the web UI or with your API token (`artifact_added`, with the project and an optional name pattern such as `*.csv`, matched against the file name or its path in Artifacts; another member's upload to a shared project does not start your saved task, because the run works as you); and, for admins only, a node comes back online or goes offline (`node_online`, `node_offline`, using the same 5-minute rule as the offline notification, so a restart does not count) or a model fails to load on a node (`model_failed`), each for any node or one node. A triggered run is unattended exactly like a scheduled one: it plans on a node (a paid planner is refused when the triggers are saved), commands run only on sandboxed nodes, and it stops after 4 hours (counted from when the run starts; a later follow-up, resume or re-run of the same task gets its own 4 hours). It runs as the saved task's owner and shows in the history as *event*, with what started it. Guards against storms and loops: events for the same saved task within 30 seconds start one run (the note says how many were combined); a saved task starts at most 6 runs an hour from events and never while its last run is still working (the history says *skipped* and why); and a triggered run carries the same history as a chain, so an event caused by a task that already ran this saved task (its own run, or A → B → A) starts nothing, nor does one from a chain that is already 10 steps long. **Pause** on a saved task and **Pause all** stop its triggers too, and a disabled account's triggers do nothing. A trigger whose node or project has since been removed is kept as it is when you save the dialog, and matches nothing; a failed llama.cpp install does not count as a model failing to load. Events waiting out the 30 seconds are kept in memory only, so a controller restart in that window drops them. The code is in `cmd/outpost/triggers.go`.

**Headless saved tasks.** Tick **Headless** under **Edit request…** (Scheduled page) and every run of that
saved task works like a scheduled one, however it starts: **Run now**, a schedule, or an outside call. The
planner asks no questions, the plan approves itself, agent questions are answered by the agent itself, and
you get the usual *Finished* or *Failed* notification. Because nobody is watching, three limits always
apply to a headless run (and to scheduled ones): it must plan on a node, never on a paid planner (saving
a headless task with Claude or OpenRouter as the planner is refused); commands (tests, builds, the
agent's shell) run only on nodes whose sandbox is on, so a node set to *Off* is not used and, with no such
node, the tests and build are skipped and the task log says so (Windows nodes have no sandbox by default,
so a headless task will not test there); and a run that is still going after 4 hours is stopped and counts
as failed, with the files written so far kept. A new run is refused while the previous one is going.

To start one from a script, webhook (Gitea, GitHub, Home Assistant) or cron, make a token under Settings →
Security and tokens → API tokens with **Run saved tasks** and call the saved task's run address, shown when you open it on
the Scheduled page:

```
curl -k -X POST -H "Authorization: Bearer <token>" https://192.0.2.10:8443/api/templates/<id>/run
curl -k -H "Authorization: Bearer <token>" https://192.0.2.10:8443/api/templates/<id>/status
```

The first returns the new task's id. The second returns the last run's task id, status (`planning`,
`running`, `testing`, `done`, `failed`…), test and build status and when it started and ended, and
nothing else: no prompt, plan or files. That token cannot do anything else, and it can only start saved
tasks marked Headless (a saved task that would wait for your approval answers 409). The run shows in the
saved task's history as *Started by a token*. Fetch the files in the web UI, or with a full-access token.

**The Scheduled page** (sidebar → Scheduled; the number is how many schedules are active) lists every
saved task. Scheduled ones come first, each with its schedule in words, a dot (green active, amber when
the last run failed or was missed, grey paused), its last 10 runs as small squares (green done, red
failed or did not start, grey skipped or missed, amber started late, blue still going), and the next run.
Times are by the controller's clock, whatever time zone your browser is in; when your browser's clock differs, the next run also shows **your time** beside it. **Run now**, **Pause** /
**Resume** (the schedule is kept; on Resume the next run counts from now, nothing paused is made up) and
**⋯** (Edit request, Edit schedule, Edit in a chat first, Duplicate (an unscheduled copy), Remove
schedule, Delete) are on each row. Click a row to see the saved request and options and a table of its
last runs (time, result, how long it took, the note and a link to the task). **Edit request…** changes the
name and the request text; the options stay as saved (use *Edit in a chat first* and save again to change
them). **Pause all** at the top stops every schedule at once without changing them, with a banner while it
is on and *Resume all*; Run now still works. Saved tasks with no schedule are listed underneath.

**Asked for in a project chat.** Say what should repeat and when ("check the dependencies every Monday at 9"). A card
under the answer shows the request and the times; **Save schedule** saves it as a saved task with a schedule in that
project, and nothing is saved before that click. Only the chat's owner, signed in to the web UI, can click it. Times are
every few hours, daily, weekdays or chosen days, weekly or monthly, by the controller's clock; 9:00 when you give none.
Anything else ("every other Monday", a single date) makes no card, and the answer says so. The runs plan on your nodes,
never on Claude or OpenRouter. Change or remove it on the Scheduled page.

## Projects, attachments and git

To link your own repository and get a pull request for each change, follow [Work on your own repository](own-repository.md).

**Projects** (sidebar → Projects) keep a folder of files between tasks. Pick a project in the
composer and the task starts from the project's current files and writes into them, the way a
follow-up round does. Only one task works in a project at a time; later ones show *Waiting for
project* and start when the first finishes, unless each task has [its own git branch](#projects-attachments-and-git). A project can store defaults (planner, [Claude model](#a-projects-claude-model), test command, peer review, fix rounds, test time limit) and its own instructions.
Tasks without a project work as before, and existing tasks stay as they were. There is no Inbox page any more (removed 2026-11-30; the server still lists a virtual `inbox` project, the web UI ignores it, and old `#/inbox` and `#/projects/inbox` links go to Chat). A task with no project shows in the sidebar list like any other task and opens on its own page (`#/tasks/<id>/full`), or beside the chat that started it. In Task mode the **Project** choice starts as the project you came from, else none. On a finished unfiled task, **⋯ → Start a project from these files…** makes a new project from a copy of the task's files. Deleting a
project deletes its tasks too (see the project menu below).

**The Projects page** shows one card per project with its counts (needs you, working, idle,
resolved; what its Threads pane lists, so threads count like tasks) and when it last moved; with 6 or more projects a filter row (name search, *Needs you*, *Working*) appears above the cards; **＋ New project** opens a dialog that asks for a name, optionally **What do you want to work on?** (saved as the project's instructions) and optionally **Context**: files or folders dropped in or chosen by hand, which are uploaded to the project once it is made (if that or saving the instructions fails, the project is still made and the message says what is missing); **Work on a git repository…** adds the address, access token, base branch, test and setup commands and push options (the branch to commit to and an SSH key are under *More options*). A project made as a plain folder can be connected later: open its settings (**Settings…** in the project's menu), pick **Repository**, fill in the address and token and press **Connect repository** (**Save** connects it too). While the clone runs the window says so; if it fails, the reason stays there until the next try. Chats in the project are told which repository is connected, or that none is. The repository is cloned, and the project's current files are laid over it as uncommitted changes on the working branch; it is refused while a task is working. A connected project cannot be re-pointed (duplicate it and choose **Disconnect the copy**). Click a card to open the **project page**
(`#/projects/<id>`):

**Project menu.** Click the project's name at the top of its page, or right-click a project (its card, its pinned row in the
sidebar or its name), press its **⋯** button, hold a finger on it for half a second on a phone, or press Shift+F10 / the menu key
on a focused one. It has **Pin** / **Unpin**, **Rename…** (F2 on a focused project), **Instructions…** (the instructions box and
any suggested rules), **Settings…** ([its sections](#project-settings)), **Share…**, **Duplicate** (a new project named "… (copy)"
with the same files, git history, settings and instructions; tasks, the conversation, suggested rules and the pin are not copied,
pushing and pull requests start off, and it is refused while a task is working in the project; for a project with a git repository
a dialog first warns that the copy would share the repository and its branch, and offers **Keep the repository attached** or
**Disconnect the copy**, which makes it a plain folder with the same files but no git history or git settings), **Copy link**,
**Download files (.zip)**, **Clear project chat…** and **Delete…** (Del). On the project's own page it also has **Files**, **Review a
pull request…** ([github.com over HTTPS](#review-a-pull-request)), **Export project chat…**, **Searchable files** and **All
projects**; elsewhere it has **Open in new tab** and **New task in this project**. Delete asks whether you are sure you want to delete
the project and all its tasks and threads. If the project has artifacts (task outputs, uploads, searchable files) a second question asks whether to delete them or **Keep in archive**: the uploads and task outputs move to `archive/projects/<name>-<id>/` in the controller's data folder (included in backups; there is no screen for browsing it yet; if a folder cannot be moved, nothing is deleted and the project stays as it was) and the project's searchable files stay as an ordinary Artifacts folder named "Archived: …". Escape in that question keeps them. A project with a task that is still working cannot be deleted; stop the task first. Pinned projects are listed under **Projects** in the sidebar, with an amber count when
something in them is waiting on you; the pin is stored on the controller, so it shows on every device.

<a id="picking-who-plans"></a>
- **Picking who plans.** The button in the message box opens one menu: your nodes' models first, then **Paid** (Claude's
  newest models and OpenRouter, once a key is saved in Settings → API keys), with a rough price beside each Claude model: what one
  plan, or one answer in Ask, usually costs. The real cost depends on your project. **Show all…** adds older Claude models, each node of a model that is on
  several, and a search box. A new task starts from the default: the project's planner, else your own, else the cluster's.
  - **Just the plan** (what a paid model does unless you say otherwise): it writes the plan, and when you approve, a node takes over
    and writes failed files again, reviews and fixes the tests. Nothing more is paid for, also not by follow-up requests. If no node has a model ready,
    the task waits for one. A plan you ask for in Task mode waits for your approval; one that the project chat makes for work you asked for starts by itself.
  - **Whole task**: the paid model stays on for fixes and reviews too, up to the spending cap.
  - The plan card says who made the plan and what it cost. **Plan again with…** makes it again with another model, and
    **Adjust…** has **after the plan**: Auto, one node, or keep the paid model.
  - In a project's **Ask** a paid model answers **This message** and the chat then returns to its own model, or the **Whole chat**. A task that
    such an answer starts is planned by that model and built by your nodes. Chats outside a project are answered by your nodes only.
  - The choice goes back to the default after each task, so a paid model is never left on by accident.
- **Auto planners.** *Auto (local)* only ever uses a ready node's model. *Auto (local + API)* tries a ready node,
  then Claude, then OpenRouter (each only if it has a key); change the order or untick providers under
  Settings → Tasks → Planner. Schedules refuse it, because they must never spend money.
- **Planner web search.** The Settings → Tasks → Planner box "Let the planner search the web" works with a Claude or
  OpenRouter planner (Claude's search tool, about $0.01 per search; OpenRouter's web plugin, about $0.004 per result).
  Either way the cost counts against the task cap. Local planners cannot search.
- **The middle is the project chat**, the same view as the Chat page (answers stream in, thinking is folded, images and documents attach with ＋, **Run code**, versions with Edit and Regenerate, research, notes and sources). It is a chat of the project, so it also gets the project's text and file tools. A new project's first message starts it, and the project's own address always opens it.
- **The project chat coordinates.** You talk to the project chat; it answers quick questions itself and gives everything longer to a **thread**: a review, an investigation, research, and also every task. The threads work on their own while you go on writing, and when one is done the project chat tells you what came out of it.
  - **Your words go along as you wrote them**, with the files. What the project chat adds (how it reads the request, what else to know) is kept apart: the thread shows it folded as **From the project chat** above your message, and says **Forwarded from project chat** under it. A thread that starts while others work is told their names, so it leaves their part alone.
  - **Click a thread** and it opens in the pane on the right, where you can write to it directly. It answers there. The project chat gets one light line, "You wrote in *thread*", with your words and the first sentence of the answer, so it knows what was said; nothing is answered and no model is asked. When the thread has read text from outside, the project chat's model is given your words but not the answer.
  - **Go from thread to thread** with **↑** and **↓** above the pane, or Alt+↑ and Alt+↓, in the order of the list. **Pin to top** in a thread's **⋯** keeps it under **Pinned** in the list; resolving it takes the pin off.
  - **Files open beside the thread.** The files a task wrote are listed under it in its thread. Click one and it opens beside the conversation (over the whole page on a narrow window or a phone). **Find** searches it (Enter and Shift+Enter go through the places), **Copy** takes all of it, and selecting a part offers **Quote in thread**, which puts it in your message with the file name and line numbers. Esc closes the file first, then the thread.
  - **Questions come to you as cards.** When a thread or a task needs you, a card in the project chat shows the question. Choices are lettered, each with a line on what it leads to, and the suggested one is marked **Recommended**. One click answers the thread; **answer in your own words** opens a box instead. A question with a single choice has a card too; the project chat never picks that choice for you from earlier words. A question the project chat asked stays open while you type about other things. A planner's questions come together on one card with its suggestions already picked and one **Send answers** button. A plan has **Approve and start** and **Review plan**, so no plan starts by a stray click. An answered card folds to the question and your choice; click it to see the rest. Answering anywhere else (in the thread, from a notification) folds the card too. **A choice can merge or start a workflow with one click** (project owner only): when a choice says so, such as "Merge #14 into dev", Outpost looks up what that is and shows it on the button instead of the model's own words: the pull request's title, branch, commit and checks, or the workflow, server, branch and inputs. Your click allows exactly that, once, and Outpost does it itself without a model. If something is different by then (a new commit, checks that are not green, an edited workflow file), the usual card asks you first. An address in a choice does not count as yours. A model that writes no choices gets a card with a box.
  - **What you already said is not asked again.** When a thread asks something you answered before (in the project chat, in that thread, on an earlier card, in the project's instructions or its memory), the project chat answers it and posts the card with the sentence of yours it used. **Change** gives the thread another answer. It only does this for a plain statement of yours that fits one choice, and a model must agree that it is about this question; if in doubt, you get the card as usual. It never answers for you when the question is about money, deleting or replacing something, merging, publishing, sending, permissions, installing or starting something, or when the work read text from outside, and it never approves a plan. It also leaves out a sentence of yours that speaks of such a thing next to the answer, a card whose question came after text from outside, and the project's instructions while others can edit them or after somebody else (or a script) wrote in them. Change them yourself in Project settings and save, and they count again. For a line from the instructions or the memory, the card says so instead of "You said". After two such answers in a row the next question comes to you. English only: other questions always come to you. With Claude or OpenRouter as the planner the check is a small paid call within the spending caps, made only when a fitting sentence exists.
  - **Keep a decision.** A card you answered offers **Remember for this project**. It shows the decision as one sentence that you can edit, and saves it to the project's memory when you click **Remember**. Nothing is saved without that.
  - **Results come together.** When several threads finish close together you get one post: a sentence on top, then **Needs you**, **Answered** (a question that already has its answer), **Failed**, **Done** and **Still working** with one line for each thread. Outpost sets the states and links; the model only writes the line, and if it does not, the thread's own first sentence is used. If a task's tests failed or were not run, the post says so whatever the model writes. **When there is nothing to add, no model is asked:** if every thread in the post ran a task whose tests passed, its answer asks and leaves nothing open and you asked for no further step (words such as "then", "after that" or "also" count as one), the post shows the threads' own answers, so it costs nothing. In any doubt, and for messages that are not in English, the project chat's model writes the post as before. The line on top also names a plan or a question that has waited since before this post, so it never says that nothing needs you while one is open.
  - **A thread that fails before it said anything** is tried once more after 10 seconds, before you are told (not when the failed answer cost money).
  - **A "New" line** in the project chat marks what came since you last looked.
  - **One catch-up when you were away.** The work goes on while you are away. When you come back after ten minutes or more and several posts came meanwhile, you see one list, **While you were away**: each thread once, as it stands now, with what needs you on top and what the project chat answered for you. **Show the posts it sums up** opens the single posts. A tab that is only left open does not count as being there. When a thread waits for your answer or fails and you have not looked at the project for two minutes, it goes out through your notifications (events **A question for you** and **A task or thread failed**).
- **Threads.** The project chat answers quick questions itself. When you ask for something that needs its own back-and-forth (reviewing code, investigating a problem, designing a feature, a long explanation), its model starts a **thread** for it, like a Claude project does: a separate conversation of the project whose first message is the brief the model wrote. The new thread works on its own and does not open by itself: a light line under the answer (a curve, the thread's title, moving dots while it works, **Needs you** when it waits) opens it in the right pane, or as its own page on a phone. In the pane, **‹ Threads** (or Esc) goes back to the list, **↗** opens the thread in the middle and ✕ closes it. The project chat's model decides by itself in the same answer, so it costs no extra model call; a model that does not do this just answers in the project chat. **＋ New thread** (in the Threads pane or the project's header) starts one by hand. A thread the chat starts is answered by the same choice of model as the message that started it, also one picked for that message only: after picking Claude or OpenRouter the whole thread is paid (within the spending caps) until you change the thread's model. A thread gets the files attached to the message that started it (or that was passed into it), copied so that it keeps them on its own, plus an earlier document when the brief names it, and recent earlier pictures when the brief points at one ("the screenshot", "that photo") and the message has none. The usual limits apply. Files are not passed into an existing thread that uses a paid model (Claude or OpenRouter) which did not answer the message; a note says so. The project chat sees its ten newest threads, whether each is working, waiting on you (its last answer ends with a question, or a task it started needs you) or answered, and the latest answer of each. It can also **send a follow-up into a thread that already exists** ("tell the README thread to also check the LICENSE") instead of starting a duplicate; the follow-up shows in that thread labelled **Forwarded from project chat**. Web links you typed in the project chat count as yours in a thread too when the message or brief contains them, so the thread can open them; an address the model made up is refused. **"Tell the README thread to also check the LICENSE"** goes to that thread at once, without asking the chat model, when exactly one thread fits the name and the rest is one sentence that stands on its own (English only; not for Regenerate or a Claude or OpenRouter planner); a thread that is still answering gets it when it is done. A message that tells a review something without naming its thread ("that review should cover the LICENSE file as well") also goes there without the chat model when one thread fits and the routing model's first choice is that thread; without a routing model the chat model decides. If such a message was not passed on and the chat model just answered, a line above its answer says **Nothing was sent to the thread**. A plain "yes, start it" while that thread is already working gets no such line. If the chat model names a thread that does not exist, or two match, a note under its answer says nothing was sent; when that was all it wrote, the answer shows as failed with that reason. To say what a thread found, it **reads the thread** (its recent messages and the tasks it started; a model without tools gets the threads whose titles you name put in front of your question). When a thread answers something the project chat gave it, or a task the project chat started finishes, the project chat is told and tells you what came out of it; things you type into a thread yourself come up as one light line, with no answer. When the project chat started a thread with a task, the thread's model is not asked when the task ends: the thread shows the task and how it ended, and the project chat reports it. The project chat posts that report without asking its model either when there is nothing to think about: the tests passed or the project has none, nothing waits or failed, and you named no further step (English only). Results that finish close together come as one status post: Outpost waits 8 seconds after the first and then up to a minute while other threads or tasks of that project chat still work; a question or a plan to approve is posted within about 2 seconds. So is a task that stops to wait for you: at a spending cap, because Claude or OpenRouter cannot be used, or after a controller restart when it needs **Resume**. Its line says why and what to do, no model is asked, and a task of the project that was not started from the project chat is listed there too. The list is a snapshot of when it was posted, except that its cards follow what happens. A thread cannot start threads or message other threads. A message waiting for a busy thread, and a result not yet told in the project chat, are saved, so a controller restart delivers them afterwards. A result waits for the project chat as long as it is busy; a message a thread cannot take for two hours is reported there as not sent. How a later round of a thread's task ended (a follow-up you sent it) goes to the project chat too. **Review and investigate requests go to threads, not tasks**: the project chat's prompt lists the choices with an example each (answer here, thread, task, follow-up) and says a review is never a task. A plain request such as "Please review the parser module" or "Investigate why startup is slow" starts its thread **at once, without asking the chat model**, so it also works while every node is busy; the thread then waits for its turn. That is only done when the message can be read one way: it begins with the request (review, investigate, look into, analyze, audit, assess, evaluate), asks for no file change, has no picture, document, quoted answer or skill, and does not point at something said before ("review it", "also", "again", "your plan"). If a thread you already have shares a telling word with the message, the routing model (below) decides between the two when it is there and sure; otherwise the chat model does. In every other message that asks for a review, an investigation or a write-up, the model is reminded of the rule once more right before your message. Add "here" or "briefly" to get the answer in the project chat instead; **Regenerate** on the "Started a thread" answer also asks the chat model, and a project whose planner is Claude or OpenRouter always decides itself. Once an answer has started threads or tasks, Regenerate starts and sends nothing more: the new version keeps what is there and says so (ask in a new message to start more), and an older such answer has no Regenerate once the chat has gone on, so that the threads' reports stay in view. English only: in other languages the chat model decides. If a small local model writes a `[start task]` anyway for a message that asks to review, investigate, explain, compare or audit and asks for no file change (words like add, fix, create or change keep it a task), Outpost opens a thread instead and says so under the answer. A task the model starts in reply to a thread's report, which you never asked for, is not started and a note says so. The same goes for a thread that was given nothing but a review: a task its model starts is left out, with a note, until you write in that thread yourself or a message to it asks for a change. An answer with nothing in it (no text, task, thread or research) shows as a failed answer with the usual retry instead of a blank message or a bare "Started:". In the project chat and its threads, a message's **Regenerate / Edit / Copy** buttons show when you point at it, with a relative time ("11m ago") under your messages. A task shows its steps as a checklist in its thread while it works.
- **Ask what the threads are doing.** "What are the threads doing?", "What needs me?", "Is anything still running?", "Status" or "How is the parser review going?" is answered at once with a list: what needs you, what failed, what is being worked on (for how long, and the last file it looked at, or how many wait for a node before it) and what finished in the last day, each with a link. Outpost writes it from the threads and tasks themselves, so it does not wait for a node that the threads keep busy and costs nothing with a paid planner. "Stop the parser thread" stops the answer that thread is writing; tasks it started go on, and the answer says so. This is for short, plain questions in English; everything else ("What did the threads find?") goes to the project chat's model, which is told the same facts. **Regenerate** on such an answer asks the model instead.
- **Routing model (optional).** Add *Nemotron 3.5 Decision 8B* from the Models page (marked **Routing**; it never appears as a chat model, and needs llama.cpp b13209 or newer on the node). With it in the library, each message you write in a project chat is also put to this decision model while the chat model writes its answer: does it continue one of the ten newest threads, need a new thread, a new task, or just an answer here? A decision model writes no text; it gives each choice a probability, on a node's CPU. It runs on a node with llama.cpp b13209 or newer and at least 10 GB of RAM, and only while enough of that is free for it, so it never pushes a running chat out of memory (with no such node the chat model simply decides alone). When it is at least 80% sure and the chat model chose differently, Outpost follows it: a single task or new thread the chat model started for a message that continues an existing thread is not started and your message goes to that thread, in your own words, instead ("Sent your message to the thread …"; only a bare go-ahead such as "yes, do it" takes the chat model's description along), a message the chat model only answered is also passed to the thread it continues ("Also sent your message to …"), and tasks for a message that asks for a review or investigation become a thread. When the chat model sent your message to one thread and the routing model is at least 90% sure of another, it goes to that other thread, unless your message names the first one. An answer that started several things always stands, and the routing model never starts a task by itself. Regenerate does not ask it again. Below 80%, or when the model is missing, copying to a node, slow or failing (after an error it is skipped for 10 minutes; a slow first start is not an error, and the server keeps loading for the next message, but three picks in a row that come too late also skip it for 10 minutes), the chat model's choice stands; the answer waits at most 20 seconds after your message for it. There is no setting: remove the model from the library to turn it off. Measured on 40 hand-written routing cases on a 4-core CPU: 35 right, and all 32 it was 80% or more sure of; about 15 seconds a call there (testing/decision_probe). On a real cluster (2026-12-22, a 48-thread CPU node, qwen3-coder-30b as the chat model) each pick took 12 to 15 seconds with six threads and about 6 GB of RAM; of 14 messages in a real project chat, 8 ended in the right place with it and 5 without it (the run without it was on an older Outpost build). Its picks of an existing thread at 80% or more were right 4 of 4 times, its other sure picks 5 of 8, which is why it never opens a thread for a message the chat model only answered (a clear request for a review is started before the chat model is asked, see above). Untested: Apple Silicon and Windows nodes.
- **A new project opens quietly**, with three starter buttons (see **Starters** below). An empty Threads pane explains in one line what will appear there.
- The Threads pane lists the threads under **Needs you**, **Working**, **Idle** and **Resolved**, newest first, with a line on what each is doing or found; a task's progress, pull requests and newest screenshot hang under its thread. The project chat is beside the list, not in it. **✓** (or **Resolve** in the thread's **⋯**) puts a finished thread under Resolved, and **Resolve all** does it for all idle ones. Nothing is deleted, and a thread comes back by itself when it works again or needs you. The conversation on screen is in the address (`#/projects/<id>/chats/<chat>`, or `#/projects/<id>/pane/<chat>` for a thread in the pane). A conversation's **⋯** (in the pane or at the top of the conversation) renames it, deletes it, moves it to another project or takes it out of the project into Chat. Ask about the project or describe work: the project's
  planner (its own, chosen in the project's **Settings**, else the default planner in Settings → Tasks; Claude, OpenRouter or a node's model) answers
  with what it can see (the project's tasks and their results, the file list, the instructions) and
  starts tasks for work you ask for, at most 3 per answer. Each task it starts appears under its answer
  as a line for the thread it runs in, and questions, plans and results come back into the project chat.
  A task the conversation starts **begins on its own** once its plan is ready (the thread says
  "Started on its own"; **Stop** ends it), because the conversation already settled what to do. It
  still stops at the plan card for you when the planner asks questions, when the plan deletes or
  renames files, when the work read text from outside, and when you have
  already seen a plan and asked for changes. **Ask for a plan** ("plan the export page", "just a plan", "don't build it yet") and you get a plan: nothing
  is built until you approve it. A limit on the work ("don't change the README") is no request for a plan. When only the chat's model thinks that you want to see a plan first, the plan waits if your message could mean that, or is not in English, and says that the model took it so; **Approve and start** builds it. A plain English order starts. The planner is given your own messages beside the request that the chat's model wrote, so such a limit reaches it. When your message was split over several threads, each thread's planner is told to plan only its own part. If a plan still changes a file you said to leave alone, or deletes one though you asked to delete nothing, the planner is asked once more; a plan that still does it waits for you and names the file and your sentence. This reads English sentences that name the file ("leave config.json as it is", "don't delete old_notes.txt yet"), from your last 12 messages, until you ask for that change yourself. A choice you clicked does not count. If a protected file was changed anyway, the status list says so. Work also waits while you owe an answer to it: when you wrote "ask me before you start" and have answered nothing yet, when a question about the same work is open and the chat goes on by itself, or when a plan you asked to see first still waits. The answer names the question. Work that waited for such a plan starts by itself once you approve that plan; when you stop or delete the plan instead, the work keeps waiting for your click and says so. Work that waited for your answer goes on a minute or so after you gave it at the web UI: it is planned again with your answer, unless its request says the same already. After an answer that may be a no, or when the chat started newer work with it, it stays for your click. A question the chat added by itself does not hold a new, clear order about something else, also when an app sends it with an API token; an app's message never counts as your answer. When the model says it started a task but wrote none, and does so again when asked once more, Outpost starts the task with your own words if they are a clear order. The same goes for a plan that the model only writes in the chat, and for "Go ahead" that it answers with one more question. An answer that calls a plan approved while plans still wait for you gets a line above it that names them. "Two separate tasks: 1. … 2. …" gives one task for each point. A newer plan in a thread stops the older one that still waits there for the same work. A plan from Claude or OpenRouter starts by itself too; the task's spending cap and the monthly caps limit the cost.
  The plan follows the choice in the message box: a node there plans the work itself, **Auto** or a model takes one of your nodes (never a paid plan),
  **Project planner** the planner from the project's settings, and Claude or OpenRouter makes the plan and leaves the rest to your nodes. **Start as task** keeps the usual plan review.
  Before answering it can **read the project's files** with read-only tools: list files, read a file
  or a range of lines, search (plain text or a regular expression) and outline (declarations only), and, when the project's
  **Artifacts** hold files, list and read those too (`list_artifacts`, `read_artifact`; PDF, Word, Excel and other documents
  as their text; a `.zip` or `.tar` archive there is listed, read file by file and searched without being unpacked and without Run code; chips say "Read Artifacts/prices.csv"; only a model on your nodes can open them, and when Claude or OpenRouter answers and wants one, a line under the answer says that Artifacts are never sent to paid models), at most 12 calls per answer. Each call shows as a chip above the answer ("Read src/app.go 1-80");
  file names and `path:line` references in the answer are links that open a read-only viewer at that
  line (the **Files** list opens it too). Files hidden by `.outpostignore` stay hidden. It still cannot
  change files or run commands; tasks do that. Models that cannot call tools (llama-server without tool
  support, or the call fails on the first try) answer as before, with the files your message names
  put in front of them.
  **Web look-ups.** With **Let chats search the web** on (Settings → Chat) the project
  conversation also gets `web_search` and `read_page`, for any planner (local or cloud), using the
  built-in free search (DuckDuckGo, Brave as failover; see chat-and-api.md) whatever *Search with* says.
  It is told to look up a product, project, library or term it does not know before answering or
  asking, to ask you only what the web cannot tell it (your preferences and scope), and to put what it
  found, with the source links, into any task it starts, because task planners with a local model
  cannot search. Searches show as chips ("Searched the web for …", "Opened web page example.org"; file chips open the file viewer, web chips do not).
  A planner that cannot call tools gets one search on your message, with the results put in front
  of it. With web search off it says it does not know the name and offers a **Turn on web search and try
  again** button instead of asking you to explain it (see chat-and-api.md, *When a setting is in the way*). **Untested:** how reliably real local models decide to search (tested with
  a stub model); small models may still ask.
  **Research from the project.** With web search on, the planner can also start a research run for a
  question that needs many sources (it writes a `[start research]` block, at most one per answer). It is
  the chat's Research mode (see chat-and-api.md): the question is split into 3 to 6 sub-questions that run
  on whichever nodes are free, then a free node writes a report with numbered sources. The lanes show live
  as their own answer in the conversation, with **Stop** (which also stops an answer in progress); the
  report appears there when it is done and is saved to the project's **Artifacts** (searchable) as
  `Research - <question>.md` (when it cannot be saved there, a note says so and the report stays in the conversation), so the project's tasks find it like any other searchable file. One run per project
  at a time; a run cut off by a controller restart is marked stopped. **Clear project chat** waits until
  it finishes. **Untested:** real local models choosing when to research, and research on the real
  cluster (tested on the e2e rig with a stub model).
  **It keeps going.** When a task or a research run that the conversation started finishes, Outpost adds a
  small note to the conversation ("Task finished", "Research finished") and the planner answers again with
  what came out of it: it carries on with your original request, starting the next task if the step is clear
  and asking you only if a real decision is left. A task's thread does this only while nothing else of the project chat is at work (a task still to finish, or another thread answering); otherwise the project chat, which sees all of them, is told and takes the next step, so that one part of your request is not started twice. A thread's question that asks for leave to build ("Shall I go ahead?") is over once its plan is started: the thread no longer waits and its card closes. At most 5 of these in a row without a message from you; after that the project chat still says that a
  message of yours never reached its thread, but does not answer that itself.
  **Labels.** A small label with a curved line says what a message belongs to. Under an answer that started
  something it is the thread's title, with "Sent to" before it when the message went to a thread you already had.
  In a thread the line of a task has a green bar beside it:
  one segment per task or step, solid when that one is done, breathing while it is being worked on, part
  filled while another node checks it, grey when it has not started. Above an answer that reports back it
  reads "Task · title" or "Research · question". The label opens the thread, task or research in the side pane.
  In a task's own card a segment also fills part way once its subtask is written and being checked, and a
  subtask's live output says "finished" only when the subtask is done.
  A task that only investigated (wrote no files) no longer says "no automated tests". **Untested:** real
  models deciding well what comes next.
  With a paid planner every tool round is a separate call, so an answer that
  reads files costs a few times more. Say what you want and the project chat decides how it is done. To decide it yourself, **＋** has **Start as a task** and **Research** for the next message, shown as a chip you can remove. **Send** (Enter; Shift+Enter adds a line, or Ctrl+Enter by the Chat send-key setting) talks it over with the model picked in the box beside it, by default **Project planner** (the project's planner, which may be Claude or OpenRouter), any loaded model, or Claude or OpenRouter for one message; **Start as a task** skips the conversation and starts your message
  as a task at once (the button says **Start task**; **Change options** is under the box) in a thread of its own; **Research** does the same for a search across nodes and saves the report to the project's Artifacts. Tasks
  started elsewhere (a schedule, the API) are in the Threads pane.
  With Claude or OpenRouter each answer is one or more small paid calls, on the Usage page as
  "*project* · project chat"; an answer that would pass the monthly cap or cost more than the
  default task cap is refused with a note. A node planner waits for a free slot on its node.
  **Stop** cancels an answer in progress; **Clear project chat…** in the project's menu empties the first conversation, or deletes the one on screen when it is another (tasks are kept).
  Conversations are kept with the chats on the controller (`chats/`) and are deleted with the project. **Make this a task…** in a conversation's menu opens Task mode with the project chosen and the conversation as the request.
- **Threads** (top bar; the amber number is how many threads and tasks need you) opens a panel on the right.
  At the top is a scrolling row of **Artifacts**: screenshots, build outputs, each finished task's
  **Result files**, files and folders you uploaded, the last pull request and the documents in the
  project's **Artifacts** (a card opens the searchable files; **View all** lists everything once there are more
  than four). Result files and build outputs open the task's file browser in the panel, as folders and
  files, instead of downloading a zip (the zip stays a button there). **Upload…** opens the project's
  own Artifacts: **Upload files** or **Upload folder** (a folder keeps its subfolders), click a file to
  open it (or **drag files or a whole folder from your computer onto the Threads panel**, or onto the open Artifacts window, to upload them), and ✕ beside a file or folder (or **Delete** above an open file) deletes it after you confirm.
  Uploads are kept on the controller in the project's folder (`artifacts/`, beside `repo/`), never on a
  node; they are not given to tasks (put files tasks should read in the project's searchable files or its files),
  and they are deleted with the project unless you choose to archive them. One upload can be up to 4 GB and must leave 512 MB free on the
  controller's disk. Below are the tasks and threads in groups: **Pinned**, **Needs you**
  (questions, a plan to approve, a cap or a resume), **Working** (including tasks queued behind
  the one that works), **Idle** (finished, failed or stopped) and **Resolved**. Each row shows the
  task's title, one line on what it is doing (or its last result note once it rests) and how long ago
  it changed; a working task adds its progress strip, a waiting one its Review or Answer button.
  Click a group's heading to fold it (Resolved starts folded); folded groups and empty groups other
  than Resolved stay out of the way, and the folds are remembered in this browser. A small dot on a row
  means the task changed since this browser last had it open (remembered in this browser; tasks that
  changed before the dot existed do not get one). A task whose git export opened a pull request shows a
  **#N** chip that opens it, and a task that made screenshots shows the newest one as a small preview.
  Unfolded, Resolved shows its five newest tasks and **View all N resolved** opens the whole list in the
  pane (**‹ Back** returns). The **Search threads** box above the list filters tasks (title, last result
  note, status) and conversations by title, showing matches in every group including Resolved; Esc clears it.
  In the conversation, a task a message started appears as one line under it (title, status, progress,
  and **Review plan** or **Answer** when it waits on you; the detail is in the pane), and quiet lines
  between the messages note changes to the project: **Updated project instructions**, **Planner changed**,
  **Remembered for this project** and **Uploaded N files**, each with a link to where it is managed.
  The project keeps its last 60 notices.
  **Resize** the panel by dragging its left edge (380 px up to 1,200 px, always leaving the
  conversation at least 420 px), or focus the edge with Tab and use ← and → (Shift for bigger steps),
  Home and End. Double-click the edge or press Enter on it to go back to the default width (480 px). The pane
  has one width, whether it lists the threads or shows a thread or a task. The width
  is remembered in this browser. On a narrow window the panel slides over the page at a fixed width;
  on a phone it fills the screen. The wide-screen open or closed choice is remembered; until you
  choose, the panel opens once the project has a task.
- **Open a task in the pane.** On a wide window (900 px and up) clicking a task in the Threads pane, or
  a task card in the conversation, opens the whole task inside the pane: its thread, plan, answers and
  composer, as on its own page. **‹** goes back to the list, **↗** opens it as a full page, ✕
  closes the pane. The address is `#/projects/<project>/tasks/<task>`, so Back and links work. The pane
  stays the same width. A task in a pane shows its spending and buttons on top and its title on a row
  of its own below. (Beside a plain chat a task still takes 60% of the page until you drag the edge.)
- **Research in the pane (plain chats).** On a window 900 px or wider, choosing **Research** in a plain chat and sending opens the same right pane (`#/chat/<chat>/research`): the sub-question lanes run live there, then the report with its sources. The chat keeps one line (**Research: N sub-questions · Done · Open**) that reopens the pane; **Esc** or ✕ closes it. On a narrower window research stays inline in the chat, and in a project research runs in a thread.
- **Open a thread in the pane.** On a wide window, clicking a thread in the Threads pane opens it inside the
  pane, with its messages and composer, while the project chat stays in the main view. **‹ Threads** or
  **Esc** goes back to the list and ✕ closes the pane. The address is `#/projects/<project>/pane/<chat>`; a modified click (new tab) and a window
  narrower than 900 px open it in the main view (`.../chats/<chat>`) as before. Esc also goes back
  from a task open in the pane.
  Ctrl- or middle-click opens the task's own page; on a narrower window or a phone a click always does.
- **Context** (the tab beside Threads) lists what the project's work reads from, each in a section that
  folds (remembered in this browser): **Instructions** (the project's standing rules; click to edit),
  **Memory** (the facts kept for this project; ＋ adds one, ✕ forgets it; the project conversation and
  each task's planner start with them and with the facts for everywhere, see Memory in
  [Chat and API](chat-and-api.md)), **Files** (the project's files as a folder tree; click a file to read
  it) and **Searchable files** (the project's documents with their indexing state; ＋ uploads, ✕ removes).
  **＋ Add context** at the top adds instructions, a memory note or searchable files.
- **Resolving** a task (✓ on its row, **✓ Resolve** on its card, **Mark resolved** in the sidebar's
  task menu, or **Resolve all** on Idle) only tidies it away: nothing is deleted, the card leaves the
  middle (a link shows the hidden ones) and the task moves to Resolved. A follow-up, a retry or
  anything that needs you brings it back to the other groups by itself; **Reopen** does it by hand. A task that finished successfully and has been quiet for 24 hours is resolved on its own (failed and stopped ones wait for you; a task you reopened stays open).
- The header is one row: the project's name, **Threads** and **＋ New thread**. Click the **name** (or right-click the project anywhere) for its [menu](#projects-attachments-and-git). While the menu is open the letter beside an item runs it (P, R, I, S, F, D, Del). Hover the name for the file count, test command and git branch.
- The main view is always the **project chat**. Threads and tasks open in the pane on the right. **On a phone** there is one thing at a time: the project chat, the list (**Threads**), or a thread, which has **Threads ›** and its title on top and **Chat** to go to the project chat. A quiet line above the message box says which thread needs you or is working, and in a thread which step it is at ("4/8 done"). A thread opened in the main view shows its title in the header with its own **⋯** menu, which also holds **Instructions for this thread…** and **Export…**.
- **Starters**: an empty project chat offers **Pick up recent work**, **Make a plan** and **Add context**; they go away with the first message. The first two fill the message box (they never send); Add context opens the pane's Context tab.

<a id="project-settings"></a>**Project settings** (**Settings…** in the project's menu) has six sections and one **Save** for all of them. The window says which
sections have unsaved changes. **Repository** and **Skills** are shown to the owner only.

| Section | What is in it |
| --- | --- |
| **General** | Name, instructions, **Draft from the files**, and **Delete project…** |
| **Repository** | The repository, its token or SSH key, the base branch, what happens when a task finishes (push, pull request, a branch for each task, [merging by itself](#merge-by-itself)) and, for an admin who owns the project, checks on another server. Before a repository is connected: the form that connects one |
| **Models & spending** | Planner, Claude model, monthly spending cap |
| **Checks** | Setup command, format or lint check, test command, fix rounds, test time limit, peer review |
| **Skills** | The skills in the project's own files, to read and approve ([below](#repository-skills)); its buttons work at once, without **Save** |
| **Nodes & permissions** | Node label, the commands the agent runs, and what is always allowed in the project's chat |

<a id="repository-skills"></a>**A repository's own skills.** A repository can bring skills for Claude Code: one folder each in `.claude/skills/`, with a
`SKILL.md` that says how something is done in this project. Outpost can use them in the project's chat and its threads, after you
approve them. Anyone who can change the repository can change such a text, and it steers the models that work for you, so:

- **Nothing is used before you approve it.** While skills wait, a line over the project chat says so; **Read them** opens **Project
  settings → Skills**. There **Read** shows every file of a skill, and characters that are normally invisible are written out.
  **Not now** hides the line in this browser until the skills change again.
- **One approval is for exactly that content.** When any file of the skill changes, also by a pull or a merged task, it is no longer used and
  asks again, with what changed. **Stop using** takes an approval back.
- **Only the project's owner can approve, signed in to the web UI.** An API token or another app can't, nor can people the
  project is shared with; they do get the skills you approved.
- **When a skill is used:** in the project chat the model sees the names and descriptions and reads a skill when the question
  calls for it (a chip shows it); one you name is used by any model. A task's planner sees the list and the text of the skills your request names;
  the writers, the reviewer and the fix rounds get the text of a skill that your request or the plan names. The task's log says which
  skill was followed. A skill with `disable-model-invocation: true` is used only when your message or the task's request names it.
- **A task goes by its own copy.** If the skill in the task's files differs from what you approved (another branch, or the task
  itself changed it), the task does not use it, and says so in its log when your request named it.
- **Before the approval** the project chat can't open the files in `.claude/skills` as plain files either. A task that works on them can, like any
  other file of the project; when a skill was named that waits, the workers are told not to follow it.
- **Limits.** At most 60 skills, each up to 100 files and 512 KB, `SKILL.md` up to 32 KB; larger ones, links and folder names other than
  lower-case letters, digits and dashes are listed as **Cannot be used**, as is one with a text file that is not UTF-8. In a task up to 8,000 characters of skills go into one prompt, after the instructions. The
  programs in a skill are not run by Outpost itself, and `allowed-tools` and lines that run a command in Claude Code have no effect.
  Skills that `.outpostignore` hides are left out, and a duplicate of a project starts with none approved.
  In a project made from a repository, a chat answer that read a skill counts as one that read outside text: a task it starts waits for your click.
- **Let chats use skills** in Settings → Chat turns them off in project chats too, but not in tasks.

Tried with stand-in models only: how well a real model follows such a skill is untested.

**Attachments:** **Attach** in the ＋ menu in Task mode takes up to 50 MB in total. Files you attached, dropped or
pasted before switching from **Ask** to **Task** go along too; only a page added from a link stays with Ask, because it is
text from outside, so remove it to start the task. A `.zip` becomes the
task's starting files (one top-level folder is stripped; scripts stay executable). In a project they go over the project's files,
once the task is accepted and no other task works in the project; the conversation says how many files were put there and how many
others they replaced, and an Undo of a request does not take them back. While the task waits for another one, it holds up neither
updates nor pictures. If it is stopped or deleted while the files go in, the project gets back what it had. A PDF, Word (`.docx`), Excel (`.xlsx`),
PowerPoint (`.pptx`), OpenDocument (`.odt`, `.odp`), RTF or EPUB file is read into text (as in chat, see [chat-and-api.md](chat-and-api.md)) and
kept as `attachments/<name>.txt`. Other files must be text. Documents and text files are shown to the
planner as context, not to the writing nodes. Images are attached the same way (see above); other binary files
are refused.

**Git:** give a project an HTTPS (`https://…`) or SSH (`ssh://…` or `git@host:path`) URL and the
controller clones it (needs the `git` command on the controller VM, `sudo apt install git`). Each
finished round is committed to the branch you choose (default `outpost`, created if missing),
with your request as the commit message, and pushed if *push* is on. An HTTPS token or an SSH
private key is stored encrypted with `secret.key`. A URL with a name, token or password in it (`https://name:token@…`) is refused: paste the token into the *Access token* box instead. Under that box Outpost says which permissions the token needs on your server, with a link to make one on github.com (the permissions come filled in), gitlab.com and Codeberg. A token that expired or was made too narrow is replaced in the project's settings, under **Repository** (**Replace…**, then **Save**). **Remove** there forgets it; an SSH key is replaced or removed the same way. A saved token or key is never shown. When the server turns a clone or push away, the message says why in plain words. A project uses only the token or key pasted into it, whoever owns it: never the SSH keys, SSH agent, saved git logins or `~/.gitconfig` of the account the controller runs as. (Projects that relied on that account's own SSH key stopped working with this version: paste a deploy key or token into the project.) Git hooks in a project's repository are never run on the controller. Symbolic links in a repository are kept as small plain files holding the link's target (the way git stores them where links are not available), so nothing on the controller follows one; a build or test that needs a real link has to make it itself. With a token, *open a pull request* also opens one from that branch to the project's **base branch** (which servers: [below](#git-servers)).
The **base branch** is where work starts from and where pull requests go, for example `dev`; leave it empty for the repository's
default branch. A branch to commit to that does not exist yet is made from it. You can change it later in the project's settings: the name is
looked up in the repository first, the working branch moves to the new base if it has no work of its own yet (nothing uncommitted,
no commits, not pushed), and otherwise it stays and only new pull requests go to the new base.
Without the next option nothing is pulled after the first clone (the one exception is a push refused because of a workflow file, below), so edits made on the remote afterwards are not seen, all tasks
share one branch, and one task works at a time.

**A branch for each task.** With *give each task its own branch* on (typing an HTTPS token for a new repository ticks it, together with pushing and pull requests, unless you touched one of the three; it needs
pushing), every new task in the project gets its own copy of the repository's files:

- It starts from the newest commit of the base branch, fetched just before planning. If the server cannot be reached it starts from what was fetched last, and the thread says so.
- It works on a branch of its own, named after the request (`outpost-fix-the-export-button-1a2b3c`), and gets one pull request. The task's header links it.
- Tasks of one project work at the same time, because none sees another's files. Work that builds on another task belongs in that task as a follow-up, or in a new task once its pull request is merged. Two tasks that change the same files take turns, see the next point.
- When a plan names files that another task of the project is changing, the task waits before it writes anything. Its card says which task it waits for. When that task is done and has a pull request, the wait goes on until you merge or close it; you are told through your notifications, and the waiting task then starts from the newest base branch. **Start now** on the card skips the wait; the two pull requests may then need a merge by hand. A follow-up, or a task you try again, waits only while the other task is at work. When the server can no longer say what became of the pull request (it is gone, or the token is), the task does not wait for it. For another person's task in a shared project the card does not say which one it is. Files that no plan names are not compared until a task has written them.
- A follow-up stays on the task's branch. Before it is planned, commits others pushed to the branch and new commits of the base branch are merged in; if they conflict they are left out, and the thread says so. When the task's pull request was merged already, the follow-up goes on from the newest base branch and gets a new pull request.
- The project's own file list, download and chat show the base branch as of the last fetch. **Save to project** is refused there: ask for the change as a task.
- Undoing an earlier request puts its files back as they were before it, also where the base branch changed them since.
- Deleting a task removes its copy and its local branch. A pushed branch and its pull request stay on the server.
- A week after a task's pull request has merged, its copy of the files is removed to save space on the controller, when nothing
  would be lost. Opening the task, downloading its files or asking a follow-up brings the copy back from the controller's own
  repository, and the week starts again. The copy is kept when the task is not done, a file in it is not committed (ignored
  files count too), a commit is not in the merged pull request, the merge is not in the base branch, or the server cannot be asked.

If others push to the branch while a task works (GitHub's *Update branch* button does), their commits are merged in before the task's work is pushed; they are never overwritten. If both changed
the same lines nothing is pushed, and the thread says so. A push that failed is made up for by the next request, also when that one changes no files. This holds without a branch for each task too.

**A push refused because of a workflow file.** GitHub sometimes refuses a push because a workflow file in the repository changed after the task started, even though the task itself did not touch it. When this happens, Outpost fetches the newest base branch, merges it into a temporary copy of the task's branch, runs the project's tests once, and pushes again without force. The task's branch moves only after that push succeeds. If the task changed a workflow file itself, if the merge conflicts, if the tests fail or cannot run, or if the second push is refused again, Outpost stops and explains what happened. The task stays finished, and you can push it yourself with your own sign-in, start a new task, or ask for a follow-up where the task has its own branch. This also holds without a branch for each task.
The task already shows as finished while these tests run. A new request in the task ends them, and its own push takes the work along. An update that waits for running tasks waits for them too. If the controller restarts in the middle, the thread says that the result is not on the server yet, with **Try again**.

Turning it on for a project that already has tasks loses nothing: older tasks keep the shared branch, and work in the project's files that is not
committed or not pushed stays where it is (saving says so), but new tasks do not have it. Tasks of people the project is shared with get a branch too, which is not pushed.

Pull requests say what was done, what was asked for and how the tests went. Commits have the token's account as author and Outpost as committer, so they count as yours on the server; where the
server does not tell the account's address for commits, or the account hides it, both are Outpost.

**Review comments.** When a task's pull request is open, its thread shows what reviewers wrote on it (comments on lines,
review summaries and the conversation), read when you open the thread or press **Refresh**. Resolved ones are folded away
(on GitHub that needs a token that may use its GraphQL API; without it all are listed). **Fix this** asks the thread for that
one change, **Fix all** for every open one, when the work there has stopped (not while the project is paused). Nothing starts by itself and nothing is posted
or resolved on the server. A comment is somebody else's text: the thread quotes it as theirs, it never counts as your own
words, links in it are not read, and the plan waits for your approval. The thread keeps that outside mark, so what it
reports in the project chat carries it too. Only the project's owner sees the comments, because they are read with the
project's token. This needs a branch for each task: with one shared branch the comments are not shown.

<a id="git-servers"></a>**Which git servers.** Any server works that `git` reaches over HTTPS or SSH. What Outpost can do beyond pushing depends on the server, which it finds out by itself:

| Server | Clone, push, a branch for each task | Opens pull requests, notices a merged one | Follows checks, merges from the project chat | Drafts reviews | The token needs |
| --- | --- | --- | --- | --- | --- |
| github.com | yes | yes | yes | yes | *Contents* and *Pull requests*, read and write (classic: `repo`) |
| GitHub Enterprise Server | yes | yes | no | no | the same |
| GitLab, gitlab.com or your own | yes | yes, as merge requests | yes | no | the `api` and `write_repository` scopes, Developer role or higher |
| Gitea and Forgejo, Codeberg or your own | yes | yes | yes | no | `write:repository`; also `read:user` for commits in your name |
| Any other git server | yes | no: merge the pushed branches yourself | no | no | whatever its pushes need |

- Pull requests need an HTTPS token, also when the repository is cloned with an SSH key. The server's web address is then taken to be `https://` on the same host.
- Turning pull requests on for a server that is none of these, or that does not answer, is refused with the reason.
- On a server without pull requests a branch for each task means that the next task has the work only after you merged its branch. The one shared branch may suit you better there: leave *give each task its own branch* off.
- A server with a certificate from your own authority works if the controller's operating system trusts that authority. `http://` addresses are refused, because the token would travel readable.

**Watching CI.** With *open PR* on, Outpost also watches the checks (on GitHub check runs and commit statuses, on GitLab a commit's jobs and statuses, on Gitea and Forgejo commit statuses) on each
commit it pushes, using the same token, every 30 seconds for up to 60 minutes; the token also needs read access to
Actions and commit statuses (a fine-grained token: Actions and Commit statuses read-only), or the thread says it cannot see them and stops. GitHub
gives fine-grained tokens no access to *check runs*, so with one, on a private repository, Outpost reads the GitHub Actions runs
instead and says that checks from other apps could not be read; a classic token with `repo` access reads everything. A
commit with no checks at all is dropped after 5 minutes. Events in the thread say when it is watching, when the checks
passed, and when they failed. When a check fails, the task goes on fixing until the checks pass, up to **10 fix attempts per request**: the planner reads
the failing logs (the end of each, GitHub Actions job logs where they can be read), fixes the files, the tests run again,
and the result is committed and pushed, which starts a new watch. The number is **Project settings → Checks → Fix attempts
after failed CI checks** (1 to 50). Each attempt with a paid planner costs money, and the spending caps still apply. Besides the logs, a fix reads the code around the lines
the checks name and the task's own change, and for something reported as unused it first asks whether it was meant to be
used. Each attempt is told what the earlier ones did. An attempt that ends without a change counts, and the next one
follows: after one that was stopped or cut off it answers in one request without tools. If the planner finds
nothing to change, the check may have failed at random: with GitHub Actions the failed jobs are first run again (the
token needs *Actions* read and write). When the fixing stops, the thread says why and offers **Try again**, which gives a
fresh set of attempts, and **Change the limit**. A follow-up also starts a fresh count. A lint step of the repository can
be run before the push by naming it as the project's **format or lint check** (project settings). Checks that were cancelled count as neither passed nor failed: the thread
names them and the watch ends. A saved task that runs next, triggers and the project chat follow the end of the request itself, not the end of a CI fix, with one exception: when the next saved task did not start only because the tests failed, it starts once a CI fix makes them pass. The fix is skipped if you started a follow-up or the branch moved on. The
watch is noted on the controller, so it carries on after a restart. On GitLab a job that may fail does not count, nor one that waits for a person to start it. The logs of failed jobs come from GitHub Actions, GitLab and Gitea 1.25 or newer; from Forgejo and older Gitea the fix gets only the check's name and its one-line description. Not used for projects without a token, or on servers whose checks Outpost does not follow ([table](#git-servers)).

<a id="merge-by-itself"></a>**Merge by itself.** Off until the project's **owner** ticks **Project settings → Repository → Merge it when its checks are green**
(in the web page only; an API token cannot turn it on). It needs pushing, pull requests and a branch for each task. Outpost then merges the pull requests of the
owner's own tasks into the base branch. No model can make it merge (one can only hold it back, below): it merges exactly the commit it pushed, and only after its checks were seen green twice in a row. The
task's thread says so when the pull request opens, with **Leave it to me** to keep that one for yourself. A pull request that was opened before you ticked it has **Merge it when green** beside its address. The merge is noted in the thread, the project chat and the audit log.

**Before the merge, Outpost reviews the pull request itself.** Once the checks are green, the task's planner reads the whole change and looks for real faults (not style), compares it with what you
asked for, and fixes what it finds. The fix is tested, pushed and checked like any other, then what is new is read again, up to 3 rounds of fixes. The thread lists what was found. It works with
local models: a remark counts only when it quotes a line of the change or words of your request exactly, each one is looked at a second time (by another node, when one with a model about as good is free) and dropped when
it does not hold, and a dropped one is not raised again. It is still a model's review: a small model misses faults. Changed documents are read once more alone. When you asked for a test and there are tests beside the changed code, Outpost itself looks whether one of them was changed or added. Names that are nowhere else in the repository (a key in a file format, a header) are compared with the ones used in the same place, because models make such names up. It also looks for browser tests that wait for an element no page has, and, when you wrote that something stays as it was, for a refusal that comes after it was changed. Generated files (`vendor/`, lock files, minified code) are not read.
While Outpost reviews, repairs and merges by itself, it asks you nothing: an agent that has a question decides itself, and the thread shows what it wanted to ask. A command that your project wants you to approve first is skipped then, and Outpost does not merge the pull request, for that reason.
Bringing the branch up to date does not start a new review. With a paid planner, the review counts toward the task's spending cap.

<a id="review-it"></a>**Review it, without a merge.** A finished task's pull request also has **Review it** beside its address, whether merging by itself is on or off. The task then does the same review and the
same rounds of fixes on its own branch, and stops there: it never merges, even when merging is turned on meanwhile. It starts at once, or when the checks that are still running are through; it does not
need green checks. Each click reads the whole change again. The thread ends with *found nothing to fix. It is not merged* or with the reason why the review stopped. A pull request that was merged or closed on the git server is not reviewed. It is for tasks of the project's owner, whose git token pushes the fixes, and works from a
script with an API token too: `POST /api/tasks/{id}/review`. While Outpost is already on its way to merge the pull request, the button is not there, because it reviews it anyway; **Leave it to me** brings it back.

The thread says *Not merged*, with the reason and **Look again**, and you are notified, when
- the review could not be used, still finds a fault after 3 rounds, or the fix for one changed nothing;
- the checks failed for good, were cancelled, could not all be read (see *Watching CI* for tokens), or there are none;
- the task's own tests or build fail, a command it wanted was not approved, or it left files gone;
- it changes files that say what the checks do (`.github/`, `.gitea/`, GitLab's CI file and the like), because those could turn the checks green;
- somebody else pushed to its branch, a reviewer asks for changes or left an unresolved comment on a line, or a rule of the repository (a required review) is not met;
- the task read web pages, quotes a review comment, or was steered by a program over MCP, so its work may follow somebody else's words;
- it has a [conflict with the base branch](#conflicts) that Outpost could not solve. Where the repository merges only up-to-date branches, Outpost brings the branch up to date itself, up to 5 times, and waits for the checks again.

<a id="conflicts"></a>**A conflict with the base branch.** This needs a branch for each task, and works with or without merging by itself. While Outpost watches a pull request's checks, after a push and while a merge waits, it also asks
the server whether the pull request still merges. When it does not, the task takes the newest base branch in, has the planner solve each conflicting place, runs the tests and pushes, and the new commit's checks are watched
as usual. A commit of a conflicting pull request is never taken as green or as "has no checks". Each time counts as one of the fix attempts after failing checks, and a paid planner's calls count toward the spending caps.
An answer that drops one side's lines is asked for again; where both sides only added lines and the planner still drops some, Outpost keeps both, one after the other. It gives up, leaves the branch as it was and says why in the
thread when a file was deleted on one side and changed on the other, is binary, too large, hidden from models or set not to be merged line by line, when there are more than 10 such files or 30 places, or when the planner's answer cannot be used.
A conflict can also come later, when the checks were green and the base branch moved on while the pull request waited. Outpost looks for that every half hour, for tasks finished in the last 30 days. With a planner on a node it solves it by itself; a pull request that Outpost had already left to you stays yours to merge, and a commit it gave up on is not tried again.
With a paid planner nothing is spent unasked: the thread says that the pull request now conflicts, with **Try again** to have it solved.

**After the merge** the task watches the checks of the base branch. When one fails there that did not fail before the merge, Outpost has it run once more, in case
it was chance (on GitHub, with a token that has *Actions* write). If it still fails, the planner reads its log and the merged change, and repairs it in the same task: a new pull request from the newest
base branch, which is tested and merged the same way. After 3 repairs in a row that did not help, or when the planner finds nothing to change, the thread says the branch *is still red*, with **Look again**, and you are notified.
A check that failed before the merge too is left alone, as is one that a newer commit has repaired. When the merge's own checks were cancelled and a newer commit is red, it may be somebody else's work: the thread says so, and **Look again** repairs it. What a person merged is not watched, and only one task of a project repairs the branch at a time. **Leave it to me** ends the watch.

Pausing the project holds merges and repairs until Resume. Changing the base branch, the repository or the owner ends the permission. Check scripts that live elsewhere in the repository (a `Makefile`, a test
script) are ordinary files to Outpost: protect them with a required review on the server if a task must not change them unseen.

**Is it green? Merge it.** In a project's chat the project's **owner** can ask about the project's own pull requests
and have one merged. *Own* means the branch is in the project's repository (never a fork) and it is the project's branch or
the branch of one of this project's tasks; anything else is left to the server. "Is it green?" lists the open
ones with their checks. "Merge it" always shows a card with the pull request, the branch it goes into, the commit and
the check state, and merges only on **Merge** (or without the card, see **Always allow** below, or by one click on a choice on a question card that says it, when the checks are green). A card cannot be
answered yes from a script with an API token or from a messaging app. A state that could not be read says *unknown*, never that it passed. If the branch, the
target or the checks change while the card waits, nothing is merged; only a second server (below) may start or pass its checks meanwhile. It is merged as one commit where the repository allows
that. The token needs to read pull requests, and to merge also write access to *contents* and *pull requests* (a
fine-grained token: Contents and Pull requests read and write). Titles, check names and logs are read as outside text, so
*Always allow* for other actions (tasks, loading models) stops applying in that conversation. Merging is offered only on a message you typed yourself, not on a
report or routed message, and needs a model that can call tools.

**Start the checks.** The owner can also ask the project chat to list the project's workflows, to say how a run ended,
and to start one on a branch, with inputs. It works with GitHub Actions on the project's own repository (the token needs
*Actions* read and write), and with a second server for checks that run elsewhere, such as a mirror on your own Gitea or
Forgejo: an admin who owns the project picks a saved HTTP API and the repository there under **Project settings →
Repository → Checks on another server**. What that server ran on a pull request's commit is shown beside the other checks. Outpost
looks at the newest 50 runs there: when the server has more and does not pick out the commit's own (older Gitea and Forgejo
versions only list the newest jobs), its result counts as unknown and the merge card always comes. It comes too when that server normally tests each change by itself (its newest runs
include one that a change of this project started) but has not started on this commit. Runs started by hand
or by a schedule are not waited for. Starting
shows a card with the workflow, branch and every input (or runs without it, see below), only for a message you typed;
it is recorded in the audit log, and the token never reaches a model.

**Always allow.** The owner can press **Always allow** on either card. It is remembered for this project only and is
narrow: a merge covers *green* pull requests into that one branch of that repository, and a start covers that workflow
file, as it is then, on that branch with exactly those inputs. The card is skipped only when your whole message, typed in
the web UI, is an order for it:

- "merge 12", "please merge #12", "if it is green, merge it" (or "merge it" while one pull request is open);
- "run the lab smoke stage", "start lab with stage=smoke on dev". Name the workflow and every input; name the branch
  unless it is the base branch.

Anything more shows the card: a question, a second sentence or line, a condition, a word that is not part of the order.
So does a message sent with an API token or from a messaging app, asking for the same answer again, a pull request whose
checks did not pass or could not be read, or a changed workflow file. Text in a pull request, a log or a file cannot
start anything by itself. A *green* merge made without the card takes the branch's newest commit, and the answer says
that it was done without asking. Take a permission back in **Project settings → Nodes & permissions → Always allowed in this project's chat**.

<a id="review-a-pull-request"></a>**Review a pull request.** In the menu on the page of a project whose repository is on github.com, with an `https://` address (owner only), **Review a pull request…** takes the address of a pull request in that same repository, such as `https://github.com/owner/repo/pull/12`. The controller reads the pull request and its diff from GitHub with the project's own token (public repositories read without one), and the project's planner (a node model or, if you chose it, Claude or OpenRouter, which then receives the diff) writes a draft review: a summary, concerns with file names, and suggestions. The draft appears in a box you can edit. Nothing is posted and nothing is kept: **Post as a comment on GitHub…** asks first and then posts the text as one comment, with a line saying a model drafted it, using the project's token (it needs permission to comment on pull requests). The pull request's own text is treated as data to review, never as instructions. Addresses in other repositories are refused, so the token is never sent anywhere else. Very large diffs are cut to what the model can read, and the box says so. Only one draft runs per project at a time. It is a first pass for you, not a replacement for reading the change.

**After a restart** (a controller update, for example), a task that was running on a local-model
planner resumes by itself the moment its planner node reconnects with its model loaded; there is
nothing to press. Nodes retry the controller every second for the first minute after losing it,
so this usually takes a second or two after the controller is back. Meanwhile the task shows
*Resuming* with a Stop button (in the header and next to Send), and an open task page reloads by
itself when the controller returns. Finished subtasks are kept. Work a node was still doing for
the old controller is cancelled when it reconnects, since nobody is waiting for that result, so
the resumed task does not queue behind it. If the node does not come back within 10 minutes, the
task waits for your Resume click. Tasks planned with Claude or OpenRouter, and tasks stopped at the
spending cap or because Claude was unavailable, always wait for your Resume click so a restart never spends money. A task that was waiting for your answer to an agent's
question goes on when you answer, whatever its planner. Turn automatic
resuming off under Settings → Tasks → Running tasks.

### A project's spending cap

**Project settings → Models & spending → Monthly spending cap** limits what one project's Claude and OpenRouter calls cost in a calendar
month, besides the cap in Settings: tasks (everybody's, in a shared project), the project chat, second opinions, drafts
and reviews. Empty means no cap of its own. A task at the cap pauses like at the monthly one, and goes on when the cap
is raised, the next month starts or you switch it to a planner on a node. Chat calls are cut short or refused. Only the
owner sets it and sees it. Spending is counted per project from the version that added this, and stays counted after a
task is deleted.

### A project's Claude model

**Project settings → Models & spending → Claude model** sets the Claude model for one project: its tasks and its project chat use it
whenever Claude plans or answers there. **Default** follows the model in Settings. A model picked for one task or
message still wins, and a model that Anthropic no longer offers gives way to the one in Settings. Only the project's
owner can change it. The planner is set the same way, just above it.

### Pausing a project

**Pause project**, in the menu under the project's name, stops the project from starting anything on its own. The owner and
people with edit access can use it, and **Resume project** (the same menu, or the banner) starts what waited.

While it is paused:

- A running task finishes the step it is on (one subtask, test run or planner call) and then waits; finished work is kept.
  **Stop it now** in the banner drops that step, which is done again on Resume. A node model loaned to the task stays loaded.
- New work, approved plans and **Run again** are accepted and wait. Research waits too.
- Your messages are still answered. With a paid planner they cost as usual; Outpost starts no answer of its own, and posts
  how threads ended without one.
- Saved tasks on a schedule, and triggers, skip their times for this project and note it in their run history. Skipped runs
  are not made up.
- A fix for failing CI checks waits. A merge you click still happens.
- A task that waits at a spending cap or because Claude is unavailable keeps that pause. Resuming the project does not
  lift it; use the task's own Resume afterwards.
- A restart of the controller leaves the project paused.
