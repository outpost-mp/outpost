---
title: Readable text from PDF files
status: Built (this PR); tested on sample files from nine programs, not on the real cluster
size: S
release: 1.5
manual: Go unit tests with PDF files made in the test (docextract_pdftext_test.go); reading documents needs no cluster
---
The text of a PDF attached to a chat, kept as an artifact or opened from a link now keeps its lines, words and table cells apart, in the order the page draws them. Before, Outpost used the PDF library's own text function, which ignores half of the ways a file can move the text position:

- the last word of a line was joined to the first of the next ("regionfell"), and the cells of a table to each other ("ItemCountHinge37");
- a page printed by Chrome came out from the bottom up;
- a page printed by Chrome with web fonts came out as garbage, because the font's table from codes to letters was not used when the font also had an encoding of its own.

`docextract_pdftext.go` follows the text position as a viewer does (matrices, line moves, letter and word spacing, glyph widths of simple, drawn and two-byte fonts, forms used inside a page) and writes a line break, a space or a tab (table cells) where the page leaves room for one. It reads the ToUnicode table of every font that has one, and the text a program gives beside glyphs (ActualText). Reading still happens in a child process with its own time and memory limits, and stops as soon as there is as much text as is kept.

Limits: text drawn column by column in a table comes out that way, a scanned page still has no text, right-to-left scripts keep the order in which they are drawn, and two-byte fonts without a ToUnicode table are readable only when the library knows their encoding.
