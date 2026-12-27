---
title: Telegram: alerts, approvals and chat from a phone
status: Built (this PR); untested with the real Telegram and on the real cluster
size: L
release: 1.0
e2e: messaging.py, leaks.py
---
The owner chose Telegram first, then Discord, and both steps of the plan (2026-12-27). An admin connects a bot of their own under Settings → Display and alerts → Telegram; each person links their account with a single-use code and a confirmation in the browser.

- **Alerts and answers:** the events selected under Notifications, for the person's own tasks (cluster events for linked admins). Approve or change a plan, answer the planner one question at a time, get a finished task's zip on tap.
- **Chat and commands:** a plain message is a chat that is also in Outpost; `/task`, `/tasks`, `/status`, `/stop`, `/new`, `/unlink`, `/help`.
- **Safety:** outgoing long polling only; bound to the permanent account number, one-to-one chats only, strangers get no answer; the account is checked again for every message, and actions pass the web UI's own gate; plans and questions by fingerprint; held plans, settings, model loads and SSH stay in Outpost; the update number is saved before acting, so nothing runs twice; a request older than 10 minutes asks first; link previews off; the token encrypted and hidden from errors.
- **Code:** `messaging.go`, `messaging_acts.go`, `messaging_telegram.go`, `web/messaging.js`. No new library.
- **Limits:** no pictures or files in; unanswered buttons keep working after a restart, but answers already given to earlier questions of the same set are asked again; alerts waiting for a connection are kept in memory only.
- **Untested:** the real Telegram servers and apps, real models' Markdown in Telegram, the real cluster.
