---
title: Project settings in sections
status: Built (this PR); tried against the rig only, not the real cluster or a phone
size: S
release: 1.6
e2e: projsettings.py
---
The Project settings window was one long scroll that mixed settings with actions. It now has five sections on the
left (**General**, **Repository**, **Models & spending**, **Checks**, **Nodes & permissions**), shown one at a time,
with **Save** always in view and a dot on each section that holds something not saved. A saved access token or SSH
key can be replaced or removed, never read. **Review a pull request** moved to the project's menu, **Clear project
chat** is only there now, and the second server for checks is saved by the same **Save**. On a phone the window
fills the screen and the sections are a row of pills. Code: `web/project.js`, `web/ciserver.js`, `web/style.css`;
checks in `testing/e2e/projsettings.py`.
