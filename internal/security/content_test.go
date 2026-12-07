package security

import "testing"

func TestIsActiveContentType(t *testing.T) {
	active := []string{
		"text/html",
		"text/html; charset=utf-8",
		"IMAGE/SVG+XML",
		"application/xhtml+xml",
		"application/atom+xml",
		"text/xml",
		"application/xml",
		"text/javascript",
		"application/javascript",
		"application/x-javascript",
		"application/ecmascript",
		"text/ecmascript",
		"text/xsl",
		"text/html; invalid==param",
	}
	for _, ct := range active {
		if !IsActiveContentType(ct) {
			t.Errorf("expected %q to be treated as active content", ct)
		}
	}

	safe := []string{
		"text/plain",
		"text/plain; charset=utf-8",
		"image/png",
		"image/jpeg",
		"application/pdf",
		"application/octet-stream",
		"video/mp4",
		"",
	}
	for _, ct := range safe {
		if IsActiveContentType(ct) {
			t.Errorf("expected %q not to be active content", ct)
		}
	}
}

func TestSanitizeHeaderFilename(t *testing.T) {
	got := SanitizeHeaderFilename("a\rb\nc\"d.txt")
	if got != "abc'd.txt" {
		t.Fatalf("SanitizeHeaderFilename=%q want %q", got, "abc'd.txt")
	}
	if got := SanitizeHeaderFilename("report-2026.pdf"); got != "report-2026.pdf" {
		t.Fatalf("unexpected change for clean filename: %q", got)
	}
}
