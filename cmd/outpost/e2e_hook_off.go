//go:build !e2e

package main

import "net/http"

func (*Node) mcpTestBuild()                    {} // see e2e_hook.go
func (*Node) powerTestBuild()                  {}
func (*Controller) mcpTestBuild()              {}
func (*Controller) drillRoutes(*http.ServeMux) {} // see drill_e2e.go
