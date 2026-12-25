---
title: Reading the web UI, what every page shares
status: Built (this PR); untested on the real cluster, in Firefox and Safari, and with a real input method
size: S
e2e: read_shared.py
---
The files behind every page (sign-in, live updates, dialogs, drafts, the palette, the page itself) were read line by line. What was wrong, and what happens now:

- **Signing out left things behind.** The next person on the same tab saw the first one's open chat for some seconds, and their picture prompt and drafts for good. Signing out now loads an empty page and deletes the drafts kept in the browser. The same happens when a session ran out and somebody else signs in; their drafts also go when that happens in a browser opened later (`tabLeave`, `tabOwner` in `web/tabs.js`).
- **The same person keeps everything.** When only the session ran out, open dialogs, the preview and the setup wizard are hidden under the sign-in page and are back after it, with what was typed in them. They used to lie on top of it.
- **The sign-in page stays still.** An open Add node dialog took the focus out of the name box every 3 seconds.
- **Sign out that did not arrive.** The page looked signed out while the browser was still signed in. It now says so and stays. Without an answer about the name box it asks again, so nobody but the first admin is locked out.
- **Live updates come back after an outage** (`stateRetry`, `web/app.js`). A tab that lost its stream asked for everything every 2 seconds until it was reloaded. It now opens the stream again when the controller answers, then at most once a minute, up to every 10 minutes while that fails, and asks on until the stream works. Behind a proxy that swallows streams it keeps asking, as before.
- **A reload after an update** threw away an unused prompt on the Images and 3D model pages.
- **Rename on a phone** showed nothing and froze the sidebar list. It asks in a dialog when the row is not on screen.
- **Long drafts** were cut to 20,000 characters without a word. The limit is 200,000, and a draft that was cut says so.
- **Smaller ones.** A good invite link opened after a bad one has its form. The palette offers plain users no admin entries and stays closed during the setup wizard. The Enter that picks a word in an input method no longer ends a rename or runs a command. A job that is gone no longer shows the job looked at before. A cancelled "Other…" in a plan leaves the choice as it was. The invite and first-run pages have the look of the sign-in page. On a phone, Recent activity has no labels of the people table, the Schedule dialog fits, and Scheduled shows the next run. The spending cap per task field names its upper limit.

Found and left: the address for the ssh command in Add node, panel widths and folded groups are kept per browser and not per person. Another tab that shows the first person's page hides it with its next request to the controller, and loads again once somebody else signs in.
