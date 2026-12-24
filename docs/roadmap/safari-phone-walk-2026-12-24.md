---
title: Safari engine and phone walk of the whole web UI, Dec 24
status: Built (this PR); WebKit, Chromium and Firefox on the e2e rig; untested in real Safari, on a real iPhone and on the real cluster
size: S
e2e: safariphone.py, tightfit.py
---
Every page, dialog, menu and main flow looked at in Playwright's WebKit (Safari's engine, but not Safari itself) at 1440, 1280, 844 (a phone held sideways), 820 and 390 px, and in Chromium at 390 px, light and dark, with 25 nodes in the lists. A sidebar of 3,400 rows and a chat of 3,000 messages behave the same in WebKit as in Chromium. What was wrong:

**In every browser:** a page opened by a link kept the scroll place of the page before (Models opened 400 px down after a scroll on Nodes); it now starts at its top, and Back still returns to your place. The "jump to latest" arrow of a long chat stayed on a new chat. Words in a chat's table were cut in two when the table was narrow.

**On a phone:** short pages were 47 px taller than the screen and scrolled for nothing; zooming in with two fingers shrank the chat to half its height; the help of a slash command was cut off; the close button of a node's settings fell to a second line; the marks under Load model's context slider overlapped.

**In Safari's engine:** dropdowns came as the browser's own gray boxes, so every dropdown now draws the same small arrow in every browser; hints in empty fields looked like typed text in dark mode; Safari on an iPhone or iPad zooms in on small fields, which the page now asks it not to do (zooming with two fingers still works there).
