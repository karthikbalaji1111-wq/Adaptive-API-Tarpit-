package pow

import "testing"

func TestSolve(t *testing.T) {
	// session.js found the same nonce for this challenge, so the two
	// sides agree on the puzzle.
	const challenge = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA.BBBBBBBBBBBBBBBBBBBBBB"
	if got := Solve(challenge, 16); got != "j1p" {
		t.Fatalf("Solve = %q, want j1p", got)
	}
	if LeadingZeroBits(challenge, "j1p") < 16 {
		t.Fatal("solution does not hold")
	}
	if LeadingZeroBits(challenge, "0") >= 16 {
		t.Fatal("a random nonce should not pass")
	}
}
