---
title: Web answers and research, graded for facts and sources
status: Built (this PR); measured with real models on a cloud machine over saved pages, untested on the real cluster and with live search engines
size: L
e2e: research.py
---
51 saved pages and 38 questions with known answers (`testing/web_grade/`) tell whether a chat with web search gets a fact right, names the page that says it, and says so when a page is old, contradicts another, is missing or cannot be read. `TestWebGradeReading` checks with the unit tests what the model is given; `testing/grade_web.py` marks the answers of a real model.

Right answers, before and after:

| | Before | After |
| --- | --- | --- |
| Chat, Qwen3.5 4B, 26 questions twice | 20 of 52 | 51 of 52 |
| ... right and naming the page | 8 of 52 | 51 of 52 |
| Chat, Qwen3.5 4B, 12 questions kept back from the tuning, twice | 14 of 24 | 23 of 24 |
| One search (what models of about 3B and smaller get), Qwen3.5 2B, 26 questions twice | 6 of 52 | 46 of 52 |
| Research, Qwen3.5 4B, 3 questions once (too few to prove anything) | 2 of 3 | 3 of 3 |
| A raw tool call shown as the answer (4B chat) | 12 of 76 | 0 of 76 |
| Seconds an answer: 4B chat, 2B, research | 43, 6, 306 | 44, 9, 403 |

After the last of these chat rounds one more change was made (a sum of two figures in the answer is not questioned) and tried on the two questions it is about, 8 of 8 right; the research rounds and the 4B rounds were not repeated for it.

What was wrong, and what changed:

- **Small models answered from the search results alone**, and often gave the call itself as the answer. Outpost now opens the first four results of a search at the same time (`readResults`, 6 seconds at most) and gives the model what each says about the question, with its date. Seen side by side, an old page and a new one, or two that disagree, are told apart.
- **Pages were read badly** (`web_page.go`). Table cells ran together, a crossed-out price looked like the price, a page's date was dropped, only the start of a long page was given, PDF and office files were refused, and a robot check, a sign-in or a "not found" page passed for the page. Of a long page the parts that match the question now come first.
- **Sources were missing or wrong.** Outpost adds the page that holds an answer's figures and names when the model leaves it out, and points out addresses that were in nothing it read and figures that are on no page.
- **Made-up figures.** Asked for a year that no page gives, the 4B model made one up in most tries. An answer with a figure from nowhere, or with a past date for "when is the next ...?" (English only), goes back to the model once (`lookAgain`). Only for a first question without other tools; the 2B model still makes some up.
- **Research reports** (`research_sources.go`): Outpost numbers the sources and writes the list; a page that no lane opened says so, and an address nobody found is no source.
- **Models of about 3B and smaller**, which get one search, get what the first pages say too.

The rules on what may be opened did not change: internal addresses stay shut for results too, also behind a redirect. At most four pages are turned into text at the same time, and a page opened unasked is read up to 1 MB, a file up to 4 MB.

Costs: more pages are opened from the controller's address than before.

Untested: the real cluster, live search engines with this many page visits, larger models, models that think first, Windows and macOS. Fifteen real pages (package sites, a download index, a PDF) were read by hand; three faults found that way are fixed. A site that needs JavaScript cannot be read.
