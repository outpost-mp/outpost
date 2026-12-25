---
title: Bugs found by reading the Artifacts, attachment, preview, Markdown and connector pages (2026-12-25)
status: Built (this PR); untested on the real cluster
size: S
e2e: read_artifacts.py
---
A read of `web/stash.js`, `fileview.js`, `preview.js`, `tools.js`, `connectors.js`, `programs.js`, `httpapis.js`, `sshservers.js` and `markdown.js` on 2026-12-25, and the fixes. No new features.

**Answers and previews**

- A copied code block keeps its tabs, so a copied Makefile runs (each tab became four spaces).
- A web address in an answer ends at a closing curly quote and at Chinese or Japanese punctuation.
- Badges (a picture inside a link), links with a number in brackets as their text (`[1]`, as sources are often written) and bold over a line break are drawn instead of showing their marks. Bold around a single character no longer takes in the text up to the next bold.
- Thousands of blank lines after a list item, or a long run of spaces, brackets or dots, no longer freeze the page (20,000 blank lines took one to three seconds for each redraw, now a few milliseconds).
- A preview card appears for a document in four backticks and a page in `~~~`, and a page with three backticks in its script is whole on its card.
- The preview panel closes when another page, chat, task or project is opened. It stays while the same one is open.
- **Save to project** offers the open project each time, not the one chosen last.
- Page Down, End and the arrows scroll a text file or table in the file viewer, and Tab reaches it.

**Attachments**

- A message or task reply waits for a file, picture or link that is still being read; it was sent without it. A chip shows the wait when it takes longer than a moment.
- A file or link that is read after the box was cleared is dropped with the rest.
- Dropping a file of a type that is not read says so.
- A large picture with transparent parts gets a white background when it is scaled down, not a black one.

**Artifacts**

- A file dropped on the "Drop files here" box is uploaded once, not twice.
- An upload that ends after you opened a chat no longer takes you out of that chat.
- A search shows only the answer to the newest question in the open folder, and its error stays on the page.
- **Cancel** on a new passage size puts the old size back in the list.
- Two folders, or two connectors, ticked quickly in a chat are both kept.

**Connectors, nodes and settings**

- A chat's connectors show beside ＋ at once, not only after ＋ was opened. One failed request no longer hides Connectors until a reload, and a connector added or repaired since shows without one.
- Pressing **Add** twice for a slow connector adds it once.
- A typed password or token stays in its box when saving it fails or when another box in that list is ticked.
- A node's log is always that of the chosen source.
- **Check cluster** and **Test links** ask again after a failed request; their button stayed off.
- Saving the clean-up with an empty number of days says so; it switched the clean-up off.

**Found and left**

- "Chats by size" shows the 100 largest and does not say that there are more: that needs a change in the controller (`chatDiskUse`).
- A preview card needs its code block to start on a line of its own, as the answer above it does. A block that starts in the middle of a sentence had a card before and has none now.
- Strikethrough and `__bold__` over a line break are still shown as marks.

Untested: Firefox, Safari, a real phone, a real mouse drag on the drop box, and real connectors, SSH servers and APIs (the script answers for them).
