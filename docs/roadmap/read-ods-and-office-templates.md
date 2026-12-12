---
title: Chats read OpenDocument spreadsheets and Office macro and template files
status: Built (this PR); untested on the real cluster
size: S
release: 1.5
checks: live.read-office-variants
---
OpenDocument spreadsheets (`.ods`, LibreOffice Calc's own format) were refused, although `.odt` and `.odp` were read. `odsText` in `docextract_more.go` reads them like an Excel workbook: `[sheet name]` and tab-separated rows. Repeated rows and cells, which LibreOffice writes for the empty rest of a sheet (a million rows), are written out only while they hold text, at most 100 times, and a row keeps at most 200 cells. Word, Excel and PowerPoint macro and template files (`.docm`, `.dotx`, `.dotm`, `.xltx`, `.xltm`, `.potx`, `.ppsx`) are the same zip formats and now go to the existing readers (`docKindExts` in `docextract.go`). The browser's file filters and the chat file picker list them too (`TestWebAcceptsEveryTextType` now also covers these types). Spreadsheet formulas are not computed: a cell shows the value the file saved.
