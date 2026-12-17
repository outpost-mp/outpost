---
name: office-documents
description: Use when asked to make, fill in or change a Word (.docx), Excel (.xlsx) or PowerPoint (.pptx) file, such as a report, a letter, a table, a budget sheet or a slide deck. Builds the file with Run code so the person can download it.
---

# Office documents

Outpost reads Office files that are attached to a chat (as text), but it hands files back only through
**Run code**: a program writes the file into `out/` and it appears under the answer for download.

## Steps

1. **Check Run code.** If `run_code` is not among your tools, say that the chat's **Run code** switch makes
   the file, and meanwhile give the content as Markdown (headings, lists, a table) so nothing is lost.
2. **Plan the content first**, in a short list: title, sections, table columns, or slide titles. For a
   changed file, work from the text Outpost read from the original (in `files/`, ending in `.txt`).
   office.py builds a new file from that text; it cannot keep the original's formatting.
3. **Use `office.py`**, which comes with this skill: it writes .docx, .xlsx and .pptx with the Python
   standard library only, so it works on any node. Once this skill is loaded, run_code finds it in
   `skills/office-documents/`, so start the program with:
   `import os, sys; sys.path.insert(0, "skills/office-documents"); from office import *; os.makedirs("out", exist_ok=True)`
   Do not copy the file into your program, and do not import python-docx, openpyxl or python-pptx (nodes
   rarely have them). If the import fails, read it with `read_skill_file` (path `office.py`) and paste it.
4. **Call one function** at the end of the program:
   - `make_docx("out/name.docx", [("title", …), ("h1", …), ("p", …), ("bullet", …), ("numbered", …), ("table", rows), ("pagebreak", None)])`
   - `make_xlsx("out/name.xlsx", {"Sheet1": rows})`: numbers stay numbers; a string starting with `=` is a formula.
   - `make_pptx("out/name.pptx", [{"title": …, "bullets": [...]}, ...])`
5. **Name the file** after its content (`budget-2027.xlsx`), never `output.docx`. For an edited file keep
   the original name with a suffix (`report-edited.docx`). The original is never changed.
6. **Answer in two or three lines:** what the file holds (sections, sheets or slide count) and that it is
   under the answer. Do not paste the whole content again.

## Good to know

- Outpost checks Office files written to `out/`. If it says a file would not open in Word, Excel or
  PowerPoint, fix the program and run it again; do not hand over a broken file.
- Formulas are worked out when the file is opened; give totals with a formula (`=SUM(B2:B9)`) rather than
  a number you added up yourself. Write formulas in English with commas. Prefer functions every Excel
  has (SUM, SUMIFS, INDEX/MATCH, IF); office.py marks newer ones such as XLOOKUP so Excel 365 knows
  them, but older Excel shows `#NAME?`. Text that starts with `=` becomes a formula: put a space first
  to keep it as text.
- Slides: 3 to 6 short bullets each, one idea per slide, a title slide first and a summary slide last.
- Pictures, charts inside Office files, tracked changes and the original file's formatting are not kept.
  For a chart, also write a PNG or SVG to `out/` (see the data-and-charts skill).
