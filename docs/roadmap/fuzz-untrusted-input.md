---
title: Fuzz tests for files, model headers, node messages and API bodies
status: Built (this PR); runs on the build machine only
size: M
release: 1.5
manual: Go fuzz and unit tests (sh testing/run_all.sh fuzz, and the nightly full run); nothing here needs the cluster
---
Go fuzz tests for the four places Outpost reads input it did not write, each checking for crashes, for inputs that take too long or allocate far more than their size, and for results the rest of the controller cannot use: `FuzzExtractDocument` (every document reader but PDF, `cmd/outpost/docextract_fuzz_test.go`), `FuzzReadShape` (`internal/gguf`), `FuzzNodeMessage` (`handleNodeMessage`, then the cluster state and node history must still encode) and `FuzzModelAPIBody` (the OpenAI, Anthropic and Ollama style routes with a valid token). `sh testing/run_all.sh fuzz` runs them all, and the nightly full e2e run ends with it.

Found and fixed with them and with hostile files built by hand (`docextract_hostile_test.go`, `docextract_pdf_bomb_test.go`, `internal/gguf/gguf_hostile_test.go`, `nodemsg_clean_test.go`):

- **XML nesting**: a 35 KB `.docx`, `.odt`, `.ods` or `.odp` of millions of open elements cost hundreds of megabytes to gigabytes. Every XML reader of a document now stops at 512 levels (`xmlWalker`, which also bounds the elements a reader steps over; `TestSheetWithManyFormulasIsReadInFull` holds the count right).
- **CSV**: 20 MB of commas on one line took over 3 GB. A record of more than about 20,000 columns is read as plain text (counted while each record is read, so quoted line breaks do not hide one).
- **PDF** (review finding KN-13): a 1 MB PDF with one page of twenty million text operators made the reader process use 9.5 GB and return 195 MB of text. The process now ends itself at 1 GB, returns at most twice the text that is kept, and the controller caps what it reads from it.
- **GGUF headers**: sizes that wrapped to negative numbers were given to the memory planner; a 235 MB header kept 1.7 GB live and a long array took most of a minute to step over. Counts are bounded, arrays are skipped in one step and at most a million array values are kept.
- **Node messages**: one heartbeat with a number beyond float32 left the node history empty for every node. Heartbeats, call results and every float in a hello or status report are brought into range as they arrive (`nodemsg_clean.go`), and a status report over its size limit (4 MB for a hello, 1 MB for a heartbeat) is ignored.

The model API fuzz test found nothing. Not covered: messages from the controller to a node (a node runs what its controller sends by design), the PDF parser itself under the fuzzer (it is known to loop, which is why it runs in a child process), and Windows and macOS (the PDF child's memory check is plain Go and untested there).
