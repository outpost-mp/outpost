---
title: Chats read Excel binary workbooks (.xlsb)
status: Built (this PR); untested on the real cluster
size: S
release: 1.5
checks: live.read-office-variants
---
Large Excel files are often saved as `.xlsb`: the same zip as `.xlsx`, but every part is a stream of binary records in place of XML. `xlsbText` in `docextract_xlsb.go` reads the sheet names from the workbook part, the shared strings, and each sheet's cells (text, numbers, true or false, and the saved result of a formula), and gives the same text as the other spreadsheets: `[sheet name]`, one line per row, tabs between cells, empty cells kept so columns line up. Dates come as Excel's serial numbers, as in `.xls`, because the reader does not read number formats. At most 200 columns of a row are kept. The chat file picker and the drop filter list the new type. Checked against four real workbooks from Apache POI's test files (not in the repo; `OUTPOST_XLSB_SAMPLES` points the test at a folder of them). Run code gets the original file, but neither openpyxl nor pandas reads `.xlsb` without an extra package, so editing one is not covered.
