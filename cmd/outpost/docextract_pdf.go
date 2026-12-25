package main

// PDFs are untrusted files and the parser (ledongthuc/pdf) can loop forever on a few hundred crafted
// bytes (a page tree that lists itself as a child). A loop cannot be recovered like a panic, and it pins a
// CPU core for good, so the PDF is read in a child process (this binary, "pdf-text") that is killed after
// pdfChildTimeout. Same self re-exec pattern as sandbox-child.
//
// The child also has a memory limit of its own (pdfChildMaxMem). A page's content stream is compressed, and
// a 1 MB PDF whose one page unpacks to twenty million text operators made the child use 9.5 GB within the
// time limit and hand 195 MB of text back; on a controller with less memory than that, the kernel may kill
// the controller instead of the child. The child now stops itself, and never returns more text than is kept.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime/debug"
	"runtime/metrics"
	"sync"
	"time"
)

var pdfChildTimeout = 30 * time.Second

const (
	// pdfMaxBytes is the largest PDF the child takes: a file in Artifacts (maxResourceBytes) or one unpacked from a
	// .gz (maxGunzip). A PDF's index is at its end, so one that is cut short cannot be read at all.
	pdfMaxBytes = max(maxResourceBytes, maxGunzip)
	// pdfChildMaxMem is the memory the PDF child may hold before it gives up. Reading the largest PDF that is
	// accepted (pdfMaxBytes) with ordinary pages stays well under it.
	pdfChildMaxMem = 1 << 30
	// pdfChildMaxOut is the most the child may write back: the text kept from one document, as JSON, with room
	// for escaping and the page marks.
	pdfChildMaxOut = 12*maxDocText + 1<<20
)

var errPDFTooBig = "the PDF needs too much memory to read (a page unpacks to far more than its size)"

// pdfMemoryUsed is the memory this process holds from the system, without what it has handed back.
func pdfMemoryUsed() uint64 {
	s := []metrics.Sample{{Name: "/memory/classes/total:bytes"}, {Name: "/memory/classes/heap/released:bytes"}}
	metrics.Read(s)
	if s[0].Value.Kind() != metrics.KindUint64 || s[1].Value.Kind() != metrics.KindUint64 {
		return 0
	}
	return s[0].Value.Uint64() - s[1].Value.Uint64()
}

type pdfChildResult struct {
	Text  string `json:"text"`
	Pages int    `json:"pages"`
	Err   string `json:"err,omitempty"`
}

// runPDFText is `outpost pdf-text`: PDF bytes on stdin, a JSON pdfChildResult on stdout.
func runPDFText() {
	data, _ := io.ReadAll(io.LimitReader(os.Stdin, pdfMaxBytes))
	var once sync.Once
	answer := func(res pdfChildResult) { // one answer only, whichever of the reader and the watchdog gets there first
		once.Do(func() {
			_ = json.NewEncoder(os.Stdout).Encode(res)
			os.Exit(0)
		})
		select {} // the other one is writing the answer and ending the process
	}
	debug.SetMemoryLimit(pdfChildMaxMem / 2) // collect harder long before the limit below
	go func() {
		for range time.Tick(20 * time.Millisecond) {
			if pdfMemoryUsed() > pdfChildMaxMem {
				answer(pdfChildResult{Err: errPDFTooBig})
			}
		}
	}()
	var res pdfChildResult
	func() {
		defer func() {
			if r := recover(); r != nil {
				res.Err = fmt.Sprintf("could not be read (%v)", r)
			}
		}()
		text, pages, err := pdfText(data)
		if len(text) > 2*maxDocText { // one page can hold far more than is kept; the rest is cut by the caller
			text = text[:2*maxDocText]
		}
		res.Text, res.Pages = text, pages
		if err != nil {
			res.Err = err.Error()
		}
	}()
	answer(res)
}

// capBuffer keeps what is written to it up to max bytes and notes when there was more. It has Write and
// nothing else a copier could use instead (os/exec would prefer a ReadFrom and go around the limit).
type capBuffer struct {
	buf  []byte
	max  int
	over bool
}

func (b *capBuffer) Write(p []byte) (int, error) {
	if room := b.max - len(b.buf); len(p) > room {
		b.over = true
		b.buf = append(b.buf, p[:max(room, 0)]...)
		return len(p), nil // not an error to the child: it is told nothing and ends as usual
	}
	b.buf = append(b.buf, p...)
	return len(p), nil
}

func pdfTextSafe(data []byte) (string, int, error) {
	if len(data) > pdfMaxBytes {
		return "", 0, fmt.Errorf("the PDF is larger than %d MB", pdfMaxBytes>>20)
	}
	self, err := os.Executable()
	if err != nil {
		return pdfText(data) // cannot re-run ourselves: read in this process, as before
	}
	ctx, cancel := context.WithTimeout(context.Background(), pdfChildTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, self, "pdf-text")
	cmd.WaitDelay = 2 * time.Second
	cmd.Env = envNoSecrets(os.Environ()) // it reads a file from outside: it gets no login of the controller's
	cmd.Stdin = bytes.NewReader(data)
	out := capBuffer{max: pdfChildMaxOut}
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", 0, errors.New("the PDF took too long to read and was stopped: split it into smaller files")
		}
		return "", 0, fmt.Errorf("the PDF could not be read (%v)", err)
	}
	var res pdfChildResult
	if out.over {
		return "", 0, errors.New(errPDFTooBig)
	}
	if err := json.Unmarshal(out.buf, &res); err != nil {
		return "", 0, errors.New("the PDF could not be read: print it to a new PDF and attach that")
	}
	if res.Err != "" {
		return "", res.Pages, errors.New(res.Err)
	}
	return res.Text, res.Pages, nil
}
