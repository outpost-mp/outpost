# Answer grades: questions over a folder of documents

20 documents of a made-up bicycle firm and 133 questions with known answers. They tell whether a chat with an Artifacts folder
finds the right passage, answers from it, names the right source, and says so when the documents do not hold the answer. The
firm is made up so that no model can know the answers from its training.

The documents are the kinds people have: an old and a new handbook (Word), two manuals that differ only in their numbers and a
lease (PDF), a newsletter in two columns, a contract, a workbook of orders, a price list (CSV), minutes that change an earlier
decision, notes, settings and code.

| Kind | Asks for |
| --- | --- |
| fact, manual, contract, code | one fact from one place |
| table | a cell of a long table |
| version, changed | what holds now, or held then, where two documents differ |
| two | something that needs two documents |
| reworded | the answer, in none of the document's words |
| followup | something that is only clear from the question before |
| absent | something close to the documents that is not in them: the right answer says so |
| general | nothing to do with the documents: they should not get in the way |

41 questions are marked `held`: they were written after the search was tuned on the other 92, and were not used for tuning.
Keep them apart (`--part held`) and do not tune on them.

## The search on its own

`TestStashGradeWords` runs with the unit tests: it checks the set (each answer is in the document its question names) and fails when
the search by words finds less than it did. With a real embedding model:

```sh
llama-server -m nomic-embed-text-v1.5.Q8_0.gguf --embeddings -c 2048 -b 2048 -ub 2048 -np 1 --port 9101 &
OUTPOST_KB_EMBED=http://127.0.0.1:9101 OUTPOST_KB_MODEL=nomic-embed-text-v1.5-q8 go test ./cmd/outpost -run TestStashGradeModel -v
```

It prints how many questions have their passage among those a chat is given, and which are missed. Vectors are kept in the temporary
folder, so the next run takes seconds. `OUTPOST_KB_RERANK` adds a reranker (`--reranking -c 4096 -b 4096 -ub 4096`; about a second a passage on 4 cores).
It also asks the 60 questions of `unrelated.txt` (recipes, trivia, code), which should get no passages at all; `nearFor` in `stash_search.go` holds the limit per
embedding model, so measure a new one here. `OUTPOST_KB_MORE` adds other files to the folder, to see whether a larger one drowns the right passage.

## The answers

A wrong answer whose passage was found is the model's fault, or the wording's; one whose passage was not found is the search's. `report` counts them apart.

```sh
# straight to a chat model, with what a chat would send it
OUTPOST_KB_OUT=/tmp/asked.jsonl OUTPOST_KB_EMBED=... OUTPOST_KB_MODEL=... go test ./cmd/outpost -run TestStashGradeModel
python3 testing/grade_answers.py ask --from /tmp/asked.jsonl --server http://127.0.0.1:9110 --times 3 --out new.jsonl
python3 testing/grade_answers.py report old.jsonl new.jsonl

# through a whole Outpost: upload, indexing, search, chat
OUTPOST_GRADE_NAME=qwen3.5-4b-q4 OUTPOST_GRADE_EXTRA=nomic-embed-text-v1.5-q8=nomic-embed-text-v1.5.Q8_0.gguf \
  sh testing/task_grade/rig.sh up Qwen3.5-4B-Q4_K_M.gguf llama-b13636-bin-ubuntu-x64.tar.gz
eval "$(sh testing/task_grade/rig.sh env)"
python3 testing/grade_answers.py run --only leave-2025,no-pension
```

`run` works on any controller; it makes a folder called *Grade answers (test)* and deletes it. A model does not answer the same way
twice: a question that flips is noise, so compare whole sets over a few rounds.

## Changing the set

`python3 testing/kb_grade/make_docs.py` writes the documents again. In `questions.json`, `want` are expressions that must all be in a right
answer, `not` ones that must not, and `evidence` says which file holds the answer and in which words; `before` is the question asked first in a follow-up.
