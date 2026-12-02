// SPDX-License-Identifier: AGPL-3.0-only

package ui

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

const page = `<!doctype html>
<html lang="en">
  <head>
    <title>Cairn</title>
    <link rel="icon" href="/favicon.svg" />
    <script type="module" crossorigin src="/assets/index-abc.js"></script>
  </head>
  <body><div id="app"></div></body>
</html>
`

// The title is written HTML-escaped, so that no title can end the element
// or add markup; the icon's address replaces the default icon's.
func TestRender(t *testing.T) {
	for _, tc := range []struct {
		brand Brand
		title string
		icon  string
	}{
		{Brand{}, "<title>Cairn</title>", `href="/favicon.svg"`},
		{Brand{Title: "Web 01 · Prod"}, "<title>Web 01 · Prod</title>", `href="/favicon.svg"`},
		{Brand{Title: `</title><script>alert("x")</script>`}, "<title>&lt;/title&gt;&lt;script&gt;alert(&#34;x&#34;)&lt;/script&gt;</title>", ""},
		{Brand{Title: "A & B 'quoted'"}, "<title>A &amp; B &#39;quoted&#39;</title>", ""},
		{Brand{Title: "Panel", Icon: "/api/v1/branding/logo?v=0123456789abcdef"}, "<title>Panel</title>", `href="/api/v1/branding/logo?v=0123456789abcdef"`},
		{Brand{Icon: `x" onload="alert(1)`}, "<title>Cairn</title>", `href="x&#34; onload=&#34;alert(1)"`},
	} {
		got := string(Render([]byte(page), tc.brand))
		if !strings.Contains(got, tc.title) || tc.icon != "" && !strings.Contains(got, tc.icon) {
			t.Errorf("%+v:\n%s", tc.brand, got)
		}
		if strings.Count(got, "<script") != 1 || strings.Count(got, "<title>") != 1 || strings.Count(got, "</title>") != 1 {
			t.Errorf("%+v added markup:\n%s", tc.brand, got)
		}
		if !strings.Contains(got, `<script type="module" crossorigin src="/assets/index-abc.js"></script>`) {
			t.Errorf("%+v changed the rest of the page:\n%s", tc.brand, got)
		}
	}
	// A page without a title or the default icon stays as it is.
	other := []byte("<html><head></head></html>")
	if got := Render(other, Brand{Title: "x", Icon: "/y"}); string(got) != string(other) {
		t.Fatalf("changed %q", got)
	}
}

// The page that web/index.html builds into has what Render looks for.
func TestIndexHasTheBrandMarkers(t *testing.T) {
	src, err := os.ReadFile("../../web/index.html")
	if err != nil {
		t.Skip("web/index.html not available:", err)
	}
	s := string(src)
	if strings.Count(s, "<title>") != 1 || strings.Count(s, "</title>") != 1 || !strings.Contains(s, `href="`+DefaultIcon+`"`) {
		t.Fatalf("web/index.html has no <title> or default icon link:\n%s", s)
	}
}

// served is what the handler answered.
type served struct {
	status int
	header http.Header
	body   string
}

func get(t *testing.T, h http.Handler, path string) served {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return served{status: rec.Code, header: rec.Header(), body: rec.Body.String()}
}

// Every page of the web UI is index.html with the panel's tab title and
// icon as they are now; the files around it are served as they are.
func TestHandlerWritesTheBrandIntoThePage(t *testing.T) {
	fsys := fstest.MapFS{
		"index.html":          {Data: []byte(page)},
		"favicon.svg":         {Data: []byte("<svg/>")},
		"assets/index-abc.js": {Data: []byte("console.log(1)")},
	}
	brand := Brand{Title: "First"}
	h := newHandler(fsys, []byte(page), func() Brand { return brand })
	for _, p := range []string{"/", "/login", "/settings/panel"} {
		res := get(t, h, p)
		if res.status != 200 || !strings.Contains(res.body, "<title>First</title>") {
			t.Fatalf("%s: %d\n%s", p, res.status, res.body)
		}
		if ct, cc := res.header.Get("Content-Type"), res.header.Get("Cache-Control"); ct != "text/html; charset=utf-8" || cc != "no-cache" {
			t.Fatalf("%s: %q %q", p, ct, cc)
		}
	}
	brand = Brand{Title: "Second <b>", Icon: "/api/v1/branding/logo?v=1"}
	if res := get(t, h, "/"); !strings.Contains(res.body, "<title>Second &lt;b&gt;</title>") || !strings.Contains(res.body, `href="/api/v1/branding/logo?v=1"`) {
		t.Fatalf("not the current brand:\n%s", res.body)
	}
	if res := get(t, h, "/favicon.svg"); res.body != "<svg/>" || res.header.Get("Content-Type") != "image/svg+xml" {
		t.Fatalf("favicon: %q %q", res.header.Get("Content-Type"), res.body)
	}
	if res := get(t, h, "/assets/index-abc.js"); res.body != "console.log(1)" || !strings.Contains(res.header.Get("Cache-Control"), "immutable") {
		t.Fatalf("asset: %q %q", res.header.Get("Cache-Control"), res.body)
	}
	// index.html by its name leads to the page that carries the brand.
	if res := get(t, h, "/index.html"); res.status != http.StatusMovedPermanently {
		t.Fatalf("/index.html: %d", res.status)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST: %d", rec.Code)
	}
}

// Without the web UI in the build, the placeholder page carries the title.
func TestPlaceholderCarriesTheTitle(t *testing.T) {
	h := newHandler(nil, []byte(placeholder), func() Brand { return Brand{Title: "Mine"} })
	if res := get(t, h, "/anything"); !strings.Contains(res.body, "<title>Mine</title>") {
		t.Fatalf("placeholder:\n%s", res.body)
	}
	if res := get(t, newHandler(nil, []byte(placeholder), nil), "/"); !strings.Contains(res.body, "<title>Cairn</title>") {
		t.Fatalf("placeholder without a brand:\n%s", res.body)
	}
}
