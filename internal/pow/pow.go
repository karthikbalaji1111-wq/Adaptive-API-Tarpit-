// Package pow is the proof-of-work puzzle behind session challenges: find
// a nonce so that SHA-256 of the challenge, a colon and the nonce starts
// with a given number of zero bits. The proxy's session.js solves the
// same puzzle in the browser.
package pow

import (
	"crypto/sha256"
	"math/bits"
	"strconv"
)

// LeadingZeroBits counts the zero bits at the start of the hash.
func LeadingZeroBits(challenge, nonce string) int {
	sum := sha256.Sum256([]byte(challenge + ":" + nonce))
	n := 0
	for _, b := range sum {
		if b != 0 {
			return n + bits.LeadingZeros8(b)
		}
		n += 8
	}
	return n
}

// Solve finds a nonce for challenge, trying base 36 counters in order as
// session.js does. It takes about 2^bits tries.
func Solve(challenge string, bits int) string {
	for n := uint64(0); ; n++ {
		nonce := strconv.FormatUint(n, 36)
		if LeadingZeroBits(challenge, nonce) >= bits {
			return nonce
		}
	}
}
