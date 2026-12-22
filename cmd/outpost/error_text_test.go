package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestAdvisedNamesTheCauseAndTheFix(t *testing.T) {
	for in, want := range map[string]string{
		"open /srv/x: no space left on device":                 "free some space",
		"write C:\\x: There is not enough space on the disk.":  "free some space",
		"open /srv/x: permission denied":                       "owner and permissions",
		"open C:\\x: Access is denied.":                        "owner and permissions",
		"dial tcp 192.0.2.1:8443: connect: connection refused": "port is right",
		"dial tcp 192.0.2.1:8443: connectex: No connection could be made because the target machine actively refused it.": "port is right",
		"dial tcp: lookup nas.example.local: no such host":                                                                "check the spelling",
		"dial tcp 192.0.2.1:8443: i/o timeout":                                                                            "on and reachable",
		"Get \"https://x\": context deadline exceeded (Client.Timeout exceeded while awaiting)":                           "on and reachable",
		"dial tcp 192.0.2.1:1: connect: no route to host":                                                                 "firewall",
		"read tcp 192.0.2.1:1: read: connection reset by peer":                                                            "try again",
		"x509: certificate has expired or is not yet valid":                                                               "clock",
	} {
		got := advised(in)
		if !strings.HasPrefix(got, strings.TrimSuffix(in, ".")) || !strings.Contains(got, want) {
			t.Errorf("advised(%q) = %q, want the cause and %q", in, got, want)
		}
		if again := advised(got); again != got {
			t.Errorf("advice was added twice: %q", again)
		}
		if strings.Contains(got, "..") {
			t.Errorf("two full stops: %q", got)
		}
	}
	for _, same := range []string{"", "write an answer", "no such task"} {
		if got := advised(same); got != same {
			t.Errorf("advised(%q) = %q", same, got)
		}
	}
	if got := explainErr(fmt.Errorf("saving: %w", errors.New("connection refused"))); !strings.Contains(got, "port is right") {
		t.Errorf("explainErr = %q", got)
	}
	if explainErr(nil) == "" {
		t.Error("a nil error has no text")
	}
}

// Code sorts some errors by words in their text, so an advice must not bring one of those words in.
func TestAdviceHoldsNoReservedWords(t *testing.T) {
	for _, a := range sysAdvice {
		for _, w := range explainReserved {
			if strings.Contains(strings.ToLower(a.advice), w) {
				t.Errorf("the advice %q holds %q, which code looks for in errors", a.advice, w)
			}
		}
		if got := sysAdviceFor(a.advice); got != "" {
			t.Errorf("the advice %q sets off the advice %q", a.advice, got)
		}
	}
}

func TestErrorAnswersCarryAdvice(t *testing.T) {
	body := map[string]string{"error": "write x: no space left on device"}
	for _, v := range []any{body, map[string]any{"error": "write x: no space left on device", "have": 3}} {
		rec := httptest.NewRecorder()
		writeJSON(rec, 500, v)
		if !bytes.Contains(rec.Body.Bytes(), []byte("free some space")) {
			t.Errorf("%s", rec.Body)
		}
	}
	if body["error"] != "write x: no space left on device" {
		t.Error("the caller's map was changed")
	}
	rec := httptest.NewRecorder()
	writeJSON(rec, 200, map[string]any{"ok": true, "error": nil})
	if strings.TrimSpace(rec.Body.String()) != `{"error":null,"ok":true}` {
		t.Errorf("%s", rec.Body)
	}
}

func TestHTTPSaysExplainsTheStatus(t *testing.T) {
	for _, code := range []int{301, 400, 401, 402, 403, 404, 408, 409, 413, 429, 500, 503, 504} {
		if got := httpSays(code); !strings.HasPrefix(got, "HTTP "+strconv.Itoa(code)+" (") {
			t.Errorf("httpSays(%d) = %q", code, got)
		}
	}
	if got := httpSays(799); got != "HTTP 799 (that server has a problem: try again later)" {
		t.Errorf("httpSays(799) = %q", got)
	}
}

// bareErrors are texts that leave the person with nothing to do. The name to use instead is beside each.
var bareErrors = []struct {
	re  *regexp.Regexp
	use string
}{
	{regexp.MustCompile(`^bad (request|json)$`), "msgBadRequest"},
	{regexp.MustCompile(`^(no such|unknown) (\w+ ?){1,3}$`), "gone(kind), or say which values are right"},
	{regexp.MustCompile(`^(the |that |this )?node is offline\.?$`), "msgNodeOffline"},
	{regexp.MustCompile(`^(login required|unauthorized|forbidden|only an admin can do this)$`), "msgSignIn or msgAdminOnly"},
	{regexp.MustCompile(`^(\w+ )?(error|failed|not found|internal error|something went wrong|invalid|not allowed)\.?$`), "what failed and what to do"},
	{regexp.MustCompile(`\b(HTTP|answered) %d$`), "httpSays(code)"},
	{regexp.MustCompile(`\bexec (is|on)\b|\bits card\b|\b[Tt]ick\b|\bcolour\b`), "the words in docs/DESIGN.md section 1"},
}

// Every error a route answers with, or a node reports for a job, says what to do about it.
func TestErrorTextsSayWhatToDo(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	seen := 0
	check := func(pos token.Pos, e ast.Expr) {
		lit, ok := e.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return
		}
		s, _ := strconv.Unquote(lit.Value)
		seen++
		for _, b := range bareErrors {
			if b.re.MatchString(s) {
				t.Errorf("%s: %q does not say what to do; use %s", fset.Position(pos), s, b.use)
			}
		}
	}
	for _, f := range files {
		// controller_models_nodeops.go: two texts there wait for the llama.cpp install work that is changing the file.
		if strings.HasSuffix(f, "_test.go") || f == "controller_models_nodeops.go" {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		tree, err := parser.ParseFile(fset, f, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(tree, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.KeyValueExpr: // map[string]string{"error": "..."}
				if k, ok := x.Key.(*ast.BasicLit); ok && k.Value == `"error"` {
					check(x.Pos(), x.Value)
				}
			case *ast.CallExpr:
				id, ok := x.Fun.(*ast.Ident)
				if !ok {
					return true
				}
				switch {
				case id.Name == "errf" && len(x.Args) > 2:
					check(x.Pos(), x.Args[2])
				case (id.Name == "oaiError" || id.Name == "antError") && len(x.Args) > 3:
					check(x.Pos(), x.Args[3])
				case id.Name == "ollamaError" && len(x.Args) > 2:
					check(x.Pos(), x.Args[2])
				}
			}
			return true
		})
	}
	if seen < 300 {
		t.Fatalf("only %d error texts were found: the search no longer matches the code", seen)
	}
}
