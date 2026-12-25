---
title: Faults found by reading the Settings, Usage, Skills and setup wizard code
status: Built (this PR); untested on the real cluster, in Safari and in Firefox
size: S
release: 1.0
e2e: read_settings.py
---
Fixed, all in the web pages:

- Usage: an amount the box cannot read (`2-5`, or letters in Firefox) is refused instead of turning the monthly cap or the electricity price off.
- Usage: a chat search, second opinion, pull request review or instructions draft under Most expensive opens its chat or project, not "no such task".
- Usage: a slow answer for the month left a moment ago no longer brings that month back.
- Usage: a person who is not an admin is no longer told "no monthly cap", which the page cannot know.
- Settings: a color picked under Name and color without changing the name raises the save bar, so it can be saved.
- Settings: the save bar compares with what is saved now. It no longer shows for a box that was only clicked, or after **Use defaults** (health colors), **Send test** (notifications), **Reset** (name and color) and **Clean up now** (storage) saved their card, and Discard goes back to the newest saved value.
- Settings: a typed backup folder, reverse proxy or CORS origin stays when the page reads the settings again or another Connect a tool tab is opened.
- Settings: a cap per task that is not above 0 and at most 1000 is refused with a message instead of being dropped after "saved".
- Settings: the monthly cap question after the first cloud key asks again when the answer is not an amount; before, it saved "no cap".
- Settings search: a plain user who finds only admin cards reads "No settings match" instead of a blank page.
- Skills: **Upload new version** shows the new version at once, so Edit and Save no longer put the old text back over it.
- Skills: Discard after a click on the skill that is already open closes the editor.
- Skills: **Try in chat** and **Edit in chat** keep the message being written in Chat.
- Skills: the search box takes Japanese, Chinese and Korean input methods.
- Setup wizard: **Show the command** for a NAS works again after the same mistake twice.
- Setup wizard: a skipped step puts the saved name, color and privacy choices back, so the last page reports what is in force.
- Setup wizard: Enter that accepts a word of an input method no longer leaves the Name step.

Found and left:

- The backup folder, reverse proxy and CORS boxes keep their own Save button and are not part of the save bar: the Backup card also holds the passphrase for a download, which would then count as an unsaved setting.
