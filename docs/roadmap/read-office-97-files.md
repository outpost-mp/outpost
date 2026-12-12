---
title: Chats read Word, Excel and PowerPoint 97-2003 files
status: Built (this PR); untested on the real cluster
size: M
release: 1.5
checks: live.read-office97, live.unsupported-types
---
Old binary Office files (`.doc`, `.dot`, `.xls`, `.xlt`, `.ppt`, `.pps`, `.pot`) were refused; they are still common in shared drives and email. `docextract_ole.go` reads the Compound File Binary container (MS-CFB: header, sector table with its DIFAT chain, mini stream, directory) and then: Word's piece table (8-bit and UTF-16 pieces; tables as tab-separated cells; fields as their shown result), Excel's BIFF8 records (shared strings across CONTINUE records, LABEL, NUMBER, RK, MULRK, BOOLERR, FORMULA with its saved result and STRING), and PowerPoint's text atoms (from the slide list, or from each slide's drawing as LibreOffice writes them, with master-slide placeholder text left out). Pure Go, no new dependency. Every offset, length and sector chain is checked against the file, chains are bounded by its sector count, and text is capped like the other readers; `TestOffice97Damaged` truncates and flips bytes in the fixtures. Refused with a message: Word 6/95 and Excel 5/95 files, and password-protected files. Not read: cell number formats (a date shows as its serial number), PowerPoint speaker notes are listed after all slides instead of under their slide, text boxes and headers/footers in Word are only read when they are in the main text. Fixtures written by LibreOffice are in `cmd/outpost/testdata/office97-*.gz`; files saved by real Microsoft Office are untested.
