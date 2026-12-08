package policy

import (
	"os"
	"path/filepath"
	"testing"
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
