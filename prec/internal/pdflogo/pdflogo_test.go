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

func TestProcessBytesRemovesCADInlineVectorLogoAndPreservesDrawing(t *testing.T) {
	ctx := context.Background()

	// Helper to build a closed filled + stroked polygon path with N vertices inside [x0,y0,x1,y1]
	buildPolygonOps := func(x0, y0, x1, y1 float64, pts int, fillOp string) string {
		var b bytes.Buffer
		fmt.Fprintf(&b, "%.2f %.2f m\n", x0, y0)
		for i := 1; i < pts-1; i++ {
			tVal := float64(i) / float64(pts-1)
			px := x0 + (x1-x0)*tVal
			py := y0
			if i%2 == 1 {
				py = y1
			}
			fmt.Fprintf(&b, "%.2f %.2f l\n", px, py)
		}
		fmt.Fprintf(&b, "%.2f %.2f l\nh\n%s\n", x1, y0, fillOp)
		return b.String()
	}

	// Stream 1: Invisible 3 Tr searchable text layer + outlined bold text glyphs + arrowheads + border triangle + first half of split CNH logo
	var s1 bytes.Buffer
	s1.WriteString("BT /F1 18 Tf 3 Tr 1 0 0 1 1407 4 Tm (NOT FOR PRODUCTION) Tj 1 0 0 1 1389 40 Tm (CNH1) Tj ET\n")
	// Vector-outlined bold text overlapping NOT FOR PRODUCTION & CNH1 (must NOT be removed)
	s1.WriteString(buildPolygonOps(1407, 4, 1520, 22, 16, "f"))
	s1.WriteString(buildPolygonOps(1389, 39, 1423, 52, 16, "f"))
	// 4-pt dimension arrowhead and border triangle (must NOT be removed)
	s1.WriteString(buildPolygonOps(256, 537, 266, 540, 4, "f"))
	s1.WriteString(buildPolygonOps(5, 589, 28, 601, 4, "f"))
	// Complex filled shape in center of sheet (must NOT be removed)
	s1.WriteString(buildPolygonOps(780, 580, 860, 620, 12, "f"))
	s1.WriteString(buildPolygonOps(790, 585, 850, 615, 14, "f"))
	// Title-block horizontal border lines surrounding logo cell (must NOT be removed)
	s1.WriteString("0.5 w 1292 164 m 1655 164 l S\n")
	s1.WriteString("1292 193 m 1655 193 l S\n")
	// First part of CNH vector logo at [1301, 167, 1369, 190], ending mid-path across stream boundary
	s1.WriteString("0.28 w\n")
	s1.WriteString(buildPolygonOps(1301.2, 167.3, 1322.9, 190.0, 14, "f"))
	s1.WriteString(buildPolygonOps(1301.2, 167.3, 1322.9, 190.0, 14, "S"))
	s1.WriteString(buildPolygonOps(1301.3, 180.7, 1313.0, 184.3, 10, "f"))
	s1.WriteString(buildPolygonOps(1301.3, 180.7, 1313.0, 184.3, 10, "S"))
	s1.WriteString(buildPolygonOps(1301.2, 176.5, 1309.1, 182.5, 8, "f"))
	s1.WriteString("1324.8 167.3 m 1340.0 190.0 l\n")

	// Stream 2: Second half of split path + remaining CNH vector logo sub-shapes
	var s2 bytes.Buffer
	s2.WriteString("1355.0 167.3 l 1369.2 190.0 l h f\n")
	s2.WriteString(buildPolygonOps(1324.8, 167.3, 1369.2, 190.0, 18, "f"))
	s2.WriteString(buildPolygonOps(1324.8, 167.3, 1369.2, 190.0, 18, "S"))
	s2.WriteString(buildPolygonOps(1324.8, 167.3, 1369.2, 190.0, 12, "f"))
	s2.WriteString("0.8 w 336 542 m 400 542 l S\n")

	stream1 := s1.String()
	stream2 := s2.String()

	objs := []testPDFObj{
		{id: 1, body: "<< /Type /Catalog /Pages 2 0 R >>"},
		{id: 2, body: "<< /Type /Pages /Kids [3 0 R] /Count 1 >>"},
		{id: 3, body: "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 1684 1191] /Resources << /Font << /F1 4 0 R >> >> /Contents [5 0 R 6 0 R] >>"},
		{id: 4, body: "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>"},
		{id: 5, body: fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(stream1), stream1)},
		{id: 6, body: fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(stream2), stream2)},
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
		t.Fatalf("ProcessBytes failed on CAD PDF: %v", err)
	}
	if report.LogosDetected != 1 || report.LogosRemoved != 1 {
		t.Fatalf("expected 1 detected and 1 removed logo, got %+v", report)
	}
	if report.Detections[0].Subtype != "VectorLogo" {
		t.Fatalf("expected VectorLogo subtype, got %s", report.Detections[0].Subtype)
	}

	conf := model.NewDefaultConfiguration()
	conf.ValidationMode = model.ValidationRelaxed
	if err := api.Validate(ctx, bytes.NewReader(cleaned), conf, nil); err != nil {
		t.Fatalf("cleaned CAD PDF failed validation: %v", err)
	}

	reInspect, err := InspectBytes(ctx, cleaned)
	if err != nil {
		t.Fatalf("re-inspect cleaned CAD PDF failed: %v", err)
	}
	if reInspect.LogosDetected != 0 {
		t.Fatalf("expected 0 logos remaining after strip, got %+v", reInspect.Detections)
	}

	parsedCtx, err := openRelaxedContext(ctx, bytes.NewReader(cleaned))
	if err != nil {
		t.Fatalf("re-open cleaned CAD PDF failed: %v", err)
	}
	pd, _, _, err := parsedCtx.PageDict(ctx, 1, false)
	if err != nil {
		t.Fatalf("PageDict(1) failed: %v", err)
	}
	rawContent, err := parsedCtx.PageContent(pd, 1)
	if err != nil {
		t.Fatalf("PageContent(1) failed: %v", err)
	}
	for _, preserved := range []string{
		"1292 164 m 1655 164 l S",
		"1292 193 m 1655 193 l S",
		"NOT FOR PRODUCTION",
		"1407.00 4.00 m",
		"780.00 580.00 m",
		"336 542 m 400 542 l S",
	} {
		if !bytes.Contains(rawContent, []byte(preserved)) {
			t.Fatalf("expected preserved content %q not found", preserved)
		}
	}
	for _, removed := range []string{
		"1301.20 167.30 m",
		"1324.80 167.30 m",
		"1369.20 167.30 l",
	} {
		if bytes.Contains(rawContent, []byte(removed)) {
			t.Fatalf("expected stripped logo path %q still present", removed)
		}
	}
}
