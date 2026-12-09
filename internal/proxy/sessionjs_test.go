package proxy

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/pow"
)

// TestSessionScriptSolvesLikeGo runs session.js under Node, when it is
// installed, and checks it finds the same nonce as the Go solver and then
// lets the process exit, so nothing it opens keeps running after it is done.
func TestSessionScriptSolvesLikeGo(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	script, err := filepath.Abs("session.js")
	if err != nil {
		t.Fatal(err)
	}
	const challenge = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA.BBBBBBBBBBBBBBBBBBBBBB"
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	code := `require(process.argv[1]).solve(process.argv[2], 16).then(n => console.log(n))`
	out, err := exec.CommandContext(ctx, node, "-e", code, script, challenge).CombinedOutput()
	if ctx.Err() != nil {
		t.Fatal("node did not exit after solving")
	}
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	if got, want := strings.TrimSpace(string(out)), pow.Solve(challenge, 16); got != want {
		t.Fatalf("session.js found %q, Go found %q", got, want)
	}
}
