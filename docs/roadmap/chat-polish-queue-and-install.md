---
title: Queued message survives a reload, same-title rows show a time, installable web app checked
status: Built (this PR); the phone and tab behaviour were not tried on real devices
size: S
manual: Browser behaviour (sessionStorage, sidebar rows, Add to Home Screen); the manifest and icons are covered by TestWebManifestAndIcons.
---
Three items from the 2026-12-09 improvements list. **REL-7:** the one message queued while an answer streams is kept in `sessionStorage` per chat (`web/chat.js`, `chatQueueSave`, `chatQueueRestore`), so a reload or switching chats and back keeps it; if the answer has ended by then the text goes back into the box instead of being sent unasked. **USE-2:** sidebar rows with a same-title neighbour show a short time on the right (`web/app.js` `sideTitleLine`, `web/groups.js`, `.side-when`). **USE-3:** found already built (`web/manifest.json`, `web/icons/`, head tags in `index.html`, no service worker); this PR adds a test that the manifest parses and every icon it names exists in the embedded UI. **Folded live answer** (Mark's screen recording, 2026-12-09): while a chat answer streams, its text now sits behind a closed "Writing the answer…" fold (`chatWriteFold` in `web/chat.js`) and shows normally once saved; a click opens it to watch. Only stills of the recording were looked at; not tried in a browser.
