# Who can do what

Outpost keeps one table of who may do what, and a test holds the code to it. This page is the table in sentences. The
table itself is two files, [`access_routes.txt`](../cmd/outpost/testdata/access_routes.txt) (every web address the
controller answers) and [`access_tools.txt`](../cmd/outpost/testdata/access_tools.txt) (every tool a model can call,
every command typed in a chat, every MCP tool and every command of the `outpost` client).

For accounts and sharing as you use them day to day, see [Users and permissions](users.md). For what Outpost does and
does not defend against, see [the threat model](threat-model.md).

## The callers

| Caller | What it is |
| --- | --- |
| Signed-out visitor | Anyone who can reach the controller's address |
| Switched-off account | An account an admin turned off. Its sign-ins and API tokens are removed and its running tasks and chats are stopped |
| Ordinary account | Role *user*. Has its own chats, tasks, projects, saved tasks, Artifacts, pictures, 3D models, memory and skills |
| Project member | An ordinary account or admin a project is shared with, as **Can use** or **Can edit** |
| Admin | Role *admin*. Runs the cluster, and can open any item by its address |
| API token | Acts as the person who made it. **Chat only**, **Chat and images**, **MCP only**, **Full access**, or a saved-task token |
| Link | An invite link, a notification button link or a task's public link: whoever has the address |
| Linked messaging account | A Telegram or Discord account a person linked: it can do a few things as that person (below) |
| Node | A machine that joined with a join code and holds a node key |
| MCP client | A tool connected to `/mcp` with an MCP only or Full access token |

## The rules

**Signed-out visitors** get the sign-in page, the license text, `/healthz` (how many nodes are on and how many tasks
run, nothing else), and what a link they hold opens. Everything else answers 401.

**A link** is its own proof. An invite link sets one account's first password, once, within 24 hours, and stops working
when the account is switched off. A notification button link approves one plan or answers one question, once, within
2 hours, and never a plan held for a click. A task's public link shows that task's conversation and files, read only,
until it expires or is removed. A wrong, used, expired or removed link gets the same "not found" as an address that
never existed.

**A linked messaging account** chats, starts, lists and stops the person's own tasks, answers the planner, approves a plan that is not
held for a click, and gets a finished task's zip, with that person's rights at that moment. An account that is not linked gets no answer.
Everyone can link and unlink their own; an admin connects the bot and can end anyone's link.

**An ordinary account** reads and changes its own things. Somebody else's item answers "not found", in exactly the
words an address nobody has would get, so an answer never tells which items exist. The cluster (nodes, models,
updates, certificates, backups, keys, accounts, SSH servers, saved APIs, connectors) is read only or closed: those
requests answer 403. Paid cloud models need the *Paid cloud models* permission. Its commands run only on nodes that
confine files.

**A project member with Can use** chats in the project, runs tasks there (which write to the shared files), and reads
and downloads its files. **Can edit** adds changing the instructions and the ordinary settings, writing and deleting
files by hand, and attaching a zip to a new task (it is unpacked over the project's files as it is). **Only the owner**
renames, pins, deletes, duplicates or shares the project, adds and removes its searchable files (everyone's chats and
tasks there still search them, and a member can open a passage an answer names, but not
the rest of the file), changes its git settings, its planner, Claude model and spending cap, its setup, test and format commands and its Agent
commands setting, and makes a public link to a task in it. When a project's owner or anyone it is shared with is not an admin, every task in it, an admin's
too, runs its commands only on nodes that confine files, because the files those commands run are partly written by
that person.

**A person removed from a project** (or lowered) loses it at once, also through the tasks and conversations they made
there: those stay theirs to read, stop and delete, but no longer show, read or write the project's files, their
running tasks in it are stopped, and public links they made stop working. An admin cannot run such a task again
either until the project is shared with its owner again.

**A switched-off account** starts nothing: its running tasks and chats are stopped, and a message or round that was
waiting in line for it does not start.

**An admin** does everything an ordinary account does, plus the cluster. Some things take a browser session and
never an API token: accounts, sign-ins, API tokens, certificates, backups, settings export and import, connectors,
saved APIs, adding or changing saved SSH servers, and making or removing a task's public link.

**API tokens.** *Chat only* reaches the model APIs (`/v1`, `/anthropic`, `/ollama`) and nothing else. *Chat and
images* adds the picture API. *MCP only* reaches `/mcp`. A saved-task token starts headless saved tasks
of its owner and reads their status. *Full access* does what its owner does in the web UI, except the session-only
things above; it cannot approve a plan held for a click unless it was made with **May approve held plans**, and it
can only answer *no* to a question card in a chat. On the web UI's own API (`/api/`) every token that is not Full
access is nobody (401), whoever owns it.

**Tools in a chat** act as the chat's owner and reach only that person's things. Loading and unloading models, SSH
and saved APIs are for admins; SSH and saved APIs also need the owner's own turn in a plain chat and show a card.
Typed commands that change something (`/start`, `/load`, `/unload`, `/ssh`) run only in the typist's own chat.

**The MCP server** acts as the person the token belongs to. Its task tools reach that person's own tasks (an admin's reach
every person's), under the same rules as in the web UI; its chat tools reach only chats the caller started through MCP. It cannot reach accounts, tokens, backups, certificates, settings, public links, SSH or saved
APIs, and it never approves a plan held for a click.

**Hermes** and **OpenClaw** ([installed by Outpost](integrations.md#hermes-in-outpost)) act as the account they belong to and reach the model
APIs and `/mcp` only. There an admin's copy reaches the admin's own tasks, not every person's, and a copy approves a plan of its account only where **Let MCP approve plans** is on. Their pages, on ports 8446 and 8447, need that account's browser sign-in; no API token opens it, and an admin cannot open
somebody else's.

**A node** fetches model files, llama.cpp builds, tools and Outpost releases, the input files of jobs that were sent
to it, and reports on those jobs only. Its key is no sign-in. A node is believed about what it has loaded (see the
threat model).

**Live streams** (the page's state, a task's or chat's live text) end within 20 seconds of a sign-out, a removed
token, a switched-off account or a lost project.

## Changing it

- A new route needs a line in `access_routes.txt`; a new tool, typed command, MCP tool or CLI command needs a line in
  `access_tools.txt`. `TestAccessTable` and `TestAccessToolsTable` fail until it has one.
- `TestAccessTable` calls every route as 21 kinds of caller and compares what happens with the line: who gets in, who
  gets 401, 403 or 404, and that somebody else's item reads exactly like an address nobody has.
- The rules are explained at the top of each file.

## Known choices

- Headless and scheduled saved tasks approve their own plan even when it read a web page named in the request (an
  interactive task would be held for a click).
- A saved Brave Search key is used for every account's web searches; the *Paid cloud models* permission covers Claude
  and OpenRouter only.
- Sharing a project can be done with a Full access token; making a task's public link cannot.
- In a shared project the owner's next finished round pushes everything in the folder, also what members' tasks
  wrote. Members' own rounds never push.
