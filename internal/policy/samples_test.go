package policy

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/fingerprint"
)

// TestSamplePolicies checks that every policy shipped in deploy/policies
// parses and compiles, so a broken sample never reaches a user.
func TestSamplePolicies(t *testing.T) {
	files, err := filepath.Glob("../../deploy/policies/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no sample policies found: %v", err)
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		p, err := Parse(raw)
		if err != nil {
			t.Errorf("%s: %v", f, err)
			continue
		}
		if _, err := Compile(p); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
}

// A person behind a company proxy or antivirus that redoes TLS sends a
// handshake that is not their browser's, and nothing else is wrong. The
// shipped policies must not feed them fake data, while a script with a
// wrong handshake and a missing header is still fooled.
func TestSamplesSparePeopleBehindTLSInspection(t *testing.T) {
	files, _ := filepath.Glob("../../deploy/policies/*.json")
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		p, err := Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		e, err := Compile(p)
		if err != nil {
			t.Fatal(err)
		}
		person := browserRequest()
		person.HasSession = true
		person.Header.Set("Accept-Language", "en-GB,en;q=0.9")
		for _, flags := range []fingerprint.Flags{fingerprint.FlagTLSMismatch, fingerprint.FlagH2Mismatch} {
			person.Contradictions = flags
			if d := e.Evaluate(person); d.Action == ActionDeceive || d.Action == ActionBlock {
				t.Errorf("%s: a person with only %v gets %s from rule %q", filepath.Base(f), flags.Names(), d.Action, d.RuleID)
			}
		}
		script := browserRequest()
		script.HasSession = true
		script.Contradictions = fingerprint.FlagTLSMismatch | fingerprint.FlagNoClientHints
		if d := e.Evaluate(script); d.Action != ActionDeceive {
			t.Errorf("%s: a wrong handshake with no client hints gets %s, want deceive", filepath.Base(f), d.Action)
		}
	}
}
