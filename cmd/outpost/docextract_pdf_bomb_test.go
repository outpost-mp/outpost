package main

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"
)

// bombPDF is a one-page PDF whose compressed content stream draws the same short text ops times.
func bombPDF(ops int) []byte { return repeatPDF("", "(AAAAAAAAAA) Tj 0 -1 Td ", "", ops) }

// repeatPDF is a one-page PDF whose compressed content stream has one piece ops times.
func repeatPDF(before, piece, after string, ops int) []byte {
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	zw.Write([]byte("BT /F1 12 Tf 72 720 Td " + before))
	op := bytes.Repeat([]byte(piece), 1000)
	for i := 0; i < ops/1000; i++ {
		zw.Write(op)
	}
	zw.Write([]byte(after + "ET"))
	zw.Close()
	var b bytes.Buffer
	var offs []int
	obj := func(s string) {
		offs = append(offs, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", len(offs), s)
	}
	b.WriteString("%PDF-1.4\n")
	obj("<< /Type /Catalog /Pages 2 0 R >>")
	obj("<< /Type /Pages /Kids [4 0 R] /Count 1 >>")
	obj("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>")
	obj("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 3 0 R >> >> /Contents 5 0 R >>")
	obj(fmt.Sprintf("<< /Length %d /Filter /FlateDecode >>\nstream\n%s\nendstream", z.Len(), z.String()))
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(offs)+1)
	for _, o := range offs {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offs)+1, xref)
	return b.Bytes()
}

// KN-13: a 0.5 MB PDF whose one page unpacks to eight million text operators made the child process use
// several GB and hand back 80 MB of text. The child stops itself at pdfChildMaxMem. (Reading ends early when there is
// enough text, so the bomb here is one operator with six million operands, which has to be read whole.)
func TestPDFStreamBombIsStopped(t *testing.T) {
	if testing.Short() || raceEnabled {
		t.Skip("takes several seconds of CPU; under the race detector the child is several times slower and uses memory the limit cannot see")
	}
	data := repeatPDF("[", "<</A 1>> ", "] TJ ", 6_000_000)
	var err error
	start := time.Now()
	mb := allocMB(func() { _, _, err = extractDocument("bomb.pdf", data) })
	if err == nil {
		t.Fatal("the PDF was read in full")
	}
	// on a very slow machine the child may run into the time limit before the memory limit; both stop it
	if !strings.Contains(err.Error(), "too much memory") && !strings.Contains(err.Error(), "too long") {
		t.Fatalf("err = %v", err)
	}
	if mb > 64 {
		t.Fatalf("the controller allocated %d MB for the child's answer", mb)
	}
	t.Logf("%d KB PDF stopped after %s: %v", len(data)>>10, time.Since(start).Round(time.Millisecond), err)
}

// A page with far more text than is kept comes back cut, not whole, and the rest of it is not read.
func TestPDFLongPageIsCut(t *testing.T) {
	text, info, err := extractDocument("long.pdf", bombPDF(8_000_000))
	if err != nil {
		t.Fatal(err)
	}
	if !info.Cut || len(text) > maxDocText+200 || !strings.Contains(text, "AAAAAAAAAA") {
		t.Fatalf("cut %v, %d characters", info.Cut, len(text))
	}
}

func TestCapBuffer(t *testing.T) {
	b := &capBuffer{max: 5}
	b.Write([]byte("abc"))
	if n, err := b.Write([]byte("defgh")); n != 5 || err != nil || !b.over || string(b.buf) != "abcde" {
		t.Fatalf("n %d err %v over %v %q", n, err, b.over, b.buf)
	}
	// through io.Copy, as os/exec fills it: a buffer with a ReadFrom of its own would take everything
	b = &capBuffer{max: 1000}
	if _, err := io.Copy(b, bytes.NewReader(make([]byte, 5_000_000))); err != nil || len(b.buf) != 1000 || !b.over {
		t.Fatalf("len %d over %v err %v", len(b.buf), b.over, err)
	}
	if _, ok := any(b).(io.ReaderFrom); ok {
		t.Fatal("capBuffer has a ReadFrom, which goes around its limit")
	}
}
