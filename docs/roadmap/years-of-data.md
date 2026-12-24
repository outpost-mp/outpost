---
title: Fast with years of data
status: Built (this PR); measured on a cloud machine with made-up data, untested on the real cluster
size: M
e2e: yearsdata.py
---
A made-up data folder of about five years of heavy use (8,000 chats, some with 4,000 messages, 5,000 tasks, 60 projects, 1.1 GB) was opened with a real controller and a real browser. The controller coped; the web page did not, because it drew every task, chat and message each time one of them changed.

- **Sidebar.** Each section draws its first 150 rows and a **Show 150 more** link (`SIDE_ROWS`, `web/groups.js`). What is working, waiting or failed in the last 30 days sorts first and is always drawn; an older failure no longer stays above newer work but sits under its date. Finished tasks are ordered by their last activity instead of when they were created, and the open item always has its row. Search and filters look at everything. A redraw went from about 600 ms to 10 ms, a page load from 1.9 s to 0.3 s.
- **Long chats.** A chat of more than 150 messages opens with its last 100, and **Show earlier messages** adds 200 at a time without moving what is being read (`CHAT_ROWS`, `web/chat.js`). Opening a chat of 4,000 messages took over 2 seconds of a frozen page, again after every answer; now under 0.1 s. Someone who asks for all the earlier messages, or follows a quote far back, gets the slow page until the chat is opened again.
- **Less to send.** The task list, chat lists, a chat and a project's overview are compressed when the browser takes gzip (the task list: 1.5 MB to 280 KB).
- **The chat list no longer holds up every chat during a slow save.** The chat list, built each second while a page is open, kept the lock of all chats while it waited for one that was being saved (`chatSummariesArch`).
- **A quoted message.** Clicking the quote above a reply left the chat; it now scrolls to the quoted message, also when that one is not drawn yet.

Measured and left alone: start-up 2 s (3.6 s with a cold disk cache), memory about 1 GB after use, search 0.2 s, backup 9 s for 316 MB, saving a chat of 4,000 messages 30 ms.

Tests: `testing/e2e/yearsdata.py` (browser) and `cmd/outpost/perf_years_test.go` (controller, `sh testing/run_all.sh perf`), both nightly.
