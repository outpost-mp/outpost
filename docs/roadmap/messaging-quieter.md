---
title: Messaging apps send less by default
status: Built (this PR); untested with the real Discord and Telegram and on the real cluster
size: S
release: 1.0
e2e: discord.py, messaging.py
---
The owner asked whether the Discord bot should send him everything or only answer what he sends it, and chose (2026-12-31) a setting per linked account, **Send me**: **Replies plus what needs me** (the default, also for links that exist), **Only replies**, or **Everything** (as before).

- **Started on the phone:** a task from `/task`, or one a phone chat starts (`Task.Via`), sends all its updates whichever choice is set, in the app it was started in. So does one acted on there (approve, change, answer, or asking for files that are not ready), from then on.
- **Default, everything else:** questions, plans to approve, pauses, stalls and failures. Finished tasks, the morning summary and the weekly report are left out.
- **Code:** `msgWanted` in `messaging.go`, `msgAlert` in `messaging_acts.go`, `web/messaging.js`. Browser, ntfy and webhook alerts are unchanged.
