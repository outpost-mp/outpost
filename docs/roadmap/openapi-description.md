---
title: OpenAPI description of the REST API
status: Built (this PR); untested on the real cluster and with generated clients
size: S
manual: Nothing runs on the cluster. TestOpenAPIRoutesAndAccess, TestOpenAPIFields and TestOpenAPIAnswers hold the file to the router, the access table and the handlers.
---
`GET /api/openapi.json` (`cmd/outpost/openapi.json`, written by hand, served by `api_openapi.go`) describes the routes for chats, tasks and models that an API token may use, so that other tools can generate a client. The tests fail when a described route is gone or its access rule changes, a described field is missing from the type the handler reads or writes or has another JSON type, a query or `Idempotency-Key` does not match the handler, or an answer the test asks the router for (the reads, and the changes that work without a node) does not fit. A new field the description leaves out does not fail them. A new route is described by adding it to the file (and `x-go-type` types to `openAPITypes` in the test).
