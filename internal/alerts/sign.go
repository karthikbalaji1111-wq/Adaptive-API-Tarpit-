// Package alerts tells people about bots as they are found, by posting
// signed JSON to webhooks each tenant sets up.
package alerts

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// SignatureHeader carries the signature on every delivery.
const SignatureHeader = "Tarpit-Signature"

// DefaultTolerance is how old a signed delivery may be before Verify
// turns it down. It stops a captured request being replayed later.
const DefaultTolerance = 5 * time.Minute

// Sign returns the signature header value for body sent at t. The time is
// part of what is signed, so it cannot be changed without the secret.
// Each extra secret adds another v1 value, so while a secret is being
// replaced, receivers holding either one can check the delivery.
func Sign(secret []byte, t time.Time, body []byte, extra ...[]byte) string {
	ts := strconv.FormatInt(t.Unix(), 10)
	var b strings.Builder
	b.WriteString("t=" + ts)
	for _, s := range append([][]byte{secret}, extra...) {
		b.WriteString(",v1=")
		b.WriteString(hex.EncodeToString(mac(s, ts, body)))
	}
	return b.String()
}

func mac(secret []byte, ts string, body []byte) []byte {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(ts))
	m.Write([]byte{'.'})
	m.Write(body)
	return m.Sum(nil)
}

// Errors from Verify.
var (
	ErrBadSignature = errors.New("alerts: signature does not match")
	ErrExpired      = errors.New("alerts: signature is too old")
)

// Verify checks a signature header made by Sign. Receivers can use it as
// is. Several v1 values are allowed, so a sender can sign with an old and
// a new secret while the secret is being changed.
func Verify(secret []byte, header string, body []byte, now time.Time, tolerance time.Duration) error {
	var ts string
	var sigs [][]byte
	for part := range strings.SplitSeq(header, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		switch k {
		case "t":
			ts = v
		case "v1":
			if b, err := hex.DecodeString(v); err == nil {
				sigs = append(sigs, b)
			}
		}
	}
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || len(sigs) == 0 {
		return fmt.Errorf("%w: header is malformed", ErrBadSignature)
	}
	want := mac(secret, ts, body)
	match := false
	for _, s := range sigs {
		if hmac.Equal(s, want) {
			match = true
		}
	}
	if !match {
		return ErrBadSignature
	}
	if tolerance > 0 {
		age := now.Sub(time.Unix(sec, 0))
		if age > tolerance || age < -tolerance {
			return ErrExpired
		}
	}
	return nil
}
