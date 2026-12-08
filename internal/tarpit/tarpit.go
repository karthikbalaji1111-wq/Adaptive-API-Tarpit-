// Package tarpit slows responses down on purpose.
//
// A scraper's whole business is speed. Blocking it outright tells it to
// switch IP and try again, but a response that arrives at a crawl wastes
// its time and connections while looking like an overloaded server.
//
// Holding connections open costs the proxy memory too, so every tarpitted
// request takes a slot from a fixed size pool, and has a hard time limit.
package tarpit

import (
	"context"
	"errors"
	"net/http"
	"time"
)

// ErrTimeUp is returned by Writer once the response has used up its time.
// The reverse proxy reacts to the failed write by dropping the connection.
var ErrTimeUp = errors.New("tarpit: time limit reached")

// Pool caps how many responses can be tarpitted at the same time.
type Pool struct {
	slots chan struct{}
}

// NewPool returns a pool with room for size concurrent responses.
func NewPool(size int) *Pool {
	return &Pool{slots: make(chan struct{}, max(size, 1))}
}

// TryAcquire takes a slot without waiting. When the pool is full it
// returns false, and the caller should answer quickly some other way.
func (p *Pool) TryAcquire() (release func(), ok bool) {
	select {
	case p.slots <- struct{}{}:
		return func() { <-p.slots }, true
	default:
		return nil, false
	}
}

// InUse reports how many slots are taken.
func (p *Pool) InUse() int { return len(p.slots) }

// Cap returns how many responses can be slowed down at once.
func (p *Pool) Cap() int { return cap(p.slots) }

// Sleep waits for d, or returns early with the context's error.
func Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// tick is how often the Writer sends the next piece of the body. Small
// pieces sent often look like a slow network rather than a pause.
const tick = 100 * time.Millisecond

// Writer wraps a ResponseWriter and sends the body at a fixed rate.
type Writer struct {
	http.ResponseWriter
	ctx      context.Context
	chunk    int
	deadline time.Time
	sleep    func(context.Context, time.Duration) error
	now      func() time.Time
}

// NewWriter returns a Writer that sends at most bytesPerSecond and gives
// up at deadline. A rate of zero sends at full speed.
func NewWriter(ctx context.Context, w http.ResponseWriter, bytesPerSecond int, deadline time.Time) *Writer {
	return &Writer{
		ResponseWriter: w,
		ctx:            ctx,
		chunk:          chunkSize(bytesPerSecond),
		deadline:       deadline,
		sleep:          Sleep,
		now:            time.Now,
	}
}

// chunkSize is how many bytes go out on each tick. Zero means no limit.
func chunkSize(bytesPerSecond int) int {
	if bytesPerSecond <= 0 {
		return 0
	}
	return max(bytesPerSecond*int(tick)/int(time.Second), 1)
}

// MaxBytes is the most a Writer at this rate can send within d. Anything
// past it would never reach the client, so callers may drop it. It
// returns -1 when the rate is unlimited.
func MaxBytes(bytesPerSecond int, d time.Duration) int64 {
	chunk := chunkSize(bytesPerSecond)
	if chunk == 0 {
		return -1
	}
	// One piece goes out at once, then one more after every tick.
	return int64(chunk) * (int64(max(d, 0)/tick) + 1)
}

// Write sends p one small piece at a time, flushing after each piece so
// the client really receives it slowly instead of all at the end.
func (w *Writer) Write(p []byte) (int, error) {
	if w.chunk == 0 {
		if w.now().After(w.deadline) {
			return 0, ErrTimeUp
		}
		return w.ResponseWriter.Write(p)
	}

	rc := http.NewResponseController(w.ResponseWriter)
	written := 0
	for written < len(p) {
		if w.now().After(w.deadline) {
			return written, ErrTimeUp
		}
		end := min(written+w.chunk, len(p))
		n, err := w.ResponseWriter.Write(p[written:end])
		written += n
		if err != nil {
			return written, err
		}
		_ = rc.Flush()
		if written < len(p) {
			if err := w.sleep(w.ctx, tick); err != nil {
				return written, err
			}
		}
	}
	return written, nil
}

// Unwrap lets http.ResponseController reach the real writer, which the
// reverse proxy uses to flush.
func (w *Writer) Unwrap() http.ResponseWriter { return w.ResponseWriter }
