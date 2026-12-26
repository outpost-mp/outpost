---
title: A web page treats an answer that broke off as no answer
status: Built (this PR)
size: S
manual: Unit test `testing/js/api_test.js`; hard to meet by hand
---
When the link broke while an answer from the controller was arriving, `api()` in `web/app.js` gave the page "nothing" as if
that were the answer, and the page then failed on it (`memData is null` in Settings, seen once in a Firefox run on GitHub).
It is now the ordinary "The controller did not answer" error, which every page already handles. An empty answer, or one that
is not JSON, still counts as success; a request the page stopped itself stays a stopped request.
