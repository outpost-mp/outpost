---
title: Live lab checks as a plain account, beside the admin
status: Built (this PR); not yet run on the real cluster
size: M
release: 1.5
checks: live.user-read-files, live.user-edit-files, live.user-features, live.user-privacy, live.user-saved-tasks
---
Every live check so far ran under the lab's API token, which is the admin's. Accounts with the role user take other paths through the controller (the scope gate, owners of chats, projects and saved tasks), so the live tier now also works as one. The checks sign in as the admin, make or switch on the standing account `lab-user` (role user), set its password to a random value through a fresh invite link (never kept), and make an API token for the run from the account's own session. At the end the token is revoked and the account is switched off again; a user cannot be deleted, so the account stays, as does what it owns. If a run is killed, the next run switches the account off before anything else, which also ends its tokens.

- `live.user-read-files`, `live.user-edit-files`, `live.user-features`: the existing live checks, run again as the plain account: reading Word, Excel, PDF and a picture; editing JSON and Word through Run code and making a spreadsheet; making a skill in a chat, looking through past chats, search, message versions, and a project of its own with instructions and files. Settings the checks need are still set by the admin; the plain account's own preferences are set and left.
- `live.user-privacy`: the two side by side. The plain account cannot open, list, find, write in or delete the admin's chat, its own chat's look-up tools do not give it the admin's text, admin routes refuse it, and the admin's project is closed to it until shared with "use", open while shared (the instructions reach its chat, and it cannot delete the project), and closed again after.
- `live.user-saved-tasks`: the account keeps two saved tasks between runs ("Lab saved task: hello file" and "Lab saved task: line count"; made the first time). The first is run for real and must finish. The admin's saved task is not listed for the plain account and cannot be run by it.

Not covered: what a plain account's code runs can reach compared with an admin's, a second plain account, and the browser (these checks use the API).
