---
title: Read more Chinese, Japanese and Korean PDFs
status: Built (this PR); untested on the real cluster
size: S
manual: TestPDFLettersOfGlyphNumbers (docextract_pdftext_test.go) and FuzzTrueTypeLetters (internal/pdf).
---
Many such files draw letters by their number in the font and leave out the table from numbers to letters, so the text
read as `�`. The reader now also uses:

- **Adobe's four character collections** (Japan1, GB1, CNS1, Korea1), when the font says it uses one. The tables add
  about 80 KB to the binary.
- **The table inside an embedded TrueType font**, when the program that made the file kept it.

**Measured** on 11,000 PDFs from the web (the digitalcorpora.org CC-MAIN-2021-31 set), of which 863 have Chinese,
Japanese or Korean text or fonts that looked unreadable. 168 of them had 20 or more unread letters; now 78 do. The files
that warn of more than a tenth unread went from 88 to 24. In the 69 files compared with poppler, the median file has the
same characters.

**Left:** 42 of the 78 are mostly TrueType fonts whose table was removed, and 26 are fonts with numbers of their own
(Adobe-Identity, CFF). Only the shapes of the letters could tell these, so it would take text recognition.
