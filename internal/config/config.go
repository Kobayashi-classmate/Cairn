// SPDX-License-Identifier: AGPL-3.0-only

// Package config loads and saves /etc/cairn/config.toml. The file is owned by
// root and readable by the cairn group; only the root helper writes it.
package config

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/pelletier/go-toml/v2"

	"github.com/Kobayashi-classmate/Cairn/internal/i18n"
	"github.com/Kobayashi-classmate/Cairn/internal/semver"
)

// DefaultPath is the location of the configuration file.
const DefaultPath = "/etc/cairn/config.toml"

// Config is the panel configuration.
type Config struct {
	Server   Server   `toml:"server"`
	UI       UI       `toml:"ui"`
	Paths    Paths    `toml:"paths"`
	Cloud    Cloud    `toml:"cloud"`
	ACME     ACME     `toml:"acme"`
	Security Security `toml:"security"`
}

// Security holds switches that only root on the server can change.
type Security struct {
	// RootAccess decides whether administrators may turn on full-disk
	// file access and root terminals in the panel ("panel", the default)
	// or not at all ("never").
	RootAccess string `toml:"root_access"`
	// Entry is the panel's secret entry path: when set, cairn-web answers
	// only browsers that opened /<entry> first, and a 404 to
	// everything else (see internal/entry). Empty means no entry. A first
	// install gets a random one; upgrades keep what they had.
	Entry string `toml:"entry"`
	// EntryHours is how long a browser keeps access once it opened the
	// entry path, counted from then (EntryHoursMin to EntryHoursMax);
	// afterwards it has to open the path again. A sign-in counts as
	// opening it. Unset is DefaultEntryHours.
	EntryHours int `toml:"entry_hours"`
	// BasicAuthUser and BasicAuthHash are HTTP Basic Auth in front of the
	// panel, behind the entry path: a browser that passed the entry is
	// asked for this user name and the password whose argon2id hash
	// (internal/auth) is kept here, before the panel's own sign-in (see
	// internal/entry). Both empty is off; Save leaves them out of the file
	// then, so that a file without them looks as before this feature. A
	// version without it ignores the keys when it reads the file, and
	// drops them when it writes it: rolled back, the panel answers
	// without Basic Auth.
	BasicAuthUser string `toml:"basic_auth_user,omitempty"`
	BasicAuthHash string `toml:"basic_auth_hash,omitempty"`
}

// BasicAuthOn reports whether HTTP Basic Auth is on.
func (s Security) BasicAuthOn() bool { return s.BasicAuthUser != "" || s.BasicAuthHash != "" }

// BasicAuthUserMax is the longest Basic Auth user name, in characters.
const BasicAuthUserMax = 64

// BasicAuthUserRule returns the rule a Basic Auth user name breaks, as the
// API's validation errors name them ("required", "max_length",
// "pattern"), or "" when it is a valid one: up to BasicAuthUserMax
// characters of valid UTF-8, without ":" (it ends the user name in the
// header) and without control characters.
func BasicAuthUserRule(s string) string {
	switch {
	case s == "":
		return "required"
	case !utf8.ValidString(s):
		return "pattern"
	case utf8.RuneCountInString(s) > BasicAuthUserMax:
		return "max_length"
	}
	for _, c := range s {
		if c == ':' || unicode.IsControl(c) {
			return "pattern"
		}
	}
	return ""
}

// maxBasicAuthHash bounds the length of a password hash in the file.
const maxBasicAuthHash = 256

// ValidBasicAuthHash reports whether s looks like a password hash of
// internal/auth: an argon2id hash in PHC string format, printable ASCII
// only. Whether it parses is for the password check to find out.
func ValidBasicAuthHash(s string) bool {
	if !strings.HasPrefix(s, "$argon2id$") || len(s) > maxBasicAuthHash {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] <= ' ' || s[i] > '~' {
			return false
		}
	}
	return true
}

// ValidBasicAuth reports whether user and hash are Basic Auth credentials
// the configuration takes: both empty (off), or a valid user name and a
// valid hash.
func ValidBasicAuth(user, hash string) bool {
	if user == "" && hash == "" {
		return true
	}
	return BasicAuthUserRule(user) == "" && ValidBasicAuthHash(hash)
}

// How long the entry path lets a browser in (Security.EntryHours). The
// default is how long a sign-in lasts by default (the default of the
// security setting security.session_absolute, internal/secset), so that
// a browser opens the entry path again for every new session.
const (
	EntryHoursMin     = 1
	EntryHoursMax     = 30 * 24
	DefaultEntryHours = 12
)

// ValidEntryHours reports whether h is a lifetime of the entry's access.
func ValidEntryHours(h int) bool {
	return h >= EntryHoursMin && h <= EntryHoursMax
}

// Entry path rules: 6 to 64 characters from A-Za-z0-9_- (unreserved in a
// URL, so the path needs no escaping anywhere).
const (
	EntryMinLen = 6
	EntryMaxLen = 64
)

// entryAlphabet is what RandomEntry draws from: lower-case letters and
// digits without the look-alikes 0, 1, i, l and o.
const entryAlphabet = "abcdefghjkmnpqrstuvwxyz23456789"

// entryReserved are the first path segments the panel itself uses: the API,
// the web UI's static files and the UI's routes (web/src/router; keep
// web/src/settings/entry.ts in step). An entry equal to one of them would
// take that address over. "port-moved" is the page a browser lands on
// after the panel's port changed.
var entryReserved = []string{
	"api", "assets", "setup", "login", "welcome", "sites", "certs", "databases", "files", "terminal",
	"cron", "backups", "logs", "firewall", "ssh", "host", "software", "jobs", "users", "messages", "audit", "settings",
	"docker", "port-moved",
}

// Why an entry is refused (EntryError.Rule): the rule names of the API's
// validation errors.
const (
	EntryRuleFormat   = "entry"
	EntryRuleReserved = "entry_reserved"
)

// EntryError is a refused entry path.
type EntryError struct{ Rule string }

func (e *EntryError) Error() string {
	if e.Rule == EntryRuleReserved {
		return "the entry path is an address the panel uses itself"
	}
	return fmt.Sprintf("the entry path must be %d to %d characters from A-Z, a-z, 0-9, - and _", EntryMinLen, EntryMaxLen)
}

// ValidEntryFormat reports whether s is empty or has the entry's format.
func ValidEntryFormat(s string) bool {
	if s == "" {
		return true
	}
	if len(s) < EntryMinLen || len(s) > EntryMaxLen {
		return false
	}
	for _, c := range s {
		if !entryChar(c) {
			return false
		}
	}
	return true
}

func entryChar(c rune) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_'
}

// CheckNewEntry checks an entry path about to be set: its format, and that
// it is no address of the panel's own (case-insensitive: the UI's router
// ignores case). The configuration file itself is only checked for the
// format, so that a route added by a later version never keeps the panel
// from starting.
func CheckNewEntry(s string) error {
	if !ValidEntryFormat(s) {
		return &EntryError{Rule: EntryRuleFormat}
	}
	for _, r := range entryReserved {
		if strings.EqualFold(s, r) {
			return &EntryError{Rule: EntryRuleReserved}
		}
	}
	return nil
}

// RandomEntry returns a new random entry path: 12 characters from
// entryAlphabet (about 59 bits).
func RandomEntry() (string, error) {
	const n = 12
	// Bytes at or above the largest multiple of the alphabet's size are
	// skipped, so that every character is equally likely.
	limit := byte(256 - 256%len(entryAlphabet))
	out := make([]byte, 0, n)
	buf := make([]byte, 2*n)
	for len(out) < n {
		if _, err := rand.Read(buf); err != nil {
			return "", err
		}
		for _, b := range buf {
			if b < limit && len(out) < n {
				out = append(out, entryAlphabet[int(b)%len(entryAlphabet)])
			}
		}
	}
	return string(out), nil
}

// Cloud configures access to the project's signed public data (official
// messages, release information). Nothing is ever uploaded.
type Cloud struct {
	Enabled bool   `toml:"enabled"`
	BaseURL string `toml:"base_url"`
	// Channel is the update channel: ChannelAuto (the default), or
	// ChannelStable or ChannelBeta as an administrator chose it. Save
	// leaves auto out of the file (see Save).
	Channel string `toml:"channel,omitempty"`
	// TrustedKeys adds ed25519 public keys (base64) to the built-in release
	// keys, for self-hosted mirrors and tests.
	TrustedKeys []string `toml:"trusted_keys"`
}

// Update channels. The signed release index lists every release as stable
// or beta (a pre-release); a panel on the beta channel is offered both.
const (
	// ChannelAuto follows the running version: beta while it is a
	// pre-release (0.1.0-rc.2), stable once it is a stable release.
	ChannelAuto   = "auto"
	ChannelStable = "stable"
	ChannelBeta   = "beta"
)

// ValidChannel reports whether s is an update channel the configuration
// accepts.
func ValidChannel(s string) bool {
	return s == ChannelAuto || s == ChannelStable || s == ChannelBeta
}

// EffectiveChannel returns the channel that a panel running version takes
// its updates from: stable or beta as chosen; for auto, beta while version
// is a pre-release and stable otherwise.
func (c Cloud) EffectiveChannel(version string) string {
	if c.Channel != ChannelAuto {
		return c.Channel
	}
	return AutoChannel(version)
}

// AutoChannel returns what ChannelAuto stands for on version. Development
// builds are pre-releases as well (0.0.0-dev without a version from the
// Makefile, 0.0.0-dev.g<commit> or 0.1.0-rc.2-3-g<commit> with one), so auto
// means beta there. A version that does not parse counts as stable; such a
// build is not offered updates at all.
func AutoChannel(version string) string {
	if v, err := semver.Parse(version); err == nil && len(v.Pre) > 0 {
		return ChannelBeta
	}
	return ChannelStable
}

// DefaultCloudURL serves the signed feed until the Cairn cloud is online.
const DefaultCloudURL = "https://github.com/Kobayashi-classmate/Cairn/releases/download/feed"

// Server configures the HTTPS listener.
type Server struct {
	// Listen is host:port; the installer picks a random port in 20000-60000.
	// It is where the panel listens in ListenScopeAll, and is never
	// rewritten by a change of the scope: switching back to all restores
	// exactly this address, a specific IP included.
	Listen string `toml:"listen"`
	// ListenScope is where the panel listens: ListenScopeAll (the default,
	// written as no key at all) on Listen, or ListenScopeLocal on the
	// loopback addresses only (127.0.0.1 and ::1, Listen's port), reached
	// through an SSH tunnel. A version without it ignores the key and
	// listens on Listen.
	ListenScope string `toml:"listen_scope,omitempty"`
	// ListenPending is the scope a switch of it waits for confirmation to
	// (internal/helper: panellisten.go); empty when none waits. While it
	// waits, the panel listens as both scopes say (ListenAddresses).
	ListenPending string `toml:"listen_pending,omitempty"`
}

// Listen scopes (Server.ListenScope).
const (
	ListenScopeAll   = "all"
	ListenScopeLocal = "local"
)

// ValidListenScope reports whether s is a listen scope.
func ValidListenScope(s string) bool { return s == ListenScopeAll || s == ListenScopeLocal }

// Scope is the scope in force: ListenScopeLocal or ListenScopeAll.
func (s Server) Scope() string {
	if s.ListenScope == ListenScopeLocal {
		return ListenScopeLocal
	}
	return ListenScopeAll
}

// LocalOnly reports whether the panel listens on the loopback addresses
// alone: scope local, and no switch waiting (during a switch the outside
// address is served as well).
func (s Server) LocalOnly() bool { return s.Scope() == ListenScopeLocal && s.ListenPending == "" }

// Port is the port of Listen ("" when it has none).
func (s Server) Port() string {
	_, port, err := net.SplitHostPort(s.Listen)
	if err != nil {
		return ""
	}
	return port
}

// ListenAddress is one address the panel listens on. A Required one that
// cannot be listened on stops cairn-web; the others are logged and left
// out (::1 on a host without IPv6).
type ListenAddress struct {
	Addr     string
	Required bool
}

// The loopback addresses of scope local.
const (
	LoopbackV4 = "127.0.0.1"
	LoopbackV6 = "::1"
)

// ListenAddresses are the addresses cairn-web listens on: Listen in
// scope all; 127.0.0.1 and ::1 on Listen's port in scope local; while a
// switch waits, both, so that the panel stays where it was and is reached
// where it goes. A wildcard Listen ("", 0.0.0.0, ::) covers the loopback
// addresses itself (Go listens on both families for it), and binding them
// beside it would fail: they are added only beside a specific address.
func (s Server) ListenAddresses() []ListenAddress {
	host, port, err := net.SplitHostPort(s.Listen)
	if err != nil {
		return nil
	}
	loopback := []ListenAddress{
		{Addr: net.JoinHostPort(LoopbackV4, port), Required: true},
		{Addr: net.JoinHostPort(LoopbackV6, port)},
	}
	if s.LocalOnly() {
		return loopback
	}
	out := []ListenAddress{{Addr: s.Listen, Required: true}}
	if s.Scope() == ListenScopeAll && s.ListenPending == "" {
		return out
	}
	if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
		return out
	}
	// Beside a specific address the loopback ones are extra: should one
	// not be possible, the panel still listens where it did.
	for _, l := range loopback {
		if lh, _, _ := net.SplitHostPort(l.Addr); net.ParseIP(lh).Equal(net.ParseIP(host)) {
			continue
		}
		out = append(out, ListenAddress{Addr: l.Addr})
	}
	return out
}

// LoopbackAddress is where a program on this machine reaches cairn-web:
// 127.0.0.1 on the panel's port whenever the panel listens there (scope
// local, a switch waiting, or a wildcard Listen; ::1 for a Listen of
// "::" as before), or Listen itself when it is a specific address and
// the scope is all. "" when Listen has no port.
func (s Server) LoopbackAddress() string {
	host, port, err := net.SplitHostPort(s.Listen)
	if err != nil {
		return ""
	}
	ip := net.ParseIP(host)
	switch {
	case s.Scope() == ListenScopeLocal || s.ListenPending != "":
		host = LoopbackV4
	case host == "" || ip != nil && ip.IsUnspecified():
		host = LoopbackV4
		if ip != nil && ip.To4() == nil {
			host = LoopbackV6
		}
	}
	return net.JoinHostPort(host, port)
}

// UI holds presentation defaults.
type UI struct {
	// DefaultLocale applies to users without a personal language, to
	// notifications and to the CLI.
	DefaultLocale string `toml:"default_locale"`
}

// Paths holds filesystem locations.
type Paths struct {
	DataDir      string `toml:"data_dir"`
	HelperSocket string `toml:"helper_socket"`
}

// Default returns the built-in defaults.
func Default() Config {
	return Config{
		Server:   Server{Listen: "0.0.0.0:28443"},
		UI:       UI{DefaultLocale: i18n.Default},
		Paths:    Paths{DataDir: "/var/lib/cairn", HelperSocket: "/run/cairn/helper.sock"},
		Cloud:    Cloud{Enabled: true, BaseURL: DefaultCloudURL, Channel: ChannelAuto},
		Security: Security{RootAccess: "panel", EntryHours: DefaultEntryHours},
	}
}

// ACME holds optional ACME settings of the root helper.
type ACME struct {
	// Resolvers are the DNS servers ("host:port") that DNS-01 validation
	// checks propagation with, for split-horizon or internal DNS: when set,
	// they alone decide that the record is visible (the zone's own servers
	// are not asked). Empty uses the system's resolvers and the zone's
	// authoritative servers.
	Resolvers []string `toml:"resolvers"`
}

// ValidateCloudURL accepts absolute http(s) URLs without credentials.
func ValidateCloudURL(s string) error {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
		return fmt.Errorf("config: cloud.base_url %q must be an absolute http(s) URL", s)
	}
	return nil
}

// Load reads path over the defaults. A missing file returns the defaults
// together with an error satisfying errors.Is(err, fs.ErrNotExist).
func Load(path string) (Config, error) {
	c := Default()
	data, err := os.ReadFile(path) //nolint:gosec // G304: path comes from a command-line flag set by root or systemd, not from requests.
	if err != nil {
		return c, err
	}
	if err := toml.Unmarshal(data, &c); err != nil {
		return Default(), fmt.Errorf("config: parse %s: %w", path, err)
	}
	return c, c.Validate()
}

// Validate checks values that would otherwise fail later in confusing ways.
func (c Config) Validate() error {
	if _, _, err := net.SplitHostPort(c.Server.Listen); err != nil {
		return fmt.Errorf("config: server.listen %q: %w", c.Server.Listen, err)
	}
	if s := c.Server.ListenScope; s != "" && !ValidListenScope(s) {
		return fmt.Errorf("config: server.listen_scope %q must be all or local", s)
	}
	if p := c.Server.ListenPending; p != "" && (!ValidListenScope(p) || p == c.Server.Scope()) {
		return fmt.Errorf("config: server.listen_pending %q must be the scope other than listen_scope", p)
	}
	if !i18n.IsSupported(c.UI.DefaultLocale) {
		return fmt.Errorf("config: ui.default_locale %q is not supported", c.UI.DefaultLocale)
	}
	if !filepath.IsAbs(c.Paths.DataDir) || !filepath.IsAbs(c.Paths.HelperSocket) {
		return errors.New("config: paths must be absolute")
	}
	if c.Security.RootAccess != "panel" && c.Security.RootAccess != "never" {
		return fmt.Errorf("config: security.root_access %q must be panel or never", c.Security.RootAccess)
	}
	if !ValidEntryFormat(c.Security.Entry) {
		// The value is a secret: the error does not repeat it.
		return fmt.Errorf("config: security.entry: %w", &EntryError{Rule: EntryRuleFormat})
	}
	if !ValidEntryHours(c.Security.EntryHours) {
		return fmt.Errorf("config: security.entry_hours %d must be %d to %d", c.Security.EntryHours, EntryHoursMin, EntryHoursMax)
	}
	if !ValidBasicAuth(c.Security.BasicAuthUser, c.Security.BasicAuthHash) {
		// Neither value is repeated: they are half of a credential each.
		return fmt.Errorf("config: security.basic_auth_user and basic_auth_hash must both be empty, or a user name of up to %d "+
			"characters without \":\" or control characters and an argon2id password hash", BasicAuthUserMax)
	}
	if !ValidChannel(c.Cloud.Channel) {
		return fmt.Errorf("config: cloud.channel %q must be auto, stable or beta", c.Cloud.Channel)
	}
	return ValidateCloudURL(c.Cloud.BaseURL)
}

const header = "# SPDX-License-Identifier: AGPL-3.0-only\n# Cairn configuration. Managed by Cairn; edit with care.\n\n"

// Save writes c to path atomically (temporary file, fsync, rename) with the
// given mode and ownership. Pass uid or gid -1 to leave it unchanged.
//
// The auto update channel is written as no channel at all: it is the
// default, and a version from before it (0.1.0-rc.2 and older), installed
// again over this one, would refuse to start on a value it does not know.
// Without the key it reads its own default, stable.
func Save(path string, c Config, mode fs.FileMode, uid, gid int) error {
	if err := c.Validate(); err != nil {
		return err
	}
	if c.Cloud.Channel == ChannelAuto {
		c.Cloud.Channel = ""
	}
	// Scope all, the default, is no key: the file looks as before the
	// scope existed.
	if c.Server.ListenScope == ListenScopeAll {
		c.Server.ListenScope = ""
	}
	body, err := toml.Marshal(c)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".config-*.toml")
	if err != nil {
		return err
	}
	// Best effort: after a successful rename there is nothing left to remove.
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := writeAndSync(tmp, append([]byte(header), body...), mode, uid, gid); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("config: write %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("config: write %s: %w", path, err)
	}
	return os.Rename(tmp.Name(), path)
}

func writeAndSync(f *os.File, data []byte, mode fs.FileMode, uid, gid int) error {
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Chmod(mode); err != nil {
		return err
	}
	if uid >= 0 || gid >= 0 {
		if err := f.Chown(uid, gid); err != nil {
			return err
		}
	}
	return f.Sync()
}
