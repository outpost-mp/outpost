---
title: Settings saves, Usage and banners walked in three browsers
status: Built (this PR); untested in real Safari and on a real phone
size: S
release: 1.0
e2e: notices.py, refusedsave.py
---
Every group of the Settings page saved and refused, the Usage table per API token, the mount-a-share command and the notices at the top, used by hand in Chromium, Firefox and WebKit, desktop and phone width, light and dark. Fixed:

- When a save was refused, a pasted key (OpenRouter, Brave, Hugging Face, ntfy, update token) was wiped from its box. It stays until it is saved.
- After a refused save the **Advisor** kept showing the refused model as if it were chosen.
- A notice at the top (safe mode, a damaged file, a full disk) pushed the message box of a chat below the screen. The page now makes room for it.
- That notice said "A saved file was damaged" also for safe mode, a model check and a failed backup. It says "For you to check:".
- Usage called chats with paid models "tasks", and the address box of the mount form was 45 pixels wide on a phone.
