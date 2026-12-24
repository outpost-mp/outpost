---
title: Table of who can do what, held by a test
status: Built (this PR); untested on the real cluster
size: L
release: 1.0
e2e: attack.py
---
One table says who may call each of the controller's 374 routes and who may use each chat tool, typed command, MCP tool and CLI command (`cmd/outpost/testdata/access_routes.txt`, `access_tools.txt`; in sentences in `docs/access.md`). `TestAccessTable` (`access_table_test.go`) reads the routes from the router itself, fails on a route with no line, and calls every route as 21 kinds of caller (signed out, a switched-off account, an ordinary account on its own and on somebody else's items, project members with Can use and Can edit, a removed member, an admin, every kind of API token of an admin and of an ordinary account, a node): about 7,300 calls. It checks who gets in, who gets 401, 403 or 404, and that somebody else's item answers word for word like an id nobody has. To ask "would this caller get in?" without running the handler, the sign-in wrappers share one point (`admitted` in `controller_auth.go`) that the test hooks. `TestAccessToolsTable` does the same for tools and commands.

Found by two full reads of the code (routes and streams; tools, commands, MCP, CLI and the node link) and fixed here:

- A person removed from a shared project kept reading and writing its files through the task and conversation they had made there, and through a public link (`projectlost.go`: the gate re-checks project access on every task and chat request, no round starts for a lost project, the person's running work is stopped, member-made links stop).
- Can use members could write chosen files by hand and delete or move files through a plan edit; that takes Can edit now. Only the owner changes a project's planner, test command and format command. A task in a project shared with an ordinary account runs commands only on nodes that confine files, whoever owns the task.
- The gate's "not found" differed from each handler's, which told an ordinary account which ids exist: now one answer.
- Sign-in told which names exist once ten made-up names were locked: every name now has its own count.
- Re-run, redo and edit-and-run check the paid permission before the key (the known leftover).
- Smaller: a project memory's text no longer appears in the project's events; the notification counter is per person; an OpenRouter list refresh needs the paid permission; an invite link ends when the account is switched off; a password reset by link ends API tokens too; a notification link ends when the admin is switched off; a demoted admin's skills stop being shared; a question card in a chat cannot be answered yes by a token; switching an account off stops its tasks and chats; a switched-off admin's running work no longer counts as an admin's; live streams end within 20 seconds of losing the right; typed `/start`, `/load` and `/unload` run only in the typist's own chat; the MCP `start_task` finds projects by name among the caller's own; output for a job nobody knows is dropped.

Left as choices for the owner (listed in `docs/access.md` under Known choices): scheduled tasks approving a plan that read a named web page, the Brave Search key and the paid permission, sharing a project with a token, members' commits in the owner's push.

Untested: the real cluster, real browsers holding a stream across a sign-out, Windows and macOS exec nodes with a shared project.
