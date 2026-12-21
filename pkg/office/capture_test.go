package office

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestCaptureURL_SmokePNG(t *testing.T) {
	if _, err := FindBrowserBinary(""); err != nil {
		t.Skipf("no local browser binary: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><body style="margin:0;padding:40px;font-family:sans-serif;background:#f8fafc;"><h1>LanOffice Capture Test</h1><p>Timeline visual smoke check.</p></body></html>`))
	}))
	defer srv.Close()

	outPath := filepath.Join(t.TempDir(), "preview.png")
	res, err := CaptureURL(context.Background(), CaptureOptions{
		URL:      srv.URL,
		OutPath:  outPath,
		Width:    960,
		Height:   600,
		FullPage: true,
		WaitMs:   300,
	})
	if err != nil {
		t.Fatalf("CaptureURL failed: %v", err)
	}
	data, err := os.ReadFile(res.OutPath)
	if err != nil {
		t.Fatalf("read captured png: %v", err)
	}
	if len(data) < 8 || string(data[:8]) != "\x89PNG\r\n\x1a\n" {
		t.Fatalf("expected valid PNG header, got %d bytes", len(data))
	}
}
