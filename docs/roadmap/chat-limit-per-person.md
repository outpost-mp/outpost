---
title: The chat limit is per person, and archiving frees room
status: Built (this PR)
size: S
manual: Unit tests TestChatRoomIsPerPerson and TestCadDoubleAskStartsOneRun; nothing on the lab cluster exercises 500 chats.
---
The limit of 500 chats was one number for every account together and counted archived chats and project threads, so one person could use up everyone's room, and a long-time owner would reach "too many chats" with a nearly empty sidebar. The limit is now per person and counts only active chats that are not project threads; a separate ceiling of 20,000 covers the whole store (`cmd/outpost/chat.go`, `chatRoomLocked`, used by every place that makes a chat). The message now says "archive or delete some first". Also in this PR: two asks at once on one 3D model start one run instead of two (`cmd/outpost/cad.go`; review ids P2-5 and P2-4).
