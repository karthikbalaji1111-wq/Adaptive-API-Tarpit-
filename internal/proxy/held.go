package proxy

import (
	"context"
	"io"
	"net/http"
	"strings"
)

// maxHeldBytes is the largest slowed down answer kept in memory. A tarpit
// that could send more than this in its time limit is not slow enough to
// be worth buffering, so it streams from the upstream instead.
const maxHeldBytes = 64 << 10

// heldResponse collects an upstream answer in memory, so the upstream
// connection and the copy buffer go back to their pools before the slow
// drip to the client starts. Without it, every held client also pins an
// upstream connection for the whole tarpit.
type heldResponse struct {
	header http.Header
	code   int
	body   []byte
	limit  int64
}

type heldKey struct{}

func newHeldResponse(limit int64) *heldResponse {
	return &heldResponse{header: make(http.Header), limit: limit}
}

func (h *heldResponse) Header() http.Header { return h.header }

func (h *heldResponse) WriteHeader(code int) {
	// 1xx answers are informational and not worth sending slowly.
	if code >= 200 && h.code == 0 {
		h.code = code
	}
}

func (h *heldResponse) Write(p []byte) (int, error) {
	if h.code == 0 {
		h.code = http.StatusOK
	}
	room := max(h.limit-int64(len(h.body)), 0)
	h.body = append(h.body, p[:min(int64(len(p)), room)]...)
	return len(p), nil
}

// Flush does nothing. The reverse proxy flushes as it copies, but nothing
// should reach the client until the drip starts.
func (h *heldResponse) Flush() {}

// replay sends the collected answer through w, which is the slow writer.
// When w gives up part way, the connection is dropped, as a stalled
// server would do, rather than ending the body cleanly.
func (h *heldResponse) replay(ctx context.Context, w http.ResponseWriter) {
	if h.code == 0 {
		// Nothing came back, for example because the client left.
		return
	}
	// Add rather than replace, as the reverse proxy does, so headers the
	// proxy set itself, such as its session cookie, are kept.
	dst := w.Header()
	for k, v := range h.header {
		dst[k] = append(dst[k], v...)
	}
	w.WriteHeader(h.code)
	if _, err := w.Write(h.body); err != nil && ctx.Value(http.ServerContextKey) != nil {
		panic(http.ErrAbortHandler)
	}
}

// cappedBody stops reading the upstream once the client could never
// receive more, and closes it so the rest is not downloaded for nothing.
type cappedBody struct {
	io.ReadCloser
	left   int64
	closed bool
}

func (c *cappedBody) Read(p []byte) (int, error) {
	if c.left <= 0 {
		_ = c.Close()
		return 0, io.EOF
	}
	if int64(len(p)) > c.left {
		p = p[:c.left]
	}
	n, err := c.ReadCloser.Read(p)
	c.left -= int64(n)
	return n, err
}

func (c *cappedBody) Close() error {
	if c.closed {
		return nil
	}
	c.closed = true
	return c.ReadCloser.Close()
}

// capHeldBody limits how much of the upstream body is read for a held
// response.
func capHeldBody(resp *http.Response) {
	if h, ok := resp.Request.Context().Value(heldKey{}).(*heldResponse); ok {
		resp.Body = &cappedBody{ReadCloser: resp.Body, left: h.limit}
	}
}

// isUpgrade reports whether the client asked to switch protocols, as a
// WebSocket does. Those connections cannot be collected in memory.
func isUpgrade(r *http.Request) bool {
	for _, v := range r.Header.Values("Connection") {
		for _, tok := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(tok), "upgrade") {
				return true
			}
		}
	}
	return false
}
