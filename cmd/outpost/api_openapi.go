package main

// The OpenAPI description of the parts of the REST API that other programs use (chats, tasks, models), so that they
// can generate a client. openapi.json is written by hand; TestOpenAPI holds it to the router, the access table and
// the types the handlers read and write. Describe only routes that an API token may use.

import (
	"bytes"
	_ "embed"
	"net/http"
)

//go:embed openapi.json
var openAPIJSON []byte

// openAPIDoc is the description with this program's version in it.
func openAPIDoc() []byte {
	return bytes.Replace(openAPIJSON, []byte(`"version": "0.0.0"`), []byte(`"version": "`+Version+`"`), 1)
}

func (c *Controller) handleOpenAPI(w http.ResponseWriter, r *http.Request) {
	writeBytesGzip(w, r, 200, openAPIDoc())
}
