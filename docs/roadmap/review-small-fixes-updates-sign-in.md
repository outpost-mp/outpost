---
title: Small review findings in updates, install and sign-in
status: Built (this PR); untested on real Windows and real Macs
size: S
manual: Covered by Go tests only (review_lows_auth_test.go); the Windows and macOS install steps have never been run on a real machine
---
The Low findings of the December 2026 line-by-line review for updates, install and sign-in that were still real (UP-5 to UP-12, AU-6 to AU-10, AU-12, AU-13, CL-5, D1-6; AU-11 had been fixed since).

- **Updates:** what is left of a cut-off download belongs to one release and is never continued with the next one's bytes (that failed the update and could stop a rollout). A stored program that does not match its record (a crash or a full disk while it was stored) is not offered. On GitLab and Gitea older pages of releases are searched too, so many branch builds no longer hide the newest normal release.
- **Install:** installing a newer program by hand ends an earlier rollback; the machine used to go on starting the old version. On Windows the running node is stopped only once the join code has worked. On macOS the install waits until the old service is gone before it starts the new one, and tries twice.
- **Accounts:** a damaged `users.json` is read from its second copy (`users.json.bak`, new, always the same accounts), and if that is damaged too the controller stops and says so. It used to replace every account with one admin.
- **Sign-in:** wrong passwords from one IPv6 network (/64) count together. An invite link's token is not written to the request log. A signed-in session whose account is gone gives its request nothing, in the held-plan and MCP checks too.
- **Config import:** the saved ntfy token does not follow an imported file to another server. The export no longer reads saved tasks while they change. A backup passphrase that cannot be stored is an error.
