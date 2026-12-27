---
title: Excel percentages and currencies reach the model
status: Built (this PR); untested on the real cluster
size: S
release: 1.0
manual: Unit tests in docextract_cells_money_test.go; the output was also checked on workbooks written by xlwt and openpyxl.
---
A cell that Excel shows as `15%` reached a chat or task as `0.15`, and money arrived without its currency. `.xlsx`, `.xlsb` and `.xls` cells, and the numbers of charts in Word files, are now written with the percent sign or the currency of their format (`numberFormat` in `docextract_cells.go`). All digits are kept, without thousands separators, so a model can still add the numbers up. A format's other units (`0" kg"`) are not shown, and no currency is guessed for Excel's built-in money formats that have no text in the file (5 to 8, 41 to 44). Two versions of a workbook are still compared by their plain numbers.

**Untested:** files saved by Microsoft Excel itself; Apple Numbers cells are unchanged (plain numbers).
