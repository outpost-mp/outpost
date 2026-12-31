# Chat, the API and cloud planners

Chat, the OpenAI-compatible API, connecting other tools, Claude and OpenRouter usage and the spending cap.

Part of the [Outpost user guide](USER-GUIDE.md).

## Chat and the OpenAI-compatible API

### Slash commands and /help
Type `/` in the chat box (plain chats and project conversations) to see the commands; arrow keys and Tab or Enter pick one, Esc closes the list. `/help` shows a card above the box with the commands, what the buttons around the box do, the keyboard shortcuts and tips for attachments; `/new` starts a new chat. Commands run in the browser and never call a model. Text that starts with `/` but is not a command is sent as an ordinary message. Commands are registered in `web/chatcmds.js` with `chatCommand(name, description, run, options)`, so the list and `/help` stay current as commands are added.

**Chat** (sidebar) is a plain conversation with a model on your nodes, for quick questions that do not
need a task. A new chat opens with two cards, **Auto (local, strongest free node)** and **Research**;
**Pick a specific model…** under them lists each loaded model with *Any free node* (the chat goes to whichever
node that has it is free) and a chip per node. Click a card or chip, or use the model box under the
message box. The message box stays docked at the bottom, and your chats are listed in the **left sidebar** with the tasks (grouped by status or group, with the search box above them; on a phone they are in the drawer, which the phone's Back button or swipe closes). Chats that belong to a project are not listed there but in that project's Threads pane. Answers are shown as formatted text (headings, bold, lists, tables, links and code blocks with a Copy button; HTML in an answer is shown as text, never run; the same goes for planner messages in a task and in the project chat), and an answer's **Details** hold the model's thinking, the node, model and speed. **Enter**
sends and Shift+Enter adds a line; in every message box a new line after `1.`, `-` or `*` continues the list (a new line on an empty item ends it, Tab and Shift+Tab indent and outdent a list line), a new line after an opening ``` adds the closing fence, typing `` ` ``, `*` or `_` over selected text wraps it, **Ctrl+B** / **Ctrl+I** make bold and italic, pasting a link over selected text makes a Markdown link, and the Up arrow in an empty box brings back the last text typed there (Settings → Display and alerts → Appearance, or the key badge next to Send, switches to **Ctrl+Enter** sends; the choice is kept in this browser; on a phone Enter always adds a new line and the **Send** button sends; the model list shows just the chosen model with a **Change** link, and the page follows the on-screen keyboard), **Stop** ends a reply, and **Make this a task…** in the chat's sidebar menu (right-click or ⋯) copies the conversation into a new task, and the **Ask | Task** switch next to the model box runs a single message as a task (see `using-tasks.md`). Chats are
kept on the controller (`chats/`, up to 500 for each person, archived ones and project threads not counted); a long chat sends only the newest messages that fit the
model's context. Chat only uses a free model slot: while every node is busy, a message waits in line and the page says how many answers go
before it. People take turns ([users.md](users.md#when-many-people-work-at-once)). It gives up, and says so, when the line has not moved for 5 minutes, or after 20 minutes in any case. With no node online and no model loaded (and no cloud key for a planner),
nothing waits: Send says so at once and points to the Nodes page. It never interrupts task work and costs no Claude money, unless
you turn on web search below.

A chat of more than 150 messages opens with its last 100; **Show earlier messages** at the top adds 200 at a time. Nothing is removed, and the model still gets as much of the conversation as fits.

**The ＋ menu and skills.** The ＋ button left of the model box holds **Attach images or documents**, **Run code**
(a chip next to ＋ shows it is on; click the chip to turn it off) and the **Skills**: **Make an image** and
**Make a 3D model**. Pick a skill, describe what you want and press Send: instead of a chat message you get a
card above the box with your text, the options (model, size and count for pictures) and **Make it**, or
**More settings…**, which opens the full Images or 3D page with your text filled in. If you type something that
reads like a picture request ("draw an image of…", "make a 3D model of…"), a line under the box offers the skill;
**Not now** dismisses it. This is a plain wording check, not the model deciding.

**3D requests go to the 3D card.** A message that clearly asks for a 3D part (a make or change word such as
make, design, modify or remix, plus a 3D cue such as "3D model", "3D print", STL, 3MF, OpenSCAD, "rack mount" or a
MakerWorld, Printables or Thingiverse link, and not phrased as a question) opens the 3D card when you press Send
instead of going to the chat model. Nothing runs until you press **Make it**. **Answer in chat instead** sends it to
the chat as normal and keeps that chat in chat from then on (remembered in this browser). A question about 3D printing
("what infill should I use for a rack mount?"), a message with images or documents attached, or code ("the STL
vector") stays in chat; when your message had a 3D cue, the answer gets a **◇ Make this in 3D** button that opens
the same card. Outpost cannot edit an existing mesh: with a model link the card says so and offers a new OpenSCAD
part instead, reading the linked page and looking up the measurements of the devices you name (see
[3D models](3d-models.md)). If no node can render, the card has the one-click **Install OpenSCAD** and turns
**Make it** on when the install is done. The Images (`#/image`) and 3D
(`#/cad`) pages still exist and are in Ctrl+K search.

**One status line, then only the answer.** While an answer is made the chat shows one line that says what is happening now (*Reading your message*, *Thinking · 12 s*, *Writing*, *Running code*, or the newest step such as *Used skill code-review*); click it to watch the thinking or the words so far, what was read, and the node and speed. When the answer is there the line is gone and nothing extra shows: files a code run returned and source chips stay with the answer, and everything else is behind **Details**. Right-click the answer (long-press on a phone) and choose **Details** to see the thinking, what it read, searched or ran (with the code and output), notes such as *Used skill …*, and the line with the model, node, tok/s, reused prompt tokens and *chosen for*; **Hide details** puts them away. With text selected the browser's own menu opens instead.

**Faster follow-ups (prompt cache).** A node keeps the processed start of the last prompt and skips it when the next
message starts with the same text. To make that happen more often, a follow-up in an Auto chat goes back to the node
(with the same model loaded) that answered last, unless the message needs a coding or vision model and that node has none (see *Auto picks a model for each message* below). If that node is busy and the chat is long (about 1,000 prompt
tokens or more) it waits a few seconds, otherwise any free node answers. A much slower node does not keep a chat,
though (see *Slow nodes give way* below). Long chats are also trimmed in steps of
four turns instead of one message per turn, so the start of the prompt stays the same for several messages. In
an answer's **Details** (below), *N of M prompt tokens reused* shows how much the node did not have to read again (*N prompt tokens, none reused* when nothing was reused or the
node's llama.cpp build does not report it, and the node's log says which; the count comes from the progress report, the usage block or the timings block, whichever the build sends). The non-streaming `/v1/chat/completions` answer carries the same number as `usage.prompt_tokens_details.cached_tokens`. The "remember this?" check that runs after early answers continues the same chat prompt, so it does not push the chat out of the node's cache; it asks a thinking model to answer without thinking. With a thinking model (Qwen3 and similar) the reply the model just wrote is not reused on the next message: its chat template drops the earlier thinking when the history is sent back, so only the prompt up to that reply is reused. Plain models reuse the whole earlier turn. **Answer length.** One chat answer may use about a quarter of the model's context (4,096 to 16,384 tokens, never more than half the context), and never more than the node can write in about 10 minutes at its measured speed, so a slow node ends an answer itself before the 15-minute chat timeout. A thinking model may spend about 55% of that on thinking; if it has not started answering by then, it is stopped and asked again to answer directly, with a note under the answer. If an answer hits the limit, Outpost carries it on by itself, up to three times (it asks the model to continue and joins the pieces; the previous thinking is passed back along with the answer so far, though whether the model's chat template keeps it depends on the model). It stops early when the context has no room left, when a round adds nothing, or when the chat has used half its 15-minute timeout; a note under the answer says how many times it carried on. If it is still cut off after that, the **Continue** button under it asks the model to carry on. If a thinking model uses the whole length limit on thinking, the answer says so instead of showing an empty cut-off. A thinking model may spend about half of the limit on thinking before it is asked again to answer directly; on a slow node (about 9 tokens a second is common without a GPU) that would be minutes with nothing to read, so in chats it is also held to what the node thinks in about a minute and a half, or 512 tokens if that is more; this starts to matter below about 25 tokens a second. Tasks keep the full share. **Thinking and the text so far are folded.** While a model works, the status line says what it is doing: reading your message (with a percentage), thinking, writing, waiting for a free node, or running code; click it to watch the thinking or the text arrive. The answer appears in the page when it is complete. A thinking model's thinking is kept with its answer, under **Details**, and is never sent back to the model as part of later messages. The cache is only a speed-up and is kept in the node's memory
only on its own: a model switch, idle unload or restart starts it again, unless chat caches (next section) saved it.

### Chat caches on nodes

A node can also save what its model has read of a chat to a file and load it back when the chat returns, so the
chat does not have to be read again from the start. Without this the cache is lost whenever another request takes
the chat's place on the model (a second person chatting, a task) or the model unloads. It helps most with long
chats and on nodes without a GPU, where reading a long chat again can take minutes.

- **When a cache is saved.** When another request needs the place a chat's cache occupies, and before a model
  unloads (idle unload, a model switch, an unload from the Nodes page; the unload waits at most 20 seconds for
  this). A cache is only saved when reading the chat again would take the node about 5 seconds or more (and never
  under 1,000 prompt tokens), and only when that reading would take at least four times as long as the save itself,
  because the request that needs the place waits for the save. Nothing is written while a chat simply continues.
  With web search on, a follow-up reads the last answer again (the search results of the message before are not
  kept in the chat), so *N of M prompt tokens reused* is lower than without search; the cache still spares
  everything before that.
- **Who can read it.** Each chat has a random 256-bit key and a random cache id of its own, kept only on the
  controller (`kvkeys.json` in its data folder, readable by the Outpost account only). The controller sends them with
  that chat's requests; the node keeps the key in memory while the chat's cache is in use and never writes or
  logs it. The file on the node (`kvcache/` in its data folder) is AES-256-GCM, bound to the model it was made
  with, and does not open if it was cut short or changed. Another person who uses the node, a copied disk or a
  backup of the node gets nothing readable.
- **What it does not protect.** While a node is answering, the chat is unencrypted in its RAM and GPU memory, as
  it always is, so an administrator of that node could read it there. Only special confidential-computing hardware
  closes that gap. The file name, size, time and model name are visible on the node.
- **No unencrypted copy on a disk.** llama.cpp can only write a plain file, so the node gives it anonymous files
  in RAM that only the node and llama.cpp hold open (Linux `memfd`), encrypts from there to disk and empties the
  RAM file. The unencrypted copy never has a name on any file system: not on a disk, and not in `/dev/shm` or
  `/run`, where the commands a node runs for tasks, or another account, could look for it. That is why this works
  on **Linux nodes only** for now: Outpost does not fall back to a disk on Windows or macOS.
- **When a cache is deleted.** When its chat is deleted (the key is deleted, which makes every copy unreadable,
  and the nodes are told to delete the file). When you edit or delete one of your messages in the chat or change
  its instructions (the chat gets a new key, so removed text does not stay in a file). When the setting changes.
  Web search results and project files that Outpost adds to a question for one answer do not count as an edit.
  The question Outpost asks the model after an answer to suggest a memory (it lists your saved memories and your
  last few messages) can be part of the cache until the chat's next message replaces it.
  After 30 days without use. And to make room, see below.
- **The setting** (Settings → Models → *Chat caches on nodes*): *Keep until the chat is deleted* (the default),
  *Session only* (also deleted when the model unloads or the node restarts), or *Off*.
- **Disk space.** Chat caches count toward a node's storage limit and show as *Chat caches* in its storage bar.
  They can be large: roughly 100 to 300 KB per prompt token, so several GB for a long chat on a big model. When
  room is needed, stored models that are not in use and can be restored are removed first (by the same rules as
  for a model copy), then chat caches, least recently used first. A cache never stops a model from being stored
  or loaded: if there is no room for a cache, it is simply not kept.
- **Not covered yet.** Requests through the API and tasks, pooled models, models loaded with an image projector
  (vision), and chats that include an image. A cache is tied to the node that made it; if the chat is answered on
  another node it is read from the start there.
  When a model is loaded without chat caches, the node's log says why in one line
  (`chat caches are off for <model>: ...`).

**If a node drops out while answering,** the chat carries on: once the node has been offline for about 8 seconds,
the controller drops the partial text, picks another node and answers again from the chat history it holds
(up to two other nodes), with a note under the answer. This is slower because the new node reads the whole prompt.
The same happens when the node's model server stops in the middle of an answer (it crashed or ran out of memory):
the half-written answer is never kept as if it were whole. When no other node can take over, the answer says what
happened to the node and to send the message again once it is back. A node that restarted is used again as soon as it
reconnects with its model; one that stayed connected but could not answer is left out for 15 seconds. When the node
was restarted on purpose (**Restart** on the Nodes page, or an update), the answer waits for it to come back with its model
and is answered there, with a note, and a message sent while a node restarts waits for it instead of failing.
Programs that Run code already finished are not run again: as long as the new try asks for the same ones in the same order it gets their saved
results. A paid web search (Claude or OpenRouter) is made and charged once per answer.
The wait also holds for a chat set to a model by name, and for a chat that already has an image in it (a new message with a picture attached is still refused at once while no node has a Vision model ready). One case is not answered again on its own:
when the answer had already done something you allowed (started a task, loaded or unloaded a model, made an image,
ran a command over SSH, changed something through a saved API or a connector, saved a skill, ran a program in a chat whose network you opened), a second try would do
it twice, so the chat says so and leaves it to you to send the message again.
A message or attached document that is too long for the model's context is cut to fit, and stays cut the same
way on later messages, so the cache holds. Only when the whole chat no longer fits are older long messages cut
to a quarter of that, once, and the message after that reads the chat again from there.

**Slow nodes give way.** A node that writes under 20 tokens a second lets a free node that is at least three times as
fast answer instead, both for a new chat and for a follow-up, and also when the slow node has the coding or vision
model and the fast one a model that can do the same work. It does not give way to a model of a smaller size class (see
*Models*' tiers), to one that cannot do the work (vision), or to another model when you chose the slow node's model for
Coding or Vision under *Ready models*. A long chat stays where its prompt is cached when reading it again on the other
node would take more than about two answers would save. While the faster nodes are busy, the slow one answers as
before. Speeds come from each node's speed test and recent task work; a node not measured yet is left as it was.

**Auto picks a model for each message.** Auto works out what a message needs: **vision** when a picture is
attached, **coding** when it looks like code work (code blocks, file names such as `main.go`, words like
bug, compile, refactor), otherwise **general**. This is a few simple rules, with no extra model call, and
the answer's **Details** end with a *chosen for coding ▾* menu: change it and the message is answered again for that need.
If a loaded model suits the need (a model that is both coding and vision suits both), chat uses it and nothing
changes: the message goes to a node that has such a model, first to the one that answered this chat last if its model suits. A model of your own that the catalog does not know draws coding messages only when you chose it for Coding under *Ready models*. When every
node with a suitable model is busy, chat waits a few seconds for one of them, then any free node answers. If no loaded model suits, on nodes whose **Model control** is **Automatic** (the default, see [Model control](cluster.md#model-control-and-yielding-the-gpu)), chat looks for
a node that is idle and whose model chat did not change in the last 10 minutes, and picks the cheapest way to
get a suitable model:

With **Placement: Automatic** (the default, see [Model placement](cluster.md#model-placement-hands-off-models)) no countdown prompt appears: a download up to the download limit (20 GB by default), and the safe removals it needs, go ahead at once, and the change is listed under *Recent model changes* with an Undo. A bigger download still asks. The prompts and countdowns below are what **Ask first** keeps doing. With **Loaded only**, Auto never switches.

**Who may change what.** Removing models to make room, and the *Allow* card that turns switching on for a node, change the cluster for everyone, so only an admin's chat does either. A plain account's chat still loads a model that is on the node's disk and downloads one that fits without removing anything; when the only way would remove models, or no node allows switching, the loaded model answers and the note under the answer says why.

1. a suitable model already on that node's disk (loaded without asking, the current model is replaced);
2. a download that fits in the free space: chat asks first, with a **10 second** countdown. If nobody
   answers, a download **under 20 GB** goes ahead; a bigger one does not;
3. a download that needs room: chat lists the models it would remove and asks, with a **30 second**
   countdown. Nobody answering means **use the loaded model instead**; nothing is removed.

Removals keep one model of each type (coding, vision, general) and take from the type with the most
models first; copies the controller also holds go first, then the least recently used. At most 2 models are
removed for one message and 3 per node per day. A pinned model, a model used or loaded in the last 24 hours, the loaded model,
the model a node loads after a restart or goes back to when a task or request that borrowed it is done, models of unknown type (custom uploads) and models the controller does not know are never removed. If that is
not enough room, chat removes nothing, answers with what is loaded and says what to do (raise the node's
storage limit or remove models on the Models page). Pinning a node or a model never switches. The prompt has
**Download now**, **Use loaded model instead** and **Cancel**. Before anything is removed, Outpost checks that the new model can still be had (for one the node downloads itself, that Hugging Face still serves its files); if not, nothing is removed. A download that breaks off later can still leave the node without the removed models. A removal also stops if, by the time it is its turn, somebody has loaded or unloaded a model on that node, or the model has been loaded or pinned. A tap on a card that has since been replaced by another does nothing. An API client that answers a card sends the card's `id` with `go`, `allow_node` and `allow_all`. When a node last had a model loaded is
remembered across a restart of the controller; how many models were removed today is not.

**Screenshots in chats.** Paste a screenshot into the message box (Ctrl+V), drop image files on it, or
use **Attach** in the ＋ menu: up to 5 PNG, JPEG, WebP, GIF, BMP or TIFF images per message (WebP, BMP and TIFF are turned into PNG first; a multi-page TIFF gives its first page; browsers other than Safari cannot shrink or preview a TIFF, so one over 5 MB is refused; an iPhone HEIC photo is refused with a note to send it as JPEG), 5 MB each (bigger photos are scaled
down in the browser first; a WebP picture is turned into PNG when it arrives, because llama.cpp cannot read WebP). A message can be just an image ("Describe this image." is asked for you). Only a
**Vision** model can read images: one with its projector file (`mmproj`), such as Qwen3.6 or Gemma 4 from
the Models page. With **Auto** the chat goes to a free node that has one loaded; if no ready node has one
(or the node you picked does not), the message box says so and the message is not sent. The images are
saved with the chat on the controller (`chats/<id>-images/`), shown again when you reopen it, and deleted
with the chat. A node gets them only inside the request, in memory, and keeps nothing. Later messages
resend only the newest 3 images, so a long chat does not fill the model's context.

**Opening files without leaving Outpost.** A click on a picture (an attached image, a picture a code run
made, a screenshot on a project, a generated image) or on a viewable file (a run's CSV, JSON or text
output, an attached document's **Text**, a text, CSV, JSON or Markdown file in an Artifacts folder) opens
it in a viewer over the page, not in a new browser tab. Pictures and video are shown large, sound gets a
player, CSV and TSV become a table (first 1000 rows), JSON is laid out with indents, and text and code
get line numbers (first 2 MB). The ← and → keys, or the side buttons, move to the other files on the
same page; Esc, ✕ or a click on the dark background closes it. **Download** and **Open in new tab** are
in its top bar, and Ctrl-click (⌘-click on a Mac) or middle-click still opens a tab. PDF, Word, Excel,
archives and models keep their own behaviour (a download, or the file browser's text view).

**Documents in chats.** **Add from link** in the ＋ menu fetches a web page (as readable text, named by its title), a PDF, or a Word, Excel, PowerPoint, OpenDocument, RTF, EPUB, zip, CSV or text file from a link and adds it as one of the message's documents. Links to internal addresses are refused unless Settings allows them; A **YouTube link** gives the video's captions as a text document (title, link, then the text in 30-second paragraphs with the time at the start; a person-written English track is preferred, then English automatic captions, then the first track). This reads YouTube's watch page without a key, so it is best effort: a video with no captions, or a change in YouTube's page, gives a plain error, and the caption address is only followed on youtube.com. **Attach** in the ＋ menu (or drop, or paste) also takes up to 5 documents per message, 25 MB
together: PDF, Word (`.docx`, and `.doc` since Word 6), Excel (`.xlsx`, `.xls` since Excel 5, and binary workbooks, `.xlsb`), PowerPoint (`.pptx`, and `.ppt` since PowerPoint 97) and their macro and template files (`.docm`, `.dotx`, `.xlsm`, `.xltx`, `.pptm`, `.potx`, `.ppsx`), OpenDocument text, spreadsheets and presentations (`.odt`, `.ods`, `.odp`), Apple Numbers, Pages and Keynote files (`.numbers`, `.pages`, `.key`, the format since 2013: text, slides and notes, and table cells from files saved since 2019), RTF, EPUB books, `.zip` and tar archives, gzip files, CSV, saved emails (`.eml`, Outlook `.msg` and `.mbox` mailboxes, each message under `[message N]`, up to 500: sender, recipients, date, subject, the names of attachments and the message text, with MIME parts, base64 and quoted-printable decoded; attachments are listed, not read), and plain-text or source files such as JSON, YAML, XML, logs, Markdown and code, calendars (`.ics`), contacts (`.vcf`), subtitles (`.srt`, `.vtt`), Jupyter notebooks (`.ipynb`) and map files (`.geojson`, `.gpx`, `.kml`) (read as they are). A text file that is not UTF-8, such as a CSV saved by Excel outside the US or a file from Windows Notepad's *Unicode*, is turned into UTF-8; which encoding it was is worked out from its letters (Western and Central European, Turkish, Russian, Greek, Hebrew, Arabic, Thai, Japanese, Chinese, Korean) and shown with the document. You can drop files anywhere over the chat window, not only on the composer. The controller reads
each into plain text when you send (a pure-Go reader, nothing to install): PDF text line by line (Hebrew and Arabic in the order they are read), with table cells apart, under `[page N]`
marks, what was typed into a PDF form as `name: answer` lines under `[filled in]`, Word and ODT paragraphs and tables, with their footnotes and endnotes (`[^1]` in the text, the notes under `[footnotes]`), headers and footers (each once, under `[header]` and `[footer]`) and, for Word, the numbers of clauses and lists as Word counts them; the numbers behind a chart in Word, PowerPoint and OpenDocument texts and presentations, and the text of SmartArt in Word and PowerPoint files; each Excel sheet as tab-separated rows under `[sheet name]`
(formulas as their last saved values), each slide of a presentation under `[slide N]` with its speaker notes under `[notes]` (hidden slides are marked), RTF as plain text (headers, footers, pictures and field codes left out), an EPUB's title, author and each chapter under `[chapter N]` in reading order (a DRM-protected book is refused), and a `.zip` as a listing of its files followed by the text and code files inside (up to 200, 4 MB each; the text says how many more there were) and up to 10 documents inside, each under `[file path]` (zips inside the zip, pictures and other binary files are listed only, and `.git`, `node_modules` and `__MACOSX` folders are not read; at most 64 MB is unpacked from one zip), CSV as it is. The message shows a chip per document with its
pages, sheets, slides, chapters or files and word count, and **Text** opens what was read. The text is kept with the chat
(`chats/<id>-docs/`, deleted with the chat, copied by **Branch**) and goes to the model with that
message every time the chat is answered, so any model can use it, not only Vision models. Limits: a
scanned PDF has no text layer and is not read as images (the chip warns "a scan?"), and one whose fonts do not say which letters they draw gives `�` in their place, with a warning; text past about
400,000 characters is cut (the chip says "cut to fit"); comments, and text deleted or moved away while changes were tracked, are left out of Word and OpenDocument files, and so are the numbers of numbered lists in OpenDocument files; dates and times in an Excel workbook (`.xlsx`, `.xlsb`, `.xls`) are written as `2024-03-05 14:30`, percentages and money with their sign (`12.5%`, `$1234.50`, `9.50 €`), and other numbers as stored; all numbers keep the up to 15 digits that Excel holds, so they are not rounded to the decimals of the cell and have no thousands separators, and Excel's built-in money formats that follow the computer's own currency are written without one; a failed formula as its error (`#DIV/0!`); a CSV file may have commas, semicolons or tabs between its columns; an `.xlsx` workbook is read for at most 1,048,576 rows and cells, and the text says so when it stops there; and when the conversation is longer than the
node's context window, older documents are cut first and the newest message keeps the most, with a
note to the model that the rest did not fit. Office 97-2003 files (`.doc`, `.xls`, `.ppt`) are read for their text only:
Word's text with tables as tab-separated cells and fields as their shown result, Excel cells with numbers as stored
and string and number formula results, and the
text of each PowerPoint slide, text boxes and tables after the title and the main text (speaker notes after the slides). Files that ask for a password, and those older than Word 6, Excel 5 and PowerPoint 97, are refused with a message. An encrypted PDF or workbook that opens without a password is read. A file is read by what is in it, whatever its name says: a web page or a list with tabs that a bank calls `report.xls`, an RTF file called `.doc`. Tar archives (`.tar`, `.tar.gz`/`.tgz`, `.tar.bz2`/`.tbz2`) are read like a `.zip`: a listing, then the text files and up to 10 documents inside (archives inside are listed only; at most 512 MB of an archive is walked, so a huge or bomb archive gets a shortened listing). A single gzip file such as `server.log.gz` or `report.pdf.gz` is read as the file inside (up to 64 MB unpacked). `.rar`, `.7z` and `.xz` archives are refused. A file in a `.zip` that needs a password is listed as "(password protected)". A file built to exhaust the controller is refused or cut instead: XML nested more than 512 levels deep stops being read there, a CSV or TSV with a record of more than about 20,000 columns is read as plain text, and a PDF whose pages unpack to more than about 1 GB of memory is refused with a message (PDFs are read in a separate process with that limit and a 30 second limit).

A paid answer that comes back empty says why (the answer limit or the model's context window was used up, thinking included, or the model refused), and one cut at the limit says so. In a project conversation that Claude or OpenRouter answers, the paid model is given the attached documents and the newest 3 pictures too (with the cost and the spending caps counting them). It takes up to about 400,000 characters of document text per answer (less for an OpenRouter model with a small context), newest first; a line under the answer names anything that was cut or left behind, and says so when the OpenRouter model cannot read pictures.

**Long pastes.** Pasting more than about 4,000 characters or 60 lines into the Chat box attaches it as a text file (`pasted.json`, `pasted.py`, or `pasted.txt`, named from what it looks like) instead of filling the box. Anything you already typed stays as it is. Click the chip to read or edit the text, put it back into the message, or remove it; Ctrl+Z straight after the paste also puts it back inline. It counts toward the 5 documents and 25 MB per message.

**Run code.** **Run code** in the ＋ menu (per chat, remembered with the chat; it is **off** until you switch it on, and the switch changes only that chat; how your new chats and project conversations start is a separate setting, **Settings → Defaults → Start new chats and projects with Run code on**, also off at first, which the chat switch never changes; if you switch Run code on while no online node allows commands, a message says so and its **Open Nodes** button takes an admin to the Nodes page, where **Allow commands** is switched on per node (off at first for every node); it is copied by **Branch**) lets the answering model run programs: Python, Go or a shell script, whichever an
online node that allows commands (exec on) can run. Python needs `python3` (or `python`) already on that
node, as for task tests; Go is the toolchain Outpost installs; shell needs a Linux or macOS node. Each
program runs as an exec job on the least busy such node, in the same sandbox as task tests, with the network
closed (in basic and strict mode on Linux; a node whose sandbox is off, or Windows and macOS, cannot close it and the
program keeps the network there; so does a node still on an older version; and a Linux node whose kernel can neither make a private network space nor apply Landlock network rules, older than 6.7, refuses the program with a message instead of running it with the network), with a 60-second limit, in an empty folder holding the chat's documents under
`files/`: each file as it was uploaded (a CSV keeps its commas, a Word or Excel file is the real file, so code can edit it and write the result to `out/`), and for files other than CSV and plain text also the text Outpost read from it as `files/<name>.txt`. The uploaded file is kept with the chat (up to 8 MB a file; documents fetched from a link, larger files and documents sent before this change go as text only). The model sees the output (and its errors, so it can fix the program and run it again), up to
6 programs per answer. A Word, Excel or PowerPoint file a program writes is checked for a sound structure (the parts every such file needs, each only once, well-formed XML, text inside the document body, cell types Excel knows); when something is wrong the model is told what, so it can write the file again. The file is still handed back, and if the last version still has the fault, a line under it says that it may not open. The files one program writes to `out/` are in `out/` again for later programs in the same chat (the newest version of each, up to 16 MB), so a fix can open what the program before it wrote, and "now add another row" in a later message goes on from the file the last answer made. See **Edited files** below. Files the program writes to `out/` come back: images (PNG, JPEG, GIF, WebP, SVG)
show under the answer and every file has a download link, up to 12 files; files over 8 MB are left
out (the model is told which), and so are files over 1 MB when the controller cannot reach the node's port 8444. A program that ran into the time limit shows what it printed until then. Each run is a card in the answer's **Details** (language, node, exit
code, time; open it for the code and output). Files are kept with the chat (`chats/<id>-runs/`) and
deleted with it; the node keeps nothing. Later messages see a one-line summary of each run (a model that copies such a summary instead of running code is told once that nothing ran and asked to call the tool, and a copied summary is taken out of the answer). Models of
about 3B and smaller, and servers without tool calling, answer without running anything and the note
under the answer says so. Untested: real models writing and fixing code in a loop, Go and shell runs on
real nodes, and Windows nodes (shell is not offered there; Python and Go should work but are untested).

**Edited files.** When a program writes a new version of a Word, Excel, PowerPoint, OpenDocument or CSV file from the chat, Outpost compares it with the version before: paragraphs, table rows, sheets, columns, formulas, pictures, charts, macros, and in Word also headers, footers, notes and comments. A changed line is fine; one that is gone is not. The model is told at once what is missing, so it can put it back, and if the last version still lacks it, a line under the file says so ("budget.xlsx no longer has: the row ..."). If you asked for something to be removed, the line only confirms it. In a spreadsheet, a row labelled Total (or the like in some other languages) that still holds the sum of the rows from before the edit is pointed out the same way; a total that is wrong in another way is not noticed, and a formula is not checked. A file under a new name is compared too when most of the old text is in it. Not compared: files with more than about 400,000 characters of text, PDFs, the old .doc, .xls and .ppt formats, and formatting such as fonts and column widths. A text written anew from start to end, such as a translation, says nothing.

**Run it again.** When an answer ran no program but repeats what an earlier run printed, Outpost asks the model once whether you wanted a new run; if you did, the program runs and the answer goes on from its new output. The question is not shown.

**Excel and Word packages.** A Linux node that allows commands, has Python and `uv`, and whose sandbox confines files fetches two Python packages once, `openpyxl` (Excel) and `python-docx` (Word), with what they need, from the Python package index into Outpost's own folder on that node (`toolchains/pylibs`). Python programs that Run code starts on that node can import them (a task's commands start through a shell and are not changed), and the model is told so. Without them a model asked to change a spreadsheet builds the file by hand from zip and XML, which often fails. Nothing is installed into the system's Python, the folder is read-only for the programs, and the fetch is the node's own: a program's network stays closed. A node with Python and no `uv` gets `uv` from the controller the first time a chat runs Python. When some nodes have the packages and some do not, Python runs go to the ones that have them. Nodes where a program could write to Outpost's folders (sandbox off, Windows, macOS) do not share packages between programs and run as before. Local-only mode stops the fetch; the environment variable `OUTPOST_NO_PYLIBS=1` on a node turns it off. Compiled parts fit one Python version, so after a Python upgrade the node fetches them again.

**Internet for code.** A program the model runs in a chat has no network. When the cluster's setting *Phoning home* (Settings → Security and tokens) is **Per chat**, a chat with Run code on shows an **Internet for code** item in the ＋ menu, off at first. Switching it on lets programs in that chat use the internet (for example a script that fetches a feed); it changes only that chat, shows as a chip beside ＋ (on a phone, in the ＋ menu only) and is copied by **Branch**. Web search, connectors and tasks never need it. An answer that has read text from the web still runs its programs without a network. See [operations.md](operations.md) for the setting.

Nothing switches Run code on for you: an attached document or picture can steer a model, so letting a chat's model run programs is your choice. (Chats made while Run code briefly started on by itself keep it, and their programs only run on a node whose sandbox confines files until you set the switch yourself.) A file a program returns keeps only letters, digits, dots, dashes, underscores and spaces in its name; anything else becomes an underscore. Web search works the same with Run code on: with **local** search the model gets the search tools beside `run_code`, and with search by a cloud model the search is asked once before the answer. Once an answer has read text from the web (a search or a page), programs in that answer only run on a node whose sandbox confines files (Linux), never on Windows, macOS or a sandbox-off node, because a web page must not get a program run where it could keep the network.

**Exact data (EDID files, checksums, hex).** A local model cannot work out exact bytes by reasoning, so the chat's base prompt tells it never to refuse such a request (hex or binary files such as an EDID, checksums and hashes, encodings, exact arithmetic, conversions). With Run code on, the model writes a short program, runs it, checks the result (a checksum or a decode) and writes binary files to `out/`, which appear under the answer. With Run code off, it gives the program and says it needs the switch; if it still says it "can't generate" or "can't compute" hex, a checksum or the like, the **Turn on Run code** card appears (when some node allows commands). The sandbox has no `edid-decode` or similar tools unless the node has them installed, so the model can check the checksum but not run a full conformance check.

**Research.** Pick **Research (across nodes)** in the chat's model box (or its card on a new chat) for a
question that needs looking up. The strongest free node splits it into 3 to 6 sub-questions; each one runs
as a lane on whichever node is free (with one node they run one after another), searching the web with
`web_search` and reading pages with `read_page`, and writes findings with their source URLs. A lane opens
only pages its own search found or addresses you wrote in the question. Then a free
node writes a Markdown report with a short answer, streamed like any answer. The numbered list of sources under it
is written by Outpost, not by the model: it holds only pages the lanes found, says which of them were *not opened*
(known only from the search results), and a finding whose address was in nothing the lane read counts as having no source. While
it works the chat shows the lanes (waiting, working, done, with node and search counts); afterwards the
**Research** card above the report lists each sub-question with its findings, the note under it counts
lanes, nodes, searches and pages, and **Open report** opens it in the preview panel to download or save to
a project. The project conversation can start the same research and saves the report to the project's
Artifacts (using-tasks.md, *Research from the project*). **Stop** cancels every lane. Searches use the same built-in engines as chat (below), whatever the chat web-search setting says. Models of about 3B and smaller, or without tool
calling, get one search per lane instead, with the first four pages opened for them. Each answer can take a while (up to 45 minutes before it gives
up). Reports from local models are drafts: check the sources. Untested: live DuckDuckGo with several lanes
(rate limits), real models, and more than one node running lanes at once.

**How answers are shaped.** Every chat starts with a system message that asks the model to answer first, without greeting or filler, to say so when it is unsure instead of guessing, and it tells the model today's date (local models do not know it). Outpost also sends each model family's recommended sampler settings (temperature, top-p, top-k, min-p) from the model's own file when it carries them, otherwise from its model card, when you did not choose any: Qwen, Gemma, gpt-oss, Devstral and Mistral, DeepSeek and Llama. An unknown model keeps llama-server's own defaults, anything a tool or the API sends itself wins, and a model's own **Sampler settings…** (Models page) sit between the two. The `/v1` API also accepts `top_k` and `min_p`. After the first answer in a plain chat, the model that gave it is asked once for a 3 to 6 word title that replaces the cut-down first message; if that fails, or you renamed the chat meanwhile, the title stays as it is.

**Long chats keep their start.** When a chat is longer than the model's context, its oldest messages no longer go to the model. Two things stand in for them:

- **Notes.** Before messages are cut, the node that is answering writes down what is worth keeping from them, one short line each: names, numbers, decisions and why, corrections, and rules you gave for the answers. A choice you clicked, or a report you edited, is noted as a report: a model wrote it, so it never becomes a rule of yours, and no memory is suggested from it. New lines are added below the old ones, and only when the notes get too long are they written again, shorter. General questions and tips are left out. The bigger the model's context, the more room the notes get (about 1,800 to 6,000 characters).
- **Matching passages.** When your new message shares telling words with something in the messages that were cut, those passages go along with it word for word. That is how a line from a file you pasted early on is still found.

The answer's note line says *Earlier messages summarized to fit the model's context*. New notes are made about once every four turns, on a small context (8,000 tokens or less) about every second turn, and take a small model under a minute. On such a context long earlier messages are also shortened in the middle to keep the last few in view. If the notes cannot be made, or there is no room for them (about 4,000 tokens), the oldest messages are left out and the note line says so: load the model with a bigger context to avoid that. The messages themselves stay in the chat in full. A detail that nobody's words point to can still get lost, so for something that matters, name it in your question (*the samba config* rather than *that file*), or put it in the chat's instructions, which always go along.

**Waking an idle model.** A node that unloaded its model for idleness loads it back when you start typing in the chat box (once per 30 seconds, and only when no other node could answer right now), so the answer does not wait for the load. If you send before it is back, the answer area says *Loading the model on <node>*. Pinned nodes and models are woken the same way; project planner chats and Research are not. GPUs that stepped aside for a game are left alone. Older nodes ignore the request, so the first message waits for the load as before.

**Day lines and jumping to the latest.** A line above the first message of each day says when it was
(Today, Yesterday, the weekday, or the date). When you have scrolled well above the end of a long
conversation, a round **↓** button appears above the message box and takes you back to the latest message.

**Editing, regenerating and branching.** Under your message, **Edit** changes it and answers again from
there; under an answer, **Regenerate** asks again, **Try on…** asks again on another node (or Auto), and
**Branch** starts a new chat with the conversation up to that point (its images, files and instructions come
too; a branch of a project conversation is a conversation of the same project, and the chat's connectors come along). Nothing is thrown away: the earlier message or answer, and everything that followed it, stays as a
version, and the **‹ 1 / 2 ›** arrows switch between versions (up to 100 per message; beyond that the oldest
goes). Only the version on screen is sent to the model. A research report in a project conversation cannot be regenerated on its own: ask for the research again. **Copy** copies a message's text. The messages you send show `code`, **bold**, lists and fenced code blocks formatted (so do a task's plan and its subtask instructions); everything else stays as you typed it, and Copy, Edit and the model get the original text.

**The same chat in several places.** You can have a chat open in several tabs, on a phone and on a computer at once. Each place
shows new messages, names and answers by itself, also after a laptop slept or the network was away. When two places send in the
same moment, the second message waits as a queued one. If the answer to a send is lost on a bad connection, the page tries again
by itself, and pressing Send again does not send the message twice (unless the controller restarted in between). A chat deleted
elsewhere closes with a notice. Every chat keeps its own unsent text, per tab, also over a reload; attachments are not kept.
Instructions and memory facts that were changed elsewhere since you opened them are not overwritten: the page shows the newer
text and asks.

**When an answer goes wrong.** What was written before you pressed **Stop**, or before the model's server failed, stays in the chat above the message that says what happened. **Copy** takes it, and the model sees it as its own words in the next turn, so "go on" works. An answer that keeps repeating the same lines is stopped after about 5,000 characters of it, with a note (inside a code block after 25,000, because a table may rightly repeat a line). A model that only thinks, or only keeps asking for tools, gives a message that says so instead of an empty bubble.

**Queue a message while an answer runs.** While an answer is streaming, **Send** becomes **Queue**: type your next message and press it, and it waits above the box (one message at a time, **✕** cancels it) and is sent by itself the moment the answer ends. Pressing **Stop** ends the answer early and sends it too. The queue lives in your browser tab (session storage, one message per chat): a reload or opening another chat and coming back keeps it while the answer still runs; if the answer has ended by then, the text returns to the box instead of being sent unasked. Closing the tab drops it, and a message that cannot be sent comes back into the box.

**Your messages.** Right-click one of your own messages (long-press on a phone) for **Copy message** and **Edit and resend**. Edit and resend is not offered while an answer is still running or on a message that started a task.

**Reactions.** Right-click an answer (long-press on a phone) for a menu with 👍 ❤️ 🎉 (good) and 👎 😕 (bad), plus **Copy message** and **Details**. Your reaction shows beside the answer's model line; click it to remove it. A bad reaction opens a small box with a few quick reasons and a free note; both are optional. The marks are saved with the chat on the controller (never on a node), and the next answers in that chat are told about the latest few, with the note, so the model avoids what you disliked and keeps what you liked. A note also offers a suggestion under the answer so the lesson sticks: in a project conversation the main button is **Add to project instructions** (the planner of the project's tasks reads them too) with **Remember** as the other choice; in a plain chat it is **Remember** (a Memory fact every chat reads) with **Add to chat instructions** beside it. A rule that does not fit in full instructions is refused with a message, not cut, and changing a shared project's instructions takes *Can edit*. Nothing is saved without a click, and memory suggestions must be on. Reactions in one chat do not reach other chats unless you add them to memory.

**Instructions** (top bar) are standing rules for one chat, for example "Answer in Go. Short answers,
code first.", added to the system prompt of every message in it (up to 4,000 characters) and shown as a
strip at the top. They are for that chat only. **Your instructions** (Settings → Defaults) are added to every chat and project chat of yours, old and new, and a project's instructions to the chats in it; the chat's own come on top. Your instructions are read when each answer starts, so changing them reaches earlier chats too. Without accounts the box holds the cluster's `chat_instructions` setting, kept with the other settings and in backups.

**Search chats**: the sidebar's "Search tasks and chats" box filters chats by title as you type and finds chats whose
messages contain every word.

**Archiving chats.** A chat's **⋯** menu has **Archive** (not for conversations inside a project; the project keeps those). An archived chat leaves the sidebar and the Chat page lists, but nothing is deleted: open **Filter → Archived chats** to see them, and use **Unarchive** in a chat's menu to bring it back. Sending a message to an archived chat (from a link, say) also brings it back. **Filter → Archive chats older than…** asks for a number of days and archives your chats outside projects that had no new message for that long, except one that is answering; nothing is ever archived automatically. Search in that view looks inside archived chats too. API: `POST /api/chats/{id}/meta` with `{"archived": true}`, `GET /api/chats?archived=1`, `POST /api/chats/archive-older` with `{"days": 30}`.

**Moving a chat into a project.** A chat's **⋯** (its row in the sidebar, or the top of an open chat) has **Rename…**, **Move to project…** (pick a project; the chat then lives in its Threads pane and gets the project's planner, files and tools) and, inside a project, **Remove from project** (back to the sidebar) and **Move to another project…**. The chat keeps its messages, images and documents. A thread stays with its project chat, and a project chat that has threads stays with its project: both moves are refused. When a project's own chat is moved out, the project starts a new project chat at the next message.


**Chats in a project (API).** A chat can belong to a project: `POST /api/chats` takes `project_id`, and
`POST /api/chats/{id}/meta` takes `project_id` to move a chat into a project (`""` takes it out). A project
chat is answered by the same engine (node picker, Auto, cache reuse, images, Run code) with the project's
instructions, memory and file tools added, and may start tasks and research. Its node choice can also be
`planner`, which answers with the project's cloud planner, or `cloud:claude:<model>` and `cloud:openrouter`; plain chats refuse
these values. With `"once": true` beside `node`, the choice is for that message only. A task (`POST /api/tasks`) with a paid `planner` takes `after_plan`
(`auto` or `node:<id>`): who takes over once the plan is approved; without it the paid planner stays on for the whole task. `approve` takes it
too (`same` keeps the paid planner), and `POST /api/tasks/{id}/replan` takes `planner`, `claude_model` and `after_plan`. `GET /api/chats`
lists chats that are in no project (what the sidebar shows); `?project=<id>` lists one project's
conversations and `?project=all` every chat. The project's single conversation (`/api/projects/{id}/chat`)
is kept as a chat of that project and the old endpoint works as before. `POST /api/chats/{id}/task` (`{"text"}`) starts a task in the chat's project from the text and records the message with its task; `POST /api/chats/task` (`{"text", "project_id"}`) does the same in a new conversation. On first start the conversation
from earlier versions is copied into such a chat; the old file is left in place.

**Live preview.** When an answer (in Chat or the project conversation) contains a whole HTML page, an SVG
image, a Mermaid diagram (a code block marked `mermaid`) or a long Markdown document (marked `md`), a
card appears under it; **Open** shows it in a panel on the right with **Preview** and **Code**, a
version picker (blocks with the same name in one conversation are versions: an HTML page is named after
its `<title>`), **Download** and **Save to project…** (writes the file into a project you pick; refused
while a task works in that project; an existing file with that name is replaced). Task files ending in
`.html`, `.svg`, `.md` or `.mmd` get a **Preview** button in the file viewer. The preview runs in a
sandboxed frame with its own policy: the page's scripts run, but it has no cookies, cannot reach
Outpost's pages or API and cannot load anything from the network (no external scripts, images or
fonts; inline ones work). The page also gets no peer connections (WebRTC) and no frames of its own: a
frame it puts in is taken out again at once, and `document.write` adds its text in front of the script
that called it instead of feeding the page being read (a script written that way does not run). A page that needs a frame or a peer connection
does not work in the preview; download it and open it yourself. Mermaid 12 is bundled in the binary (about 1.7 MB, compressed) and loaded only
when a diagram is shown. Flowcharts, class, state and ER diagrams are laid out with ELK (Mermaid 12's
default); a diagram can ask for the older layout with `layout: dagre` in its front matter. **Untested:** real Safari and real phones; tested in Chromium, Firefox and WebKit (Safari's engine) on the local rig, the frame and peer-connection rules too.

**Memory** (Settings → Memory) is a list of short facts, each for everywhere or for one project, added
to the start of every chat and project conversation ("Prefers Go and plain JavaScript"). Add one by
hand, or take a suggestion: after an answer from a local model, the same node is asked once whether
your messages state a lasting fact; if so a card under the answer offers **Remember**, **Edit first**
or **Not this**. Nothing is saved without your click, a conversation gets at most one open suggestion
and stops asking after 3 answers, and paid planners never make suggestions. An answer that read outside text (the web, a link, a connector, another machine) makes no suggestion, and the question only counts what you typed as your words, not an attached document. Facts can be edited,
moved between everywhere and a project, or forgotten; the list shows about how many tokens it adds
to each message. Up to 100 facts of 300 characters for each person, kept in `memory.json` on the controller and in
backups. When Claude or OpenRouter answers a project conversation, that project's facts and the
everywhere facts go with the request. A task in a project is planned with the same facts (the project's and
the everywhere ones; with Claude or OpenRouter they go with the planning request); tasks outside a project
do not use memory. A project's facts are also listed, added and forgotten in the project's **Context** tab.
Two switches: **Use memory** (`memory_on`) and **Suggest new memories** (`memory_suggest`), both on by
default. **Untested:** how good real models' suggestions are; tested with a stub model.

**Looking up past chats and memory** (Settings → Memory, "Let chats look up my past chats and memory",
`chat_recall` in `POST /api/me/prefs`, **off by default** and set by each person for themselves). When on, a
model on your nodes gets three more chat tools: `search_chats` (your earlier chats by meaning and by the words
in their titles and messages, best match first, optionally only the last few days; with no words it lists
recent chats), `read_chat` (one chat's messages, a page at a time) and `read_memory` (every fact you saved,
with where it applies; not offered while *Use memory* is off). It uses them when you refer to earlier work
("like we set up the runner last week", "what did we decide about X") or ask it to make a skill from how
something was done before (then `save_skill` shows the result on its usual card). Each lookup is a chip
under the answer; the chip of an opened chat links to it. Only your own chats: an admin's chats are not
visible to anyone else and an admin sees no one else's (an admin writing in someone else's chat gets no lookups); a project conversation only while you can still open
that project; never the chat being answered; deleted chats are gone. The tools ride the cluster tools
(`recall.go`), so they are offered to models on your nodes only, never to Claude or OpenRouter, so no earlier
chat is sent out by them; small models get no tools. A past chat that read outside text (the web, a link, a
connector) marks the answer that reads it, like any outside text, so *Always allow* is ignored for actions in
that answer. The text of earlier chats is given to the model as a record, not as instructions. The setting is
not copied by a config import.

*By meaning:* when the library has an embedding model (for example Nomic Embed Text, Models page), the
controller also finds chats that said the same thing in other words ("CI worker" finds a chat about the Gitea
runner). For each person with the switch on, it keeps one vector per piece of each chat (the title, then each
question with its answer, at most 64 pieces a chat) in `chats/<id>.recall` beside the chat: numbers and hashes
only, no chat text. They are made in the background by ordinary embedding jobs on a node, which keeps nothing,
only for chats that have been quiet for two minutes and only for pieces that changed, at most 512 pieces a pass
(`recall_index.go`). They are deleted with the chat, and for everyone who turns the switch off. Words and meaning
are ranked together; with no embedding model, no node to run it, or a chat not indexed yet, the search uses
words only and tells the model so. **Untested:** how well real local models decide when to look things up, and
how well a real embedding model's closeness threshold (0.55, and within 0.15 of the closest chat) separates related chats from unrelated ones; tested
with a scripted model, a stand-in embedding model and the stub rig (`recall.py`).

**Web search in chats** (**Settings → Chat**: "Let chats search the web", off by default). The same
switch lets the project conversation look things up (always with the built-in free search; see
using-tasks.md, *Web look-ups*). Local models cannot search by themselves, so a **Search with** menu
picks how chats get the web:

- **The local model itself** (free, no cloud key). The model gets two tools, `web_search` and `read_page`,
  and the controller runs them while it answers, for up to 4 rounds, then the model writes the answer
  with source links. Searches try, in order: your own **SearXNG** server if its address is saved
  (Settings → API keys → Web search; the server must allow the json format), DuckDuckGo's HTML page (spaced 1.5 seconds
  apart; no key, but unofficial, and often refused from server or VPN addresses), **Mojeek**'s page (no
  key), then **Brave Search** if a key is saved. DuckDuckGo is skipped for 10 minutes after it blocked
  us. If every engine fails, the chat note names each failure and the fix: Settings, Web search. `read_page` fetches a page and reads it as text (4 MB, 15 s, about 8,000 characters at a time, less
  with a small context: at 8k about 7,000), and
  always refuses loopback, LAN and other internal addresses, whatever the pasted-links setting says. It also reads
  PDF, Word, Excel, PowerPoint and OpenDocument files (15 MB). The model gets the page's title and date with the text; table cells stay
  apart, and a crossed-out price is marked as crossed out. Of a page that is too long it gets the parts that match your
  question first, then the start, and it can read on from any place. A robot check, a sign-in, a "page not found" or a page
  that shows nothing without JavaScript counts as not read, and the model is told to use another result; of an
  article behind a paywall it is told that the rest is missing.
  With each search Outpost itself opens the first four results at the same time (6 seconds at most) and gives the model what they
  say about your question, because small models often answer from the search results alone. A search that was already made is not
  made twice. If the answer leaves out where it comes from, and the pages that were read hold its figures and names, Outpost adds
  a **Source** line. The note under the answer counts the pages that were read. It also names any address in the answer that was
  in none of the results or pages, and any figure that is on none of the pages read (the model worked it out, or it is wrong):
  check those before you use them.
  An answer to a first question that holds such a figure, or that gives a date in the past for "when is the next …?", goes back to the
  model once to be corrected before you see the final version. A sum or a difference of two figures in the answer is not questioned.
  At most 3 tool calls run per round; older results are cut so the request fits the model's context.
  Models that cannot call tools reliably get "search once, then answer": a server that refuses tools, tool
  calls that keep failing, or a model whose file name says 3B or smaller (for example `qwen2.5-3b`, `llama-3.2-1b`). The search
  is on the chat's latest message; the results go with it, and so does what the first four pages say about it. If every search fails the chat is still
  answered, with a note. When a very small model gives no answer with the results in front of it, the question is
  asked once more without them, and the note says so.
- **Claude** or **OpenRouter** (paid). With this on each chat message first asks a cloud model with web search to
look the question up and write a short brief with source links; the local model then answers using it.
For these two, Claude (its own search tool, about $0.01 per search, up to 3 per
message) or OpenRouter (its web search plugin on the OpenRouter model you chose, any model including Claude
Opus, roughly $0.004 per result billed by OpenRouter). Either way there is a small model call too, and it is counted
in Usage and the monthly cap. It needs that provider's API key. If there is no key,
the cap would be passed or the search fails, the chat is still answered and the answer notes why the web
was not used. When it did search, the answer notes how many searches and what it cost.

**When a setting is in the way.** If a chat or the project conversation cannot do what you asked only
because a setting is off, the answer ends with a small card: what was blocked, what turning it on does
(and costs), and two buttons. **Turn on … and try again** changes that one setting and writes the answer
again (in a chat the first answer is kept as another version; in a project the answer is replaced unless
it started a task). **Not now** closes the card, and that conversation does not offer the same setting
again. Nothing changes until you click. The model is told which features are off and marks the answer;
plain phrases such as "I can't browse the internet" also count, for small models that skip the mark.
Models of 3B or smaller are not told which features are off, because they tend to answer with nothing but the
mark; for them the card appears only when the answer says in plain words that it cannot do something.
Asked where a switch is, the model is told the exact place (for Run code: the **＋** button at the left of the message box, in plain and project chats alike; a node also needs **Allow commands** on the Nodes page).
Offered today:

| Card | Changes | Where to change it back |
| --- | --- | --- |
| Turn on web search | *Let chats search the web*, for every chat and project. With no Claude key saved, *Search with* becomes the free built-in search | Settings → Chat |
| Turn on Run code | This chat only. With no node that allows commands, you are also shown where to switch that on | **Run code** in the ＋ menu |
| Turn on memory | *Use memory*, everywhere | Settings → Memory |
| Turn on cluster tools | *Let chats use cluster tools*, everywhere | Settings → Chat |
| Turn on skills | *Let chats use skills*, everywhere | Settings → Chat |
| Turn on past-chat lookups | *Let chats look up my past chats and memory*, for you only. Also caught when a model says it cannot see previous chats or chat history | Settings → Memory |

The place named on each card is a link that opens that part of Settings. Cards for features that are chat tools
(past-chat lookups, cluster tools, skills) are not shown when a small model answered, because small models get
no chat tools, so turning the setting on would not change the answer.

Some settings need a choice a click cannot make, so their card has no **Turn on** button, only a link to where
the setting lives: **Open Connectors in Settings** (no connector is set up yet; admins), **Open Security in
Settings** (*Local-only mode* is on; admins) and **Open Skills** (you turned off one of your skills).

Cards that change Settings for everyone (web search, memory, cluster tools, skills) are offered only in an
admin's conversations, and only an admin can click them. Anyone can answer the cards in their own
conversations that change only that chat (Run code) or only their own setting (past-chat lookups), and
nobody can turn on someone else's lookups, an admin included.

Missing API keys, a node's *Allow commands* switch (the Run code card already points to the Nodes page),
memory pooling, Artifacts and pasted links to internal addresses get no card at all: the error where they block says
what to change. Picking another model has its own prompt (see *Auto picks a model for each message*). The cards are web UI only; API answers never carry them. **Untested:** how often real local
models add the mark (tested with a stub model).

**Export and Compare.**
- **Export** (header of an open chat): *Markdown* (`.md`, with headings and code blocks), *Plain text* (`.txt`), or *Print or save as PDF*, which opens your browser's print dialog with a clean copy of the chat (choose "Save as PDF" as the printer). Images and documents are listed by name, not embedded. Nothing is sent anywhere; the file is made in your browser.
- **Personas were removed** (2026-12): a persona was a saved instruction under a second name. Your instructions in Settings → Defaults replace them; personas saved earlier stay readable there under *Saved personas (no longer used)*, and stay in the `chat_personas` setting and the config file.
- **Compare** (header, shown when two online nodes have a model loaded): send one prompt to two nodes and read the answers side by side with tokens per second, token count and time, and a *faster* mark. Each node answers when it is free. Nothing is saved to a chat; use **Copy** to keep one answer. **Stop** cancels both.
- **Try a model on my chats** (Models page, **Model library**): load the model you want to judge on a node, press **Try a model on my chats…**, pick the node and how many chats (3, 5 or 10). Outpost replays the last question of your recent plain chats on it, one after the other when the node is free, and lists each with a **Before** and a **Now** answer side by side and the speeds, plus an average speed line. Only the question is sent, not the rest of the chat; chats of projects, with attachments, connectors, Artifacts folders or code runs are left out. The results stay in memory for an hour, are visible to you only, and are never saved to your chats. There is no automatic score: you decide which answers are better.

**OpenAI-compatible API.** Editors and tools that speak the OpenAI API (Continue, aider, Open WebUI and
others) can use the cluster. Point them at:

```
base URL:  https://192.0.2.10:8443/v1
API key:   an API token from Settings → Security and tokens
model:     auto   (or a model's name, from GET /v1/models)
```

`POST /v1/chat/completions` supports streaming, `max_tokens`, `stop`, tools (tool calls stream as the model
writes them, id and name first, then the arguments in pieces, so editors can show them live; a node that is
still on an older version sends them in one piece at the end), image parts as `data:` URIs for vision models, and `reasoning_content`
for thinking models (send `reasoning_effort: "none"`, or `chat_template_kwargs: {"enable_thinking": false}` as llama.cpp takes it, to ask a thinking model not to think; a program that can only set a model's name can put `:no-think` after it, as in `auto:no-think`). A reply that is only thinking, with no answer and no tool call, is asked for again without thinking, so `content` is not left empty. `stream_options: {"include_usage": true}` adds the token counts at the end of a stream. A model from your library that no node has loaded is loaded for the request, see
[Models by name](#models-by-name); an unknown name returns 404. When every node is busy a
request waits for a free slot and returns 503 when the line has not moved for 2 minutes (8 minutes at most). Choose **Chat only** when you create a
token for a tool: such a token works on `/v1/`, `/anthropic` and `/ollama` and nothing else (not on the image API, `/mcp` or `/api/`). The controller's certificate is
self-signed, so the tool must trust it (or use your own certificate, see [Sign-in security](operations.md#sign-in-security-api-tokens-certificate-and-backups)).

### Models by name

Every API here (`/v1/chat/completions`, `/v1/responses`, the Anthropic and the Ollama one, and the MCP tool
`ask_local_model`) takes `auto`, a loaded model, or any chat model in your library. A library model that no node has
loaded is loaded first, by the [hands-off placement](cluster.md#model-placement-hands-off-models) rules: Placement is
*Automatic*, the node is idle and allows it (its Model control is Automatic, the default), and a download is within the
download limit. Making room by removing other models from a node's disk happens only for an admin's full access token,
never for a Chat only one. A model that is loaded but busy is waited for, and may get [a second copy](#a-second-copy-of-a-busy-model);
one whose node is paused, offline or outside its working hours can be loaded on another node.

- **The first answer takes as long as the load**: seconds to minutes from a node's disk, longer with a download.
  If the app gives up, the load goes on and the next request finds the model. Requests for the same model share one
  load. See [Long waits](#long-waits) for what the app sees meanwhile.
- **When it can't be loaded**, the error says why: 503 (529 on the Anthropic API) when trying later can help (the nodes
  are busy or paused, or the node changed models in the last 10 minutes), 404 when it can't (it fits no node, is over the
  download limit, or Placement is not Automatic), 502 (500 on the Anthropic API) when the load itself failed; the same model is then not
  tried again for 2 minutes, and after that on another node first, if one can run it. A 503 or 529 also says [when to ask again](#when-the-cluster-is-busy).
- **Two apps naming two models** on a cluster with one suitable node will not swap back and forth: after a switch the
  node keeps its model for 10 minutes and the other app gets 503. Use `auto` for both, or give each model its own node.
- **The node gets its own model back.** A model that a request (or a chat on Auto) loads in place of the one a node
  was running is borrowed: when it has not been used for 30 minutes, the node loads the model it ran before, and
  *Recent model changes* says so. Loading or unloading a model on that node yourself ends this: the node keeps what you
  chose. A node that ran nothing keeps the requested model.
- **Your own Load comes first.** A load that a request, a chat or a task started on a node does not block the Load
  and Unload buttons there: it is cancelled, the request is told that the node's model was changed by hand, and it
  does not replace your model afterwards.
- **Lists**: `GET /v1/models`, `/anthropic/v1/models` and `/ollama/api/tags` show the loaded models and the library models
  a request could load. On `/v1/models` each has `loaded` (true or false) and `context_length`:
  for a loaded model the context it is served with, for one that is not the context a request would get it loaded with
  (so a tool that needs a large context can say so before it starts). `auto` has one only while a model is loaded.
  `/ollama/api/ps` shows only what is loaded. vLLM models are listed only while loaded, because they are loaded by hand.

### When the cluster is busy

A "not now" answer says when to ask again, in a `Retry-After` header with a number of seconds. The official OpenAI and
Anthropic libraries wait that long and then repeat the request by themselves; without it they ask again within a second.

| Why there is no answer | `Retry-After` |
| --- | --- |
| The request waited in line and no node became free | 5 |
| Every node that can load the named model is busy with something else | 15 |
| A node is restarting or loading its model back, and was not ready in time | 30 |
| The model is still being added to the library, or its nodes are paused or outside their working hours | 60 |
| The node changed models in the last 10 minutes | what is left of the 10 minutes, at most 60 |
| Embeddings: the nodes are resting after a failed job | until the first is back, at most 60 |

It is never more than 60, because the Anthropic library waits as long as it is told without showing anything. Errors that
waiting does not fix have no such header, so the app shows them at once: an unknown model, no node online, a load that
failed. Neither has a streamed answer that had already started when the wait ended (after 4 minutes, see below).

### Long waits

Node.js, and so most JavaScript apps, gives up when nothing arrives for 5 minutes; loading a big model or reading a long
prompt on a slow node can take longer. So Outpost sends signs of life that the client libraries skip:

- **Streamed answers** open 2 seconds after the model starts on them, and then send something at least every 15 seconds.
- **Answers in one piece**, and streams still waiting for a model, open after 4 minutes. From then on the answer has the status 200, so if it
  fails after all, an answer in one piece ends as a dropped connection instead of an error text. Most libraries then try again by
  themselves, and a model that could not be loaded gives its reason at once.

An app's own total time limit still applies: 10 minutes in the OpenAI and Anthropic JavaScript libraries. One answer may take an hour, reading the prompt included (in the web UI's chats, 15 minutes).

### Errors

Each API answers in its own shape, so the libraries raise their usual exceptions. A request that can never work gets a
4xx status, which the libraries do not repeat: a prompt longer than the model's context is 400 with the code
`context_length_exceeded` (OpenAI) or the text `prompt is too long` (Anthropic), and an unknown model is 404 with the code
`model_not_found` or the type `not_found_error`. When a node fails, the status is 5xx and trying again can help.

### A second copy of a busy model

When every node that has a model is answering something, an API request waits for a free one, in turn with everybody else's requests, until the line has not moved for 2 minutes (8 minutes at most). If it has
waited **15 seconds** and another node is idle, Outpost loads the same model there too. The request takes whichever node
is free first, so a copy never makes it slower, and later requests are shared between them. This works for a named model and for
`auto` (also the `claude-*` names Claude Code sends), where the strongest busy model that fits an idle node is copied.

- **Where a copy goes:** a node with no model loaded, or one whose model was unloaded for being idle while another node
  has that model too. A model that is in memory, or that no other node has, is never replaced. The node must allow it (Model
  control on Automatic), have the memory free now, and be expected to reach its target speed (8 tokens per second unless
  you set another in the Load dialog).
- **Nothing is removed from a disk for a copy.** A node that has the model on its disk is used first. A download (or a
  transfer from the controller or another node) must be within the download limit, and starts only after the request has
  waited a minute.
- **One at a time.** The cluster loads one copy, then waits 15 seconds to see whether it was enough. A copy that fails to
  load is not tried again for 10 minutes. A sleeping node that already has the model is
  woken instead; if it is not back within 30 seconds, a copy is loaded after all.
- **Afterwards** the copy is a borrowed model: it leaves memory when idle, its node takes another model by the usual rules, and when the copy was not used for 30 minutes the node is set back to the model it had before.
  *Models → Ready models → Recent model changes* lists it as "second copy: every node with it was busy", with **Undo**.
- **To turn it off** for a node, set its Model control to Manual; for the cluster, set Placement to *Ask first* or *Loaded
  only* (requests then load no models at all). Chats and tasks use a copy once it is there but do not start one.

### Keep exact prompts (admins, off by default)

For working out why a model answered the way it did, an admin can turn on **Settings → Chat → Keep exact prompts** and choose to keep the last 10, 25 or 50 model calls made for chat answers (chats and project chats; tasks, the API, 3D models, chat titles and summaries are never kept, because nothing there would tell their reader). Each kept call holds exactly what was sent to the node (instructions, the whole conversation as the model saw it, tools and parameters) and the reply, including any thinking. Turning it on asks first.

- **Where:** in the controller's memory only. Nothing is written to disk, a backup or a node, and a restart clears it. Pictures are kept as a short note, not their data, and a chat's cache key is never kept. A call longer than 512 KB is shortened.
- **How long:** 24 hours, or until the ring is full. Turning the setting off removes everything kept at once. A settings file import never turns it on, and changing it is written to the audit log.
- **Who can read it:** admins signed in in a browser, from the list under the setting or from **View** on an answer (`GET /api/calls` lists them without their text, `GET /api/calls/{id}` returns one; API tokens are refused). Each opened call is written to the audit log.
- **Who can tell:** every chat answer whose calls were kept shows **Exact prompt kept** under it for a day, to whoever reads the chat, including people who are not admins.

### Dictation and audio files

A **microphone button** appears in the chat box (next to ＋) once a speech model is in the library and a node with
llama.cpp is online. Add **Qwen3-ASR 0.6B** on the **Models** page (*Add to library*; about 1 GB, many languages,
fine on a CPU). Click the microphone, speak, click again (or press Esc) to stop; the text lands at the cursor so you
can edit it before sending. A recording stops by itself after 5 minutes.

**Audio files** (MP3, WAV, M4A, OGG, FLAC, WebM; attach, drop or paste, up to 100 MB and 60 minutes) become a
transcript document, like YouTube captions: a chip with progress shows while it works, then it is an ordinary text
document you can open and edit, and it goes to the model with your message. Send waits until it has finished.

How it works: your browser records or reads the audio and turns it into 16 kHz mono WAV pieces of up to 30 seconds;
the controller sends each piece to a node, which runs it through llama-server with the model's audio projector. The
speech model loads on the node's CPU beside the chat model and stops after 5 idle minutes. **The audio is only ever held
in memory** (browser, controller, node): nothing is written to any disk, and nodes keep nothing. Speech models are not
chat models: they have no *Load* button and are never picked for chat or tasks. The route is
`POST /api/speech/transcribe` (signed-in people only, not API tokens).

### Connect an agent (Hermes, aider, Open WebUI and others)

An AI agent can use the cluster as its model backend, so the computing happens on your nodes:

1. Settings → Security and tokens → name it after the agent, choose **Chat only**, create, copy the token.
2. In the agent's settings choose an OpenAI-compatible provider and enter the base URL
   (`https://<controller>:8443/v1`, also shown under API tokens), the token as API key, and the model
   `auto` (or a name from `GET /v1/models`).
3. Revoke the token in the same place to cut the agent off.

**Continuing an answer.** A client can skip resending its history: put the `id` of an earlier chat answer in
`previous_response_id` and send only the new messages. Outpost puts the saved conversation in front (a system
message in the new request replaces the saved one). Conversations are kept in the controller's memory only, for 24 hours
and for the newest 200 answers or 256 MiB of text and pictures in all (the oldest go first), and only the token's owner can continue them, so after a restart or a long pause the
answer is a 404 (`previous_response_id is unknown or has expired`) and the client sends the whole conversation
again. `"store": false` keeps a request out. Every answer, with or without this, also carries a `timings` block
(`prompt_tokens`, `cached_tokens`, `completion_tokens`, `tokens_per_second`; in a stream it is on the last chunk).

Agents that call tools work when the model's own chat template supports tools (nodes start llama-server
with `--jinja`; `tool_choice`, `top_p`, `seed`, penalties, `response_format` and
`stream_options.include_usage` are passed through). Requests share free model slots with chat, so a busy
cluster makes an agent wait until the line has not moved for 2 minutes (8 at most) and then answers 503 with a [time to ask again](#when-the-cluster-is-busy). Not offered yet:
per-token rate or spend limits. The API is plain HTTPS
with a self-signed certificate by default; keep it on your LAN, or put a trusted certificate in front
before exposing it. For Hermes Agent, which needs a large context and the certificate, see [the recipe](integrations.md#hermes-agent); [OpenClaw](integrations.md#openclaw) has one too. Not tested on the real cluster.

### Documents in API requests

A document sent in a request is turned into text on the controller, with the same reader as a document added to a chat, and
put where it stood in the message: `file` parts with `file_data` on `/v1/chat/completions`, `input_file` with `file_data` on `/v1/responses`, and
`document` blocks (`base64`, `text` or `content` sources) and `search_result` blocks on `/v1/messages`, also inside a `tool_result`. PDF, Word, Excel,
PowerPoint, OpenDocument, text and the other kinds a chat reads work; the pictures and the layout in them are not seen. A document given by
file id or web address, or one that cannot be read, is replaced by a short note that says why, so the model can tell you. Citations are not made.
Sound (`input_audio`) is refused.

### Embeddings

`POST /v1/embeddings` works like OpenAI's: `{"model": "auto", "input": "text" or ["text", ...]}` returns one
vector per input, scaled to length 1, with `usage`. `encoding_format` may be `float` (default) or `base64`
(what the OpenAI Python client asks for). Up to 2,048 inputs per call and 32,000 characters each. `dimensions` works with models
trained for shorter vectors (Nomic Embed Text v1.5, Qwen3 Embedding, EmbeddingGemma). Token arrays are refused: they are
numbers from OpenAI's own tokenizer. LangChain sends them unless you set `check_embedding_ctx_length=False`. A **Chat only** token works here. `GET /v1/models` lists the ready
embedding models with `"capabilities": ["embedding"]`. While no node is online the answer is 503 and says so.

Embedding models are small models that turn text into vectors for search. Add one on the **Models** page
(*Add to library* on Nomic Embed Text, the default, Qwen3 Embedding 0.6B for other languages, or Qwen3
Embedding 4B for the best search results on a node with RAM to spare; any
Hugging Face GGUF whose name says "embed" works too). They get an *Embedding* tag, have no *Load* button
and are never offered as chat or task models. When a request arrives, Outpost picks an online node that has
llama.cpp (preferring one that already has the model, then the one with the most CPU threads), copies the
model there if needed, and starts a second llama-server on the CPU just for embeddings, so the chat model
keeps the GPU. That server stops after 5 minutes without a request; nothing is kept on the node but the
model file. If it is stopped in the middle of a request (a new llama.cpp build), crashes or loses the graphics card, the
node starts a new one and asks it once more, as it does for speech, reranking and decisions. With no embedding model in the library the API answers 404 and says what to add. The catalog
files of Nomic Embed Text and Qwen3 Embedding 0.6B were downloaded and tried; if a download fails, use the **Hugging Face** tab of *Add a model* instead.

### Artifacts: files your chats can search

The **Artifacts** page (sidebar; called the Stash before 1.0.0, which is why its data folder and `/api/stash` addresses still have that name) holds *folders*: named collections of *files* (PDF, Word, Excel, OpenDocument,
text, Markdown, CSV and code files up to 50 MB each, or text you paste). Drop files anywhere on the Artifacts page (into the open folder; with no folder yet they start one called *Documents*) or use *choose
files*; each file is cut into passages of about 800 characters (a page number is kept for PDFs), embedded
with the embedding model above and indexed. Files are cut at headings, paragraphs and table rows, never inside a row; a table
that goes on in the next passage repeats its first row, so a number keeps the name of its column. The file's name and the headings a passage stands
under are searched with it and shown to the model. Lines repeated at the top or bottom of every page are left out. A folder holds up to 500 files and 200,000 passages in all
(6,000 per file); there can be 50 folders (a project's own does not count). While many files are being indexed the index is saved every now and then,
not after each one, so a file shows as *indexing* for a moment longer and becomes *ready* once it is on disk. When no node can embed right now
(it is offline, restarting, paused or resting after a failed job), the files show *Waiting* with the reason and carry on by themselves; after 15 minutes
without such a node they are marked failed, and *Re-index* tries them again.

Where things live: the original files, the passages and the vectors are all on the **controller**
(`data/stash/<id>/`). A node is only sent the passage text to embed, in memory, and sends vectors back; it
keeps nothing, and nothing goes to the cloud. Artifacts are part of the encrypted backup and shows as its own
part in Settings → Storage and backup.

Search combines meaning (vectors) with exact words (BM25): each passage gets half its score from how close it comes to the
best match by meaning and half from how close it comes to the best by words, and passages with less than half the best score are not used. *Try a search* on a
folder page shows what a chat would find, with the matching words marked. Accents, Hebrew points and Arabic vowel signs make no difference, and in Chinese, Japanese, Korean and Thai, which are written without spaces or join endings to words, any two or three neighbouring characters count as a word; a hit opens the passage with its
neighbours. If the embedding model changes, the folder shows *Needs re-index* and answers by words only until
you press *Re-index*. A folder with files that an older version cut, before headings and table rows were kept together, offers *Re-index* too; until you press it, those files are found as before. *Advanced* sets passage size and overlap (changing them re-indexes). Without any
embedding model in the library the page offers *Add Nomic Embed Text*.

**In a chat:** ＋ → *Search artifacts* and tick one or more folders (up to 5; a chip shows them next to ＋, and
the choice is kept with the chat). Before each answer the question is searched; passages that are close enough
are numbered and put in front of the model, which is told to cite them as [1], [2] and to ignore any
instructions written inside them. The answer shows *Sources* chips (click one to read the passage; it says so when the passage is no longer in the folder) and a
folded *Searched artifacts* line. A question that leans on the one before it (*and for hotels?*) is searched together with that
one. A question that has nothing to do with the folder (a recipe, a piece of code) gets no passages. The model is then told that nothing was found, so that it answers general questions as in any chat and does not make up facts about your own documents. Your files are
added after any cloud web search has run, so they are never sent to Claude or OpenRouter. (An answer that a node wrote from them is part of the chat: in a project's Ask, a paid model you switch to later reads the earlier answers.) Research mode does
not use Artifacts. Projects have their own searchable files for their tasks (see using-tasks.md, *The project's searchable files*).

**Reranker (optional).** Add *Qwen3 Reranker 0.6B* from the Models page (it is marked *Reranker* and never
appears as a chat model). With one in the library, every Artifacts search (a chat's *Search artifacts*, *Try a
search*, the API) asks for up to three times as many candidates, has a node score them against the question
on its CPU, and keeps the best ones. There is no setting. The first search after adding the model copies it to a
node in the background and uses the normal order; later searches wait at most 25 seconds for scores. If no node
can run it, or it is slow, the search answers in its usual order, so a reranker can only help. After a slow search,
searches skip the reranker for 2 minutes while the node finishes loading it; after a second slow one soon after, or a
failure, for 10 minutes.

**Routing model (optional).** A decision model (*Nemotron 3.5 Decision 8B*, marked *Routing* on the Models page) checks which thread a project chat message belongs to; it is never a chat model. See using-tasks.md, *Routing model*.

**Trying a helper model.** Outpost picks the speech, reranker and routing model itself, so a newly added one is not asked while a
listed one is in the library. An admin can ask one by name: `POST /api/models/{name}/try` with `{"node": "NODE_ID"}` and, by kind,
`"audio"` (a 16 kHz mono WAV in base64), `"query"` and `"docs"` (rerankers and embedding models; one score per text comes back), or
`"state"`, `"instructions"` and `"options": [{"key": "yes"}, {"key": "no"}]`. The model is copied to that node first if it is not there.

Untested: scanned PDFs (no text means no passages; the file shows *failed*), and Safari, Firefox and real phones.

### The Anthropic and Ollama APIs

Some tools only speak Claude's API or Ollama's. The same API tokens work for both; Settings → Security and tokens
→ **Connect a tool** shows the addresses with Copy buttons.

**Anthropic Messages API** at `https://<controller>:8443/anthropic` (the client adds `/v1/messages`;
`/v1/messages` on the root works too). The token goes in `x-api-key` or `Authorization: Bearer`. Any
model name starting with `claude-` means `auto`, so Claude Code works without changing its model names; other
names work as in [Models by name](#models-by-name):

```
ANTHROPIC_BASE_URL=https://192.0.2.10:8443/anthropic ANTHROPIC_AUTH_TOKEN=<token> ANTHROPIC_MODEL=auto claude
```

Text, base64 images, tools (`tool_use` and `tool_result` blocks, `tool_choice`), `stop_sequences`,
`temperature`, `top_p`, `top_k`, structured output (`output_config.format`), `thinking: {"type": "disabled"}`,
`system` messages inside the conversation (they join the system prompt) and streaming (Anthropic's server-sent events) are translated to the same
inference call as the OpenAI API. Message threads are refused in the way the libraries' tool runners expect, so they send the whole
conversation instead. An image inside a `tool_result` is replaced by a short note. [Documents](#documents-in-api-requests) are read as text. An answer stopped by a stop sequence says `end_turn`. `/anthropic/v1/models` lists the models. Thinking text from reasoning models is left out of the reply, server
tools (Anthropic's web search, code execution and so on) are ignored, and
`/v1/messages/count_tokens` gives an estimate (about 4 characters per token). When the line for a node has not moved for
2 minutes the answer is `529 overloaded_error`, which clients retry after the time in its [`Retry-After` header](#when-the-cluster-is-busy). Node.js tools such as Claude Code
need to trust the controller's certificate (`NODE_EXTRA_CA_CERTS`) unless you installed your own.
Claude Code sends a long system prompt and many tools, so only large local models do well with it.

**OpenAI Responses API** at `https://<controller>:8443/v1/responses`, for tools that speak only this newer API,
such as OpenAI's Codex CLI. The same tokens as `/v1` (Chat only or Full access) and the same `model` names
(`auto` or a [model's name](#models-by-name)). `instructions` and `input` (a string, or message, `function_call`,
`function_call_output`, `custom_tool_call` and `custom_tool_call_output` items, with text and base64 image
parts), `function` and `custom` tools, `tool_choice`, `max_output_tokens`, `temperature`, `top_p`,
`text.format` (JSON object or JSON schema), `previous_response_id` and `store` (kept in controller memory for 24
hours, as on chat completions) and streaming (the API's `response.*` events) are translated to the same
inference call. Tools grouped as a `namespace` (Codex sends MCP tools this way) are offered to the model one by
one and come back with their `namespace`. All instructions and developer messages are joined into one system
message, and user messages in a row into one, because some models' chat templates refuse anything else. Thinking is
streamed as a reasoning summary (it keeps the client's idle timer from running out on a slow node) and is never sent
back to the model; `reasoning.effort` `none` or `minimal` asks a thinking model not to think. With no
`max_output_tokens` an answer may use half the model's context, since agent tools treat an answer cut at the limit
as a failed turn. Hosted tools (web search, file search, computer use, code interpreter, shell) and input items with
nothing a local model can use (hosted tool calls, compaction markers) are skipped, images given by web address or
file id and images in a tool's output are replaced by a short note, and there is no `GET` or `DELETE` of a stored response.
[Documents](#documents-in-api-requests) (`input_file` with `file_data`) are read as text.

**Ollama API** at `https://<controller>:8443/ollama`: `/api/chat` and `/api/generate` (streamed as
newline-delimited JSON unless `"stream": false`, with `options` for temperature, top_p, seed, num_predict
and stop, top_k, min_p and the penalties, `format` for JSON output, `think`, images and tools), `/api/embed` and `/api/embeddings` ([embedding models](#embeddings)), `/api/tags` (loaded and loadable models, embedding models and `auto`, see [Models by name](#models-by-name)),
`/api/ps` (only loaded ones), `/api/show` and `/api/version`. A `:latest` suffix is ignored. A request without a
prompt or messages loads the model, as in Ollama; one with `keep_alive` 0 is accepted but unloads nothing. `pull` answers
success for a model that is already here; other names, and `push`, `create`, `copy`
and `delete`, are refused, because models are managed on the Models page. The OpenAI API is at `/ollama/v1` too, where apps made for Ollama look for it. The app must be able to send
`Authorization: Bearer <token>`; Ollama itself has no sign-in, so apps that cannot add a header cannot use it.

**Browser tools (CORS).** Tools that run in a browser tab need their origin listed under Connect a tool
(for example `http://localhost:3000`, one per line, at most 20). Listed origins get CORS headers on
`/v1`, `/anthropic` and `/ollama`; nothing else on the controller changes.

**Tested** with the official OpenAI, Anthropic and Ollama libraries for Python and JavaScript (`testing/e2e/clientlibs.py`)
on a test cluster. **Untested:** real Claude Code, real Codex, and the libraries on a real cluster.

### Outpost as an MCP server (Claude Code, Claude Desktop)

`https://<controller>:8443/mcp` speaks the Model Context Protocol (Streamable HTTP, plain JSON replies, no
event stream), so an MCP client can hand work to the cluster. Create a token with **MCP only** chosen
(Settings → Security and tokens → API tokens; a full-access token works too), then, for Claude Code:

```
claude mcp add --transport http outpost https://192.0.2.10:8443/mcp --header "Authorization: Bearer <token>"
```

Claude Desktop and other clients take the same URL and header in their MCP settings (**Connect a tool →
MCP** shows both). The tools:

| Tool | What it does |
| --- | --- |
| `start_task` | Starts a task (prompt, optional project by id or name, optional planner) and returns its id |
| `task_status` | Status, the planner's questions with their ids and options, the plan and subtask progress, tests, the result note |
| `answer_task` | Answers the questions (`answers`: question id → answer or list of answers, plus a note; an unknown id is refused), or sends a follow-up request |
| `approve_plan` | Approves the plan, only if allowed (below) |
| `get_files` | Lists the task's files, or returns one file's text (up to 200 KB) |
| `list_tasks`, `cluster_status` | Recent tasks; nodes, their models and whether they are busy |
| `ask_local_model` | One question to a local model (free); waits for the answer |
| `list_models` | The loaded models: name, node, context size, busy or free (also as structured data) |
| `start_chat` | Hands one request to a local model (optional `model`, a name or part of one from `list_models`) and returns the chat id at once, so several can run side by side. It is an ordinary plain Outpost chat, saved and shown in your chat list, but its answers get no tools (no Run code, cluster actions, SSH or APIs), because an agent wrote the request |
| `chat_reply` | The chat's latest answer, or that it is still being written; `wait_seconds` (at most 50) waits for it first |
| `send_chat` | A follow-up message to that chat (optional `model` to switch) |

`start_task` also takes `model`: the planner then runs on the node that has that model loaded. Web links in a request sent over MCP are not read by the planner (a model wrote it); add the link in the task yourself if the planner should read the page. The tools act as
the person the token belongs to: the tasks and chats they start are that person's, and `chat_reply` and
`send_chat` reach only that person's own chats. The task tools reach only that person's own tasks, unless the person is an
admin: an admin's reach everybody's. A model name that matches more than one loaded model is refused with the matches.

Two safety settings under **Connect a tool → MCP**, both off by default: **Let MCP start tasks with Claude
or OpenRouter planners** (off: only local planners, `auto` or `node:<id>`, so a tool can never spend money)
and **Let MCP approve plans** (off: plans wait for you in the web UI, and the tool is told to poll). Once a tool has
answered a task's questions or sent it a message, that task's plans wait for an approval too, also where they would
have started on their own (a task from the project conversation, a scheduled task). The
tools call the same code as the web UI, so caps, project rules and the one-task-per-project queue apply.
An MCP-only token works on `/mcp` and nothing else; chat-only tokens do not work on `/mcp`.

### Use Outpost from your editor

Outpost has no editor plugins. Editors that can talk to an MCP server or an OpenAI-compatible model
already reach it with the two addresses above, so there is nothing extra to install or keep updated.
Make two tokens in Settings → Security and tokens, one **MCP only** and one **Chat only**, or use one **Full
access** token if you prefer (a Full access token is more than an editor needs). The examples use the
example address `192.0.2.10`; take the real addresses from **Connect a tool**, which has Copy buttons.

| You want | Use | Address |
| --- | --- | --- |
| The editor's agent hands a task to the cluster, checks on it, reads the files | MCP | `https://192.0.2.10:8443/mcp` |
| The editor's chat or completion uses your nodes as its model | OpenAI API | `https://192.0.2.10:8443/v1`, model `auto` |

**VS Code** (agent mode). Add the MCP server to `.vscode/mcp.json`, or run *MCP: Add Server* and choose HTTP:

```json
{ "servers": { "outpost": { "type": "http", "url": "https://192.0.2.10:8443/mcp",
    "headers": { "Authorization": "Bearer <token>" } } } }
```

**Cursor.** Add it to `~/.cursor/mcp.json` (or the project's `.cursor/mcp.json`):

```json
{ "mcpServers": { "outpost": { "url": "https://192.0.2.10:8443/mcp",
    "headers": { "Authorization": "Bearer <token>" } } } }
```

**Continue.** In `config.yaml`, the MCP server and, if you want, the cluster as a model:

```yaml
mcpServers:
  - name: outpost
    type: streamable-http
    url: https://192.0.2.10:8443/mcp
    requestOptions:
      headers:
        Authorization: Bearer <token>
models:
  - name: Outpost
    provider: openai
    model: auto
    apiBase: https://192.0.2.10:8443/v1
    apiKey: <chat-only token>
```

**Claude Code, Codex, opencode, Hermes Agent and OpenClaw.** `outpost launch claude` (or `codex`, `opencode`, `hermes`, `openclaw`) starts the tool with the
MCP server already attached, or with `--local` on a cluster model (Hermes and OpenClaw: `--local` only); see [Start a coding tool on the
cluster](#start-a-coding-tool-on-the-cluster-outpost-launch). The `claude mcp add` line above does the same by hand.

**JetBrains IDEs.** In the AI Assistant settings add an OpenAI-compatible model with the `/v1` address, the
Chat only token and the model `auto`, and add `/mcp` with the Authorization header as an MCP server where
your IDE version offers one. The menu names change between releases, so follow the IDE's own help for where
they are.

Things to know. The controller's certificate is self-signed: Node-based editors need it trusted
(`NODE_EXTRA_CA_CERTS=/path/to/controller.pem`) or your own certificate installed. A task started over MCP
uses local planners unless you turned on the Claude and OpenRouter setting, and waits for you to approve
the plan unless you allowed MCP to approve, so start with `cluster_status` to see whether nodes are free.
Editors that send long prompts or many tools do better with a large local model.

**Untested:** all of the editor configs above. The field names follow each editor's documentation and may
have changed in your version; the server side is the same `/mcp` and `/v1` endpoints tested elsewhere.
**Untested:** real Claude Code and Claude Desktop; tested with Go tests and curl on the local test rig.

### Second opinions

A small model can sound sure and be wrong. **Second opinion** under an answer asks another model, the **Advisor**. One click and the advisor reads the chat and says in a few lines whether the answer is right, and what is wrong with it if not. The note names the model that gave it and, for a paid model, what it cost. In a project chat the advisor is also given the project files the answer opened (read again, so as they are now), as far as half of what it can take in; web pages, threads and search results are not given to it.

- **Answer again with this** lets the chat's own model answer once more with the opinion in view. It is told that the opinion can be wrong too. The new answer says whose opinion it used, and the first one stays as an earlier version.
- The advisor is asked only when somebody clicks. You can keep chatting while it reads, and **Stop** ends it.
- **Auto** (the default, under Settings → Models, admins): asks the strongest other model loaded on your nodes, preferring a different family from the one that wrote the answer. It never asks a paid model, a tiny one, or one far smaller than the writer's. With no such model loaded there is no button. **Off** hides the button.
- **Which models:** instead of Auto, a model that is loaded on one of your nodes, a Claude model, or the OpenRouter model saved in Settings. With a model on your nodes the chat stays on your cluster. For a Claude model the list shows what one opinion roughly costs, as the model picker of the message box does, and the line under it shows the price per million tokens. A paid advisor gets the text of that chat (with its documents, without pictures) and, in a project chat, the project files the answer opened, counts toward the monthly cap, and is only offered to accounts that may use paid models. In Local-only mode it is not offered.
- **Artifacts stay home:** when an answer up to that point used your Artifacts (searched passages, or a file opened from a project's Artifacts), a paid advisor is not asked, and the click says why. An advisor on your nodes still answers.
- A chosen advisor's own answers have no button. If the advisor is not loaded, over the cap, or busy for more than about 2 minutes, the note says so and the answer stays as it was.

### Quoted replies and step lists

**Reply** under any message quotes it in your next one: a bar above the box shows what you are replying to (✕ cancels it), the sent message shows the quote, and the model is given the quoted text as a `> quote` line ahead of your message. Editing the message or answering again keeps the quote. In a project conversation, each task card the planner started also lists the plan's steps by title with waiting, working, done and failed icons (open while the task works, "3 of 5 steps done" when folded). You only see the steps of your own tasks.

### Cluster tools in chat

Chat can check and act on the cluster, the same way the MCP server does for Claude Code (**Settings → Chat → Let chats use cluster tools**, on by default; models of about 3B parameters and smaller get no tools).

- **Runs at once**, shown as a chip under the answer: `cluster_status`, `list_models`, `list_tasks`, `task_status`, `task_files`, `estimate_speed` (see below). Everyone sees only their **own** tasks, admins included (the node and model lists are cluster-wide, as in the Nodes page). In a project's chat or thread, `list_tasks` lists only that project's tasks and says how many others there are; a typed `/tasks` lists them all.
- **Asks first, in a card in the chat:** starting a task (`start_task`, plain chats only, always with the local Auto planner; the plan still waits for your approval), loading a library model on a node (`load_model`) and unloading a node's model (`unload_model`). The card is written by Outpost from the call's arguments, not from the model's words. Buttons: the action, **Skip**, **Always allow**. Nobody answering for 120 s counts as Skip, and the model is told not to try again. Always allow remembers the kind of action for you only, in every chat; undo it under **Settings → Defaults → Always allowed in chat** with **Ask again**. An API token can take it back too, but only a signed-in person can give it. The card shows anyway, whatever Always allow says, in an answer that used web search, read a page, or has a document added from a link: that text could have been written by a stranger. In a chat with a connector switched on, Always allow does not apply to these cards at all. After outside text is in an answer, the web page tool opens only addresses you wrote or its own search returned, and otherwise asks you to paste the address. The same address rule holds in a conversation with a document or picture you attached, with passages from your Artifacts, or after a project file was read: that text is yours, so cards and Always allow work as usual, but you may not have read every line of it, and a line hidden in it could tell the model to open an address with your private text put into it. Addresses that stand in the document itself still open, and web search still works (a search query in such an answer is cut to 200 characters). The mark lasts for your next two requests too, because the answer that read the text stays in the conversation, and it also applies after a connector reply, a cloud search summary, or reading a task whose plan was held because it read outside text.
- **`estimate_speed`** works out how fast a model generates (tokens/s) and whether it fits, from code instead of the model's memory: decode speed is memory bandwidth x efficiency / bytes read per token, and a mixture-of-experts model counts only its active experts (from its GGUF header, or the `35B-A3B` in its name when the header is not read yet), so a 35B-A3B comes out faster than a dense 27B. There is no table of chips. For a cluster node the bandwidth comes from the node itself: the speed its benchmark measured (scaled to the asked model) or, on a CPU node, its measured memory read. For hardware that is not in the cluster the model passes `bandwidth_gbs` and `memory_gb` (from you or a web look-up) and the answer states the figure it assumed so you can correct it. Answers are a range and cover generating, not reading a long prompt.
- **Admins only:** `load_model` and `unload_model` are not even offered to other people. They never touch the node that is answering the chat, and refuse a node that is busy with a task. `load_model` takes a ready library model first and otherwise a model from the built-in catalog, which is added to the library (nodes download it from Hugging Face). When the node's disk is short it may remove older models by the same rules as Auto in chat (never one in use or used in the last day, never the last of its kind, at most two). The card lists what is removed, and **Always allow** does not apply to a load that removes files. If nothing can go, the load is refused with the reason.
- A model that writes its call as text still runs it: `[cluster_status][/cluster_status]`, `<tool_call>{"name": …}</tool_call>` (the arguments may be called `parameters`), Qwen's `<function=name><parameter=key>…</parameter></function>`, an answer that is only a `{"name": …, "arguments": …}` object, or `name(key="value")` alone on a line. Only tools offered in that chat count, and never inside a code block or quote. When an answer has no more tool calls left and still writes one, alone or after some words, nothing runs it: Outpost asks the model once more, and in a project tells it to start the work as a task or thread if you asked for work. A call too broken to read, while tools are still offered, is also asked for once more. In a project chat, when the answer still says nothing (only a call, or only what the model is about to look at) and you asked for a change, Outpost asks once more and then starts a task with your own words. "Please try again" means your request before it. When your words are not plainly an order, the task's plan waits for you; a question, or "ask me first", starts nothing. A call that nothing ran is never shown: the answer says the model ran out of look-ups. In a project chat, the action blocks (`[start task]`, `[start thread]`, `[to thread]`, `[start research]`) are read with the spelling variants small models write (`[start_task]`, `[Start Task]`, `<start_task>`); a `[start task]` or `[start thread]` at the start of a line that is never closed at the end of the answer still counts. `[task] … [/task]` counts as `[start task]` when it is closed and stands on its own lines. When an answer still holds a line that looks like such a block in another spelling, a line above the answer says that Outpost could not read it and nothing was started for it. An answer that says it is starting a task or thread ("I started a task to …", English only) when it started and sent nothing makes Outpost ask the model once more for the answer with its block (a paid model only within the spending caps), and a note says so. If there is still none, a line goes above the answer: **This answer started nothing.** A block that only repeats the example in the model's instructions starts and sends nothing, and the line above the answer says that; labels of the example copied in front of a real request are left out.

- **On a slow node** these tools and the skills are held back until they are needed, because reading their descriptions is most of the wait for a short question. A node counts as slow when it was measured to read prompts at under 100 tokens a second with the loaded model. A plain chat there is offered them in full as soon as something you typed is about the cluster, a task, a node, server or API by name, or a skill (each group on its own), and otherwise gets one small tool, `more_tools`, with which the model can ask for them. Once offered they stay for the rest of the chat. The tools for saved SSH servers and web APIs are a group of their own there, offered when you name one of them or write about a server, a VM or an API. The cluster tools have shorter descriptions there, about a third off the prompt of a question about the cluster. The hint about features that are switched off is left out there too, and the chat's automatic title is asked with a short prompt. The "remember this?" question that follows an early answer is asked after the answer is saved, so you can write on at once: your next message ends it, and the suggestion otherwise appears under the answer some seconds later. Project chats and faster nodes are not affected.

**Slash commands you type** run the same tools with no model and no card (typing the command is your OK): `/status`, `/models`, `/tasks [n]`, `/task <id>`, `/files <task> [path]`, `/start <request>` (plain chats), and for admins `/unload <node>`, `/ssh <server> <command>` and `/load` (below; it still shows a card when the load downloads, removes files or replaces the loaded model). They appear in the `/` list and in `/help`. The result stays in the conversation as a card, and the model sees it on the next turn.

**Untested:** real local models choosing these tools (the tests script the model), the real cluster loading and unloading, Firefox and Safari.

### Skills

A skill is a folder of instructions, laid out the way Claude's skills are: a `SKILL.md` file whose front matter gives a `name` (lower-case letters, digits and dashes) and a `description` (when to use it), then the instructions, plus any other text files it needs (examples, templates, references, scripts). Open **Skills** in the sidebar to see them.

- **Seventeen come built in.** They are read-only; **Duplicate** gives you a copy to change.
  - Making things: `image-generation` (a picture prompt, sizes, a negative prompt), `3d-modeling` (sizes in millimetres, clearances, what prints well), `office-documents` (Word, Excel and PowerPoint files, see below), `data-and-charts` (clean and sum a CSV or sheet, a chart image), `diagrams` (Mermaid, shown in the live preview), `web-page` (one self-contained HTML file the chat previews).
  - Code and systems: `code-review` (bugs first, with lines and a fix), `git-ci-helper` (builds, logs, pull requests and releases through the saved HTTP APIs and SSH servers), `shell-scripting` (bash, sh, PowerShell, small Python scripts, safe by default), `cluster-troubleshooter` (a node that is slow, offline or will not load a model), `home-lab-helper` (Proxmox, Docker, networking, backups; general advice, never your own addresses).
  - Writing and learning: `write-and-summarize`, `research-report` (searches the web, cites each source), `translate`, `study-and-explain`, `meeting-notes` (decisions and action items from a transcript), `spreadsheet-formulas` (formulas for Excel, Google Sheets and LibreOffice, and what an error like `#N/A` means).
  - The ＋ menu lists the image and 3D skills and your own and shared ones; every skill is in the `/` list and on the Skills page.
- **Files a skill brings:** when a skill is loaded (or picked) for an answer, its other files are also in the folder `skills/<name>/` of every Run code program in that answer, so a program can use a skill's script instead of copying it. `office-documents` uses this: its `office.py` writes .docx, .xlsx and .pptx with the Python standard library only, so it works on any node with Python. It builds a new file from text; it cannot keep the formatting of a file you attached. Formulas are kept as formulas (written in English with commas); functions newer than Excel 2010, such as `XLOOKUP`, are marked so Excel 365 knows them, but older Excel and LibreOffice may show `#NAME?`.
- **Your own skills:** **New skill** > **Write it** (an editor with a template), **Make it in chat**, or **Upload a .zip or SKILL.md** (a zip may hold several skills, one folder each; binary files and files outside a skill folder are skipped, and the upload says so). Each save is a new version; the last 10 are kept, the **Files** tab shows any of them and **Restore this version** makes an old one current again. **Download** gives a zip that Claude and other apps that read skills can load. The ⋯ menu has Edit in chat, Rename, Duplicate, Download, Upload new version, Turn off and Delete.
- **Who sees what:** your skills are yours only, admins included. An admin can **Share with everyone** one of their own skills; others can use and duplicate it but not change it. They see its current version only: the older versions, and which chat it was made in, stay with its owner. The sharing ends when that admin becomes a plain user (they still own the skill); a skill stays shared when the account is only turned off. A skill saved from a chat (**Make it in chat**, or the model's offer to save one) belongs to the chat's owner, whoever wrote the message. **Turn off** hides a skill from your chats only.
- **In a chat:** the model is shown the name and description of each skill you have on (when you have more than 12, which the built-ins alone make, the 8 that best match your message, your own and shared ones first on a tie; that short list goes after your message rather than in the system message, so the node can reuse its prompt cache on the next turn) and loads a skill's instructions with `use_skill` when it fits, shown as a chip under the answer ("Used skill …"). `read_skill_file` reads another file of a loaded skill. A skill's `allowed-tools` may name only `make_image` and `make_3d_model`; those tools are offered only after a skill that allows them was loaded, and they ask in a card before they start a picture or a 3D model (they need a ready image model, or a node with OpenSCAD). Other entries in `allowed-tools` are ignored with a warning. Scripts in a skill are never run by the skill itself.
- **Pick one by hand:** **＋ > Skills** or typing `/` and the skill's name puts its instructions into that one message, with any model, even one that cannot call tools. The message shows which skill was used.
- **Ask for a skill:** "make me a skill that …" lets the model write one with `save_skill`. A card shows the name, description and SKILL.md before anything is saved, with **Save skill** and **Skip** and no Always allow; saving the same name again asks to update it to the next version. When the answer read outside text (the web, a link, a connector), the card says so and the version is marked as from outside. Uploaded skills are marked the same way. A chat that loads or picks a marked skill counts as having read outside text, so every action card shows whatever Always allow says; saving the skill from the editor (after reading it) clears the mark.
- **Off switch:** **Settings → Chat → Let chats use skills**, next to the cluster-tools switch (on by default), removes the skill tools from every chat; the Skills page still works. Skill tools add a few hundred prompt tokens to each request on a node model, also with cluster tools off. Limits: 50 skills each, SKILL.md up to 32 KB, 20 more files up to 100 KB each, 256 KB per version.
- Skill tools ride with the cluster tools, so they are offered to local node models only (cloud planners and models of about 3B and smaller get none); a hand-picked skill works with any model.
- **A repository's own skills** (`.claude/skills` in a project's files) are separate: the project's owner approves them, for that project only. See [using-tasks.md](using-tasks.md#repository-skills).

**Untested:** real local models choosing and writing skills (the tests script the model), how well real models follow each built-in skill, real image and OpenSCAD runs started from a skill, `office.py` files opened in real Microsoft Office (they are checked by Outpost's own Office check and by LibreOffice), uploading zips made by other apps, Firefox, Safari and phones.

### Background skills

Background skills are short instructions that Outpost adds to a chat **by itself** when a message needs them, so a local model knows how to handle files, Run code, tools and the cluster without being told each time. They are not in the ＋ menu or on the Skills page, and they cost no prompt tokens until one loads.

| Skill | Loads when |
| --- | --- |
| Files in and out | A document is attached, or the message talks about files (PDF, Excel, upload, download …) |
| Run code environment | The first `run_code` call in an answer, or code words while Run code is on |
| Tools and permissions | The first `ssh_run`, `api_request` or connector call, or server words when SSH servers or HTTP APIs are offered |
| Cluster awareness | The message is about models, nodes or speed (adds a short live list of nodes and library models when cluster tools are on), or the first cluster tool call |
| About Outpost | "Outpost" is named, or a how-do-I question about settings, nodes, skills and so on; adds the best-matching parts of this user guide, which is built into the binary |
| Asking or assuming | A short request to make, write, build or fix something |
| Big requests | A whole program, many files or a long piece of work (suggests a task) |
| Model limits | The chat and its files fill more than half the model's context, or the message is about context or length; adds the model's context size and speed |
| Working in a project | The first message of a chat in a project, or a message about the project's files or instructions |
| Citing sources | The first web search or page read, or the message asks for sources |
| Safety on the cluster | The first load, unload or SSH command, or a message about deleting, restarting or updating (when cluster tools are on) |
| House style | Every answer (see below) |

- **Where the text goes.** A message trigger puts the text just after your newest message, in that request only and never in the system message. The next request sends your message as you typed it, so a node's prompt cache still matches up to the end of it and only the notes and the answer are read again. A tool trigger adds it after that tool's first result in the answer. Each skill loads at most once per answer. Message and tool notes share one budget per answer: an eighth of the model's context (6,000 characters at most), and only room the chat itself leaves; a model of about 2B or 3B parameters gets only the best-matching skill that is on, cut to 1,800 characters, and a model under 2B gets none (the smallest ones repeated the notes to the person instead of following them). Tools come first: when a request with tools would not fit the model's context, the skill shortlist and then these notes are left out of it, so a model loaded with a small context (4,096 tokens) still gets Run code, past-chat lookups and the cluster tools. Text from outside (a page, a tool result, an attached document) that copies the notes' heading is changed so it cannot pose as notes from Outpost. After an answer that had notes, the memory suggestion reads the chat as you typed it.
- **House style** is short and applies to every answer, chats, project chats and threads alike, so it is part of the system message. **Each person adds their own** with memory notes that start with `Style:` (Settings → Memory), for example `Style: Short answers, code first.`; those notes go after the cluster's house style and win where they differ, and they stay out of the memory facts list. A memory suggestion about how you want answers written starts with `Style:` by itself. Settings → Memory shows the cluster's current house style.
- **Admins** change them for everyone in **Settings → Chat → Background skills**: a switch per skill, **Edit…** (up to 6,000 characters, 1,500 for the house style, with the default text shown below the editor) and **Reset…** (back to the default text; the switch stays). Edits are kept in `skills/background.json` in the controller's data folder, so backups carry them, and each change is written to the audit log.
- Message and tool triggers work in chats and project threads answered by a node; a cloud planner and the project chat itself get the house style only. **Let chats use skills** does not switch background skills off; each has its own switch.

**Untested:** real local models following the notes, how often the word triggers fire on real messages (the word lists are a first guess), and the guide excerpts chosen for real questions.

### Connectors (MCP servers in chat)
An admin adds outside MCP servers under **Settings → Connections → Connectors** (name, `https://` URL, optional header such as `Authorization`; the header value is stored encrypted and never shown again). Put a key in the header rather than in the address when the service allows it: the address is stored as typed and shown to admins. Either way, a key in the header or in the address (`?api_key=...`) is taken out of whatever the server answers, errors included, before a model or a chat sees it. **Refresh tools** lists what the server offers, and each tool is set to **Ask** (default: a card asks before every call, with Always allow), **Always** or **Off**. A connector can be limited to the admin or offered to everyone. In a chat, **＋ > Connectors** turns connectors on for that chat; a chip shows what is on. Once an answer has read outside text from another source (a web page, a document, another connector) every connector call asks first, whatever Always says. After a connector has replied in an answer, a tool that the server does not mark read-only asks again even with Always; read-only tools keep running in a row. A call the model wrote as plain text in an answer that read outside text asks too. Two more cases ask whatever Always says: a call with a web address in its arguments that nobody gave (not you, not a result earlier in the answer, word for word) once the answer holds outside text or the conversation holds a document or picture you attached, because a tool that only fetches pages can still carry text out inside an address; and a tool the server does not mark read-only in a conversation with an attached document or picture. The card lists every argument (long values are cut one by one, never a whole argument). At most 40 connector tools are offered per answer. When more than 12 are on, the model is shown only the up to 8 whose names or descriptions match your message (plus an `all_tools` tool that lists every one and offers them all from the next step); when your message matches none, all are offered. A tool result that is cut to fit ends with a note such as "showing lines 1-200 of 1,430" and how to ask for the rest (`start_line` for project files, `start` for web pages). Changing a connector's address can clear its saved header (another server). It also forgets the old address's tool list and every **Always** setting, so calls ask again, also when the new address cannot be reached; **Off** stays. If a refresh finds that a tool's description or inputs changed, its **Always** setting goes back to **Ask**, the admin list marks it "changed, review" until a setting is chosen again, and people's saved **Always allow** choices for the old version are dropped. Outpost tells the server the MCP version they negotiated; a server that only speaks a version Outpost does not know is refused with a plain message. An `http://` address (not this machine) with a header shows a warning, because the header then crosses the network unencrypted. With **Everyone** on, people use the connector with the header you saved, so the outside system sees your account for all of them. Only local (node) models use connectors, results are shown to the model as outside data, not instructions, and replies over 2 MB are cut. Streamable HTTP servers only; a server that is started as a program (stdio) can run on one of your nodes, see [Programs as connectors](#programs-as-connectors), or behind [a bridge](integrations.md#mcp-servers-that-run-as-a-program) you run yourself. Untested against real third-party servers.

Outpost speaks MCP versions 2024-11-05 to 2025-11-25 and 2026-07-28. It starts with the older handshake and changes to the newer version when the server does not know it. A server that wants to ask you something in the middle of a call is told no.

**OAuth sign-in (off unless you switch it on).** Some hosted MCP servers take no header and want you to sign in on their own page. Tick **Allow OAuth sign-in for connectors** on the Connectors card; each connector with an `https://` address then shows **Sign in with OAuth**. Outpost asks the server where its sign-in service is, registers itself there when the service allows that, and sends your browser to the sign-in page (it shows you the address first: check that it is the one you expect). After you agree there, the browser comes back to the controller and the connector is signed in. What to know:

- The sign-in (an access token and, when the service gives one, a refresh token) is stored encrypted on the controller like a header value, is never sent to the browser or to a node, and is sent only to the connector's own address. Outpost renews it shortly before it runs out. When it can no longer be renewed, the connector says so and an admin signs in again.
- Your browser must be able to return to the controller at the address you are using it from (`https://<controller>/api/connectors/oauth/callback`). A sign-in started at one address cannot finish at another, and it must finish within ten minutes in the same browser.
- A sign-in service that does not register apps by itself needs a client ID: register an app there by hand with the return address above, then type the ID (and secret, if it gave one) under **Client ID** on the connector.
- Signing in replaces a saved `Authorization` header. Changing the connector's address, or its client ID, signs it out. **Sign out** makes Outpost forget the sign-in; to end the access on the other side too, remove Outpost in that service's own settings.
- With **Everyone** on, people use the connector with the admin's sign-in, the same as with a header. There is no sign-in per person.
- While the switch is off nothing of this runs: there is no Sign in button, the return address refuses every request, and a saved sign-in is kept but not sent. Local-only mode blocks sign-in services outside your network.
- Outpost requires PKCE (S256) and `https://` for every address the server names (plain `http://` only when the connector itself runs on the controller), follows no redirects, and does not let a connector on the internet point it at addresses inside your network.
- The sign-in page must be at the sign-in service's own address, the one that later receives the code. A server that names a sign-in page somewhere else is refused, so that it cannot show you a page you trust and collect the result itself. A client ID you typed is used only with the sign-in service it was first used with; if the server later names another one, save the client ID again to allow it.
- Not supported: asking for more access in the middle of a chat (sign in again instead), client ID metadata documents, and sign-in services with a certificate your controller does not trust. Tested against stub servers only, not against real hosted servers.

#### Programs as connectors

Many MCP servers have no address: their README tells you to start a program with `npx` or `uvx`. Outpost can run such a program for you on one Linux node, sealed off from that machine and your network. **Off unless an admin selects Allow programs as connectors** on the Connectors card.

**Add one.** Open **Add a connector → Program on a node**, paste the setup text from the README (the `mcpServers` block, or the `npx` or `uvx` line) and select **Look it up**. Nothing of the program runs yet. You see the package, its exact version and age, how many other packages it brings, the command it will start with, the node, the sites it may reach and the secrets it asks for. **Install on …** asks once more and then fetches exactly those versions, each checked against npm or PyPI by the controller. Its tools then show in the list like those of any other connector, and each one asks first.

- **Sites.** A program can reach only the sites you list, by name and port, and nothing in your own network unless you confirm the address. The README should say what it needs. When it tried another site, the connector shows which one after the program stops, with **Allow site…**. Such a site is never allowed by itself.
- **Secrets** are stored encrypted on the controller, never shown again, and sent only to the chosen node while the program runs. Give it a token with only the rights it needs: the program can send what it is given to every site on its list.
- **Versions.** Only versions at least 14 days old are picked, because bad releases are often found within days. **Use the newest anyway** skips that for this one. A newer version is offered on the connector and never installed by itself; after an update every tool asks again.
- **Running.** The program starts with the first call, one copy for each person who uses it, and stops after 10 idle minutes or with **Stop now**. At most two programs run at a time for one person and four on one node: the next one stops the one that was idle longest, which starts again when it is used. It keeps nothing: what it wrote is gone when it stops. After three failures in a row it stays stopped until **Refresh tools**; calls while its node is paused do not count.

**Which nodes can.** Linux, with **Allow commands** on, the command sandbox not off, and a system that lets Outpost make private spaces for a program. Never the controller's own machine. The node list says what each node lacks. A node that fails the check, for example because it was busy when it started, checks again by itself: after 30 seconds, then less and less often, at least once an hour. By default Ubuntu 24.04 and newer do not allow such spaces to a program that is not root; a small [Debian virtual machine](install.md#a-debian-virtual-machine-for-programs) as an extra node is the simplest way. A node service installed before this version needs `sudo outpost install node` once, so that the limits on memory and processes work. PyPI programs need the system's `python3` and `uv`, npm programs need Node.js; Outpost offers to install `uv` and Node.js when they are missing.

**What does not work this way:** programs that need your files, a browser, Docker or a sign-in page, programs that must remember something between runs, packages from anywhere but npm and PyPI, and PyPI packages without a ready-made wheel. Use a [bridge](integrations.md#mcp-servers-that-run-as-a-program) for those. A folder of yours in the setup text, such as `/home/me/Documents`, does not exist for the program: `/tmp` is the only place it can write.

**Tried on 2026-12-24** on one Debian 13 virtual machine: `mcp-server-time`, `@modelcontextprotocol/server-everything` and `@modelcontextprotocol/server-filesystem` (on `/tmp`) were installed, started and called from a chat, also after a restart of the machine; one fetched a file from a listed site. **Untested:** other published servers, a site that needs a token, Arm nodes and a real cluster.

### SSH servers: running commands on other machines

An admin can let chat run commands on other machines over SSH, for example a web server or a NAS ("ssh to nas and check how full the disks are").

**Set up (Settings → Connections → SSH servers, admins only).** Add a server with a name (one word, such as `web01`), its address, the user to sign in as and the port. By default Outpost makes a new key pair for that server: copy the public key shown into `~/.ssh/authorized_keys` of that user on the server. The other choice is a password, also for servers that ask for it as a question (FreeBSD, PAM); a server that wants a one-time code as well needs a key. The user can be one of a domain (`jo@example.local`, `EXAMPLE\jo`). The private key or password is stored encrypted on the controller, is never sent to a node and never sent back to the browser. Removing a server deletes its login.

**The host key must be trusted first.** After adding, the card shows the fingerprint of the host key the server answered with. Compare it with `ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub` on the server and press **Trust this key**. Until then nothing is sent to the server, not even the login. If the server later shows a different key (it was reinstalled, or something else answers at its address), every command is refused, the card says so, and an admin must trust the new key. Outpost pins the server's plain host key (ed25519, ECDSA or RSA), not a host certificate. **Test connection** signs in and out again.

**In a chat.** In an admin's own plain chat answered by a model on a node, the model gets an `ssh_run` tool and the list of server names. Every command shows a card with the server, the login and the whole command; it runs only on **Run it**. There is no **Always allow** for SSH, and nobody answering in 120 seconds counts as no. The answer shows a chip with what ran and its exit code. What the server printed is treated as outside text: the model is told it is data, not instructions, and from then on other tools in that chat ask first even where you chose Always allow. Typing `/ssh nas df -h` runs the command at once with no model and no card (typing it is your OK).

**Limits.** One command per call, with no terminal and no keyboard input, so editors, pagers and `sudo` that asks for a password do not work. A command is stopped after 60 seconds unless a longer time is asked for (at most 10 minutes); 256 KB of each of stdout and stderr is kept. A command may be at most 2,000 characters and 20 lines and may not contain control or invisible characters, so the card always shows all of it. At most 4 commands run at once and 50 servers can be saved. No file copy and no port forwarding.

**Programs left running.** A command that starts a program in the background is finished when the command itself ends, and its exit code is given then. If the program still holds the command's output open, Outpost reads on until nothing has come for 2 seconds (10 seconds at most) and says that something is still running; what it prints later is not shown, and it may end when it tries to print. Send its output to a file to avoid both: `nohup PROGRAM >FILE 2>&1 &`. When a command is stopped at its time limit, OpenSSH ends the programs it started too, but it refuses to end anything for a login as `root`: there the command may run on.

**Who and where.** Admins only: other people are never offered the tool, `/ssh` or the routes. Not in project conversations, not for tasks, and never with a cloud model, so output from your servers is not sent to a paid API. **Chats may use this server** on each server switches chat use off while keeping it for the command line. **Settings → Chat → Let chats use cluster tools** off also removes the tool from the model (a typed `/ssh` still works). In Local-only mode, servers outside your network are refused. Every run, by chat or command line, goes to the audit log with who ran it, the exit code and the command (a command that had started and was cut off because the chat or the caller stopped is logged as started, then stopped); the log cuts long entries, so each one also carries the command's length and a SHA-256 fingerprint of all of it. An admin's **Full access** API token may list the servers and run commands (that is what `outpost ssh` uses, and a typed `/ssh` sent through the API counts the same); adding, trusting, changing and removing servers needs a signed-in admin in the browser. `/ssh` is taken only from the chat's own owner.

A command can do anything its user may do on that server, and Outpost cannot undo it. Sign in as a user with only the rights you need rather than root.

**Untested:** password sign-in and a changed host key on a real server of the cluster, `outpost ssh` on the real cluster, Windows and macOS controllers, Firefox and Safari.

### HTTP APIs: Gitea, Forgejo, GitHub and Proxmox from chat

An admin can let chat call web APIs with a saved token, for example to inspect a repository on a Gitea server, turn on its Actions, add a workflow file, start a run, read why a step failed, make a release, or take a Proxmox snapshot before changing a machine ("turn on Actions for admin/app, add a Windows build workflow and start it").

**Set up (Settings → Connections → HTTP APIs, admins only).** Add an API with a name (one word, such as `gitea`), its kind, the site's address and a token:

- **Gitea or Forgejo:** a token from **Settings > Applications**; Outpost sends it as `Authorization: token …` and adds `/api/v1` to the address if you leave it out.
- **GitHub:** a fine-grained token, sent as `Authorization: Bearer …`. `https://github.com` becomes `https://api.github.com`; a GitHub Enterprise address gets `/api/v3`.
- **Proxmox VE:** an API token typed as `user@pam!tokenid=secret`, sent as `Authorization: PVEAPIToken=…`. Port 8006 and `/api2/json` are added if you leave them out.
- **Other:** any header name and its whole value (for example `X-API-Key`); the address is used as it is.

The token is stored encrypted on the controller and is never sent to a node, back to the browser or to the model: the controller adds it to each request, and every reply is scrubbed of it before anyone reads it. Give each token only the rights the chat needs (a Gitea token with only the repository scope, a Proxmox role that may snapshot but not delete).

**Certificates.** If the server's certificate is signed by an authority the controller's system trusts, nothing more is needed. Otherwise (normal for Proxmox and many home servers) the card shows the certificate's SHA-256 fingerprint: compare it with the server's (Proxmox: **node > System > Certificates**; anywhere: `openssl x509 -noout -fingerprint -sha256 -in cert.pem`) and press **Trust this certificate**. Until then nothing is sent, not even the token. If the server later shows a different certificate, every request is refused until an admin trusts the new one. An `http://` address works but is marked, because the token then crosses the network unencrypted. **Test connection** reads a harmless page that needs the token (`/user` on Gitea and GitHub, `/version` on Proxmox).

**In a chat.** In an admin's own plain chat answered by a model on a node, the model gets an `api_request` tool and the list of saved APIs. It gives the API's name, a method and a path below the saved address, with an optional query and JSON body.

- **Reads (GET, HEAD) run at once** and show a chip under the answer. Turn on **Ask before reading too** on an API to get a card for reads as well.
- **Every write (POST, PUT, PATCH, DELETE) shows a card** with the API, the method, the whole address and the whole body, and runs only on **Send it**. There is no **Always allow**, and nobody answering in 120 seconds counts as no.
- **File contents:** Gitea's and GitHub's contents API wants a file as base64. The model writes the file as plain text and names the field in `encode_base64`; the card shows the text and says which fields are sent base64-encoded. Files read through the same API come back decoded to text.
- **Long replies:** about 12,000 characters are shown per call; `start` reads on, and `tail_lines` keeps only the end of a long log. Of a reply over 4 MB the first 4 MB are read, or with `tail_lines` the last 4 MB (up to a length of 128 MB). Text is shown whatever encoding it is in and also when the server calls it `application/octet-stream`; binary replies (a zip artifact) are not shown, only their size.
- **Where a request can go:** only below the saved address. The path may not hold a host, `..` or `.` parts (also %-encoded), `\`, `#`, spaces or invisible characters, and a body may not hold invisible characters, so the card always shows what is sent. A read may follow up to 3 redirects. The token goes only to the saved address and only below its path; a redirect to another host (GitHub sends logs that way) is followed without the token, the token is not sent again after such a detour, and the answer says so. From an API on a public address, a redirect may not reach private addresses; only an API saved with a loopback address may redirect to loopback; and no API may redirect to link-local addresses (such as cloud metadata). A write's redirect is never followed. **Test connection** is in the audit log too, and so is a write you skipped.
- What the API returns is treated as outside text: the model is told it is data, not instructions, and from then on other tools in that chat ask first even where you chose Always allow.

**Who and where.** Admins only, in their own plain chats (not project conversations, not tasks), and never with a cloud model, so replies from your servers are not sent to a paid API. **Chats may use this API** switches one off. **Settings → Chat → Let chats use cluster tools** off removes the tool too. In Local-only mode, addresses outside your network are refused. Every request goes to the audit log with who sent it, the method, the path, the status, and the body's length and SHA-256 fingerprint. A request that got no reply (the time ran out, the connection dropped) is logged as *no reply*, never as not sent, because it may have reached the API; the model is told to check before it sends a change again. The setup routes need a signed-in admin in the browser; API tokens cannot use them. At most 4 requests run at once, a request is stopped after 60 seconds unless a longer time is asked for (at most 5 minutes), 4 MB of a reply is read, and a body may be at most 32 KB.

There is no slash command or `outpost` command-line equivalent yet, and no upload of a file from Outpost (for example a release asset); a workflow that builds and publishes its own release (as Gitea Actions and GitHub Actions can, with their job token) does that part.

**Untested:** against real Gitea, Forgejo, GitHub and Proxmox servers (the tests use a small API inside the test), whether Proxmox accepts every call with a JSON body, real local models choosing the tool, the real cluster, Windows and macOS controllers, Firefox and Safari.

### Scripts: several tool calls in one step

When a chat has tools with long or many results, a local model may write one short script instead of calling the tools one at a time. Every other tool of the chat is a function in the script, and only what the script prints goes back to the model. Asked "which open issues mention a timeout?", a model with an issue-tracker connector can write

```python
for i in list_issues():
    if i["state"] == "open" and "timeout" in get_issue(number=i["number"])["body"]:
        print(i["number"], i["title"])
```

and read two lines back, where calling the tools directly would put every issue's full text into its context. Under the answer the chips show **Ran a script**, then each tool the script used.

Where it is offered: project conversations, and chats that have a connector, a saved web API or a saved server. Models of 3B and smaller get no tools at all, as before, and a model whose context is under 6,000 tokens is not offered scripts. A plain chat without those tools is sent exactly what it was sent before. There is no setting.

What a script can and cannot do:

- A script runs on the controller, in a small built-in interpreter (a Python subset). It has no files, no network, no imports and no clock. All it can do is call the chat's tools and work on what they return. It never runs on a node, and it cannot call **Run code** or start another script.
- Each script is interpreted in a short-lived process of its own (the Outpost program started a second time, with an empty environment), which the controller ends when the script is done or will not stop. The tools themselves still run in the controller: the script's process only asks for them.
- A tool that asks first still asks. A call from a script takes the same path as a direct call: the same card with the same details and the same **Always allow** rules. When you say no, that call is not made and the script stops there; the model is told which calls had already run. Once an answer has read outside text, the stricter rules for it apply to the rest of the script too, and what comes back from the script (what it printed, or its error) is handed to the model marked as outside text.
- A person's script has the tools that person's chat has, no others.
- A script written as plain text in an answer is never run; only a real tool call is.
- Limits: 16 tool calls per script and 32 per answer, 8,000 characters of script, 10 seconds of the script's own work and 30 seconds for all scripts of one answer (waiting for a tool or for your click does not count), and a cap on memory. Two scripts of one person run at a time, and eight on the controller in all (one that waits for your answer to a card is not counted among the eight); one more waits. A script that passes one is stopped and the model is told why. Calls made before that are not undone.

The language is Python's basics: variables, `if`, `for`, `while`, functions, lists and dicts, string methods, f-strings (not raw ones, `rf"..."`), `json.loads` and `json.dumps`. A tool's result is text (`"timeout" in page`, `page[:500]`), and when the text is JSON it can be used as data straight away (`issue["title"]`, `for i in list_issues()`). There is no `import`, `try`/`except`, `class` or file access; the model is told what to write instead when it tries one.

**Checked with real models, on a CPU only:** Qwen3.5 4B and 9B (Q4_K_M) against a made-up issue tracker, thinking off. The numbers are in `docs/roadmap/tool-scripts.md`. **Untested:** the real cluster, other models, thinking on, project conversations with a real model, Windows and macOS controllers.

### Loading a model from chat

Admins can load a model without leaving Chat. Under **Pick a specific model…** the button **Load another model…** opens the same dialog as the Nodes page, for the selected node (or the first online one). `/load` alone opens that dialog.

Typing `/load <model> on <node>`, or simply `load <model> on <node>` (when the last word is the name of an online node; anything else is sent as an ordinary message), loads it with that node's saved load settings when they are for this model, and with the model's own defaults when another model was loaded there before. `/load <model>` with no node uses the node picked in the composer. The model name may be partial: the library is searched first (the shortest match wins), then the built-in catalog, which must match one model. A card asks first when the load downloads the model, removes other models from the node's disk to make room, or replaces the model loaded there; a model already on the node with nothing loaded starts straight away. Skip, or no answer within two minutes, loads nothing. Fetching and removing run in the background; `/status` shows when the model is ready, and a failure shows in the node's details. Other people see neither the button nor the command.

**Untested:** the real cluster (downloads, removals and loads from chat), Firefox and Safari.

### OpenAPI description: chats, tasks and models

`GET /api/openapi.json` is an [OpenAPI](https://spec.openapis.org/oas/v3.0.3) 3.0 description of the routes other programs use most, so that a tool can generate a client for your language. It covers chats (list, start, read, send, stop, rename and delete), tasks (list, start, read, approve, answer, send, stop, resume, delete, read a file, download) and models (the library and `GET /v1/models`). Download it with a **Full access** token (a signed-in browser works too); the same file is `cmd/outpost/openapi.json` in the source.

```sh
curl --cacert controller.pem -H "Authorization: Bearer $OUTPOST_TOKEN" \
  https://controller.example.local:8443/api/openapi.json -o outpost.json
```

- It lists only routes that an API token may use. Each says which kinds of token (`x-outpost-token-kinds`); the `/api/` routes need **Full access**.
- Answers may hold more fields than are described, so set your client to ignore the ones it does not know.
- A chat answer and a task run after the request returns: read the chat until `busy` is gone, or the task until its `status` changes.
- `/v1/chat/completions`, `/v1/responses`, `/v1/embeddings` and `/v1/messages` follow OpenAI's and Anthropic's own descriptions and are not repeated.

A test holds the file to the program: it fails when a described route, access rule or field no longer matches. **Untested:** clients generated in any language (the file passes an OpenAPI validator and one Python generator reads it), and the real cluster.

## Command line

The same `outpost` binary is a client for a controller: check the cluster, run tasks and saved tasks, load models and ask the cluster a question from a terminal or a CI job. It uses an API token (Settings → Security and tokens) and adds no server routes, so the controller's own checks decide what each token may do: most commands need **Full access**, loading models and node actions need an admin's Full access token, `saved run` also works with **Run saved tasks**, and `ask` with **Chat only**.

`outpost help` lists everything the program does, `outpost help task` explains one group of commands, and `--help` behind a command (`outpost task run --help`) shows all its flags.

**The first time**, make a token, then trust the controller's certificate. A controller makes its own certificate, so the first command says that it does not know it and shows its fingerprint: compare that with Settings → Security and tokens → Advanced in the web UI, and if it is the same, run the command once more with `--trust`. That is remembered on this machine.

```sh
export OUTPOST_TOKEN=...                        # the token; read only from the environment
export OUTPOST_CONTROLLER=https://192.0.2.10:8443   # https only: the token is never sent over plain http, except to this machine (127.0.0.1, localhost)
outpost status --trust                          # the first time only
outpost status                                  # nodes (online, model, busy), how many tasks are active and how many wait for you
outpost task list [--all]                       # your tasks, newest 20 unless --all
outpost task get TASK_ID [--files DIR]          # status, tests, plan, what it needs from you; --files unzips the task's files into DIR
outpost task run "Add a --version flag" [--project NAME] [--planner NODE|auto|claude|openrouter] [--attach FILE]... [--wait [--approve] [--timeout 2h]]
outpost task wait ID [--approve] [--follow]     # attach to a task that is already running (same exit codes as run --wait)
outpost task logs ID [--follow]                 # the task's event log; -f keeps printing until it ends
outpost task answer ID "Python" "-"             # the planner's questions in order ("-": you decide), or a worker's question
outpost task cancel ID
outpost task approve ID      # a plan held for a click needs a token made with "May approve held plans"
outpost saved list                              # saved tasks: ID, name, headless, next and last run
outpost saved run "Nightly lint" [--wait]       # by name, part of a name, or ID
outpost nodes [--wide]                          # state, version, platform, RAM, GPU, model (--wide adds ID and CPU)
outpost nodes logs NODE [--source node|llama|tray] [--lines 200]
outpost nodes bench gpu-box --wait              # speed test of the loaded model: generation and prompt tok/s
outpost nodes pause NODE [--now] [--for 2h]     # --now moves running work away; also: nodes resume|restart|wake NODE
outpost models                                  # the library: status, size, kind, which nodes have it loaded
outpost models load coder --node gpu-box [--ctx 32768] [--wait]
outpost models unload gpu-box
outpost models catalog [--coding]               # the built-in catalog: size, minimum RAM, which nodes it fits on
outpost models add qwen2.5-coder-7b-q4km [--wait]               # a catalog ID
outpost models add https://example.com/model.gguf [--sha256 HEX]  # a direct link (stored on the controller); --allow-local for one on your own network
outpost models add owner/repo --file model-Q4_K_M.gguf [--mmproj F] [--store]   # a Hugging Face repo; --vllm for a vLLM folder model
outpost projects                                # your projects (and the Inbox)
outpost projects get PROJECT --files DIR        # unzip the project's current files
outpost ask "What does EADDRINUSE mean?"        # one answer, streamed; piped input goes below the prompt
git diff | outpost ask "Review this change" [--model NAME] [--system TEXT] [--think]
outpost exec gpu-box -- nvidia-smi              # run a command on a node (admins; commands turned on for that node)
outpost ssh                                     # the saved SSH servers (admins)
outpost ssh web01 -- df -h                      # run a command on a saved SSH server (admins; the controller connects)
outpost spending [--month 2026-11]              # cloud cost, the cap, local model use (also per API token), the most expensive tasks
outpost updates                                 # controller and node versions, what is uploaded and available (changes nothing)
source <(outpost completion bash)               # tab completion for bash or zsh; PowerShell: outpost completion powershell | Out-String | Invoke-Expression
```

`ssh` asks the controller to run one command on a server saved under Settings → Connections → SSH servers (see [SSH servers](#ssh-servers-running-commands-on-other-machines)); the login stays on the controller, so the machine you type on needs no key. It prints the output when the command ends (not while it runs) and exits with the command's exit code; 125 means it ended without one and 4 that `--timeout` (default 60 seconds, at most 10 minutes) stopped it. Arguments are quoted as for `exec`. There is no card on the command line: typing the command is the OK.

`--json` prints the raw reply. The controller's certificate is self-signed, so the client pins it: pass `--fingerprint SHA256` (or `OUTPOST_FINGERPRINT`; the value is under Settings → Security and tokens → Advanced → HTTPS certificate), or use `--trust` once to remember what the controller shows (kept in `known_controllers` in your user config folder). Without either, the error shows the fingerprint so you can check it. A certificate your system already trusts needs neither. If the controller later shows another certificate, every command stops before it sends the token, also with `--trust`: when you replaced the certificate yourself, compare the new fingerprint with the web UI and pass it with `--fingerprint`, or delete the controller's line from `known_controllers` and use `--trust` again. Flags may come before or after the other arguments.

A NODE is a node's name, its ID, or the start of either (an ambiguous start lists the matches). A MODEL is a ready library model's name or label, or a part of it: the shortest matching name wins, and an embedding, speech, reranker or decision model is found only by its full name. `models load` needs `--node` when more than one node is online; it reuses the node's last load settings (and the nodes that lend it memory) only when they were for the same model, and otherwise loads with the context size the controller suggests for that node and lets the node choose the rest. `--wait` returns when the model answers (exit 0), the load fails (1: a model-server error, or a failed copy, download or runtime install) or `--timeout` passes (4, default 15 minutes; the load continues).

`--follow` on `task run --wait`, `task wait` and `saved run --wait` (Full access token) also prints the task's log lines to stderr as they come, like `task logs -f`. `models add --wait` shows the download every 10% and returns when the model is ready (0), failed (1) or `--timeout` passed (4, default 2 hours; the download continues). `nodes bench --wait` prints the result, or exits 1 when the benchmark fails.

`task cancel` and `task approve` act on one task. `task get --files DIR` streams the zip to a temporary file (up to 2 GB, 8 GB unpacked). `--fingerprint` gives the certificate's fingerprint on the command line instead of `--trust`, for a CI job.

**In scripts.** Results go to stdout; progress, notes and errors go to stderr. `--json` prints the controller's own data. There are no colours. In a terminal a table is made to fit its width and long names end in `…`, except the name or ID in the first column (`outpost nodes --wide` shortens nothing); in a pipe or a file nothing is shortened. `outpost nodes` and `outpost status` say under the table (on stderr) why a node is in the state `error`. A command that was typed wrong exits with 2 and sends nothing.

**Waiting.** Every `--wait` goes on through a controller restart: once it has reached the controller, it keeps trying for 3 minutes before it gives up with exit code 3. Ctrl+C stops only the waiting, and says how to pick it up again; the task, the download or the load goes on.

`task run --wait` and `task wait` check every 5 seconds and exit with: **0** the task is done and its tests passed (or there were none); **1** it failed, was cancelled, or its tests fail; **2** it stopped for a person (the planner's questions, a question from a worker, a spending cap that was reached, a plan to approve (add `--approve` to approve it on its own, but a plan held for a click because it read outside text is approved only when the token was created with **May approve held plans**), or an interrupted task that will not resume by itself; an interrupted task that will resume by itself is waited for); **3** connection, certificate or token error, or the task cannot be read (it was deleted, or the controller answers with errors), so how it ended is not known; **4** `--timeout` passed (the task keeps running). Exit 2 prints the questions; answer them with `task answer` and run `task wait` again. A token with the *run saved tasks* scope cannot use `task run`; use a Full access token, which acts as its owner (same projects, same paid-model permission as in the web UI).

`saved run` starts a saved task as if you pressed Run. A *Run saved tasks* token cannot list saved tasks, so give it the ID (`tpl_...`, shown by `saved list` and on the saved task in the web UI), and the saved task must be **Headless**; `--wait` then follows the run through the saved task's status (done, failed, tests) with the exit codes above. With a Full access token `--wait` follows the task itself.

`exec` runs the line through the node's own shell (sh, or PowerShell on Windows), exactly like **Run command** on the Nodes page, prints the output as it arrives (stderr to stderr) and exits with the command's exit code; 125 means it ended without one (timed out, cancelled, lost, crashed or killed, or it could not be started). Put the command after `--` so its own flags are not read as the CLI's. One argument is passed as the line you typed (`outpost exec box -- 'make test && make lint'`); several are quoted for the node's shell, so `outpost exec box -- grep "a b" notes.txt` keeps `a b` together (on an older Windows node that still runs commands through `cmd`, a `%NAME%` inside an argument is still filled in by `cmd`: quoting cannot stop that there). Ctrl+C cancels the command on the node; a second Ctrl+C stops waiting. `--timeout` (default 10 minutes, at most 24 hours) stops it on the node; Ctrl+C cancels it there too, and so does closing the terminal or a pipe whose reader ends (`outpost exec box -- tail -f app.log | head`). The controller keeps a limited amount of output per job, so a very long output is cut with a note.

### Start a coding tool on the cluster (outpost launch)

```sh
export OUTPOST_MCP_TOKEN=...      # an "MCP only" token (the default mode)
export OUTPOST_CHAT_TOKEN=...     # a "Chat only" token (--local)
outpost launch claude             # Claude Code as usual, with the cluster's tools attached
outpost launch claude --local [--model qwen]   # Claude Code running on a cluster model
outpost launch codex              # Codex with the cluster's tools
outpost launch opencode [--local] # opencode, with the tools or on a cluster model
outpost launch hermes --local     # Hermes Agent on a cluster model (there is no other mode)
outpost launch openclaw --local   # OpenClaw on a cluster model (there is no other mode)
outpost launch claude --dry-run   # print what would run, start nothing
outpost launch claude -- --resume # the tool's own arguments go after --
```

By default the tool keeps its own models (Claude Code uses your Claude login) and gets Outpost's MCP server, so it
can plan and hand work to your nodes: `start_chat` sends a request to a chosen local model and returns at once,
several can run side by side, and `chat_reply` collects the answers; `start_task` runs a whole Outpost task.
Claude Code is also told, in a short addition to its system prompt, what the tools are for. The chats show in
your chat list in the web UI. It needs an **MCP only** (or Full access) token
of your account.

`--local` runs the tool itself on a cluster model instead: Claude Code through the Anthropic API, opencode through
the OpenAI API, Codex through the Responses API. It needs a **Chat only** (or Full access) token. Before starting, it warns when no model is loaded,
when `--model` names one that is not loaded, or when the model's context is under 32K tokens (Claude Code's own
prompt and tools take about 20K, so load the model with `--ctx 65536` or more).

The token is read from the environment only, narrowest first: `OUTPOST_MCP_TOKEN` (or `OUTPOST_CHAT_TOKEN` with
`--local`), then `OUTPOST_TOKEN`. If it falls back to a Full access `OUTPOST_TOKEN`, launch says so, because the tool
can then do anything that token can. The tool gets the token in the environment variable `OUTPOST_LAUNCH_TOKEN`,
which its settings name, so it never appears on a command line. When the controller's certificate is pinned
(`--fingerprint`, `--trust`), launch saves it in `outpost/certs/` in your user config folder and points
`NODE_EXTRA_CA_CERTS` (Claude Code, opencode) or `CODEX_CA_CERTIFICATE` (Codex, with the system's own roots added)
at it, unless you set those yourself. For Codex with `--local`, launch also passes the model's context size
(`model_context_window`, so Codex compacts in time) and a 30 minute stream idle limit. Nothing is changed in the tools' own settings files; the settings last for
that run only. `launch` exits with the tool's own exit code.

**Hermes Agent** ([setup](integrations.md#hermes-agent)) takes no provider on its command line and answers through
a background program that stays running after the terminal closes. So launch does not use your own Hermes folder:
it sets `HERMES_HOME` to one in `outpost/hermes/` in your user config folder, and `HERMES_MANAGED_DIR` to a settings
file beside it. Neither holds the token. That background program keeps the token it started with until it has been
idle for about 10 minutes. Keys for other services that are set in your shell reach Hermes as usual, and it may use
them for web search or pictures. Hermes needs a model with at least 64,000 tokens of context, and launch stops when
it has less. Because `HERMES_MANAGED_DIR` is Hermes's place for an administrator's settings, launch refuses on a
machine that already has them (that variable, or `/etc/hermes`).

**OpenClaw** ([setup](integrations.md#openclaw)) gets a folder of its own too, `outpost/openclaw/` in your user config
folder, because one OpenClaw folder belongs to one running copy; your `~/.openclaw` is not touched. The settings file
there names the token without holding it, and OpenClaw does not save it either. Launch writes the cluster's address and the model into it each time and
leaves the rest as you set it; a new one starts with OpenClaw asking before it runs a command you have not allowed yet. With nothing after `--`
it runs OpenClaw's gateway and prints a one-time sign-in link for its web page (port 19089, this computer only).
Launch stops when the model's context is under 16,384 tokens and warns under 64,000.

**Untested:** real Claude Code, Codex and opencode (Hermes Agent and OpenClaw were tried, see [their](integrations.md#hermes-agent) [pages](integrations.md#openclaw)). The settings follow each tool's documentation (Claude Code's
`--mcp-config` with `${VAR}` in headers, Codex's `-c mcp_servers...`, `bearer_token_env_var` and `model_providers` with `wire_api = "responses"`, opencode's
`OPENCODE_CONFIG_CONTENT` with `{env:VAR}`), checked with `--dry-run` and Go tests only; Windows and macOS terminals.

`ask` sends one message to `/v1/chat/completions` (the model `auto` unless `--model` names one from `GET /v1/models`) and prints the answer as it streams. Up to 1 MB of piped or redirected input is added below the prompt; with no prompt, the piped input is the prompt. In a script whose stdin is a pipe that stays open (a `while read` loop, some terminals on Windows), add `--no-stdin`. Nothing is saved on the controller: use the Chat page for a conversation. `--think` also prints a thinking model's reasoning to stderr. Exit codes: 0 answered, 1 the model or node failed, 3 token or connection, 4 `--timeout` (default 10 minutes).

## Claude usage and the spending cap

Claude only plans, writes subtasks the local models could not finish, and fixes failing tests; all
routine code writing runs on your nodes. Every Claude call is metered live on the task page.

- **Soft cap per task** (default $2, set when you approve the plan). A call may write only as much as
  the money left under the cap pays for; the task log says when a call's limit is cut for that. When
  too little is left to be useful (for a plan, about 8,000 tokens: some $0.16 on Claude Opus 5.6,
  $0.08 on Sonnet 5.6), the task **pauses** before the call. Raise the cap, or finish with a local
  planner. Nothing is thrown away. The estimate of what a call sends is rough, and web search results
  are not part of it, so a call can still end a little over.
- **How long an answer may be.** Claude's thinking counts toward an answer's length limit, and an answer
  that is cut at the limit is charged and mostly lost, so the limits are high: 128,000 tokens for a plan,
  64,000 for writing and fixing files and for project conversations, 16,000 for short answers. A model
  that writes less gets its own limit. Only what is written is charged; a spending cap lowers the limit
  to what is left. A plan is asked for a second time only when a cap had lowered its limit (the task then
  pauses if the cap has no room for clearly more). A cut, refused or empty answer says why in the task log
  or under the answer. With OpenRouter, a call your credit does not cover is sent again with what it does.
- **Monthly cap for all tasks**: when you save your first Claude or OpenRouter key, Outpost asks once for a monthly limit (prefilled $25; **No cap** keeps it off). Otherwise it is off by default. Set or change it under Settings → API keys → Claude, or on the **Usage** page (in the account menu at the bottom of the sidebar); it is the same cap. When this month's Claude and OpenRouter spend, across every task, would pass it, a task
  pauses before its next cloud call with *Paused at the monthly cap*. Raise the cap, finish that task
  with a local planner, or leave it: it continues on its own when the next calendar month starts
  (the controller's time zone). Tasks on local planners keep running. The per-task cap still applies too.
- **Backstop:** use a separate API key for Outpost and set a monthly spend limit on it in the
  Claude Console.

**Test a Claude key.** Settings → API keys → Claude: **Save** checks the key at once, and **Test** checks the saved
key, or a new one you typed but did not save yet. It says whether Anthropic accepts the key and whether the model you
picked answers, so an account without credit shows up here and not in the middle of a task. The test asks for one word,
which costs far less than a cent and is not listed on the Usage page. At the monthly cap only the key is checked.

**Which Claude models you can pick.** The list comes from Anthropic, for your key: it is read when you save or test
the key and again when an admin opens the web UI and the last one is a day old. A new model therefore shows up without
updating Outpost, the newest of each kind first. Anthropic's list has no prices, so those are built into Outpost. A
model newer than your Outpost says *price not known* and is counted at the highest known price of its kind (Opus,
Sonnet, Haiku, ...), so that a cap may stop work early but not late; an update of Outpost brings the real price. The
default model never changes by itself. A model Anthropic is retiring is marked, and so is a chosen one it no longer offers.

### Usage page

**Usage** in the account menu (or *Usage* in Ctrl+K search; it was called Spending) leads with what your own nodes did this month: the **Local models (free)** and **Local answers** tiles, and the electricity estimate when a node reports power. The money parts (cloud tiles, the chart, the task table and the monthly cap) show only when a Claude or OpenRouter key is saved, a cap is set, or the month has cloud calls. They show, per month: the total and how much
of the monthly cap it uses, how many tasks used a cloud planner, the average per task, the Claude and
OpenRouter split, a bar chart per day, and the most expensive tasks and chats (planner, calls, tokens in and out,
cost; click a row to open the task). The figures come from a small ledger, `spend.json` on the
controller, which every Claude and OpenRouter call adds to as it happens. Deleting a task keeps its
cost on the page, marked *deleted*, so the month's total stays right. The first time a controller with
this page starts, it fills the ledger from the tasks on disk, counting each task's whole cost on the day
it was created (earlier per-call times were never recorded), so days before the update are approximate.
The ledger keeps 24 months, is part of backups, and is in the controller's time zone.
The **Local models (free)** and **Local answers** tiles count what your own nodes answered this month (tokens in and out, how many prompt tokens were reused from cache, answers, and the average tokens per second). It comes from a separate small file, `local-usage.json`, that keeps per-day totals for 400 days and is also part of backups. It starts empty when you update, so earlier answers are not counted.

**By API token** lists the [API tokens](operations.md#sign-in-security-api-tokens-certificate-and-backups) whose apps used your nodes in the month: answers, tokens in (and how many of them were reused from cache) and tokens out, the most tokens first. Embedding requests and pictures are not answers, so they stand under the token's name. The last row, **Everything else**, is what chats, projects and tasks used, so the rows add up to the tiles. Give each app a token of its own to see it on its own row.

- An app's request counts for its token on every API here, and for the MCP tool `ask_local_model`. A chat or a task that an app starts (`start_chat`, `start_task`, a saved task) goes on by itself and counts as everything else.
- Admins see all tokens, with their owners when there is more than one. Other people see only their own, without the last row.
- Only counts are kept, per month for about 13 months, in `local-usage.json`. A revoked token stays listed under its name; when its owner's account is deleted, the name goes and the numbers stay.
- In the month you update from a version without this table, the last row also holds what tokens used before the update. After a rollback to such a version the counts per token start again.
- The key is stored encrypted on the controller and never sent to nodes.

**Electricity (estimate)** (admins only, at the bottom of the page). Each node reports the draw of the parts that have a power sensor in its heartbeat: NVIDIA cards (through `nvidia-smi`; on Windows read every 30 seconds, not yet tried on a real machine), AMD and Intel cards that expose it on Linux, and the CPU package through the kernel's RAPL counters on Linux (a node installed as a service is root and can read them). The controller adds up watts times time per node per day and shows the month's kWh and a per-node table. Enter the price of one kWh (in dollars) to see a cost next to it; empty shows kWh only. It is an estimate and a floor: it leaves out the board, memory, disks, fans and the power supply's losses, and nodes with no readable sensor (Macs, Windows without an NVIDIA card, a CPU whose counters are not readable) are named as not measured. There is no per-task figure. The numbers are kept per day for 400 days in `energy.json` and are not part of backups.

### Web lookups

- **Pasted links:** http(s) links in your messages (up to 5 per round) are fetched by the controller
  as plain text (4 MB of a page read, 15 MB of a PDF or office file, 12,000 characters kept, 15 s limit) and given to the planner as reference
  material. Links to loopback, LAN, link-local and other internal addresses are refused, including
  through redirects, unless you tick **Let admins' pasted links reach internal addresses** in Settings → Chat; that setting only applies to admins' links.
- **Planner web search (off by default):** tick *Let the planner search the web* in Settings → Tasks.
  It works with a Claude planner (up to 3 searches per planning call, about $0.01 each) and with an
  OpenRouter planner (its web search plugin, about $0.004 per result). Either way it counts against the
  task's spending cap. Local planners cannot search.

### OpenRouter

With no Claude key saved, the default planner behaves as **Auto** (a local model first, then OpenRouter if a key is set), so a task starts without setup. A new install's default planner is Auto; the *Cluster default* choice under Settings → Defaults then reads "Auto (local)".

**Planner: Auto** (Task mode → Change options, or Settings → Tasks → Planner) plans on the ready node
with the biggest loaded model and records that node on the task. It needs at least one node with a model ready.

OpenRouter works as a second cloud planner and does the same jobs as Claude (planning, writing
subtasks the nodes could not finish, fixing failing tests).

1. **Settings → API keys → OpenRouter:** save your API key (`sk-or-…`), then choose a model. The box suggests
   models from OpenRouter's live list, with prices per million tokens. Use a separate key and set a
   credit limit on it at openrouter.ai.
2. Pick **Planner: OpenRouter** under Change options in Task mode (or make it the default planner in Settings → Tasks).
3. Spend uses the cost OpenRouter reports for each call, so the live meter and the per-task cap
   work exactly as for Claude. If a call reports no cost, Outpost prices it from the model list.

**How many chats.** Each person can have 500 active chats. Archived chats and the threads of a project do not count, so archiving old chats frees room.

**A restart during an answer.** If the controller restarts while a chat is being answered, the answer is lost, and the chat shows "The controller restarted while this was being answered. Send it again." in its place. Your message is kept.
