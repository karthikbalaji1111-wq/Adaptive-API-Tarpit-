package tarpit

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPool(t *testing.T) {
	p := NewPool(2)
	r1, ok1 := p.TryAcquire()
	_, ok2 := p.TryAcquire()
	_, ok3 := p.TryAcquire()
	if !ok1 || !ok2 || ok3 {
		t.Fatalf("got %v %v %v, want true true false", ok1, ok2, ok3)
	}
	if p.InUse() != 2 {
		t.Fatalf("in use = %d", p.InUse())
	}
	r1()
	if _, ok := p.TryAcquire(); !ok {
		t.Fatal("released slot should be free again")
	}
}

// fakeClock lets the drip run instantly while still counting time.
type fakeClock struct{ now time.Time }

func (c *fakeClock) sleep(_ context.Context, d time.Duration) error {
	c.now = c.now.Add(d)
	return nil
}

func newTestWriter(rate int, limit time.Duration) (*Writer, *httptest.ResponseRecorder, *fakeClock) {
	rec := httptest.NewRecorder()
	clock := &fakeClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	w := NewWriter(context.Background(), rec, rate, clock.now.Add(limit))
	w.sleep = clock.sleep
	w.now = func() time.Time { return clock.now }
	return w, rec, clock
}

func TestWriterDripsAtRate(t *testing.T) {
	// 100 bytes per second means 10 bytes every tick.
	w, rec, clock := newTestWriter(100, time.Minute)
	start := clock.now
	body := strings.Repeat("x", 250)

	n, err := w.Write([]byte(body))
	if err != nil || n != 250 || rec.Body.String() != body {
		t.Fatalf("n=%d err=%v", n, err)
	}
	// 25 chunks need 24 pauses between them.
	if got := clock.now.Sub(start); got != 24*tick {
		t.Fatalf("took %v, want %v", got, 24*tick)
	}
	if !rec.Flushed {
		t.Fatal("writer should flush after each piece")
	}
}

func TestWriterStopsAtDeadline(t *testing.T) {
	w, rec, _ := newTestWriter(100, time.Second)
	n, err := w.Write([]byte(strings.Repeat("x", 1000)))
	if !errors.Is(err, ErrTimeUp) {
		t.Fatalf("err = %v", err)
	}
	// About one second of data at 100 bytes per second.
	if n < 100 || n > 120 || rec.Body.Len() != n {
		t.Fatalf("wrote %d bytes", n)
	}
}

func TestWriterFullSpeedStillHonoursDeadline(t *testing.T) {
	w, rec, clock := newTestWriter(0, time.Second)
	if _, err := w.Write([]byte("hello")); err != nil || rec.Body.String() != "hello" {
		t.Fatalf("err=%v body=%q", err, rec.Body.String())
	}
	clock.now = clock.now.Add(2 * time.Second)
	if _, err := w.Write([]byte("late")); !errors.Is(err, ErrTimeUp) {
		t.Fatalf("err = %v", err)
	}
}

func TestWriterStopsWhenClientLeaves(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	rec := httptest.NewRecorder()
	w := NewWriter(ctx, rec, 20, time.Now().Add(time.Minute))
	cancel()
	if _, err := w.Write([]byte(strings.Repeat("x", 100))); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestSleep(t *testing.T) {
	if err := Sleep(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Sleep(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestMaxBytesCoversWhatTheWriterSends(t *testing.T) {
	for _, tc := range []struct {
		rate  int
		limit time.Duration
	}{
		{64, 60 * time.Second},
		{256, 45 * time.Second},
		{5, 3 * time.Second}, // below one byte per tick
		{2000, 250 * time.Millisecond},
	} {
		w, rec, _ := newTestWriter(tc.rate, tc.limit)
		_, _ = w.Write([]byte(strings.Repeat("x", 1<<20)))
		if got, max := int64(rec.Body.Len()), MaxBytes(tc.rate, tc.limit); got > max {
			t.Errorf("rate %d for %v: sent %d bytes, MaxBytes says %d", tc.rate, tc.limit, got, max)
		}
	}
	if MaxBytes(0, time.Minute) != -1 {
		t.Error("an unlimited rate should have no byte limit")
	}
}
