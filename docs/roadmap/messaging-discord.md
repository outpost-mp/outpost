---
title: Discord: alerts, approvals and chat from a phone
status: Built (this PR); untested with the real Discord and on the real cluster
size: M
release: 1.0
e2e: discord.py, leaks.py
---
The second app the owner chose (2026-12-27), on the base built for [Telegram](messaging-telegram.md), with the same abilities and the same limits on them.

- **Connection:** one outgoing WebSocket to Discord's gateway with the direct-messages intent only, no privileged intent. Sessions are not resumed: after every connection the direct messages since the last one handled are read, each handled once. Connections that keep ending are made again more slowly, and none is made when few of the day's 1,000 sign-ins are left, because Discord cancels the token at the end of them. Local-only mode ends the connection.
- **Linking:** the code alone, because Discord opens its own menu at a "/". Messages from servers, other bots and webhooks are not read.
- **Messages:** nobody can be pinged, no previews, and a link always shows its address. Buttons are receipted at once, since Discord allows three seconds.
- **Code:** `messaging_discord.go`; the shared part gained a form with a known length and a client per app. No new library.
- **Limits:** no pictures or files in; buttons and "/" commands used while Outpost is off are lost; blocking the bot does not end the link, because Discord gives the same answer when no server is shared.
- **Untested:** the real Discord servers and apps, real models' Markdown in Discord, the real cluster.
