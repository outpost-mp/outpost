---
title: Edited Office files keep their content, and "run it again" runs
status: Built (this PR); untested on the real cluster
size: M
release: 1.5
checks: live.edit-docx, live.edit-xlsx, live.edit-csv, live.code-network
e2e: runcode.py
---
Two faults the live lab runs of 2026-12-23 found in chats that run code.

**An edited file lost something and nobody was told** (2 of 8 edits). Asked to add a row, the model's program overwrote one; asked to change a sentence, it left the paragraph out. The program ended without an error. Now every Word, Excel, PowerPoint, OpenDocument or CSV file a program writes is compared with the version it was made from (`docLost` in `officelost.go`): the newest file of the same name in the chat, or under another name the one that more than half of whose lines it holds (`sourceOf` in `chat_run_files.go`). Lines are matched by their words and rows by their cells, where the first cell and text weigh more than numbers, so a changed line is not a lost one. Also compared: sheets, columns, formulas that became plain values, pictures, charts and macros. The run's result tells the model what is missing and which file to start from; when the last version still lacks it, `lost` on the file makes the web page show a line under it. A document written anew from start to end is not reported. Not compared: more than about 400,000 characters of text, PDFs, .doc, .xls and .ppt, and formatting.

**A later answer could not open the file an earlier one had made.** Found while reproducing the first fault: `out/` was empty again in each answer, so "now also add Water" could only start from the file first attached, without the rows added since. The newest version of each file from earlier answers is now in `out/` again (`loadMade`), and an edit is held to that version. When one loses something, the version before stays in `before/` for the next runs. A file that only lay there is not handed out again.

**"Run the same code again" was answered from the old output** (2 of 4). When an answer ran nothing but repeats at least half the words an earlier run printed, the model is asked, in replies of one letter, whether the person wanted a run, and then whether the same program or a changed one. The same one Outpost runs itself, a changed one the model writes, and without a wish for a run the first answer stands (`chat_run_again.go`). No list of words, so it works in any language.

Measured on 2026-12-24 with Qwen3.6 35B-A3B (2-bit) on a four-core machine, about 6 tokens a second, so the numbers are small:

| Case | Old code | New code |
| --- | --- | --- |
| "Run it again" (four wordings), the model's first answer set to the old output | runs nothing | ran 12 of 12 |
| A question about the result, not a run | | ran nothing in 12 of 12 |
| "Run the same code again", nothing set | nothing ran in 1 of 21 | not measured |
| First program set to lose a row or a sentence | 1 of 2 right; the other said "Done" with the sentence missing | 5 of 6 right; the sixth ends with a line under the file |
| The person asked for the row to go | | left alone in 3 of 3 |
| Ordinary edits, nothing set | not measured | 4 of 5 right; the fifth was the sheet written twice, below, before its check existed |

In one more ordinary edit the first program lost a row by itself and was told so, but the run was cut off before its answer. Old and new code were not compared on ordinary edits: too slow here for enough tries.

**A changed sheet written beside the old one.** Found while measuring: without the Excel package, a program copied every part of the workbook and then added the new sheet, so the file held it twice, and Excel calls such a file damaged. The structure check now says so to the model (`officecheck.go`), and a file that still has any structure fault in its last version has a line under it, not only a note to the model.

`TestRunCodeProbe` (`chat_run_probe_test.go`) measures both with a real model and is skipped without one. Not covered: other wrong edits that lose nothing, such as a row in the wrong place.

**A total that left the new row out** (follow-up, 2026-12-24). In the tries above the model typed five totals as a number, and two were wrong, one of them among the "5 of 6 right", which only looked at the content. A cluster run had a third. All three were 1350, the sum of the rows before the edit. `staleTotals` (`officetotal.go`) looks for exactly that: a row with a total's label whose number is the sum of the rows before the edit and not of the numbers above it now. The model and the person are told as for lost content. On 20,000 made-up correct sheets it was wrong 4 times, each one an average of small numbers in the Total row; it found 72% of the totals made stale on purpose. How well the model repairs it is not measured. Not noticed: any other wrong total (an average, a discount or a price in the last row would look the same), totals under a formula, a formula whose range misses the new row, and a label that is not in the short list of words.
