---
title: The web fixes of 2026-12-25 in Firefox and Safari's engine
status: Built (this PR); untested in real Safari, on a real phone and with a real input method
size: S
release: 1.0
e2e: inputmethod.py, read_shared.py
---
The fixes from reading the web UI ([web-read-shared.md](web-read-shared.md) and the other `web-read-*.md`) had run in Chromium only. All browser scripts were run in Firefox and in WebKit, and the changed screens were looked at in both at 1280 and 390 px, light and dark. Fixed:

- **A word being typed in Japanese, Chinese or Korean broke off** when the list or chat around its box was drawn again: at every letter in the search of the model picker, and in the edit of a message when anything in the chat changed. The redraw now waits until the word is done, and the box keeps its text, the focus and the caret (`composeOn` in `web/app.js`).
- **Back could show the last person's page.** Safari can bring a page back from memory just as it was left, also after somebody else signed in in another tab. It now stays empty until the controller has said who is signed in (`pageshow` in `web/tabs.js`).
- An answer cut off by leaving the page no longer throws an error in Safari (image settings), and looking for unsent text in a thread no longer touches the sandboxed preview frame.
- The refusal of a used invite link is a sentence of its own.
- `docs/access.md` said that Can edit includes a project's searchable files. The controller lets only the owner change them, as `docs/users.md` and the Share dialog say.

Differences that are the browser's: Safari does not let a second minus sign into a number box, so `2-5` is seen and saved as 25.
