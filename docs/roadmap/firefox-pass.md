---
title: Firefox and WebKit pass over the whole UI
status: Built (this PR); checked with Playwright's Firefox 155 and WebKit 26.6 on Linux, not in a desktop Firefox, real Safari or on real phones
size: M
release: 1.0
e2e: taskmenu.py, projmenu.py, chatsidebar.py
---
Every browser script in `testing/e2e/` now runs in Firefox or WebKit as well as Chromium: `OUTPOST_E2E_BROWSER=firefox` (or `webkit`) picks the engine through `testing/e2e/pwlaunch.py`, and the nightly E2E workflow runs the full set in Firefox on `dev`. The first Firefox run found two real faults, both fixed: Shift+F10 and the menu key did not open the sidebar, project and group menus in Firefox (and never on macOS, which sends no menu event for Shift+F10), so `web/app.js` now opens the menu from the key itself on items that list Shift+F10 in `aria-keyshortcuts` and swallows a browser's own keyboard menu event that follows; and the unsaved-changes guard threw "page is not defined" when Firefox unloaded a project thread frame that was still loading (`web/guard.js`). The other Firefox failures were test code that only worked in Chromium (page-made paste events, frame lookups, a select's text, the microphone permission, a CDP touch press, drags past the window edge, console noise from an aborted state stream). Untested: desktop Firefox with a GPU (headless Firefox here has no WebGL, so the 3D viewer's drawing is checked in Chromium only), Safari on a real Mac or iPhone.
