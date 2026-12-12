---
title: Run code keeps out/ between runs of one answer, and CSVs say their separator
status: Built (this PR); untested on the real cluster
size: S
release: 1.5
checks: live.edit-csv, live.edit-xlsx, live.make-chart
---
Found in live lab run 5. Every Run code program starts in an empty folder, so a model that wrote `out/budget.xlsx` in one run and opened it in the next got `FileNotFoundError`, and it spent extra runs (each up to its time limit) on that. Now the files a run returns are put back in `out/` for the answer's later runs (`codeRunner.keep` and `runInputs` in `chat_run.go`). A later file with the same name replaces the earlier one, names are made safe with `runFileName`, names that start with a dot are skipped, and at most 16 MB is carried. The tool description and each run's result say so. In the same run, models read a CSV with `sep="\t"` and got a `KeyError`: the document block shows a CSV with tabs between cells, but `files/<name>.csv` is the uploaded file with its commas. The block now says "shown here with tabs between cells; the file itself is comma-separated" (`docBlock`, only when the shown text has tabs and the file is not a `.tsv`).
