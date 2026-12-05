package main

// PDFs are untrusted files and the parser (ledongthuc/pdf) can loop forever on a few hundred crafted
// bytes (a page tree that lists itself as a child). A loop cannot be recovered like a panic, and it pins a
// CPU core for good, so the PDF is read in a child process (this binary, "pdf-text") that is killed after
// pdfChildTimeout. Same self re-exec pattern as sandbox-child.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"
)

var pdfChildTimeout = 30 * time.Second

type pdfChildResult struct {
	Text  string `json:"text"`
	Pages int    `json:"pages"`
	Err   string `json:"err,omitempty"`
}

// runPDFText is `outpost pdf-text`: PDF bytes on stdin, a JSON pdfChildResult on stdout.
func runPDFText() {
	data, _ := io.ReadAll(os.Stdin)
	var res pdfChildResult
	func() {
		defer func() {
			if r := recover(); r != nil {
				res.Err = fmt.Sprintf("could not be read (%v)", r)
			}
		}()
		text, pages, err := pdfText(data)
		res.Text, res.Pages = text, pages
		if err != nil {
			res.Err = err.Error()
		}
	}()
	_ = json.NewEncoder(os.Stdout).Encode(res)
}

func pdfTextSafe(data []byte) (string, int, error) {
	self, err := os.Executable()
	if err != nil {
		return pdfText(data) // cannot re-run ourselves: read in this process, as before
	}
	ctx, cancel := context.WithTimeout(context.Background(), pdfChildTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, self, "pdf-text")
	cmd.Stdin = bytes.NewReader(data)
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", 0, errors.New("the PDF took too long to read and was stopped")
		}
		return "", 0, fmt.Errorf("the PDF could not be read (%v)", err)
	}
	var res pdfChildResult
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		return "", 0, errors.New("the PDF could not be read")
	}
	if res.Err != "" {
		return "", res.Pages, errors.New(res.Err)
	}
	return res.Text, res.Pages, nil
}
