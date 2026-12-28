---
title: Fuzz tests for Telegram, Discord and connector input
status: Built (this PR); runs on the build machine only
size: S
release: 1.5
manual: Go fuzz tests (sh testing/run_all.sh fuzz, and the nightly full run); nothing here needs the cluster
---
Go fuzz tests for the outside input added since the first fuzz pass, run by the same `sh testing/run_all.sh fuzz`:
`FuzzTelegramUpdates`, `FuzzTelegramButtons` and `FuzzDiscordEvent` (a message or pressed button from the linked account or a stranger, through to the reply), `FuzzMessagingText` (splitting and marking up answers to each app's size limit), all in `cmd/outpost/messaging_fuzz_test.go`, and `FuzzConnectorReply` (`mcp_client_fuzz_test.go`: what a connector's server answers, such as Home Assistant's, read as a tool list and a tool result, without the token coming back out). `FuzzModelAPIBody` has three new saved inputs shaped like Home Assistant's requests (`testdata/fuzz/FuzzModelAPIBody/`).

Nothing was found, so no product code changed. Not covered: the Discord gateway connection itself (the test decodes its messages as the session does), a connector's OAuth sign-in replies, and the real Telegram, Discord and Home Assistant.
