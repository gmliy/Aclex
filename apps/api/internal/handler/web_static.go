package handler

import (
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/gmliy/aclex/apps/api/pkg/response"
)

// NewWebStaticHandler returns an http.Handler serving a pre-built Next.js
// static export (output: "export") directly from the Go API binary.
//   - Unknown /api/* routes always get a JSON 404 (never HTML).
//   - /_next/static/* assets are served with immutable 1-year caching.
//   - HTML pages are resolved via exact file, <path>.html, or <path>/index.html
//     with no-store cache headers and security headers.
func NewWebStaticHandler(staticDir string) http.Handler {
	cleanRoot := filepath.Clean(strings.TrimSpace(staticDir))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/api" {
			response.Error(w, http.StatusNotFound, response.CodeNotFound, "endpoint not found")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}

		reqPath := path.Clean("/" + r.URL.Path)
		if strings.Contains(reqPath, "..") {
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		// Security headers matching the former Next.js config.
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")

		resolveFile := func(rel string) (string, bool) {
			trimmed := strings.TrimPrefix(rel, "/")
			full := filepath.Join(cleanRoot, filepath.FromSlash(trimmed))
			// Guard against traversal outside cleanRoot.
			if full != cleanRoot && !strings.HasPrefix(full, cleanRoot+string(filepath.Separator)) {
				return "", false
			}
			info, err := os.Stat(full)
			if err != nil || info.IsDir() {
				return "", false
			}
			return full, true
		}

		var target string
		var ok bool
		if reqPath == "/" {
			target, ok = resolveFile("/index.html")
		} else {
			if target, ok = resolveFile(reqPath); !ok {
				if target, ok = resolveFile(reqPath + ".html"); !ok {
					target, ok = resolveFile(path.Join(reqPath, "index.html"))
				}
			}
		}

		if !ok {
			if notFound, has404 := resolveFile("/404.html"); has404 {
				w.Header().Set("Cache-Control", "no-store, must-revalidate")
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusNotFound)
				if r.Method == http.MethodGet {
					if data, err := os.ReadFile(notFound); err == nil {
						_, _ = w.Write(data)
					}
				}
				return
			}
			http.NotFound(w, r)
			return
		}

		if strings.HasPrefix(reqPath, "/_next/static/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else if strings.HasSuffix(strings.ToLower(target), ".html") {
			w.Header().Set("Cache-Control", "no-store, must-revalidate")
		} else {
			w.Header().Set("Cache-Control", "public, max-age=3600")
		}
		http.ServeFile(w, r, target)
	})
}
