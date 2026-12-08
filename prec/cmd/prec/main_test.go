package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestCLIStripAndInspect(t *testing.T) {
	dir := t.TempDir()
	inPath := filepath.Join(dir, "in.pdf")
	outPath := filepath.Join(dir, "out.pdf")

	img := "\xFF\x00\x00"
	p1 := "q 140 0 0 40 40 770 cm /Logo Do Q\nBT /F1 12 Tf 40 650 Td (CLI test PREC) Tj ET\n"
	objs := []struct {
		id   int
		body string
	}{
		{1, "<< /Type /Catalog /Pages 2 0 R >>"},
		{2, "<< /Type /Pages /Kids [3 0 R] /Count 1 >>"},
		{3, "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Resources << /Font << /F1 4 0 R >> /XObject << /Logo 5 0 R >> >> /Contents 6 0 R >>"},
		{4, "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>"},
		{5, fmt.Sprintf("<< /Type /XObject /Subtype /Image /Width 100 /Height 40 /ColorSpace /DeviceRGB /BitsPerComponent 8 /Length %d >>\nstream\n%s\nendstream", len(img), img)},
		{6, fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(p1), p1)},
	}
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	offs := make([]int, len(objs)+1)
	for _, o := range objs {
		offs[o.id] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", o.id, o.body)
	}
	xref := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for i := 1; i <= len(objs); i++ {
		fmt.Fprintf(&buf, "%010d 00000 n \n", offs[i])
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xref)

	if err := os.WriteFile(inPath, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("write input pdf: %v", err)
	}
	if err := run([]string{"strip", inPath, "-o", outPath, "--json"}); err != nil {
		t.Fatalf("run strip failed: %v", err)
	}
	if _, err := os.Stat(outPath); err != nil {
		t.Fatalf("expected output file %s: %v", outPath, err)
	}
	if err := run([]string{"inspect", outPath, "--json"}); err != nil {
		t.Fatalf("run inspect failed: %v", err)
	}
}
