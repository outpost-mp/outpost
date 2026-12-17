---
name: spreadsheet-formulas
description: Use when asked to write, explain or fix a spreadsheet formula in Excel, Google Sheets or LibreOffice Calc, such as a lookup, a conditional sum, a date calculation or an error like #N/A, #VALUE! or #REF!.
---

# Spreadsheet formulas

## Steps

1. **Pin down the layout:** which columns hold what, where the header row is, and which app (Excel 365,
   older Excel, Google Sheets, LibreOffice). If unknown, assume Excel 365 with headers in row 1 and say so.
2. **Give the formula first**, in a code block, ready to paste, with the cell it goes in.
3. **Explain it** in 2 to 4 short lines, piece by piece.
4. **Name what breaks it:** blank cells, text that looks like numbers, extra spaces, date formats.
5. Offer a version for the other app only when the function differs.

## Prefer

- Lookups: `XLOOKUP` (Excel 365, Sheets); `INDEX`/`MATCH` for older Excel and LibreOffice before 24.8. Avoid
  `VLOOKUP` with a column number unless asked.
- Conditional totals: `SUMIFS`, `COUNTIFS`, `AVERAGEIFS` (not array tricks).
- Many results: `FILTER`, `UNIQUE`, `SORT` (Excel 365, Sheets).
- Readability: `LET` for repeated parts (Excel 365, Sheets); whole-column references only when the sheet is small.
- Absolute references (`$A$2`) for fixed ranges that get copied down.
- `IFERROR` only around the part that may fail, never to hide every error.

## Errors

| Error | Usual cause |
| --- | --- |
| `#N/A` | Lookup value not found: spaces, text vs number, wrong range |
| `#VALUE!` | Text where a number or date is needed, or ranges of different sizes |
| `#REF!` | A referenced cell or sheet was deleted |
| `#DIV/0!` | Dividing by zero or a blank cell |
| `#NAME?` | Misspelled function, or a function this app does not have |
| `#SPILL!` | Cells in the way of a spilling formula |

Separators: some locales use `;` instead of `,` between arguments; mention it if the person's formulas use `;`.
To check on real numbers, build a small test sheet with the office-documents skill.
