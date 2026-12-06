package proxy

import "net/http"

// statusRecorder remembers the status code and body size of a response
// so they can go into the request's event.
type statusRecorder struct {
	http.ResponseWriter
	code  int
	bytes int64
}

func (r *statusRecorder) WriteHeader(code int) {
	if r.code == 0 {
		r.code = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.code == 0 {
		r.code = http.StatusOK
	}
	n, err := r.ResponseWriter.Write(b)
	r.bytes += int64(n)
	return n, err
}

// status returns the code that was sent. A handler that wrote nothing at
// all, for example because the client went away, is reported as 499, the
// usual code for a client that closed the connection.
func (r *statusRecorder) status() int {
	if r.code == 0 {
		return 499
	}
	return r.code
}

// Unwrap lets http.ResponseController reach the real writer for flushing.
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }
