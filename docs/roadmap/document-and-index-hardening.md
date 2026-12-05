---
title: Document reading and Artifacts indexing hold up against bad input
status: Built (this PR)
size: S
manual: Unit tests cover each limit (TestXLSXWorkIsBounded, TestDocBlockCannotBeClosedByTheDocument, TestCheckEmbedShape); no lab check, because the inputs are crafted files and a faulty node.
---
Three fixes from the second code read (review ids P2-1, P2-2, P2-3). A spreadsheet can no longer keep the controller parsing for minutes: reading stops for the whole workbook at the text limit, a part is read once however many sheet entries name it, and at most 200 sheets, 2 million shared strings and 256 MB of unpacked sheet data are read (`cmd/outpost/docextract.go`, `xlsxText`). The text of an attached document cannot close its own `<<<DOCUMENT>>>` block (`docBlock`). An embedding result from a node is refused unless every vector has the same sensible length, and a panic while indexing a document marks that document failed instead of stopping the controller (`cmd/outpost/embed.go` `checkEmbedShape`, `cmd/outpost/stash.go` `stashWork`). Not built from P2-1: streaming the sheet XML and a time limit for link documents other than PDF.
