---
title: Bug hunt of the merges #1098 to #1105
status: Built (this PR); untested on the real cluster
size: S
manual: Unit tests in `sealed_test.go` and `messaging_discord_test.go` failed before the fixes. By hand, press Check now for Hermes in the evening and look the next morning whether a new version was installed.
e2e: sealedapps.py
---
A read of what merged to `dev` from #1098 to #1105: MCP for every account, Telegram and Discord, Hermes and OpenClaw run by
Outpost, and the Integrations page they share.

**Fixed**

- **A restart of the controller cut off the download of Hermes or OpenClaw (over 1 GB), or left an update half done.** An
  installation, update or removal now counts as a transfer, so a controller update waits for it. `transfersLocked` in
  `restart_hold.go`.
- **A restart or "Delete data" pressed during an update counted as the new version failing.** With one account that took
  everyone back to the version before, and the new one was never tried again at night. `comesUp` in `sealed_install.go`.
  Deleting somebody's data at that moment, or while the app is looked after, also no longer makes a new empty record.
- **Check now in the evening cost that night's automatic update.** It is due now unless Outpost looked in the same night.
- **Check now said "is up to date" after a check that had failed**, right after the message with the error.
- **Hermes and OpenClaw could not hand a short question to a smaller model.** Their own prompts need 64,000 tokens
  of context, and that rule was also put on `ask_local_model`, which they are told to use for this.
- **Messages sent to the Discord bot while Outpost was away were lost after a quiet week.** Telegram numbers its messages anew
  after a week, Discord does not, but the rule for that was used for both.
- **The app could be switched on through the API while it was being removed**, which could leave a copy running that Outpost no
  longer knew. This is refused now.
- The message for linking an app without a bot named the wrong page in Settings.
- Tests only: a stand-in for llama-server failed its test when another test's program took its port first. It says so in
  llama-server's words now, so the node takes another port as it does for the real one.

**Found and left**

- With **Restart now** in the middle of an update of Hermes or OpenClaw, the new version stays without the check
  whether most copies started. Each copy still says why it does not start.
- A version counts as bad also when systemd itself failed for a moment while it was tried. **Update now** tries it again.
- A download of an app that runs already is not cut off when local-only mode is switched on.
- Discord: when a chat could not be read after a connection, newer messages arrive, and the next connection fails before it is made,
  the messages in between are not read again.
- After the controller is uninstalled, copies of the apps run for up to ten minutes more, then end by themselves.

**Untested:** the real cluster, the real Telegram and Discord, an update between two real versions of Hermes or OpenClaw.
