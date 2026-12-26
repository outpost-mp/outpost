---
title: The web UI used for everyday jobs
status: Built (this PR); untested on the real cluster
size: S
e2e: everyday.py
---
Every page was used with 15 machines, 170 chats and 6 projects: find an old chat, change models, take a project task from
plan to result, read why something failed, add and update a node, change a setting. What was slow or unclear, and fixed:

- **Search in the sidebar:** each result has its date and up to two lines of its title, the tooltip has all of it, and Enter
  opens the first one.
- **A task that failed** names the subtask, the machine and the reason, and says how many were not started. Only the newest
  failure has **Try again**; the plan card no longer offers the same thing under another name (`failBody` in `web/thread.js`).
- **A finished task** has **Show changes** beside **Download .zip**. **Files** opens with a file in it.
- **The plan editor** lists the subtasks to start after by name, as boxes to tick, and opens at its top. Waiting subtasks name
  what they wait for.
- **Load on N nodes it fits** asks first when it would replace models in use, and names them.
- **Updates:** the line on the Nodes page has no tick when the last check failed or nodes run another version, and says why.
  The table opens a group only when it has something to update and lists what is being updated first. In a node's details the
  version chip is the button that updates it.
- **Add node** offers to load a model on the node that just joined. Systems go by their usual names (`sysName` in `web/app.js`).
- Projects say **Needs you** like the rest of the UI; a failed model load is told once; Send keeps the right edge beside an open pane.

Found and left: the project list is sorted by name, not by last use; job names carry the planner's ids ("Writing t3", made by
the controller).

Two layout changes the owner chose from a mockup on 2026-12-26 followed in a second PR:

- **A node's details** open with the model, its whole name and its buttons, then a failed load; the meters follow, and the charts
  fold into one line that stays as it was left (`histFold` in `web/nodes.js`).
- **A task in a project's pane** has one heading row, as beside a plain chat: ‹ goes back to the threads.
