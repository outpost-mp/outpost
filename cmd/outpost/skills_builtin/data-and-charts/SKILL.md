---
name: data-and-charts
description: Use when asked to analyse, clean, summarise or chart data from a CSV, spreadsheet, table or numbers in the chat, for example totals by month, a trend, a comparison or a chart image.
---

# Data and charts

Work out numbers with **Run code**, never in your head. The person's attached files are in `files/`
(spaces in names become `_`). A CSV or text file is there as it is; a Word, Excel or PDF file is there
too, with the text Outpost read from it as `files/<name>.txt`: read the `.txt`. Each run stops after
60 seconds, and an answer can run at most 6 programs.

## Steps

1. **Look before you compute.** First run: load the data, print the column names, the row count, the
   first 5 rows and the empty or odd values per column. Nothing else.
2. **Say what you will do** in one line (for example "Totals by region per month, dropping 3 empty rows").
3. **Clean on purpose:** trim spaces, turn "1,234" and "$5" into numbers, parse dates, drop exact
   duplicate rows. Print how many rows each step changed. Never drop rows silently.
4. **Compute** with the standard library (`csv`, `statistics`, `collections`, `datetime`). Use pandas only
   if `import pandas` works on that node; if it fails, carry on without it.
5. **Chart** when it helps: one chart per question, a title, labelled axes with units, and the source
   rows in the caption. Without matplotlib, write an SVG by hand (bars or lines are a few `<rect>` or a
   `<polyline>`), save it to `out/chart.svg`, and print nothing else for it. With matplotlib, save PNG to
   `out/` at 150 dpi.
6. **Write the cleaned data** to `out/` as CSV when you changed it, or as .xlsx with the
   office-documents skill if asked for Excel.
7. **Answer:** the finding first, in plain words with the key numbers, then a small table (at most 10
   rows), then the chart and file names. Say what you assumed and what you dropped.

## Pick the right chart

- Change over time: line. Compare a few categories: horizontal bars, sorted. Parts of a whole: stacked
  bar (a pie only for 2 to 4 parts). Two measures against each other: scatter.
- Start bar axes at zero. Round shown numbers sensibly (no 12.3456789).

## Be careful

- Averages hide spread: also give the median or the range when values vary a lot.
- Correlation is not cause; say so when it matters.
- If the data cannot answer the question, say what is missing.
