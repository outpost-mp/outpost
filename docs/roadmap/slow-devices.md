---
title: The web UI on slow laptops and phones
status: Built (this PR); measured in Chromium with a slowed-down processor and link, untested on a real slow laptop or phone
size: M
e2e: slowdevice.py
---
The web UI measured with the processor slowed down 4 and 6 times, on a link of 1.6 Mbit/s with 150 ms delay, in laptop and phone sizes, with 14 nodes, 500 tasks, 400 chats and a chat of 400 messages. What made it slow, and what was done. Nothing looks different.

| At 4 times slower | Before | Now |
| --- | --- | --- |
| How busy the page is while an answer is written | 99% | 5 to 17% |
| Page layouts in 2.5 s of that | 86 | 2 to 4 |
| Page layouts for each key typed in a long chat | 3 | 1 |
| Messages drawn again when one is sent in a long chat | 106, about 320 ms | 1, about 70 ms |
| Page layouts when Nodes or Models is opened | 12, 9 | 4, 4 |
| Kept after an hour of news from the nodes | not measured | 0.5 MB more, no more elements or listeners |

- **The moving bar** was moved with a margin, so the browser laid out and drew the whole page 60 times a second for as long as an answer was written. It moves with `transform` now, which the browser does beside the page's own work. The band in the update bar did the same.
- **The words so far** were put together and drawn ten times a second, although they are folded away until somebody opens them. They are drawn only while the fold is open, and then only the blocks that changed (`mdGrow` in `markdown.js`), for at most a fifth of the device's time (`chatLiveFill` in `chat.js`).
- **Sending a message and the end of an answer** drew every message again, because Regenerate, Edit and others are greyed out meanwhile. The list is now drawn in pieces, and only pieces that are different are replaced (`drawParts` in `app.js`); the greying out is done on the page (`data-idle`). A run or a report opened in an older message now also stays open.
- **Every redraw asked the browser what is selected**, which makes it lay the page out first, once per panel. It asks only after the selection changed (`selectionIn`).
- **The message box** measured itself three times for each letter; once is enough while text is only added (`boxFit` in `composer.js`). A message is laid out by itself (`contain: layout`), so typing does not go through all the others.
- **First load**: the page no longer reads the state twice, and the lists no longer wait for the list of models. The task list is not sent again on a change of page when it is the same.
- **A switch in Settings could undo itself** (found while checking this work, not a matter of speed): cards that save themselves wait 0.3 s, and when the settings were read again in that moment, because of another save or another tab, the tick was lost. The read now waits until the tick is sent (`autosaves` in `settings.js`).

Rules for new code: move things with `transform`, never with a margin, `left` or a width. What changes many times a second is drawn only where somebody can see it. What greys out a control in a message belongs in `data-idle`, not in the message's HTML. Nothing in a message may stick out over the next one: a menu is added to the page itself, as the right-click menu is.

Left:

- A first load on such a link takes 4 to 5 seconds, nearly all of it for the 500 KB of the page itself. Chrome keeps nothing of a site whose certificate it does not trust, so with Outpost's own certificate every reload costs that again; with a trusted one it does not. Leaving the comments out of the files that are sent would save about 60 KB, a third of a second.
- Opening a long chat takes about a second at 4 times slower: a hundred messages are drawn at once. Fewer at first would be faster, and would change what is seen.
- Asking for the first data while the scripts are still loading was tried and gained nothing that could be measured, so it was left out.
