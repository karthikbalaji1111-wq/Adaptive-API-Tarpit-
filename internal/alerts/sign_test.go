package alerts

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestSignAndVerify(t *testing.T) {
	secret := []byte("whsec_test")
	body := []byte(`{"type":"ping"}`)
	at := time.Unix(1_800_000_000, 0)
	h := Sign(secret, at, body)

	if err := Verify(secret, h, body, at.Add(time.Minute), DefaultTolerance); err != nil {
		t.Fatalf("fresh signature: %v", err)
	}
	if err := Verify([]byte("other"), h, body, at, DefaultTolerance); !errors.Is(err, ErrBadSignature) {
		t.Errorf("wrong secret: got %v", err)
	}
	if err := Verify(secret, h, []byte(`{"type":"pong"}`), at, DefaultTolerance); !errors.Is(err, ErrBadSignature) {
		t.Errorf("changed body: got %v", err)
	}
	if err := Verify(secret, h, body, at.Add(10*time.Minute), DefaultTolerance); !errors.Is(err, ErrExpired) {
		t.Errorf("old signature: got %v", err)
	}
	if err := Verify(secret, h, body, at.Add(time.Hour), 0); err != nil {
		t.Errorf("no tolerance should skip the age check: %v", err)
	}
}

func TestVerifyAcceptsAnyListedSignature(t *testing.T) {
	body := []byte("x")
	at := time.Unix(1_800_000_000, 0)
	h := Sign([]byte("new"), at, body, []byte("old"))
	if strings.Count(h, "v1=") != 2 {
		t.Fatalf("header %q should carry two signatures", h)
	}
	for _, s := range []string{"old", "new"} {
		if err := Verify([]byte(s), h, body, at, DefaultTolerance); err != nil {
			t.Errorf("secret %s: %v", s, err)
		}
	}
	if err := Verify([]byte("other"), h, body, at, DefaultTolerance); !errors.Is(err, ErrBadSignature) {
		t.Errorf("an unlisted secret got %v", err)
	}
}

func TestVerifyRejectsMalformedHeaders(t *testing.T) {
	for _, h := range []string{"", "t=abc,v1=00", "t=1800000000", "v1=zz", "garbage"} {
		if err := Verify([]byte("s"), h, nil, time.Unix(1_800_000_000, 0), 0); !errors.Is(err, ErrBadSignature) {
			t.Errorf("%q: got %v", h, err)
		}
	}
}

// FuzzVerify checks that no header makes Verify panic, that it accepts
// whatever Sign makes, and that a changed body is turned down.
func FuzzVerify(f *testing.F) {
	now := time.Unix(1_800_000_000, 0)
	f.Add([]byte("whsec_test"), "t=1800000000,v1=00", []byte(`{"type":"ping"}`))
	f.Add([]byte("k"), "t=,v1=,v1=zz,,=", []byte(""))
	f.Add([]byte(""), "v1=abcd, t = 1", []byte("x"))
	f.Fuzz(func(t *testing.T, secret []byte, header string, body []byte) {
		_ = Verify(secret, header, body, now, DefaultTolerance)
		sig := Sign(secret, now, body)
		if err := Verify(secret, sig, body, now, DefaultTolerance); err != nil {
			t.Fatalf("Verify turned down its own signature: %v", err)
		}
		if err := Verify(secret, sig, append(body, 'x'), now, DefaultTolerance); !errors.Is(err, ErrBadSignature) {
			t.Fatalf("a changed body got %v", err)
		}
	})
}
