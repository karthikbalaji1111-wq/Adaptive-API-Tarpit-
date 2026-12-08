package controlplane

import (
	"bufio"
	"bytes"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestOpenAPICoversEveryRoute keeps openapi.yaml in step with the routes
// registered in api.go, in both directions.
func TestOpenAPICoversEveryRoute(t *testing.T) {
	src, err := os.ReadFile("api.go")
	if err != nil {
		t.Fatal(err)
	}
	route := regexp.MustCompile(`mux\.Handle(?:Func)?\("([A-Z]+) (/v1/[^"]+)"`)
	var code []string
	for _, m := range route.FindAllStringSubmatch(string(src), -1) {
		code = append(code, m[1]+" "+m[2])
	}
	if len(code) < 30 {
		t.Fatalf("found only %d routes in api.go; has the registration style changed?", len(code))
	}

	path := regexp.MustCompile(`^  (/v1/\S+):$`)
	method := regexp.MustCompile(`^    (get|post|put|patch|delete):$`)
	var spec []string
	cur := ""
	sc := bufio.NewScanner(bytes.NewReader(openAPI))
	for sc.Scan() {
		line := sc.Text()
		if m := path.FindStringSubmatch(line); m != nil {
			cur = m[1]
			continue
		}
		if m := method.FindStringSubmatch(line); m != nil && cur != "" {
			spec = append(spec, strings.ToUpper(m[1])+" "+cur)
		}
		if line != "" && !strings.HasPrefix(line, " ") {
			cur = ""
		}
	}

	slices.Sort(code)
	slices.Sort(spec)
	for _, r := range code {
		if !slices.Contains(spec, r) {
			t.Errorf("%s is served but not in openapi.yaml", r)
		}
	}
	for _, r := range spec {
		if !slices.Contains(code, r) {
			t.Errorf("%s is in openapi.yaml but not served", r)
		}
	}
}
