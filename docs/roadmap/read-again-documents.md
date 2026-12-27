---
title: Close read of the document readers with real files
status: Built (this PR); untested on the real cluster
size: L
release: 1.0
manual: Each fix has a unit test that failed before it (docextract_real_test.go, docextract_pdfform_test.go, internal/pdf/pdf_test.go).
---
About 2,100 real files (the test files of Apache POI, PDFBox and Tika, pypdf, pdfminer, pdfplumber and two iWork readers) were read, and what came out was compared with what PDFium and LibreOffice show. What a person saw and a model did not get:

- **PDF:** some 28 files that every viewer opens were refused: a wrong or missing index, bytes before the header, encryption that asks for no password, other packings. Answers typed into a form were missing. Words ran together where a program sets narrow gaps. The library was replaced by a reader of our own, `internal/pdf`, that began as a copy of it.
- **Word:** the numbers of clauses and lists, footnotes and endnotes, headers and footers, ticked boxes, charts and SmartArt were missing. `.doc` from Word 6 and 95 is read, and of a document with another one inside it is the outer one.
- **Excel:** numbers came with noise (`0.30000000000000004`), long ones as `4.11e+15`, columns after the 200th were lost, and failed formulas were empty. Excel 5 and 95 are read, and so are workbooks that are encrypted only because their structure is protected.
- **PowerPoint:** a `.ppt` saved many times gave every older version of its slides (405 for a file with 29).
- **Keynote:** slides came in the order of their part names, skipped ones were not marked, and a `.key` that was a folder zipped by the Finder was empty.
- **Names that lie:** a web page, a list with tabs or an RTF file called `.xls` or `.doc` was refused as damaged. The content decides now, as in Office.
- **Email:** Outlook messages in older code pages were garbled, and those with only a compressed RTF body had no text.
- A locked file in a `.zip` and a password-protected `.docx` are said to be so.

**Left:** percentages and currencies are shown as plain numbers; list numbers in OpenDocument files; Word comments; text drawn as WordArt in `.ppt`; PowerPoint 95; iWork tables saved before 2019; `.tar.xz` and `.tar.zst`.

**Untested:** the real cluster; Arabic and Hebrew PDFs from publishing programs.
