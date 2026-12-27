---
title: Fixes from reading the web UI's code a second time
status: Built (this PR); checked in Chromium and Firefox on the test rig, untested in real Safari and on the real cluster
size: M
release: 1.0
e2e: again_page.py, again_chat.py, again_art.py, again_project.py, again_tasks.py, again_nodes.py, again_models.py, again_settings.py
---
A second read of every file in `web/`, by fresh eyes, a day after the first one (`web-read-*.md`). Most of what was left were sequences: press something, open something else, and then the first answer arrives. Each line below is what a person saw; every one has a check that failed before its fix. All are fixed.

**The page around everything** (`again_page.py`)

- A task was renamed and the chat box clicked: the focus jumped to the sidebar once the name was saved, in the middle of a word.
- The same after renaming a group.
- On a slow link the answer to a page change came after newer lists had been pushed: a new project or group was gone again until something else changed.
- Dismiss on the notes at the top did nothing at all when the controller refused.
- "Local only" beside the account was missing until Settings had been opened, and stayed after somebody else switched it off.
- The page loads again by itself after an update. Text pasted for an Artifacts folder went with it once the box was left.

**Chat** (`again_chat.py`)

- A chat with one answered question, made without the page.
- A message was being edited, another page was opened for a moment: the edit was gone.
- An edit was sent, another chat opened, and then the edit was refused: its text was gone.
- Instructions saved for a chat not started yet were gone after a look at another page.
- /status in a new chat, another chat opened before the answer: the page jumped away from it.
- What was typed after a command in a new chat stayed behind in New chat when the chat was there.
- A command that was refused after another chat was opened landed in that chat's box.
- "/load on <node>" asked the controller for a model called "on <node>" instead of opening the dialog for that node.
- Two clicks on Branch made two copies of the chat.
- Another chat opened before the branch was there: the page jumped away from it.
- Reply pressed on an answer while a message was still on its way: the quote was thrown away.
- A queued message came back into the box without its picture and document, and nothing said so.
- A queued message with a picture was refused: it stayed "Queued, sends when the answer ends" with no answer to wait for.
- The page was reloaded while a message was being edited: the edit was gone.
- Instructions and Run code set while the chat was still loading said "saved" and were thrown away.
- A reason picked under a thumbs-down replaced what had been typed there.
- One lost request while two models answered, and Compare stopped following them: the answers never came.
- A long dictation of which one part failed: all of it was thrown away, also what had been understood.
- Shift+Tab at the start of a list line sent the caret to the end of the text.
- An address pasted over a selected address made a link of the two instead of replacing it.
- The Up arrow brought back something typed long ago instead of the message that was just sent (one that came back after a reload).
- Signed in on a link to a chat: the chat's own node was shown as Auto, and the next message went to any node.
- Save to project offered projects that are shared for use only, and the controller then refused.
- Save to project with an empty file name did nothing and said nothing.
- Preview, Code and Preview pressed quickly: the preview could stay empty.

**Artifacts, files, images, 3D, memory and skills** (`again_art.py`)

- "Add text" pressed twice added the text twice, and what was typed for the next one while it was sent was wiped.
- The "Uploading 1 of 1" line of one folder stood in the folder opened after it.
- A folder that was deleted elsewhere: Open did nothing at all for a person who is not an admin, and neither did any other failure.
- While folder B was still loading, the buttons of folder A were there and worked on B, or failed with a line of code.
- Two results pressed one after the other: the slower first one came last and stood there instead of the second.
- Search, remove a file, press a result: the passage of another file opened.
- A person who is not an admin was offered "Add Nomic Embed Text", which is refused.
- A folder renamed on the Artifacts page kept its old name on the chat's chip until the page was loaded again.
- A damaged STL opened as an empty box, and so did a good one with bytes after its last triangle.
- A picture uploaded again under the same name: the old one stayed on screen, also after a click on it in the list.
- Alt+Left is the browser's Back; with a file open it stepped to the previous file instead.
- "Use prompt" on a picture of a size that is not in the list left the size empty, and another size was made.
- Settings: a limit the browser could not read was saved as 0, which means keep everything for ever.
- A value typed while the last ones are being rendered was gone when the render ended. A change written for one part was gone after a look at another one. The next description, typed while the first was sent, was wiped.
- Settings opened by its address: every fact of a project said "Project (deleted) only", and no project could be chosen.
- Edit on a second fact threw away what was typed in the first without a word.
- "Remember …?" that was answered came back under the answer when Details was opened.
- New skill, nothing typed yet, then a click on the skill that is open: the editor stayed and the click did nothing. Save pressed twice made two versions. What was typed while a version was being saved went into no version: the box takes nothing then. After a refusal it can be typed in again.
- "Try in chat" on a skill that is turned off led to a message that was refused.
- The skills could not be read: the page said "No skill matches" and "0 of 50 skills".
- "Make it in chat" with unsaved edits: Stay kept the edits, and still put words into the chat's box.
- One failed read of the skills, and Make an image and Make a 3D model were gone from the ＋ menu for good.
- Another node was chosen for OpenSCAD, then the description changed: the card was drawn again and installed on the first one.
- A card with a description typed in it: another skill, or another request, took its place and the text was gone.
- A pasted text was open for editing when a link before it failed: Save changed another text, or none.
- The list of chats could not be read once, and the error stayed for good although it was read again.
- Copy in a node's log said "Copied" also when the browser had refused.

**Projects and groups** (`again_project.py`)

- A starter on the empty project page threw away the message that was being written.
- A task was started, another project opened before the answer came: the answer took the person to a chat that is not in that project.
- A new thread in the pane that starts with a task: the page around it went on naming an empty new thread, and a reload lost it.
- The card of a thread the project chat started stood still: "Thread", done, while the thread had a name and was working.
- Rules typed in a project's settings were lost when a repository was connected from the same dialog.
- Rules over 8,000 letters were cut at the end, and the page said "Saved".
- A git address typed before Cancel was still used by the next new project, with its box out of sight.
- A copy of a big project takes a while: who had opened another project was taken to the copy.
- A memory note over 300 letters was cut without a word, and one that could not be saved was gone.
- A review draft that came after the dialog was closed showed a JavaScript error.
- Del on a project somebody else shared asked "Delete the project and all its tasks?", and was then refused.
- A new group showed twice when the pushed list came before the answer.
- A thread open in the pane was moved to another project: the page around it went on showing it in the old one.
- The answers of a finished try-out could not be read any more once the model was unloaded.
- The node that was to take over after the plan was removed: the list said Auto, but Approve sent the node that is gone and was refused.
- Something forgotten or deleted while the page was just reading the list came back on screen, and stayed for seconds.

**Tasks, saved tasks and dialogs** (`again_tasks.py`)

- Answers a request itself, late if asked to; the bodies that were sent come in the list.
- Files showed the file as it was when it was last looked at. Edit started from that old text, and Save undid what a request had done since.
- Files ticked for the zip lost their ticks each time the working task wrote another file.
- Options picked on the planner's questions were the suggested ones again after a look at another page, or a reload.
- Paused at the cap: the local planner picked in the list jumped back to the first node when any node changed its model.
- News about the plan drew its card again while a cap was typed: the rest of the number went nowhere, and Chromium threw an error.
- A message or a plan was being edited when the task was started from another tab: the editor came back later with the old text.
- A message sent below while the plan was open in its editor: a new plan came and the edits were gone, unasked.
- The late answer to a saved edit closed the editor that was open in another task by then.
- An emptied cap box said "Continuing", and the task stopped again at once.
- Save, Esc, and the next saved task opened: the answer to the first closed the second one, with what was typed in it.
- A double click on Run now started the saved task twice; a second Enter ran a command twice on the node.
- New task from the palette emptied the chat box, and "Edit in a chat first" wrote over it.
- Duplicate with unsaved plan edits: after Discard an empty chat opened; after Stay it said "Copied" and had changed the chat box unseen.
- A saved task is named after its request, so often a question: the title of "Delete…?" broke off inside the name.

**Nodes** (`again_nodes.py`)

- Every change is answered here; the rig's node never hears of it.
- Load pressed for one node, the dialog closed and opened for another: the first answer closed it, or put its error there.
- Tuning found that 8 calls at once is best: with its saved settings the dialog showed nothing there and loaded for 1.
- Helpers ticked, then saved settings chosen: the ticks were gone, and the model was loaded on this node alone.
- The links had been measured, but ticking a helper said "not tested" and asked to test them.
- A context size the browser cannot read as a number (32e): the model was loaded with another size and nothing was said.
- The target speed box emptied to type another number: 8 was saved for the node at once.
- Pick best could not ask the controller: the error stood under "Checking what fits…", which never ended.
- The charts of 24 hours could not be read: the page said they start after a minute of heartbeats, for two minutes.
- The controller restarted while it tuned: the dialog said "Tuning…" for ever, with a Stop that did nothing.
- A node with a model server of its own: its row offered Pick best and Change…, and Unload took it along. The controller refuses all three.
- Storage limit "1 TB" for several nodes: a limit of 1 GB was set.
- A node that downloads a model: its line in the list ended in "Pause", the word on a button that is not there.
- Esc in the search box above the list empties it. It also closed the details that were open.
- Next node pressed twice from the keyboard: the second Enter closed the details, and in All settings it did nothing.
- Low disk was told at 9 GB free, but not when nothing was left.
- A node that connected over IPv6 was shown with the address "[fd00".
- A plain user on a cluster of more than a hundred nodes: Show more was greyed out, so the rest could not be seen.

**Models, Usage, updates and the setup wizard** (`again_models.py`)

- A cap typed but not saved yet was replaced by the saved one at the next poll, or by saving the price beside it.
- A poll asked before the cap was saved and answered after it put the old cap back on the page and in the box.
- A plain user was told that the nodes had answered nothing this month, whatever they had answered.
- List files for one repo, then for another: the slow first answer took the place of the second one's files.
- The same for Check on a web address.
- Download to controller: pressed twice it was sent twice, and the next link, typed while it was being added, was wiped.
- The next file, chosen while one uploads, was gone when that upload ended.
- Save for one model, then open another's settings: the first answer closed the second dialog with what was typed in it.
- A strength picked in the list jumped back to the old one when the list was drawn before the next model list came.
- Clean up: copies that could not be deleted were told only in the dialog, which was closed by then.
- The controller's clock 30 s behind: an update cancelled right away was taken for an old one, and the page said "Controller restarting…" for a minute and a half, then that it had not come back.
- Update everything, the controller waits for a transfer: its row said "installing and restarting" all the while.
- Of several builds dropped at once, one that was refused was named for two seconds and then replaced by "uploaded".
- A plain user dragging a file over the Nodes page was offered to upload a release, which is refused.
- A Hugging Face token typed in the wizard was gone after Back and Next, and when the network folders answered late.
- Skip on "Where models live": Back then showed the choice that was never saved.
- Next, and Skip while that was still saving: the step after it was passed without being seen, and ticked as done.
- One failed request for the join code left the error in the command box for good, and Copy copied it.
- Load failed the same way a second time: the button stayed grey, so there was no third try.
- Finish later right after ticking "run models on this controller too": a line of program text came up as a message.
- Advanced setup: a key typed in Cloud and web was gone after Back and Next, and what was typed ahead after Back and Skip.

**Settings and connectors** (`again_settings.py`)

- The OpenRouter model and the SearXNG address have a Save of their own: saving the key beside them emptied the box.
- Two "Always allowed" choices taken back one right after the other: the first one was allowed again.
- A slow test of one server ended while the password of another was being typed: the box lost the cursor, and the rest of it was typed nowhere.
- A program tried two sites. "Allow site…" on the second one threw away the first, which was not saved yet.
- Sites of one program were being saved while those of another were edited: the answer closed that editor.
- A site typed in the install form, not added yet, was gone after a look at the other nodes, and Install did not ask about it.
- One failed look while a program installs (a bad moment of the Wi-Fi) and the page said "installing…" for ever.
- The exact prompt of one call, asked for and closed again, came late and took the place of the one open now.
- A background skill was still being saved when another one was opened: the answer closed that one, with what was typed.
- Test of an update address that does not answer, then of the right one: the first answer came last and called it broken.
- A mistake in the user name for a share: corrected, "Show the command" refused, because the folder was already added.
- A folder being read when the person looked at another section stayed at "Checking…" when they came back.
- Settings were being read when a list that saves itself was changed: the old choice came back on screen, and the next switch of that card saved it.
- More was typed in a box while the bar was saving it: the answer took that away, and nothing said it was not saved.
- "Discard changes" on leaving Settings: the change was still there on the way back, and the next Save saved it.
- A Claude model that is being retired, picked and discarded: the warning about it stayed under the model that is used.
- Leaving Settings asked about unsaved changes when all was saved: a server with a password, a web API, a theme, a search, a backup.
- Test connection while the controller was away for a moment: the button stayed dead afterwards.
- Create token pressed twice on a slow line: two tokens were made, and only one was ever shown.
- Change password and Add user, pressed twice on a slow line: it worked, and an error said it did not.
- A connector's header was being saved while the list was drawn again: the saved secret stayed in the box, or more typed since was wiped.
