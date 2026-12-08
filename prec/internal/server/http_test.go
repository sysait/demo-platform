package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sysait/demo-platform/prec/internal/pdflogo"
)

func buildSamplePDF(t *testing.T) []byte {
	t.Helper()
	img := "\xFF\x00\x00"
	p1 := "q 140 0 0 40 40 770 cm /Logo Do Q\nBT /F1 12 Tf 40 650 Td (Dokument testowy PREC) Tj ET\n"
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
	offsets := make([]int, len(objs)+1)
	for _, o := range objs {
		offsets[o.id] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", o.id, o.body)
	}
	xref := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for i := 1; i <= len(objs); i++ {
		fmt.Fprintf(&buf, "%010d 00000 n \n", offsets[i])
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xref)
	return buf.Bytes()
}

func TestStripLogosMultipartAndHealth(t *testing.T) {
	var auditBuf bytes.Buffer
	h := &Handler{
		MaxUploadBytes: 10 << 20,
		AuditOut:       &auditBuf,
	}
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()

	healthResp, err := http.Get(srv.URL + "/health")
	if err != nil {
		t.Fatalf("GET /health failed: %v", err)
	}
	defer healthResp.Body.Close()
	if healthResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on /health, got %d", healthResp.StatusCode)
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", "faktura.pdf")
	if err != nil {
		t.Fatalf("CreateFormFile failed: %v", err)
	}
	if _, err := fw.Write(buildSamplePDF(t)); err != nil {
		t.Fatalf("write pdf failed: %v", err)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart writer: %v", err)
	}

	req, err := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/pdf/strip-logos", &body)
	if err != nil {
		t.Fatalf("NewRequest failed: %v", err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /api/v1/pdf/strip-logos failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", resp.StatusCode)
	}
	if got := resp.Header.Get("X-Logos-Removed"); got != "1" {
		t.Fatalf("expected X-Logos-Removed=1, got %q", got)
	}

	cleaned, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response pdf: %v", err)
	}
	report, err := pdflogo.InspectBytes(context.Background(), cleaned)
	if err != nil {
		t.Fatalf("InspectBytes on HTTP output failed: %v", err)
	}
	if report.LogosDetected != 0 {
		t.Fatalf("expected 0 remaining logos, got %+v", report)
	}

	var auditEntry map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(auditBuf.Bytes()), &auditEntry); err != nil {
		t.Fatalf("invalid audit JSON line %q: %v", auditBuf.String(), err)
	}
	if auditEntry["audit_action"] != "pdf.logos_stripped" {
		t.Fatalf("unexpected audit_action: %v", auditEntry["audit_action"])
	}
}

func TestStripLogosRejectsNonPDF(t *testing.T) {
	h := &Handler{MaxUploadBytes: 1 << 20}
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/api/v1/pdf/strip-logos", "application/pdf", bytes.NewBufferString("not a pdf"))
	if err != nil {
		t.Fatalf("POST failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 Unsupported Media Type, got %d", resp.StatusCode)
	}
}
