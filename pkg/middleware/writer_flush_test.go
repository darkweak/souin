package middleware

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCustomWriterFlushIsSupportedAndBuffers(t *testing.T) {
	rec := httptest.NewRecorder()
	rq := httptest.NewRequest(http.MethodGet, "/", nil)
	w := NewCustomWriter(rq, rec, new(bytes.Buffer))

	_, _ = w.Write([]byte("first,"))
	if err := http.NewResponseController(w).Flush(); err != nil {
		t.Fatalf("Flush through http.ResponseController = %v, want nil", err)
	}
	if rec.Flushed || rec.Body.Len() != 0 {
		t.Fatalf("Flush reached the wrapped writer (flushed %v, body %q); it must stay buffered until Send", rec.Flushed, rec.Body.String())
	}
	_, _ = w.Write([]byte("second"))

	if _, err := w.Send(); err != nil {
		t.Fatal(err)
	}
	if got := rec.Body.String(); got != "first,second" {
		t.Fatalf("body after Send = %q, want %q", got, "first,second")
	}
}
