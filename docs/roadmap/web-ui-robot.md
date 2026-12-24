---
title: A robot that uses the web UI at random
status: Built (this PR); run in Chromium and Firefox on the test rig, untested in Safari's engine and on the real cluster
size: M
e2e: robot.py, robotfinds.py
---
`testing/e2e/robot.py` uses the web UI at random, as an admin and as a plain user, on computer and phone sizes, on a cluster with months of data where other work goes on. How to run it and what it looks for: `testing/README.md`, *A robot in the web UI*. A 4-minute version runs every night with a new seed.

What it found first, all fixed and checked by `robotfinds.py` unless noted:

- **A plain user could work greyed-out controls** on the Nodes and Models pages and in a node's settings: with the keyboard, by pressing a switch's label, and with links such as Set hours and Reset. The controller refused each one, so nothing was changed, but an error came up. They are now dead without the mouse too (`users.js`).
- **A plain user was offered what only an admin may do**: pausing all schedules, the monthly cap, the price of electricity, downloading an image model and accepting its licence. Claude and OpenRouter were the default planner of someone who may not spend money, so starting a task failed.
- **Back or Forward with a dialog open** left the dialog over the next page, where its buttons asked for the task `null`. The dialog now closes with its page; a question is answered with no.
- **An unsent chat message was lost** by a reload, and in a project by opening another page; one written in chat A went along to chat B. Fixed in [many-tabs.md](many-tabs.md); text typed while a project is still opening, then left, is kept since this PR (`tabs.js`).
- **A file saved by hand opened its dialog again** over the page the person had gone on to.
- **Export in a chat that does not exist** ended in a script error.
- **The plan editor lost what was being typed** when news about the task drew the conversation again. It now stays as it is until its rows change (`thread.js`). Its buttons, and those on the Skills page, gave a script error when pressed while the page was changing.
- A schedule without its own limits said **"undefined fix rounds · tests undefined min"**.
- **A download that failed replaced the whole app** with the error's raw text; downloads now stay downloads.
- The two switches for what MCP may do were shown to plain users.
- Hidden words in table heads made Nodes scroll sideways on a phone.
- A file whose indexing had only just begun said **Indexing NaN%**; a task's bar did not fit the project pane on a 1024 px screen; the Advanced choices of an artifact folder were wider than a small phone.
- Opened at Settings, the page asked for the connector, server and certificate lists before it knew who was signed in, which a plain user is refused.

Memory: about 3,000 actions in one page without a reload took the page from 4 to 9.5 MB, with no more elements or listeners than at the start. Nothing the robot typed ran as HTML.
