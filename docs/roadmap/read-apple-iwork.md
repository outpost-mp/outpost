---
title: Chats read Apple Numbers, Pages and Keynote files, and name HEIC photos
status: Built (this PR); untested on the real cluster and against files from a current Mac
size: M
release: 1.5
checks: live.read-apple
---
Files from a Mac or an iPhone were refused. `docextract_iwork.go` now reads the format Apple has used since 2013: a zip whose parts are Snappy-compressed lists of protobuf messages. Apple publishes no schema, so the reader uses only the few message types and field numbers that the open readers of these files agree on, and has its own small Snappy and protobuf walkers (no new dependency). **Numbers**: each table under `[sheet S, table T]`, one line per row with tabs between cells: text, numbers (decimal, printed exactly), true or false, dates, lengths of time in seconds, and a formula's saved result. Long tables kept in several tiles are joined. **Pages**: the body text first, then text boxes, headers and notes, then any tables. **Keynote**: each slide's text under `[slide]` with presenter notes marked `[notes]`; placeholder text that only repeats the master slides ("Title Text") is left out. Slides come in the order the file stores them, which is usually but not provably the show order (not numbered for that reason).

Limits, said plainly: table cells are read only from files saved since about 2019 (cell layout version 5); an older table gets a line saying so instead of silence. Files from before 2013 (iWork '09) are refused with a message to save them again. A document that is a folder (a "package") cannot be picked in a browser at all. Cut or damaged files give an error or what could be read, never a crash (a fuzz target and a cut-anywhere test cover that).

Checked against: a Numbers file written by the numbers-parser package from a blank document saved by Numbers itself (kept, cut down, as a test file; a 700-row table checked the tile joining), and Apache Tika's 2013 Numbers, Pages and Keynote test files (not in the repo; `OUTPOST_IWORK_SAMPLES` points a test at a folder of them). No file saved by this year's Numbers, Pages or Keynote was available on the build machine.

**HEIC**: iPhone photos in HEIC (and AVIF) cannot be decoded without a C library, which the single binary rules out. They were refused with the general "only PNG, JPEG..." message; they now get a message of their own, in the browser and from the server (`isHEIC` in `tasks_images.go`), saying to send the photo as JPEG. An iPhone's own picker already converts to JPEG when a page does not list HEIC, so this mostly matters for photos copied to a computer.
