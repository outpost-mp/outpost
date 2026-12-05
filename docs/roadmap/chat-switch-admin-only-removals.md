---
title: Only an admin's chat removes models or turns switching on
status: Built (this PR); untested on the real cluster with real accounts
size: S
release: 1.0
manual: Covered by Go tests (chat_switch_test.go, TestChatSwitchPlainUserCannotAllowOrRemove)
---
Found in the 2026-12-05 code review (second pass, P2-8). Chat's Auto model switching could, from any account's chat, turn on "Let chat switch models" for one node or every node (the Allow card) and remove models from a node to make room. Both change the cluster for everyone. Now only a chat owned by an admin shows the Allow card or runs a plan with removals, and `POST /api/chats/{id}/prompt` refuses `allow_node` and `allow_all` from a plain account. A plain account's chat still loads models already on a node and downloads ones that fit (`chat_switch.go`).
