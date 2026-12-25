---
title: Project pages, file viewer and memory, read line by line
status: Built (this PR); untested on the real cluster
size: S
e2e: read_project.py
---
A read of `web/project.js`, `web/files.js` and `web/memory.js`, with each fault tried in a browser before it was fixed.

**Fixed**

- **Back in a project with threads.** Opening a thread in the pane put an extra step in the browser's history, so Back changed
  the pane and not the address: a blank pane, or another thread than the address said, where a message then went. Back and
  Forward now take both along (`pjFrame`), also after a reload.
- **Project settings kept what was typed before Cancel**, and Save then said "Saved" without saving it. The dialog starts from the saved settings each time.
- **Draft from the files** no longer lands in another project's settings when that dialog is open by the time the draft comes.
- **Add to instructions and Dismiss** on a suggested rule leave everything else typed in the dialog; an added rule goes after the typed text.
- **New project says when its files were not uploaded** (disk full, connection lost, over 4 GB); it said "Project created".
- A project file opened a second time stayed on "Loading…".
- A slow file's text or error could show under the name of the file opened after it, in both file viewers.
- When a project's details cannot be read, what is on screen stays, and a page with nothing yet says "Loading…" instead of "No files yet".
- **People who can only use a shared project** no longer get Upload, Add instructions, delete and Searchable files buttons that are refused; they
  read the instructions in the Context tab. People who can edit no longer get Rename or Searchable files, which are the owner's.
  For both, Searchable files stayed on "Loading…"; it now says whose they are.
- A memory of a deleted project keeps its place when its text is edited; it silently became one for every chat.
- An open edit of a memory survives adding or forgetting another one.
- Searching projects for something that is not there says "No projects match."
- The Enter that picks a word in Japanese, Chinese or Korean no longer adds the memory or saves the project settings.
- Deleting an uploaded folder called "constructor" asks about the right number of files.

**Found and left**

- Following a link to another thread inside a thread in the pane changes the pane only: the address keeps the first one until Back.
- `docs/access.md` says that Can edit includes the project's searchable files, and the Share dialog says only the owner has them. The controller
  refuses them to everybody but the owner (`/api/stash/{id}` belongs to a person, `userdata.go`), and the page now follows that.
