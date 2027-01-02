package middleware

import "net/http"

var _ http.Flusher = (*CustomWriter)(nil)

// Flush is a no-op: CustomWriter buffers the whole response until Send, so
// there is nothing to flush early, and flushing the wrapped writer would send
// the headers before Cache-Status is set. Without it, http.ResponseController
// returns ErrNotSupported to handlers that flush (FrankenPHP logs a warning on
// every PHP flush() behind the cache). Caddy's buffering ResponseRecorder does the same.
func (r *CustomWriter) Flush() {}
