---
title: Error messages that say what to do
status: Built (this PR); untested on the real cluster
size: M
release: 1.0
e2e: errorwords.py
---
Every error a person can meet says what went wrong and what to do about it, in the web UI, the command line client, the API and the logs. `explain.go` holds the shared part: advice for causes that come from the system or the network (disk full, no permission, connection refused, no answer in time, a name that cannot be looked up, an expired certificate, a dropped connection), plain words for another server's HTTP status, and the common answers (a missing item, an unreadable request, an offline node). `writeJSON`, `errf`, stored failures and log lines go through it. About 200 other texts were rewritten by hand.

In the web UI a controller that does not answer, a sign-in that has ended and an answer without a text now have their own words instead of "Failed to fetch", "login required" or an empty pop-up, and a pop-up stays long enough to read. The rules are in `docs/DESIGN.md` section 8 and `error_text_test.go` keeps the empty phrases out.

Not covered: the llama.cpp install and pooling files, which another change was editing at the time, and texts that come from llama.cpp, git or a connector, which are passed on as they are.
