---
title: Web page faults from the whole-repo read
status: Built (this PR); untested in Safari and Firefox and on the real cluster
size: S
e2e: fable_web.py
---
Nine small faults in the web UI, found by reading. Each was first reproduced by `testing/e2e/fable_web.py`, which
failed on all nine before the fix.

- **Blocked tab storage** stopped the whole page from redrawing (the missing-chat notice read it without a guard).
- **Esc with a file open beside a thread** closed the file instead of the `/` list, the ＋ menu or the help card,
  and also when it only cancelled a word being typed with an input method.
- **The help card** described the Ask | Task | Research switch in projects, where it is hidden, and not in plain
  chats. In a project it now points to the ＋ menu.
- **The Send button** did not change when Task or Research was picked in the ＋ menu, or its chip removed.
- **A redraw held back** while the mouse was down left Edit and Regenerate on during an answer.
- **Edit and resend** in the right-click menu was offered for a message that had started a thread.
- **Copy** of a messaging link code said nothing, also when it failed.
- **Test links** pressed again started another test and another poller.
- **The setup wizard** could make two join codes when the controller was slow.

Untested: real Safari and Firefox, real input methods, a phone, the real cluster.
