package pdflogo

import (
	"bytes"
	"context"
	"fmt"
	"testing"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
)

type testPDFObj struct {
	id   int
	body string
}

func buildTestPDF(t *testing.T) []byte {
	t.Helper()

	// 1x1 RGB raw image bytes (valid for 1x1 /DeviceRGB 8bpc)
	img1 := "\xFF\x00\x00"
	img2 := "\x00\xFF\x00"
	imgLarge := "\x00\x00\xFF"

	page1Stream := "" +
		"q 140 0 0 40 40 770 cm /LogoHdr Do Q\n" +
		"q 90 0 0 28 460 28 cm /LogoFtr Do Q\n" +
		"BT /F1 12 Tf 40 650 Td (Sprawozdanie finansowe PREC 2026 - strona 1) Tj ET\n" +
		"BT /F1 10 Tf 40 630 Td (/LogoHdr Do) Tj ET\n"

	page2Stream := "" +
		"q 140 0 0 40 40 770 cm /LogoHdr Do Q\n" +
		"q 460 0 0 520 65 150 cm /ScanBody Do Q\n" +
		"BT /F1 12 Tf 40 710 Td (Tabela wynikow - strona 2) Tj ET\n"

	objs := []testPDFObj{
		{id: 1, body: "<< /Type /Catalog /Pages 2 0 R >>"},
		{id: 2, body: "<< /Type /Pages /Kids [3 0 R 4 0 R] /Count 2 >>"},
		{id: 3, body: "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Resources << /Font << /F1 5 0 R >> /XObject << /LogoHdr 6 0 R /LogoFtr 7 0 R >> >> /Contents 8 0 R >>"},
		{id: 4, body: "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Resources << /Font << /F1 5 0 R >> /XObject << /LogoHdr 6 0 R /ScanBody 9 0 R >> >> /Contents 10 0 R >>"},
		{id: 5, body: "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>"},
		{id: 6, body: fmt.Sprintf("<< /Type /XObject /Subtype /Image /Width 100 /Height 40 /ColorSpace /DeviceRGB /BitsPerComponent 8 /Length %d >>\nstream\n%s\nendstream", len(img1), img1)},
		{id: 7, body: fmt.Sprintf("<< /Type /XObject /Subtype /Image /Width 90 /Height 28 /ColorSpace /DeviceRGB /BitsPerComponent 8 /Length %d >>\nstream\n%s\nendstream", len(img2), img2)},
		{id: 8, body: fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(page1Stream), page1Stream)},
		{id: 9, body: fmt.Sprintf("<< /Type /XObject /Subtype /Image /Width 800 /Height 900 /ColorSpace /DeviceRGB /BitsPerComponent 8 /Length %d >>\nstream\n%s\nendstream", len(imgLarge), imgLarge)},
		{id: 10, body: fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(page2Stream), page2Stream)},
	}

	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objs)+1)
	for _, o := range objs {
		offsets[o.id] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", o.id, o.body)
	}
	xrefOffset := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n", len(objs)+1)
	buf.WriteString("0000000000 65535 f \n")
	for i := 1; i <= len(objs); i++ {
		fmt.Fprintf(&buf, "%010d 00000 n \n", offsets[i])
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xrefOffset)
	return buf.Bytes()
}

func TestInspectBytesDetectsLogosAndSkipsLargeImages(t *testing.T) {
	pdfData := buildTestPDF(t)
	conf := model.NewDefaultConfiguration()
	conf.ValidationMode = model.ValidationRelaxed
	if err := api.Validate(context.Background(), bytes.NewReader(pdfData), conf, nil); err != nil {
		t.Fatalf("synthetic PDF failed validation: %v", err)
	}

	report, err := InspectBytes(context.Background(), pdfData)
	if err != nil {
		t.Fatalf("InspectBytes failed: %v", err)
	}

	if report.PagesProcessed != 2 {
		t.Fatalf("expected 2 pages processed, got %d", report.PagesProcessed)
	}
	if report.LogosDetected != 3 {
		t.Fatalf("expected 3 logo detections, got %d (detections=%+v)", report.LogosDetected, report.Detections)
	}

	var scanBodyDetected bool
	var scanBodyLogo bool
	for _, d := range report.Detections {
		if d.Name == "ScanBody" {
			scanBodyDetected = true
			scanBodyLogo = d.IsLogo
		}
	}
	if !scanBodyDetected || scanBodyLogo {
		t.Fatalf("expected ScanBody to be inspected and excluded as non-logo (detected=%v isLogo=%v)", scanBodyDetected, scanBodyLogo)
	}
}

func TestProcessBytesRemovesLogosAndPreservesTextAndContentImages(t *testing.T) {
	ctx := context.Background()
	pdfData := buildTestPDF(t)

	cleaned, report, err := ProcessBytes(ctx, pdfData)
	if err != nil {
		t.Fatalf("ProcessBytes failed: %v", err)
	}
	if report.LogosDetected != 3 || report.LogosRemoved != 3 {
		t.Fatalf("expected 3 detected and 3 removed logos, got %+v", report)
	}

	conf := model.NewDefaultConfiguration()
	conf.ValidationMode = model.ValidationRelaxed
	if err := api.Validate(ctx, bytes.NewReader(cleaned), conf, nil); err != nil {
		t.Fatalf("cleaned PDF failed validation: %v", err)
	}

	reInspect, err := InspectBytes(ctx, cleaned)
	if err != nil {
		t.Fatalf("re-inspect cleaned PDF failed: %v", err)
	}
	if reInspect.LogosDetected != 0 {
		t.Fatalf("expected 0 logos after cleaning, got %+v", reInspect.Detections)
	}
	if len(reInspect.Detections) != 1 || reInspect.Detections[0].Name != "ScanBody" {
		t.Fatalf("expected only ScanBody to remain, got %+v", reInspect.Detections)
	}

	parsedCtx, err := openRelaxedContext(ctx, bytes.NewReader(cleaned))
	if err != nil {
		t.Fatalf("re-open cleaned PDF failed: %v", err)
	}
	for pageNr, wantText := range map[int]string{
		1: "Sprawozdanie finansowe PREC 2026 - strona 1",
		2: "Tabela wynikow - strona 2",
	} {
		pd, _, inh, err := parsedCtx.PageDict(ctx, pageNr, false)
		if err != nil {
			t.Fatalf("PageDict(%d) failed: %v", pageNr, err)
		}
		rawContent, err := parsedCtx.PageContent(pd, pageNr)
		if err != nil {
			t.Fatalf("PageContent(%d) failed: %v", pageNr, err)
		}
		if !bytes.Contains(rawContent, []byte(wantText)) {
			t.Fatalf("page %d missing preserved body text %q in %q", pageNr, wantText, string(rawContent))
		}
		if pageNr == 1 && !bytes.Contains(rawContent, []byte("(/LogoHdr Do)")) {
			t.Fatalf("page 1 literal text string containing (/LogoHdr Do) was corrupted: %q", string(rawContent))
		}
		resDict := effectiveResources(parsedCtx, pd, inh)
		if _, _, _, _, ok := resolveXObject(parsedCtx, resDict, "LogoHdr"); ok {
			t.Fatalf("page %d still has LogoHdr in XObject resources", pageNr)
		}
		if _, _, _, _, ok := resolveXObject(parsedCtx, resDict, "LogoFtr"); ok {
			t.Fatalf("page %d still has LogoFtr in XObject resources", pageNr)
		}
	}
}

func TestProcessBytesRemovesVectorFormLogo(t *testing.T) {
	ctx := context.Background()
	formLogo := "0.1 0.2 0.8 rg 0 0 120 36 re f\n"
	page1Stream := "" +
		"q 1 0 0 1 40 770 cm /BrandForm Do Q\n" +
		"BT /F1 12 Tf 40 650 Td (Umowa handlowa nr 12/2026) Tj ET\n"

	objs := []testPDFObj{
		{id: 1, body: "<< /Type /Catalog /Pages 2 0 R >>"},
		{id: 2, body: "<< /Type /Pages /Kids [3 0 R] /Count 1 >>"},
		{id: 3, body: "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Resources << /Font << /F1 4 0 R >> /XObject << /BrandForm 5 0 R >> >> /Contents 6 0 R >>"},
		{id: 4, body: "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>"},
		{id: 5, body: fmt.Sprintf("<< /Type /XObject /Subtype /Form /BBox [0 0 120 36] /Length %d >>\nstream\n%sendstream", len(formLogo), formLogo)},
		{id: 6, body: fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(page1Stream), page1Stream)},
	}

	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objs)+1)
	for _, o := range objs {
		offsets[o.id] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", o.id, o.body)
	}
	xrefOffset := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n", len(objs)+1)
	buf.WriteString("0000000000 65535 f \n")
	for i := 1; i <= len(objs); i++ {
		fmt.Fprintf(&buf, "%010d 00000 n \n", offsets[i])
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xrefOffset)

	cleaned, report, err := ProcessBytes(ctx, buf.Bytes())
	if err != nil {
		t.Fatalf("ProcessBytes failed on vector Form PDF: %v", err)
	}
	if report.LogosRemoved != 1 {
		t.Fatalf("expected 1 Form logo removed, got %+v", report)
	}
	reInspect, err := InspectBytes(ctx, cleaned)
	if err != nil {
		t.Fatalf("re-inspect failed: %v", err)
	}
	if reInspect.LogosDetected != 0 || len(reInspect.Detections) != 0 {
		t.Fatalf("expected 0 remaining XObjects, got %+v", reInspect.Detections)
	}
}
