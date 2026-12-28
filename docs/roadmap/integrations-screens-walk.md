---
title: Rough spots on the Integrations, certificate and missing-chat screens
status: Built (this PR); walked in Chromium, Firefox and WebKit; untested on a real phone, real Safari and the real cluster
size: S
e2e: sealedapps.py, messaging.py, discord.py, trustcert.py
---
The screens that landed on 2026-12-27, walked as an admin and as an ordinary account:

- Every card under **Settings → Integrations** starts closed (Hermes and OpenClaw used to start open), and help text
  inside a card is shown whole, without **More** links.
- An ordinary account is no longer shown an admin's steps in the Home Assistant card, a link to an admin-only page, or
  the warning about what Telegram or Discord can see while no bot is connected.
- **Not me** and **Link this account** stay side by side.
- On a phone, `outpost-ca.crt` has its **Download** button below its description, and the fingerprint to compare is
  shown whole.
- A long list of missing chats scrolls by itself, so that it does not push the page away.
