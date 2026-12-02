// SPDX-License-Identifier: AGPL-3.0-only

package modules_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Kobayashi-classmate/Cairn/internal/modules/core"
)

// pngOf is a w×h PNG image.
func pngOf(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for x := range w {
		img.Set(x, 0, color.RGBA{R: 15, G: 118, B: 110, A: 255})
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func jpegOf(t *testing.T, w, h int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewGray(image.Rect(0, 0, w, h)), nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// upload sends data as the request body, the way the settings page
// uploads a logo; chunked leaves the length out.
func (c *client) upload(path string, data []byte, chunked bool) reply {
	c.e.t.Helper()
	var body io.Reader = bytes.NewReader(data)
	if chunked {
		body = io.MultiReader(bytes.NewReader(data))
	}
	req, _ := http.NewRequest("PUT", c.e.srv.URL+path, body)
	c.authorize(req)
	req.Header.Set("Content-Type", "application/octet-stream")
	res, err := c.hc.Do(req)
	if err != nil {
		c.e.t.Fatal(err)
	}
	defer res.Body.Close()
	out := reply{status: res.StatusCode, body: map[string]any{}}
	raw, _ := io.ReadAll(res.Body)
	out.raw = string(raw)
	_ = json.Unmarshal(raw, &out.body)
	return out
}

// fetched is the answer to fetch.
type fetched struct {
	StatusCode int
	Header     http.Header
	data       []byte
}

// fetch GETs path as a browser loads an image: cookies only.
func (c *client) fetch(path string) fetched {
	c.e.t.Helper()
	res, err := c.hc.Get(c.e.srv.URL + path)
	if err != nil {
		c.e.t.Fatal(err)
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(res.Body)
	return fetched{StatusCode: res.StatusCode, Header: res.Header, data: data}
}

func brandingOf(t *testing.T, r reply) core.Branding {
	t.Helper()
	var b core.Branding
	raw, _ := json.Marshal(r.body["branding"])
	if err := json.Unmarshal(raw, &b); err != nil {
		t.Fatal(err)
	}
	return b
}

const logoPath = "/api/v1/settings/branding/logo"

// The defaults: "Cairn" in the sidebar and the tab, the default logo, and
// a server card with the address only. The public metadata says so before
// anyone signs in.
func TestBrandingDefaults(t *testing.T) {
	e := newEnv(t)
	anon := e.client()
	got := brandingOf(t, anon.expect(anon.do("GET", "/api/v1/meta", nil), 200, ""))
	want := core.Branding{Title: "Cairn", TabTitle: "Cairn", Card: core.ServerCard{Address: true}}
	if got != want {
		t.Fatalf("meta branding %+v, want %+v", got, want)
	}
	admin := e.setupAdmin("admin")
	v := admin.expect(admin.do("GET", "/api/v1/settings/branding", nil), 200, "")
	if v.body["title"] != "" || v.body["tabTitle"] != "" || v.body["defaultTitle"] != "Cairn" || v.body["logo"] != nil {
		t.Fatalf("settings %v", v.body)
	}
	if card := v.obj("card"); card["hostname"] != false || card["address"] != true || card["os"] != false {
		t.Fatalf("card %v", card)
	}
	res := anon.fetch("/api/v1/branding/logo")
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("logo without an upload: %d", res.StatusCode)
	}
}

// Titles: trimmed, at most 64 printable characters; empty puts the default
// back (the tab title then follows the sidebar title). Only what is sent
// changes; every change is audited with what it set.
func TestBrandingTitlesAndCard(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	anon := e.client()

	v := admin.expect(admin.do("PUT", "/api/v1/settings/branding", map[string]any{"title": "  Web 01 · Prod  "}), 200, "")
	if v.body["title"] != "Web 01 · Prod" || v.body["tabTitle"] != "" {
		t.Fatalf("after the title: %v", v.body)
	}
	if b := brandingOf(t, anon.do("GET", "/api/v1/meta", nil)); b.Title != "Web 01 · Prod" || b.TabTitle != "Web 01 · Prod" {
		t.Fatalf("meta: the tab does not follow the sidebar title: %+v", b)
	}
	admin.expect(admin.do("PUT", "/api/v1/settings/branding", map[string]any{"tabTitle": "Prod panel"}), 200, "")
	b := brandingOf(t, anon.do("GET", "/api/v1/meta", nil))
	if b.Title != "Web 01 · Prod" || b.TabTitle != "Prod panel" || b.Card != (core.ServerCard{Address: true}) {
		t.Fatalf("meta after the tab title: %+v", b)
	}
	card := map[string]any{"hostname": true, "address": false, "os": true}
	v = admin.expect(admin.do("PUT", "/api/v1/settings/branding", map[string]any{"card": card}), 200, "")
	if v.body["title"] != "Web 01 · Prod" || v.body["tabTitle"] != "Prod panel" {
		t.Fatalf("the card changed the titles: %v", v.body)
	}
	if b := brandingOf(t, anon.do("GET", "/api/v1/meta", nil)); b.Card != (core.ServerCard{Hostname: true, OS: true}) {
		t.Fatalf("meta card %+v", b.Card)
	}
	// Empty: the defaults again.
	admin.expect(admin.do("PUT", "/api/v1/settings/branding", map[string]any{"title": "", "tabTitle": " "}), 200, "")
	if b := brandingOf(t, anon.do("GET", "/api/v1/meta", nil)); b.Title != "Cairn" || b.TabTitle != "Cairn" {
		t.Fatalf("meta after emptying the titles: %+v", b)
	}

	for _, tc := range []struct {
		body  map[string]any
		field string
		rule  string
	}{
		{map[string]any{"title": "two\nlines"}, "title", "printable"},
		{map[string]any{"title": "evil\u202etxt"}, "title", "printable"},
		{map[string]any{"title": strings.Repeat("a", 65)}, "title", "max_length"},
		{map[string]any{"tabTitle": "tab\there"}, "tabTitle", "printable"},
		{map[string]any{"tabTitle": strings.Repeat("\u9762", 65)}, "tabTitle", "max_length"},
	} {
		r := admin.expect(admin.do("PUT", "/api/v1/settings/branding", tc.body), 400, "validation.invalid")
		if p := r.params(); p["field"] != tc.field || p["rule"] != tc.rule {
			t.Errorf("%v: %v", tc.body, p)
		}
	}
	admin.expect(admin.do("PUT", "/api/v1/settings/branding", map[string]any{"title": "x", "logo": "y"}), 400, "request.invalid_json")
	if b := brandingOf(t, anon.do("GET", "/api/v1/meta", nil)); b.Title != "Cairn" {
		t.Fatalf("a refused change was stored: %+v", b)
	}
	// 64 characters are fine, in any script.
	admin.expect(admin.do("PUT", "/api/v1/settings/branding", map[string]any{"title": strings.Repeat("\u9762", 64)}), 200, "")

	var params []string
	rows, err := e.db.Query(`SELECT params FROM audit_log WHERE action = 'settings.branding' AND result = 'ok' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var p string
		_ = rows.Scan(&p)
		params = append(params, p)
	}
	if len(params) != 5 || !strings.Contains(params[0], `"title":"Web 01 · Prod"`) || !strings.Contains(params[1], `"tabTitle":"Prod panel"`) ||
		!strings.Contains(params[2], `"hostname":true`) || strings.Contains(params[2], "title") {
		t.Fatalf("audited %q", params)
	}
}

// Only administrators change the branding; roles that read the settings
// see it. The logo itself is public (behind the entry gate): the sign-in
// page shows it.
func TestBrandingPermissions(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	admin.elevate("")
	admin.expect(admin.do("PUT", logoPath, nil), 400, "panel.logo_not_image")
	admin.expect(admin.upload(logoPath, pngOf(t, 4, 4), false), 200, "")
	for _, role := range []string{"operator", "auditor"} {
		admin.expect(admin.do("POST", "/api/v1/users", map[string]any{"username": role, "password": pw, "role": role}), 201, "")
		c := e.client()
		c.expect(c.login(role, pw), 200, "")
		c.expect(c.do("GET", "/api/v1/settings/branding", nil), 200, "")
		c.expect(c.do("PUT", "/api/v1/settings/branding", map[string]any{"title": "x"}), 403, "auth.forbidden")
		c.expect(c.upload(logoPath, pngOf(t, 4, 4), false), 403, "auth.forbidden")
		c.expect(c.do("DELETE", logoPath, nil), 403, "auth.forbidden")
	}
	anon := e.client()
	anon.expect(anon.do("GET", "/api/v1/settings/branding", nil), 401, "auth.unauthenticated")
	anon.expect(anon.do("PUT", "/api/v1/settings/branding", map[string]any{"title": "x"}), 401, "auth.unauthenticated")
	anon.expect(anon.upload(logoPath, pngOf(t, 4, 4), false), 401, "auth.unauthenticated")
	if res := anon.fetch("/api/v1/branding/logo"); res.StatusCode != 200 {
		t.Fatalf("the logo without a session: %d", res.StatusCode)
	}
	if b := brandingOf(t, anon.do("GET", "/api/v1/meta", nil)); b.Title != "Cairn" {
		t.Fatalf("changed by someone else: %+v", b)
	}
}

// A logo is a PNG or JPEG image, told by decoding it: at most 512 KiB and
// 1024 by 1024 pixels. It is served with exactly its type and nosniff, at
// the address the metadata gives (with its version), and the audit log
// describes it without its data. "Use default" removes it.
func TestBrandingLogo(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	anon := e.client()

	logo := pngOf(t, 64, 32)
	v := admin.expect(admin.upload(logoPath, logo, false), 200, "")
	sum := sha256.Sum256(logo)
	hash := hex.EncodeToString(sum[:])
	l := v.obj("logo")
	if l["type"] != "image/png" || l["size"] != float64(len(logo)) || l["width"] != float64(64) || l["height"] != float64(32) || l["sha256"] != hash {
		t.Fatalf("logo %v", l)
	}
	url := "/api/v1/branding/logo?v=" + hash[:16]
	if l["url"] != url {
		t.Fatalf("logo address %v, want %s", l["url"], url)
	}
	if b := brandingOf(t, anon.do("GET", "/api/v1/meta", nil)); b.Logo != url {
		t.Fatalf("meta logo %q", b.Logo)
	}
	res := anon.fetch(url)
	data := res.data
	if res.StatusCode != 200 || !bytes.Equal(data, logo) {
		t.Fatalf("served %d, %d bytes", res.StatusCode, len(data))
	}
	if ct, ns := res.Header.Get("Content-Type"), res.Header.Get("X-Content-Type-Options"); ct != "image/png" || ns != "nosniff" {
		t.Fatalf("served as %q, %q", ct, ns)
	}
	if cc := res.Header.Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Fatalf("the current version is not kept: %q", cc)
	}
	if res := anon.fetch("/api/v1/branding/logo?v=0000000000000000"); res.Header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("another version is kept: %q", res.Header.Get("Cache-Control"))
	}
	var params string
	_ = e.db.QueryRow(`SELECT params FROM audit_log WHERE action = 'settings.branding_logo' AND result = 'ok'`).Scan(&params)
	if !strings.Contains(params, hash) || !strings.Contains(params, `"type":"image/png"`) || len(params) > 300 {
		t.Fatalf("audited %q", params)
	}

	// A JPEG replaces it, served as one.
	photo := jpegOf(t, 1024, 1024)
	admin.expect(admin.upload(logoPath, photo, true), 200, "")
	if res := anon.fetch("/api/v1/branding/logo"); res.Header.Get("Content-Type") != "image/jpeg" || !bytes.Equal(res.data, photo) {
		t.Fatalf("served %q, %d bytes", res.Header.Get("Content-Type"), len(res.data))
	}

	// Refused, by content: the JPEG stays.
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)
	gif := []byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;")
	cut := pngOf(t, 200, 200)
	cut = cut[:len(cut)-40]
	html := append(append([]byte{}, pngOf(t, 1, 1)[:8]...), []byte("<html><script>alert(1)</script></html>")...)
	for name, data := range map[string][]byte{"svg": svg, "gif": gif, "truncated png": cut, "html after a png signature": html, "empty": nil} {
		if r := admin.upload(logoPath, data, false); r.status != 400 || r.code() != "panel.logo_not_image" {
			t.Errorf("%s: %d %s", name, r.status, r.code())
		}
	}
	r := admin.expect(admin.upload(logoPath, pngOf(t, 1025, 10), false), 400, "panel.logo_too_big")
	if p := r.params(); p["width"] != float64(1025) || p["height"] != float64(10) || p["maxSide"] != float64(1024) {
		t.Fatalf("params %v", p)
	}
	admin.expect(admin.upload(logoPath, jpegOf(t, 8, 2000), false), 400, "panel.logo_too_big")
	big := append(append([]byte{}, logo...), make([]byte, core.LogoMaxBytes)...)
	for _, chunked := range []bool{false, true} {
		r := admin.expect(admin.upload(logoPath, big, chunked), 413, "panel.logo_too_large")
		if r.params()["maxBytes"] != float64(core.LogoMaxBytes) {
			t.Fatalf("params %v", r.params())
		}
	}
	if res := anon.fetch("/api/v1/branding/logo"); res.Header.Get("Content-Type") != "image/jpeg" {
		t.Fatalf("a refused upload replaced the logo: %q", res.Header.Get("Content-Type"))
	}

	// Back to the default: no file, no address, a 404 for the old one.
	v = admin.expect(admin.do("DELETE", logoPath, nil), 200, "")
	if v.body["logo"] != nil {
		t.Fatalf("logo after the reset: %v", v.body["logo"])
	}
	if b := brandingOf(t, anon.do("GET", "/api/v1/meta", nil)); b.Logo != "" {
		t.Fatalf("meta logo after the reset %q", b.Logo)
	}
	if res := anon.fetch(url); res.StatusCode != 404 {
		t.Fatalf("the old logo after the reset: %d", res.StatusCode)
	}
	if _, err := os.Stat(filepath.Join(e.dataDir, "branding", "logo")); !os.IsNotExist(err) {
		t.Fatalf("the file stays: %v", err)
	}
	admin.expect(admin.do("DELETE", logoPath, nil), 200, "")
	if n := e.count(`SELECT count(*) FROM audit_log WHERE action = 'settings.branding_logo_reset' AND result = 'ok'`); n != 1 {
		t.Fatalf("%d resets audited", n)
	}
}

// What was set is there after a restart; a logo file that is no longer an
// image is not shown.
func TestBrandingSurvivesARestart(t *testing.T) {
	e := newEnv(t)
	admin := e.setupAdmin("admin")
	admin.expect(admin.do("PUT", "/api/v1/settings/branding", map[string]any{
		"title": "Edge", "tabTitle": "Edge tab", "card": map[string]any{"hostname": false, "address": false, "os": true},
	}), 200, "")
	admin.expect(admin.upload(logoPath, pngOf(t, 16, 16), false), 200, "")
	before := brandingOf(t, admin.do("GET", "/api/v1/meta", nil))

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dir := filepath.Join(e.dataDir, "branding")
	if info, err := os.Stat(filepath.Join(dir, "logo")); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("logo file: %v %v", info, err)
	}
	restarted := core.NewSettings("en")
	if err := restarted.LoadBranding(context.Background(), e.db, dir, log); err != nil {
		t.Fatal(err)
	}
	if got := restarted.Branding(); got != before || got.Logo == "" {
		t.Fatalf("after a restart %+v, before %+v", got, before)
	}

	if err := os.WriteFile(filepath.Join(dir, "logo"), []byte("<svg/>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := restarted.LoadBranding(context.Background(), e.db, dir, log); err != nil {
		t.Fatal(err)
	}
	if got := restarted.Branding(); got.Logo != "" || got.Title != "Edge" {
		t.Fatalf("with a broken logo file %+v", got)
	}
}
