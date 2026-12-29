# Users and permissions

Outpost has named accounts (new in 1.0.0). A controller upgraded from 0.x has one **admin** called `admin`
with the password it always had; nothing changes until you add someone.

## Roles

- **Admin**: everything, as before. Adds users, changes settings, manages nodes, models and updates.
- **User**: their own chats, projects, memory and settings; can see the cluster (nodes, models) but not change it.
  Admin-only pages and settings are hidden, and the controller refuses those requests (403).
- One permission, **Paid cloud models**, lets a user spend on Claude or OpenRouter. Off by default; admins always have it.

## Adding someone

**Users** (account menu at the bottom of the sidebar, admins only) → name, role → **Add user**. You get a one-time link (valid 24 hours). Send it to
them; opening it lets them choose their own password and signs them in. The same page has **New link** or **Reset
password** (a fresh link; their old password stops working when it is used), **Disable** (signs them out everywhere,
removes their API tokens; their data stays), **Delete…** on a disabled account (below), and a **Recent activity** list (sign-ins, user and permission changes,
tokens; also kept in `audit.log` in the controller data folder, rolled over at 5 MB; names are cut to 64 characters and details to 300). One person can hold 50 API tokens and the controller 500 in all, so one account cannot use up everyone's room.

**Deleting an account.** Disable it first; the row then has **Delete…**. The dialog counts what the account owns, and deleting removes
the account together with all of it: chats, tasks, projects (with everything in them, also the conversations and tasks other people have
in a project the account shared), Artifacts, memories, saved tasks, skills (also ones shared with everyone), pictures, 3D models, sidebar
groups, API tokens and sign-ins, and its place in other people's projects. It cannot be undone. A task of theirs that is still working
stops the delete: stop it first. You cannot delete your own account, and the first admin account cannot be deleted (what was saved
before there were accounts belongs to it). The audit log keeps its lines about the account, and a backup made earlier still holds
everything ([What deleting removes](operations.md#what-deleting-removes)).

The last active admin cannot be demoted or disabled. Names can be in any language, up to 40 characters, and are not case sensitive. Once there is more than one user
the sign-in page asks for a name as well; with one user it stays password-only.

## Locked out

`sudo outpost reset-password` resets the first admin as before. `sudo outpost reset-password --user NAME` sets
another user's password; with `--clear` it prints a one-time link instead (add your controller's address in front).
`--reset-password` on the controller (clearing everything) refuses when other users exist.

## What each person has

- **Their own**: chats, tasks, projects (with their files and Artifacts), Artifacts folders, saved and scheduled tasks, groups,
  pictures, 3D models, memory, browser notifications, API tokens and sessions. Lists show only your own; asking for someone
  else's item by its address gets "not found". This holds for admins too: an admin's lists are their own, and the Users page is where
  they manage people. Memory is per person, so one person's facts never reach another person's chats.
- **Shared, read-only for users**: the cluster. Nodes and Models show everything but their controls are greyed out, and the
  controller refuses the requests (403). Users cannot add nodes, load or remove models, change update sources, certificates, backups,
  API keys, the Ready models settings or any other cluster setting.
- **Settings** has two groups: **Mine** (defaults, memory, display, password, sessions, API tokens, connect a tool) for everyone, and
  **Cluster (admins)** for the rest. Users see only the first.
- **Defaults (Mine → Defaults)**: each person has their own default planner, their instructions for every chat and instructions for every
  task. A box left empty uses the cluster's value (from the *Cluster (admins)* sections, shown in grey), so nothing changes until someone sets one.
  A task, a saved task or a schedule uses its owner's defaults. A person without the Paid permission cannot pick a paid planner (Claude, OpenRouter, Auto with API).
- **Sharing a project**: the owner picks **Share…** in the project's ⋯ menu and adds people as **Can use** (chat, run tasks, read
  and download files) or **Can edit** (also change the instructions and ordinary settings, and write, delete and move files by hand; the planner, the Claude model, the spending cap, the setup, test and format commands and the Agent commands setting stay the owner's). The project's files,
  instructions and searchable files are shared; **each person's conversations and tasks stay their own** (a person has their own
  project conversation and sees only their own threads and tasks, and the owner's project chat is told only about the owner's own
  tasks). Their tasks write to the shared files, one task runs in the project at a time (unless each task gets its own git branch; theirs is not pushed). Only the owner renames, deletes,
  duplicates, shares, changes git or sets the planner, the Claude model, the spending cap, the setup and test commands, format check and Agent commands (they run on the owner's nodes), and manages the searchable files (everyone's chats still search them). **Tasks of other
  people never push or open pull requests with the owner's git token**: their rounds are committed in the project's repo only. A
  person answers with the project's planner under their own paid-models permission and their own memory. Removing a person (or
  disabling them) ends their access at once, also through the tasks and conversations they made in the project: those stay theirs to read, stop and delete, their running tasks there stop, and they no longer show or reach the project's files. Only the owner makes a public link to a task in the project. While a project is shared with someone who is not an admin, every task in it runs its commands only on nodes that confine files. The full list of who can do what is in [Who can do what](access.md). Deleting the project deletes
  everyone's conversations in it. Admins can still open any item by its address.
- **Usage**: a user sees only the cloud cost of their own tasks; admins see the whole ledger.
- **Hermes** and **OpenClaw**: once an admin has [installed one](integrations.md#hermes-in-outpost), each person has their own, with its own memory and files. It works as that person. An admin can restart it and delete its data, but not open it.
- **Telegram and Discord**: each person can link their own account and gets their own tasks' events there ([Telegram](operations.md#telegram), [Discord](operations.md#discord)).
- **Notifications**: the ntfy topic and the webhook are the admin's, so only admin-owned events go there. Other people's task events
  reach their own browser tabs.
- **API and tokens**: a token acts as the person who made it; disabling that person removes it. The MCP server is for
  every account: a person's tools reach their own tasks and chats only, an admin's task tools reach everybody's.
- **Paid cloud models**: Claude and OpenRouter cost money, so a user needs the permission (Users page). Without it a task, project
  conversation or web search that would use them is refused, and the default planner becomes a node instead of an error.

## Where it lives

`users.json` and `audit.log` in the controller data folder (PBKDF2 hashes, never plain passwords). `admin.json` is still written and kept
in step with the `admin` account, so rolling back to a 0.x controller keeps your password. `users.json.bak` is a second copy, used when `users.json` is damaged or missing. API tokens, sessions and
saved data carry an owner; anything saved before 1.0.0 belongs to `admin`.

Untested: real Safari, Firefox on Windows and macOS, a real multi-person household, rollback to 0.x with several users (the others are ignored there).

## When many people work at once
A node answers one request at a time, or a few when its model was loaded with more parallel slots. When every node is busy, people **take turns**:
the person whose last turn is longest ago goes first, however many requests somebody else has waiting. One person's own requests go in
the order they were sent, and chats, tasks, API requests and model loads all stand in the same line. A chat that waits shows how many answers
go before it. Pictures, and texts being read for search, take turns the same way; a search goes before documents that are still being indexed.
Only requests that could use the same node are in each other's way, so a chat pinned to one node waits longer than one on Auto.

Each person can have 20 comparisons and 2 scripts running at once.

## Where plain users' commands run
Tasks, chat code runs, task screenshots and 3D renders started by a non-admin account only use exec nodes whose sandbox confines
files (Linux with Landlock). Windows and macOS nodes have no file sandbox yet, so they only run admins' commands.
An admin can allow everyone's commands on such a node with **Everyone's commands** under
**All settings…** in the node's details. If no node qualifies, the task log says so and the tests are skipped.
