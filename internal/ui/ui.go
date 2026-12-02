// SPDX-License-Identifier: AGPL-3.0-only

// Package ui serves the single-page web UI. Builds with the "embedui" tag
// embed internal/ui/dist (copied there from web/dist by `make web`); other
// builds serve a placeholder page.
package ui

import (
	"bytes"
	"html"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"
)

const placeholder = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Cairn</title></head>
<body><h1>Cairn is running</h1>
<p>This build does not include the web UI. Build it with <code>make web go</code>.</p></body></html>
`

// Brand is how the page names itself before its scripts run: the browser
// tab's title and the address of its icon ("" keeps the default icon).
type Brand struct {
	Title string
	Icon  string
}

// DefaultIcon is the address of the default tab icon in web/index.html
// (web/public/favicon.svg); a Brand's Icon takes its place.
const DefaultIcon = "/favicon.svg"

// Handler serves static files, and index.html for any other non-API path so
// the client-side router can handle it (history mode). brand, which may be
// nil, gives the title and icon written into index.html, so that the tab
// shows the panel's own name from the start rather than after the page
// asked the API.
func Handler(brand func() Brand) http.Handler {
	fsys, ok := distFS()
	if !ok {
		return newHandler(nil, []byte(placeholder), brand)
	}
	index, err := fs.ReadFile(fsys, "index.html")
	if err != nil {
		return newHandler(nil, []byte(placeholder), brand)
	}
	return newHandler(fsys, index, brand)
}

// newHandler serves fsys (nil: no files) with index as the page for every
// other path.
func newHandler(fsys fs.FS, index []byte, brand func() Brand) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fsys != nil && r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		// Cleaning a rooted path removes every "..", and fs.ValidPath rejects
		// anything else unusual; the FS is the embedded build output anyway.
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if fsys != nil && name != "" && fs.ValidPath(name) {
			if st, err := fs.Stat(fsys, name); err == nil && !st.IsDir() {
				if strings.HasPrefix(name, "assets/") {
					// Vite puts content hashes in asset file names.
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				} else {
					w.Header().Set("Cache-Control", "no-cache")
				}
				http.ServeFileFS(w, r, fsys, name) //nolint:gosec // G703: name is cleaned and validated above.
				return
			}
		}
		page := index
		if brand != nil {
			page = Render(index, brand())
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(page))
	})
}

// Render writes b into the page: its title (HTML-escaped) between the first
// <title> and </title>, and its icon (when set) in place of the default
// icon's address. A page without those is returned unchanged.
func Render(page []byte, b Brand) []byte {
	out := page
	if b.Title != "" {
		if i := bytes.Index(out, []byte("<title>")); i >= 0 {
			start := i + len("<title>")
			if j := bytes.Index(out[start:], []byte("</title>")); j >= 0 {
				out = splice(out, start, start+j, html.EscapeString(b.Title))
			}
		}
	}
	if b.Icon != "" {
		old := []byte(`href="` + DefaultIcon + `"`)
		if i := bytes.Index(out, old); i >= 0 {
			out = splice(out, i, i+len(old), `href="`+html.EscapeString(b.Icon)+`"`)
		}
	}
	return out
}

// splice returns a copy of b with b[from:to] replaced by s.
func splice(b []byte, from, to int, s string) []byte {
	out := make([]byte, 0, len(b)-(to-from)+len(s))
	out = append(out, b[:from]...)
	out = append(out, s...)
	return append(out, b[to:]...)
}
