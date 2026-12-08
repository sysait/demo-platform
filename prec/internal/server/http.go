package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sysait/demo-platform/prec/internal/pdflogo"
)

const defaultMaxUploadBytes = 50 << 20 // 50 MiB

// Handler serves the PDF upload UI and logo-stripping API.
type Handler struct {
	MaxUploadBytes int64
	AuditOut       io.Writer
}

// NewHandler constructs a Handler with safe defaults.
func NewHandler() *Handler {
	return &Handler{
		MaxUploadBytes: defaultMaxUploadBytes,
		AuditOut:       os.Stdout,
	}
}

// Routes registers HTTP handlers on a ServeMux.
func (h *Handler) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", h.handleHealth)
	mux.HandleFunc("GET /", h.handleIndex)
	mux.HandleFunc("POST /api/v1/pdf/strip-logos", h.handleStripLogos)
	return mux
}

func (h *Handler) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{
		"status":  "ok",
		"service": "prec",
	})
}

func (h *Handler) handleIndex(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, indexHTML)
}

func (h *Handler) handleStripLogos(w http.ResponseWriter, r *http.Request) {
	maxBytes := h.MaxUploadBytes
	if maxBytes <= 0 {
		maxBytes = defaultMaxUploadBytes
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)

	pdfBytes, filename, err := extractPDFPayload(r, maxBytes)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if !bytes.HasPrefix(bytes.TrimLeft(pdfBytes, " \t\r\n"), []byte("%PDF-")) {
		writeJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "uploaded file is not a valid PDF"})
		return
	}

	cleaned, report, err := pdflogo.ProcessBytes(r.Context(), pdfBytes)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": fmt.Sprintf("failed to process PDF: %v", err)})
		return
	}

	h.emitAuditLog(filename, report)

	if strings.EqualFold(r.URL.Query().Get("format"), "json") {
		writeJSON(w, http.StatusOK, report)
		return
	}

	outName := cleanFilename(filename)
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, outName))
	w.Header().Set("X-Logos-Detected", strconv.Itoa(report.LogosDetected))
	w.Header().Set("X-Logos-Removed", strconv.Itoa(report.LogosRemoved))
	w.Header().Set("X-Pages-Processed", strconv.Itoa(report.PagesProcessed))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(cleaned)
}

func extractPDFPayload(r *http.Request, maxBytes int64) ([]byte, string, error) {
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.HasPrefix(ct, "multipart/form-data") {
		if err := r.ParseMultipartForm(maxBytes); err != nil {
			return nil, "", fmt.Errorf("invalid multipart upload: %w", err)
		}
		file, hdr, err := r.FormFile("file")
		if err != nil {
			return nil, "", fmt.Errorf("missing multipart field 'file': %w", err)
		}
		defer file.Close()
		data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
		if err != nil {
			return nil, "", fmt.Errorf("read uploaded file: %w", err)
		}
		if int64(len(data)) > maxBytes {
			return nil, "", fmt.Errorf("file exceeds max upload size (%d bytes)", maxBytes)
		}
		return data, filepath.Base(hdr.Filename), nil
	}

	data, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("read request body: %w", err)
	}
	if int64(len(data)) > maxBytes {
		return nil, "", fmt.Errorf("body exceeds max upload size (%d bytes)", maxBytes)
	}
	if len(data) == 0 {
		return nil, "", fmt.Errorf("empty PDF payload")
	}
	return data, "document.pdf", nil
}

func cleanFilename(name string) string {
	base := filepath.Base(strings.TrimSpace(name))
	if base == "" || base == "." || base == "/" {
		return "document-clean.pdf"
	}
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	stem = strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			return r
		}
		return '_'
	}, stem)
	if stem == "" {
		stem = "document"
	}
	return stem + "-clean.pdf"
}

func (h *Handler) emitAuditLog(filename string, report *pdflogo.Report) {
	out := h.AuditOut
	if out == nil {
		return
	}
	entry := map[string]any{
		"timestamp":       time.Now().UTC().Format(time.RFC3339),
		"audit":           true,
		"level":           "info",
		"audit_category":  "app",
		"audit_action":    "pdf.logos_stripped",
		"resource_type":   "pdf_document",
		"resource_name":   filename,
		"pages_processed": report.PagesProcessed,
		"logos_detected":  report.LogosDetected,
		"logos_removed":   report.LogosRemoved,
		"message":         fmt.Sprintf("stripped %d logo(s) across %d page(s)", report.LogosRemoved, report.PagesProcessed),
	}
	b, err := json.Marshal(entry)
	if err != nil {
		return
	}
	_, _ = out.Write(append(b, '\n'))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

const indexHTML = `<!doctype html>
<html lang="pl">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width,initial-scale=1">
  <title>PREC - Usuwanie logotypow z PDF</title>
  <style>
    :root { color-scheme: dark; --bg: #0b1020; --card: #121a2f; --border: #253256; --accent: #38bdf8; --text: #e2e8f0; --muted: #94a3b8; }
    * { box-sizing: border-box; font-family: system-ui, -apple-system, sans-serif; }
    body { margin: 0; min-height: 100vh; display: grid; place-items: center; background: var(--bg); color: var(--text); padding: 24px; }
    main { width: 100%; max-width: 520px; background: var(--card); border: 1px solid var(--border); border-radius: 14px; padding: 28px; }
    h1 { margin: 0 0 8px; font-size: 20px; }
    p { margin: 0 0 20px; color: var(--muted); font-size: 14px; line-height: 1.5; }
    .drop { display: block; border: 1.5px dashed var(--border); border-radius: 10px; padding: 22px; text-align: center; cursor: pointer; margin-bottom: 16px; }
    .drop:hover { border-color: var(--accent); }
    input[type=file] { width: 100%; color: var(--muted); }
    button { width: 100%; padding: 12px 16px; border: 0; border-radius: 10px; background: var(--accent); color: #06121f; font-weight: 700; cursor: pointer; }
    button:disabled { opacity: 0.5; cursor: wait; }
    #status { margin-top: 14px; font-size: 13px; color: var(--muted); min-height: 20px; }
  </style>
</head>
<body>
  <main>
    <h1>PREC - PDF Logo Remover</h1>
    <p>Wgraj dokument PDF. System automatycznie wykryje logotypy i zwroci oczyszczony plik bez zmiany pozostalej tresci.</p>
    <form id="uploadForm">
      <label class="drop">
        <input id="pdfFile" name="file" type="file" accept="application/pdf,.pdf" required>
      </label>
      <button id="submitBtn" type="submit">Wykryj i usun logotypy</button>
    </form>
    <div id="status"></div>
  </main>
  <script>
    const form = document.getElementById('uploadForm');
    const fileInput = document.getElementById('pdfFile');
    const btn = document.getElementById('submitBtn');
    const status = document.getElementById('status');
    form.addEventListener('submit', async (e) => {
      e.preventDefault();
      const file = fileInput.files[0];
      if (!file) return;
      btn.disabled = true;
      status.textContent = 'Przetwarzanie PDF...';
      try {
        const fd = new FormData();
        fd.append('file', file);
        const res = await fetch('/api/v1/pdf/strip-logos', { method: 'POST', body: fd });
        if (!res.ok) {
          const err = await res.json().catch(() => ({ error: res.statusText }));
          throw new Error(err.error || 'Blad przetwarzania');
        }
        const removed = res.headers.get('X-Logos-Removed') || '0';
        const pages = res.headers.get('X-Pages-Processed') || '0';
        const blob = await res.blob();
        const url = URL.createObjectURL(blob);
        const a = document.createElement('a');
        a.href = url;
        a.download = file.name.replace(/\.pdf$/i, '') + '-clean.pdf';
        a.click();
        URL.revokeObjectURL(url);
        status.textContent = 'Gotowe: usunieto ' + removed + ' logotyp(ow) na ' + pages + ' stronach.';
      } catch (err) {
        status.textContent = 'Blad: ' + err.message;
      } finally {
        btn.disabled = false;
      }
    });
  </script>
</body>
</html>
`
