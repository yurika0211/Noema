// Package web 是灯織的最小 Web 样品。它由 noema -listen 提供，不另起服务。
package web

import (
	"embed"
	"io/fs"
	"net/http"
)

//go:embed tokens.css index.html app.js trace.html trace.js inspector.html inspector.js activity.html activity.js decisions.html decisions.js approval.html approval.js calls.html calls.js avatar.js
var files embed.FS

func Handler() http.Handler {
	sub, err := fs.Sub(files, ".")
	if err != nil {
		return http.NotFoundHandler()
	}
	filesHandler := http.FileServer(http.FS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; connect-src 'self' ws: wss:; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		switch r.URL.Path {
		case "/trace", "/inspector", "/activity", "/decisions", "/approval", "/calls":
			r.URL.Path += ".html"
		}
		filesHandler.ServeHTTP(w, r)
	})
}
