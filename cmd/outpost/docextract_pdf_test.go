package main

import (
	"bytes"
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

// A page tree that lists itself as a child loops forever in the parser; the child is stopped.
func TestPDFSelfReferencingPageTreeIsStopped(t *testing.T) {
	old := pdfChildTimeout
	pdfChildTimeout = 3 * time.Second
	defer func() { pdfChildTimeout = old }()
	d := tinyPDF([]string{"<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [2 0 R] /Count 1 >>"})
	start := time.Now()
	_, _, err := extractDocument("loop.pdf", d)
	if err == nil || !strings.Contains(err.Error(), "too long") {
		t.Fatalf("want a timeout error, got %v", err)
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
