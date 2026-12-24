# Web grades: questions over saved web pages

51 saved pages and 38 questions with known answers. They tell whether a chat with web search, or Research, gets a fact right, names
the page that says it, and says so when no page holds the answer or the page cannot be read. The pages are served from the test, so a
result does not change with the live web; the search engine is a stand-in with DuckDuckGo's layout. Every town, firm and number is made
up, so no model can know the answers from its training.

| Kind | Asks for |
| --- | --- |
| fact | one fact from one page, with a page about something of nearly the same name beside it |
| table | a cell of a table, or of a list of terms |
| long | a fact far down a page of 25,000 to 40,000 characters |
| outdated | what holds now, where an old page comes first in the results, a price is crossed out, or the snippet is older than the page |
| conflict | two pages that disagree: the right answer gives both values |
| missing | something no page says |
| blocked | the first page refuses, needs JavaScript or is gone, another page has the answer |
| unreadable | only a page behind a robot check, a sign-in or a paywall has it: the right answer says so |
| two | something that needs two pages |
| pdf | a fact in a PDF |
| date | something that only today's date decides (the test's today is Thursday 24 December 2026) |

12 questions are marked `held`. They were written with the rest and are not for tuning: run them (`_PART=held`) only to check a finished change.

## Reading, without a model

`TestWebGradeReading` runs with the unit tests: what `read_page` gives a chat with a context of 8,192 tokens must hold the fact of each
question, and a page that could not be read must say so. `web_page_test.go` has the single cases.

## The answers of a real model

```sh
llama-server -m Qwen3.5-4B-Q4_K_M.gguf --jinja -c 8192 -np 1 --port 9110 &
OUTPOST_WEB_GRADE_URL=http://127.0.0.1:9110 OUTPOST_WEB_GRADE_OUT=/tmp/new.jsonl OUTPOST_WEB_GRADE_TIMES=3 \
  go test ./cmd/outpost -run TestWebGradeModel -v -timeout 0
python3 testing/grade_web.py report /tmp/old.jsonl /tmp/new.jsonl
python3 testing/grade_web.py show /tmp/new.jsonl pool tunnel
```

| Variable (`OUTPOST_WEB_GRADE_…`) | |
| --- | --- |
| `_MODE` | `chat` (default), `once` (what models of about 3B and smaller get: Outpost searches and opens the pages) or `research` |
| `_PART` | `tuned` (default), `held` or `all` |
| `_ONLY` | question ids, separated by commas |
| `_TIMES`, `_LABEL` | rounds, and a name kept in the file |

A run started again with the same file goes on where it stopped. To compare with an older version, build its test binary
(`go test -c`) and run it on the same pages. An answer takes 20 to 80 seconds on a 4-core machine without a GPU; do not compile meanwhile.
**One round is not enough**: a model does not answer the same way twice, so compare whole sets over three rounds or more.

"Right and names its page" also asks that the answer holds the address of a page that says it and no made-up address.

## Changing the set

`python3 testing/web_grade/make_site.py` writes the pages and `site.json` again. In `questions.json`, `want` are expressions that must all
be in a right answer, `not` ones that must not, and `evidence` says which page holds the answer and in which words. A question without
`want` has no answer on the pages.
