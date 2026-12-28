---
title: Restore or delete chats that have only their second copy
status: Built (this PR); untested on the real cluster
size: S
release: 1.6
manual: Unit tests (lost_chats_test.go) cover who is asked, restore and delete; the notice itself was looked at by hand on the e2e rig
---
A chat whose file is missing while its second copy is there used to be a long notice telling the person to rename or delete
files and restart the controller. It is now a short notice with Restore and Delete for each chat and for all of them
(`cmd/outpost/lost_chats.go`, `POST /api/lost-chats`, `renderLost` in `web/app.js`). Each person is asked about their own;
an admin also about ones with no owner left. Deleting a project or an account takes its missing chats along.
Current versions do not leave such a copy when a chat is deleted (the copy goes first); a rollback to before 1.5.16
deletes the copies beforehand (PR 944). Untested: real cluster, Windows, macOS, Safari.
