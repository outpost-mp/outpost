---
title: People's text in every language
status: Built (this PR); tried on a cloud machine with a stand-in model, untested on the real cluster, Windows and macOS
size: L
e2e: languages.py
---
Arabic, Hebrew, Chinese, Japanese, Korean, Thai, Hindi, accented letters, emoji and very long names were put into accounts, chats, projects, tasks, files, uploads, documents, searches, exports, the command line and the web UI. This is about people's own text; the interface stays in English. What broke first, and what changed:

| Tried | What broke | Now |
| --- | --- | --- |
| Accounts | A name of 30 Arabic, Hindi or Thai letters, or 16 Korean ones, was refused as longer than 40 characters: bytes were counted. | 40 characters, whatever they are |
| Files not in UTF-8 | A CSV from Excel in most countries, or a Notepad *Unicode* file, was refused or lost its accented letters; old web pages, mails, RTF files and names in zip files came out as nonsense. | Read in about 25 encodings, named by the file or worked out from its letters |
| PDF | Hebrew and Arabic came out backwards. | In reading order, with numbers and English words the right way round |
| Searches | A Chinese, Japanese or Thai sentence counted as one word, so no word in it was found. A long query was cut in the middle of a character and found nothing. *élèves* typed on a Mac did not match the same word from Windows. | Found, also without accents or vowel signs |
| Downloads | Names in other letters were sent in a form browsers may garble, and project and task archives were named by an id. | The real name |
| Long file names | A name of 100 Chinese characters is over the disk's 255 bytes: the upload failed, once with a wrong reason. | Shortened, with a mark that keeps two such names apart |
| Web UI | Arabic and Hebrew titles showed their end and hid their beginning; full stops stood on the wrong side; a long project name filled the page. | Fixed on desktop and phone |
| Cut text | Titles, log lines and command output could end in half a character (�) or half an emoji. | Cut between letters |
| Prompt size | Three bytes a token is right for most languages and models, but Hebrew with Llama 3 takes 1.9 and Arabic with Mistral 7B 2.0, so a long chat was refused by the model. | The chat sends a shorter prompt and says so |

- **Text** (`textlang.go`). `foldText` is the form in which searches compare text; `splitWords` gives the words, or pairs and triples of characters where there are no spaces; `clipBytes`, `clipRunes` and `clipEnd` cut between letters; `tidyFileName` and `setDownload` are for file names. New code that cuts, searches, stores or sends people's text should use them, and `cut`, `fold` and `markWords` in `web/app.js`.
- **Encodings** (`textenc.go`). `decodeText` turns a file into UTF-8. The tables come from `golang.org/x/text` and add 0.7 MB to the binary.
- **PDF** (`docextract_pdfrtl.go`). The pieces of a line are put in the order of their places on the page, then turned round. A line whose letters were stored in reading order after all is recognised by letters that only end a word.
- **Prompts that do not fit** (`context_full.go`). The model server says how many tokens it counted; the second try is sized by that. Chats and their summaries only.
- **Web UI.** Titles have `dir="auto"`, and paragraphs, list items, table cells and input boxes take their direction from their own first letter (end of `style.css`). Code stays left to right.

Token counts were measured with the tokenizers of Llama 3.2, Qwen3, Gemma 3, Mistral 7B and TinyLlama. PDFs were made with Chrome and LibreOffice. Known gaps are in [known-limits.md](../known-limits.md#languages).

Untested: real models answering in these languages, PDFs from Word and from Arabic publishing programs, scans with hidden Hebrew text, Windows and macOS file names and consoles, and native readers of these languages.

Tests: `testing/e2e/languages.py` (nightly) and `cmd/outpost/languages_test.go`.
