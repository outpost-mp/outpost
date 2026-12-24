---
title: Answers from documents, graded
status: Built (this PR); graded with real small models on a cloud machine, untested on the real cluster, Windows and macOS
size: L
e2e: stash.py
manual: The answers of real models are graded by hand with testing/grade_answers.py; the search by words is checked in every go test
---
133 questions with known answers over 20 documents of a made-up firm (`testing/kb_grade/`: Word, PDF, Excel, CSV, notes, code) say how well a chat answers from an Artifacts folder, and whether a wrong answer is the search's fault or the model's. 41 of them were written after the tuning and not used for it. What was wrong, and what changed:

| Fault | Now |
| --- | --- |
| Files were cut every 800 characters: in the middle of table rows, away from their column names, two sections in one passage | Cut at headings, paragraphs and rows; a table's first row is repeated in each passage; running page headers are left out; code keeps its indents (`stash_chunk.go`) |
| A passage did not say what it was from: "tighten to 25 Nm" matched every manual | The file's name and the headings are searched with the passage and shown to the model |
| Ranks were merged, so a passage that alone held an order number lost to several that were a little close | Scores are merged, half meaning, half words (`fuse` in `stash_search.go`) |
| *And for hotels?* was searched on its own | Searched with the question before it when it leans on that (`leansBack`) |
| Six passages went to every question, and a 2B model then said the documents do not name the capital of Australia | Passages under half the best score are left out; a question that has nothing to do with the folder gets none (`aboutStash`), and the model is told that nothing was found, or it makes up facts about the user's own firm |
| Each cell of a table in a Word or PowerPoint file came out on a line of its own | A line per row, with tabs (`rowText` in `docextract.go`) |

| | Before | After |
| --- | --- | --- |
| Passage with the answer is given (Nomic): tuned, kept-back questions | 61 of 76, 27 of 34 | 73 of 76, 31 of 34 |
| By words only | 56 of 76, 26 of 34 | 71 of 76, 31 of 34 |
| Right answers, Qwen3.5 2B, one round: tuned, kept-back | 64 of 92, 26 of 41 | 78 of 92, 35 of 41 |
| Right answers, Qwen3.5 4B, one round: kept-back | 31 of 41 | 37 of 41 |
| Unrelated questions that are given passages (Nomic) | nearly all | 13 of 60 |

Files indexed before this keep their old passages until *Re-index* is pressed; the folder page says so. Tried and dropped: longer instructions, and instructions after the passages (both fewer right answers with the 2B model); other weights of words and meaning (0.5 to 0.7 is flat).

Left: small models name no source in about four of ten answers (when they do, it is the right file nine times in ten); the limit for unrelated questions is measured for Nomic Embed Text and Qwen3 Embedding only, other embedding models give passages to every question as before; a reranker takes about a second a passage on 4 cores and was not graded in full. The documents and questions are in English.
