// SPDX-License-Identifier: AGPL-3.0-only

package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/authz"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/modutil"
	"github.com/Kobayashi-classmate/Cairn/internal/tlsutil"
)

// Branding: how the panel names itself (the sidebar title and the browser
// tab's title), its logo, and what the server card at the top of the
// sidebar shows. These are display settings for the whole panel, changed by
// administrators without a re-authentication (like the default language)
// and without root: the names and switches are one value in the kv table,
// the logo a file in cairn-web's own data directory. Settings caches all of
// it, since the public metadata and every load of the web UI's page read it.

const (
	// DefaultTitle is the sidebar title while none is set.
	DefaultTitle = "Cairn"
	// TitleMaxLength is the longest title, in characters.
	TitleMaxLength = tlsutil.MaxNameLength
	// LogoMaxBytes is the largest logo file taken.
	LogoMaxBytes = 512 << 10
	// LogoMaxSide is the largest width and height of a logo, in pixels.
	LogoMaxSide = 1024
	// LogoPath is where the uploaded logo is served, to anyone past the
	// entry gate (the sign-in page shows it, and browsers fetch tab icons
	// without the session key).
	LogoPath = "/api/v1/branding/logo"

	brandingKey = "ui.branding"
	// logoFile is the logo's name in the branding directory.
	logoFile = "logo"
	// logoReadTimeout is how long an upload may take to send the logo.
	logoReadTimeout = time.Minute
)

// ServerCard says what the server card in the sidebar shows; with nothing
// on, the card is not shown.
type ServerCard struct {
	Hostname bool `json:"hostname"`
	Address  bool `json:"address"`
	OS       bool `json:"os"`
}

// defaultCard shows the server's address only.
var defaultCard = ServerCard{Address: true}

// Branding is the branding in effect, as the public metadata gives it.
type Branding struct {
	// Title is the sidebar title: the one set, or DefaultTitle.
	Title string `json:"title"`
	// TabTitle is the browser tab's title: the one set, or Title.
	TabTitle string `json:"tabTitle"`
	// Logo is the address of the uploaded logo with its version, "" while
	// the panel shows its default logo.
	Logo string     `json:"logo"`
	Card ServerCard `json:"card"`
}

// brandingStored is the kv value. Empty titles mean the defaults.
type brandingStored struct {
	Title    string     `json:"title"`
	TabTitle string     `json:"tabTitle"`
	Card     ServerCard `json:"card"`
}

// logoImage is an uploaded logo that decoded as a PNG or JPEG image within
// the limits.
type logoImage struct {
	data          []byte
	contentType   string // image/png | image/jpeg
	sum           string // hex SHA-256 of data
	width, height int
}

// version names the logo in its address, so that a new one is fetched anew.
func (l *logoImage) version() string { return l.sum[:16] }

func (l *logoImage) url() string { return LogoPath + "?v=" + l.version() }

// brandState is the cached branding of Settings.
type brandState struct {
	// saveMu orders the changes, which read, change and store the value.
	saveMu sync.Mutex
	mu     sync.RWMutex
	// dir keeps the logo; "" until LoadBranding.
	dir    string
	stored brandingStored
	logo   *logoImage
}

// LoadBranding reads the stored branding into the settings; call it at
// startup, before serving requests. dir is where the logo is kept (inside
// cairn-web's data directory). No stored value means the defaults; a logo
// file that is not a valid logo (any more) is not shown, and is replaced by
// the next upload.
func (s *Settings) LoadBranding(ctx context.Context, db *sql.DB, dir string, log *slog.Logger) error {
	stored := brandingStored{Card: defaultCard}
	var v string
	err := db.QueryRowContext(ctx, `SELECT value FROM kv WHERE key = ?`, brandingKey).Scan(&v)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return err
	default:
		if err := json.Unmarshal([]byte(v), &stored); err != nil {
			log.Warn("the stored branding is not valid; the defaults apply", "err", err)
			stored = brandingStored{Card: defaultCard}
		}
		// Changed by hand, perhaps: a title the panel would refuse is not shown.
		if t, err := cleanTitle(stored.Title); err == nil {
			stored.Title = t
		} else {
			stored.Title = ""
		}
		if t, err := cleanTitle(stored.TabTitle); err == nil {
			stored.TabTitle = t
		} else {
			stored.TabTitle = ""
		}
	}
	logo, err := readLogo(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Warn("the uploaded logo cannot be shown; the default logo applies", "err", err)
	}
	s.brand.mu.Lock()
	defer s.brand.mu.Unlock()
	s.brand.dir, s.brand.stored, s.brand.logo = dir, stored, logo
	return nil
}

// readLogo reads and checks the logo kept in dir; nil and an error wrapping
// fs.ErrNotExist when there is none.
func readLogo(dir string) (*logoImage, error) {
	if dir == "" {
		return nil, fs.ErrNotExist
	}
	f, err := os.Open(filepath.Join(dir, logoFile)) //nolint:gosec // G304: a fixed name inside the data directory.
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, LogoMaxBytes+1))
	if err != nil {
		return nil, err
	}
	return decodeLogo(data)
}

// Branding returns the branding in effect.
func (s *Settings) Branding() Branding {
	s.brand.mu.RLock()
	defer s.brand.mu.RUnlock()
	b := Branding{Title: s.brand.stored.Title, TabTitle: s.brand.stored.TabTitle, Card: s.brand.stored.Card}
	if b.Title == "" {
		b.Title = DefaultTitle
	}
	if b.TabTitle == "" {
		b.TabTitle = b.Title
	}
	if s.brand.logo != nil {
		b.Logo = s.brand.logo.url()
	}
	return b
}

func (s *Settings) brandingStored() (brandingStored, *logoImage) {
	s.brand.mu.RLock()
	defer s.brand.mu.RUnlock()
	return s.brand.stored, s.brand.logo
}

// saveBranding applies the given changes (nil: unchanged) and stores the
// result, then updates the cache.
func (s *Settings) saveBranding(ctx context.Context, db *sql.DB, title, tabTitle *string, card *ServerCard) error {
	s.brand.saveMu.Lock()
	defer s.brand.saveMu.Unlock()
	next, _ := s.brandingStored()
	if title != nil {
		next.Title = *title
	}
	if tabTitle != nil {
		next.TabTitle = *tabTitle
	}
	if card != nil {
		next.Card = *card
	}
	v, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO kv(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		brandingKey, string(v)); err != nil {
		return err
	}
	s.brand.mu.Lock()
	s.brand.stored = next
	s.brand.mu.Unlock()
	return nil
}

// saveLogo keeps logo as the panel's logo: written next to the old one,
// then renamed over it, so that a failure leaves the old one in place.
func (s *Settings) saveLogo(logo *logoImage) error {
	s.brand.saveMu.Lock()
	defer s.brand.saveMu.Unlock()
	s.brand.mu.RLock()
	dir := s.brand.dir
	s.brand.mu.RUnlock()
	if dir == "" {
		return errors.New("no directory to keep the logo in")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := writeFileAtomic(filepath.Join(dir, logoFile), logo.data); err != nil {
		return err
	}
	s.brand.mu.Lock()
	s.brand.logo = logo
	s.brand.mu.Unlock()
	return nil
}

// removeLogo goes back to the default logo; it returns the logo removed,
// nil when there was none.
func (s *Settings) removeLogo() (*logoImage, error) {
	s.brand.saveMu.Lock()
	defer s.brand.saveMu.Unlock()
	s.brand.mu.RLock()
	dir, old := s.brand.dir, s.brand.logo
	s.brand.mu.RUnlock()
	if dir != "" {
		if err := os.Remove(filepath.Join(dir, logoFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}
	s.brand.mu.Lock()
	s.brand.logo = nil
	s.brand.mu.Unlock()
	return old, nil
}

// writeFileAtomic replaces path with data (mode 0600): a new file next to
// it, written and synced, then renamed over path.
func writeFileAtomic(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		return errors.Join(err, os.Remove(tmp))
	}
	return nil
}

// cleanTitle trims a title and checks it the way the name of the panel's
// self-signed certificate is checked: at most TitleMaxLength characters,
// all of them printable (no line breaks, no control or format characters
// such as bidirectional overrides). "" stands for the default.
func cleanTitle(s string) (string, error) { return tlsutil.CleanName(s) }

// titleError is the validation error of a refused title.
func titleError(field string, err error) error {
	var ne *tlsutil.NameError
	if !errors.As(err, &ne) {
		return err
	}
	p := map[string]any{"field": field, "rule": ne.Rule}
	if ne.Rule == "max_length" {
		p["max"] = TitleMaxLength
	}
	return api.NewError(http.StatusBadRequest, "validation.invalid", p)
}

// Errors of a refused logo.
const (
	codeLogoNotImage = "panel.logo_not_image"
	codeLogoTooLarge = "panel.logo_too_large"
	codeLogoTooBig   = "panel.logo_too_big"
)

var (
	pngSignature  = []byte("\x89PNG\r\n\x1a\n")
	jpegSignature = []byte{0xff, 0xd8, 0xff}
)

func errLogoTooLarge() error {
	return api.NewError(http.StatusRequestEntityTooLarge, codeLogoTooLarge, map[string]any{"maxBytes": LogoMaxBytes})
}

// decodeLogo checks that data is a logo the panel shows: a PNG or JPEG
// image, told by its content (never by a file name or a type the browser
// sent), at most LogoMaxBytes, at most LogoMaxSide pixels wide and high,
// and decoding completely. The size is read from the header before the
// image is decoded, so that a small file cannot make the panel unpack a
// huge picture. Nothing else is taken: SVG in particular can carry
// scripts.
func decodeLogo(data []byte) (*logoImage, error) {
	if len(data) > LogoMaxBytes {
		return nil, errLogoTooLarge()
	}
	var (
		config      func(io.Reader) (image.Config, error)
		decode      func(io.Reader) (image.Image, error)
		contentType string
	)
	switch {
	case bytes.HasPrefix(data, pngSignature):
		config, decode, contentType = png.DecodeConfig, png.Decode, "image/png"
	case bytes.HasPrefix(data, jpegSignature):
		config, decode, contentType = jpeg.DecodeConfig, jpeg.Decode, "image/jpeg"
	default:
		return nil, api.NewError(http.StatusBadRequest, codeLogoNotImage, nil)
	}
	c, err := config(bytes.NewReader(data))
	if err != nil || c.Width < 1 || c.Height < 1 {
		return nil, api.NewError(http.StatusBadRequest, codeLogoNotImage, nil)
	}
	if c.Width > LogoMaxSide || c.Height > LogoMaxSide {
		return nil, api.NewError(http.StatusBadRequest, codeLogoTooBig,
			map[string]any{"width": c.Width, "height": c.Height, "maxSide": LogoMaxSide})
	}
	img, err := decode(bytes.NewReader(data))
	if err != nil {
		return nil, api.NewError(http.StatusBadRequest, codeLogoNotImage, nil)
	}
	sum := sha256.Sum256(data)
	b := img.Bounds()
	return &logoImage{data: bytes.Clone(data), contentType: contentType, sum: hex.EncodeToString(sum[:]), width: b.Dx(), height: b.Dy()}, nil
}

// brandingView is the branding as the settings page shows and changes it.
type brandingView struct {
	// Title and TabTitle as set; "" means the default (DefaultTitle, and
	// the sidebar title for the tab).
	Title        string     `json:"title"`
	TabTitle     string     `json:"tabTitle"`
	DefaultTitle string     `json:"defaultTitle"`
	Card         ServerCard `json:"card"`
	// Logo is null while the panel shows its default logo.
	Logo *logoView `json:"logo"`
}

type logoView struct {
	// URL is where the logo is served, with its version.
	URL    string `json:"url"`
	Type   string `json:"type"`
	Size   int    `json:"size"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	SHA256 string `json:"sha256"`
}

func (m *Module) brandingView() brandingView {
	stored, logo := m.Settings.brandingStored()
	v := brandingView{Title: stored.Title, TabTitle: stored.TabTitle, DefaultTitle: DefaultTitle, Card: stored.Card}
	if logo != nil {
		v.Logo = &logoView{URL: logo.url(), Type: logo.contentType, Size: len(logo.data), Width: logo.width, Height: logo.height, SHA256: logo.sum}
	}
	return v
}

// brandingBody changes the branding; what is left out stays as it is.
type brandingBody struct {
	// Title is the sidebar title; "" puts back the default.
	Title *string `json:"title,omitempty"`
	// TabTitle is the browser tab's title; "" makes it follow the sidebar
	// title.
	TabTitle *string `json:"tabTitle,omitempty"`
	// Card is what the server card shows, all three switches.
	Card *ServerCard `json:"card,omitempty"`
}

func (m *Module) brandingRoutes(r *api.Router, settingsDoc func(string) api.RouteOption) {
	r.Handle("GET "+LogoPath, m.serveLogo, api.Public(),
		api.Doc("meta", "The logo an administrator uploaded (PNG or JPEG; 404 while the panel shows its default logo); "+
			"its address in the metadata carries the version"),
		api.ReturnsFile(http.StatusOK, "image/*"))
	r.Handle("GET /api/v1/settings/branding", m.getBranding, api.Require(authz.SettingsRead),
		settingsDoc("The panel's sidebar title, browser tab title, logo and what the sidebar's server card shows"),
		api.Returns(http.StatusOK, brandingView{}))
	r.Handle("PUT /api/v1/settings/branding", m.setBranding, api.Require(authz.SettingsManage),
		settingsDoc("Change the sidebar title, the browser tab title (empty: the sidebar title) or what the server card shows; "+
			"fields left out stay as they are"),
		api.Body(brandingBody{}), api.Returns(http.StatusOK, brandingView{}))
	r.Handle("PUT /api/v1/settings/branding/logo", m.uploadLogo, api.Require(authz.SettingsManage),
		api.RawBody("application/octet-stream"),
		settingsDoc("Upload the panel's logo, also its browser tab icon: a PNG or JPEG image of at most 512 KiB and 1024 by 1024 pixels"),
		api.Returns(http.StatusOK, brandingView{}))
	r.Handle("DELETE /api/v1/settings/branding/logo", m.resetLogo, api.Require(authz.SettingsManage),
		settingsDoc("Go back to the default logo"), api.Returns(http.StatusOK, brandingView{}))
}

func (m *Module) getBranding(w http.ResponseWriter, _ *http.Request) error {
	return api.WriteJSON(w, http.StatusOK, m.brandingView())
}

func (m *Module) setBranding(w http.ResponseWriter, r *http.Request) error {
	var req brandingBody
	if err := api.DecodeJSON(r, &req); err != nil {
		return err
	}
	params := map[string]any{}
	if req.Title != nil {
		t, err := cleanTitle(*req.Title)
		if err != nil {
			return titleError("title", err)
		}
		req.Title = &t
		params["title"] = t
	}
	if req.TabTitle != nil {
		t, err := cleanTitle(*req.TabTitle)
		if err != nil {
			return titleError("tabTitle", err)
		}
		req.TabTitle = &t
		params["tabTitle"] = t
	}
	if req.Card != nil {
		params["hostname"], params["address"], params["os"] = req.Card.Hostname, req.Card.Address, req.Card.OS
	}
	if len(params) == 0 {
		return api.WriteJSON(w, http.StatusOK, m.brandingView())
	}
	if err := m.Settings.saveBranding(r.Context(), m.DB, req.Title, req.TabTitle, req.Card); err != nil {
		return err
	}
	m.audit(r, modutil.ActorOf(r), "settings.branding", "ok", params)
	return api.WriteJSON(w, http.StatusOK, m.brandingView())
}

// uploadLogo takes the request body as the panel's new logo. The audit
// entry describes the image (type, size, dimensions, hash), never its data.
func (m *Module) uploadLogo(w http.ResponseWriter, r *http.Request) error {
	if r.ContentLength > LogoMaxBytes {
		return errLogoTooLarge()
	}
	// Uploads have no time limit of their own (api.RawBody); a logo is small.
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(logoReadTimeout))
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, LogoMaxBytes))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return errLogoTooLarge()
	}
	if err != nil {
		return err
	}
	logo, err := decodeLogo(data)
	if err != nil {
		return err
	}
	if err := m.Settings.saveLogo(logo); err != nil {
		return err
	}
	m.audit(r, modutil.ActorOf(r), "settings.branding_logo", "ok", map[string]any{
		"type": logo.contentType, "size": len(logo.data), "width": logo.width, "height": logo.height, "sha256": logo.sum,
	})
	return api.WriteJSON(w, http.StatusOK, m.brandingView())
}

// resetLogo goes back to the default logo; without an uploaded logo there
// is nothing to do (and nothing to audit).
func (m *Module) resetLogo(w http.ResponseWriter, r *http.Request) error {
	old, err := m.Settings.removeLogo()
	if err != nil {
		return err
	}
	if old != nil {
		m.audit(r, modutil.ActorOf(r), "settings.branding_logo_reset", "ok", map[string]any{"sha256": old.sum})
	}
	return api.WriteJSON(w, http.StatusOK, m.brandingView())
}

// serveLogo answers with the uploaded logo, with exactly its type and no
// sniffing. Asked for by its current version (?v=, as the metadata gives
// its address), it may be kept for good; otherwise it is checked again
// each time.
func (m *Module) serveLogo(w http.ResponseWriter, r *http.Request) error {
	_, logo := m.Settings.brandingStored()
	if logo == nil {
		return api.ErrNotFound
	}
	h := w.Header()
	h.Set("Content-Type", logo.contentType)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("ETag", `"`+logo.sum+`"`)
	if r.URL.Query().Get("v") == logo.version() {
		h.Set("Cache-Control", "private, max-age=31536000, immutable")
	} else {
		h.Set("Cache-Control", "no-cache")
	}
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(logo.data))
	return nil
}
