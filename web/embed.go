// Package web holds the dashboard, a single page app built with Vite into
// dist/app and compiled into the control plane binary.
package web

import (
	"bytes"
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"
)

//go:embed all:dist
var dist embed.FS

// placeholder is served when the binary was built without the dashboard.
const placeholder = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Tarpit</title></head>
<body><p>The dashboard was not built into this binary. Run make dashboard before
go build, or use the container image, which includes it. The API is at /v1/.</p></body>
</html>
`

// Handler serves the dashboard. Paths that are not files get index.html,
// so the app's own routes work on reload and as shared links.
func Handler() http.Handler {
	root, err := fs.Sub(dist, "dist/app")
	if err != nil {
		panic(err)
	}
	if _, err := fs.Stat(root, "index.html"); err != nil {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(placeholder))
		})
	}
	return spa(root)
}

func spa(root fs.FS) http.Handler {
	files := http.FileServerFS(root)
	index, err := fs.ReadFile(root, "index.html")
	if err != nil {
		panic(err)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if _, err := fs.Stat(root, name); err != nil || name == "" || name == "index.html" {
			// The app shell must never be cached, so new releases load at once.
			w.Header().Set("Cache-Control", "no-cache")
			http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(index))
			return
		}
		if strings.HasPrefix(name, "assets/") {
			// Vite puts a content hash in asset names, so they never change.
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		files.ServeHTTP(w, r)
	})
}
