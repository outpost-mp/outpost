package main

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func tinyPDF(objs []string) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	var offs []int
	for i, o := range objs {
		offs = append(offs, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	x := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, o := range offs {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, x)
	return b.Bytes()
}

// A PDF that loops the parser forever is stopped: the child is killed after pdfChildTimeout.
// The parser now bounds its own page-tree walk, so a child that never answers stands in for the next loop.
func TestPDFChildThatHangsIsStopped(t *testing.T) {
	old := pdfChildTimeout
	pdfChildTimeout = 3 * time.Second
	defer func() { pdfChildTimeout = old }()
	t.Setenv("OUTPOST_TEST_PDF_HANG", "1")
	start := time.Now()
	_, _, err := extractDocument("loop.pdf", tinyPDF([]string{"<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [] /Count 0 >>"}))
	if err == nil || !strings.Contains(err.Error(), "too long") {
		t.Fatalf("want a timeout error, got %v", err)
	}
	if time.Since(start) > 15*time.Second {
		t.Fatalf("took %s", time.Since(start))
	}
}

// A page tree that lists itself as a child used to loop forever in the parser; it now ends quickly and is
// said to have no pages.
func TestPDFSelfReferencingPageTreeEndsQuickly(t *testing.T) {
	d := tinyPDF([]string{"<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [2 0 R] /Count 1 >>"})
	start := time.Now()
	text, _, err := extractDocument("loop.pdf", d)
	if strings.TrimSpace(text) != "" {
		t.Fatalf("want no text, got %q", text)
	}
	if !errors.Is(err, errPDFNoPages) && (err == nil || !strings.Contains(err.Error(), errPDFNoPages.Error())) { // a reader that was stopped also gives no text
		t.Fatalf("not said to have no pages: %v", err)
	}
	if time.Since(start) > 15*time.Second {
		t.Fatalf("took %s", time.Since(start))
	}
}

func TestPDFGarbageStillReportsAnError(t *testing.T) {
	_, _, err := extractDocument("x.pdf", []byte("not a pdf at all"))
	if err == nil {
		t.Fatal("want an error")
	}
}
