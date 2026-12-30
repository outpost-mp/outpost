---
title: Whole-repo read of December 29 (dev 170121b) and its document reader fixes
status: Built (this PR); the other findings are fixed in their own pull requests
size: S
release: 1.0
manual: Five faults in document readers with Go tests on crafted files; no screen changed
---
All code that is not a test (about 230,000 lines) was read again in 16 parts, with most care for what was new since
December 22 and for where two changes meet. Result: nothing critical, 2 serious faults, 12 of medium weight, about 55
small ones. The newest code (the project chat that hands work to threads, #1195 to #1199), sign-in and access, updates,
the command sandbox and the sealed apps held up: no serious fault, and every route's access rule was compared again.

This pull request fixes the document readers, where both serious faults were. Each has a test that fails on the old code:

- **A spreadsheet of 5 KB could take gigabytes of the controller's memory.** In OpenDocument (`.ods`), Excel binary
  (`.xlsb`) and Numbers files, a long text named by many cells of a row was written out once for each cell, with no
  limit until the row ended. The test files took 289 to 572 MB and grow with the file. A row is now held to the text
  kept from one document, as `.xlsx` rows already were (`TestCheapCells*`).
- **An Outlook `.msg` could hold a document slot for up to an hour.** The reader of the message's date read one large
  stream again for every directory entry of the same name. It now reads the first one, and at most 1 MB of it
  (`TestMsgTimeReadsOneStreamOnce`).
- **Comparing an edited Office file with its original took minutes for a long list of short lines.** The step that
  places short lines that changed whole walked the document for each of them. It now works in one pass
  (`placeShort`), and gives what the slow way gave (`TestLostLinesShortSameAsBefore`, `TestLostLinesManyShort`).
- **One file in an attached zip was held whole in memory**, up to the 500 MB limit. It is now copied to its file as it
  is unpacked.
- **A PDF object that claims to be a stream inside an object stream** was read from the wrong place in the file, which
  could end the read of a page. It is read as its dictionary, as viewers do. Read only: no test file was made for it.

Code: `cmd/outpost/docextract_more.go`, `docextract_xlsb.go`, `docextract_iwork.go`, `docextract_mail.go`,
`officelost.go`, `attachments.go`, `internal/pdf/read.go`. Tests: `cmd/outpost/docextract_cheap_test.go`.

Found and left (document readers):

- `readArchive` reads up to 10 documents of a small archive without taking a document slot.
- An attachment part named `..` is refused with a file-system error and not a plain message. Nothing is written
  outside the task.
- In Word text, a table nested deeper than the limit closes the row of the table above it; only the layout of the
  text suffers.

The other findings went to seven pull requests of their own, one per group of files: what counts as the owner's word
in a project chat, thread reports that get lost, git servers and messaging, updates and models, the node, small
controller and task faults, and the web pages.

Not read: the tests themselves (about 184,000 lines), `vendor/`, and `testing/`. Nothing was run on Windows, macOS or
the real cluster.
