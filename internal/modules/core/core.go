// SPDX-License-Identifier: AGPL-3.0-only

// Package core is the always-on module: instance metadata, first-run setup,
// sign-in (with an optional TOTP second step), step-up re-authentication,
// the user's own account, and panel settings.
package core

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/audit"
	"github.com/Kobayashi-classmate/Cairn/internal/auth"
	"github.com/Kobayashi-classmate/Cairn/internal/authz"
	"github.com/Kobayashi-classmate/Cairn/internal/buildinfo"
	"github.com/Kobayashi-classmate/Cairn/internal/entry"
	"github.com/Kobayashi-classmate/Cairn/internal/events"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/i18n"
	"github.com/Kobayashi-classmate/Cairn/internal/module"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/modutil"
	"github.com/Kobayashi-classmate/Cairn/internal/secrets"
	"github.com/Kobayashi-classmate/Cairn/internal/secset"
)

// Settings holds runtime-adjustable panel settings: the default language
// from the config file, and the branding and the security settings (the
// step-up switch among them) from the database (see LoadBranding and
// LoadSecurity).
type Settings struct {
	mu            sync.RWMutex
	defaultLocale string

	// brand caches the branding (branding.go).
	brand brandState

	// security is the registry of the security settings (security.go);
	// securityIgnored the stored values its last read ignored (under mu),
	// securityLog registers the log of changes once.
	security        *secset.Registry
	securityIgnored []string
	securityLog     sync.Once

	// clients finds the client of every request under the trusted-proxy
	// settings (proxies.go); proxyMu orders putting them in force.
	clients api.ClientResolver
	proxyMu sync.Mutex
}

// NewSettings returns settings initialized from the config.
func NewSettings(defaultLocale string) *Settings {
	s := &Settings{defaultLocale: defaultLocale, security: secset.Panel()}
	s.brand.stored.Card = defaultCard
	s.followProxies()
	return s
}

// DefaultLocale returns the panel default language.
func (s *Settings) DefaultLocale() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.defaultLocale
}

func (s *Settings) setDefaultLocale(l string) {
	s.mu.Lock()
	s.defaultLocale = l
	s.mu.Unlock()
}

// Helper is the subset of the helper client the module uses.
type Helper interface {
	Call(ctx context.Context, action string, caller helperapi.Caller, req, resp any) error
}

// Module implements module.Module.
type Module struct {
	DB       *sql.DB
	Settings *Settings
	Helper   Helper
	Box      *secrets.Box
	Events   *events.Bus // may be nil
	Log      *slog.Logger
	// Modules is the registry of the running panel (menu, module switches).
	Modules *module.Registry
	// Entry is cairn-web's entry gate (the panel's secret entry path); nil
	// leaves the entry settings out.
	Entry *entry.Gate
	// SignedIn, when set, is told of every successful sign-in (intrusion
	// prevention exempts an administrator's address).
	SignedIn func(r *http.Request, username, role string)
	// TLS is the panel's certificate, for the security check-up; nil
	// leaves it unknown there.
	TLS CertSource

	// router knows which routes take tickets (set by Routes).
	router *api.Router
	// listening is what this process listens on (SetListening).
	listening atomic.Pointer[Listening]
	// checkup caches the helper's answers for the security check-up.
	checkup checkupCache
}

// ID implements module.Module.
func (m *Module) ID() string { return "core" }

// Info implements module.Describer.
func (m *Module) Info() module.Info {
	return module.Info{Nav: []module.NavItem{
		{Key: "settings", LabelKey: "common.nav.settings", Icon: "settings", Route: "settings", Group: module.GroupSystem, Order: 100},
	}}
}

// Routes implements module.Module.
func (m *Module) Routes(r *api.Router) {
	m.router = r
	self := api.Require(authz.Self)
	// The account's own security (password, sessions, tokens, two-step
	// sign-in) is never reachable with an API token.
	account := api.SessionOnly()
	authDoc := func(s string) api.RouteOption { return api.Doc("auth", s) }
	accountDoc := func(s string) api.RouteOption { return api.Doc("account", s) }
	settingsDoc := func(s string) api.RouteOption { return api.Doc("settings", s) }
	noContent := api.Returns(http.StatusNoContent, nil)
	// What an account that has to set up two-step sign-in first may still
	// do (see secondFactorCheck): everything else is refused with
	// auth.second_factor_required once its grace period is over.
	enrolment := api.Enrolment()
	r.SetSecondFactorCheck(m.secondFactorCheck)

	r.Handle("GET /api/v1/meta", m.meta, api.Public(), api.Doc("meta", "Instance metadata and supported languages"), api.Returns(200, metaResponse{}))
	r.Handle("POST /api/v1/setup", m.setup, api.Public(), authDoc("Create the first administrator with the setup token; answers with the session key"),
		api.Body(setupRequest{}), api.Returns(200, sessionResponse{}))
	r.Handle("POST /api/v1/auth/login", m.login, api.Public(), authDoc("Sign in; answers with the session key, or with a second-step challenge"),
		api.Body(loginRequest{}), api.Returns(200, loginResponse{}))
	r.Handle("POST /api/v1/auth/login/mfa", m.loginMFA, api.Public(), authDoc("Complete sign-in with a TOTP or recovery code; answers with the session key"),
		api.Body(loginMFARequest{}), api.Returns(200, sessionResponse{}))
	r.Handle("POST /api/v1/auth/logout", m.logout, self, enrolment, authDoc("Sign out this session"), api.NoBody(), noContent)
	r.Handle("GET /api/v1/auth/me", m.me, self, enrolment,
		authDoc("Current user, permissions, step-up state and where the account stands with the account policies"), api.Returns(200, meResponse{}))
	r.Handle("POST /api/v1/auth/elevate", m.elevate, self, account, enrolment,
		authDoc("Re-authenticate for sensitive actions (step-up): with the current TOTP code when the account has two-step sign-in, "+
			"otherwise with the password; recovery codes are not accepted"),
		api.Body(elevateRequest{}), api.Returns(200, elevateResponse{}))
	r.Handle("POST /api/v1/auth/tickets", m.issueTicket, self, account,
		authDoc("Get a one-time ticket for a request that cannot carry the session key (WebSocket, download link)"),
		api.Body(ticketRequest{}), api.Returns(200, ticketResponse{}))

	r.Handle("PUT /api/v1/me/locale", m.setMyLocale, self, enrolment, accountDoc("Set my language"), api.Body(localeRequest{}), noContent)
	r.Handle("PUT /api/v1/me/theme", m.setMyTheme, self, enrolment, accountDoc("Set my colour scheme: light, dark or system"), api.Body(themeRequest{}), noContent)
	r.Handle("PUT /api/v1/me/terminal-scheme", m.setMyTerminalScheme, self, accountDoc("Set my web terminal's colour scheme"), api.Body(terminalSchemeRequest{}), noContent)
	r.Handle("PUT /api/v1/me/password", m.changePassword, self, account, accountDoc("Change my password; signs out other sessions"),
		api.Body(changePasswordRequest{}), noContent)
	r.Handle("GET /api/v1/me/sessions", m.listSessions, self, account, accountDoc("List my sessions"), api.Returns(200, sessionsResponse{}))
	r.Handle("DELETE /api/v1/me/sessions/{id}", m.revokeSession, self, account, accountDoc("Revoke one of my sessions"), noContent)
	r.Handle("DELETE /api/v1/me/sessions", m.revokeOtherSessions, self, account, accountDoc("Revoke all my other sessions"), api.Returns(200, revokedResponse{}))
	r.Handle("POST /api/v1/me/totp/begin", m.beginTOTP, self, account, enrolment, api.StepUp(), accountDoc("Start two-step sign-in enrollment"), api.NoBody(),
		api.Returns(200, totpBeginResponse{}))
	r.Handle("POST /api/v1/me/totp/confirm", m.confirmTOTP, self, account, enrolment, accountDoc("Confirm enrollment and get recovery codes"),
		api.Body(codeRequest{}), api.Returns(200, recoveryCodesResponse{}))
	r.Handle("DELETE /api/v1/me/totp", m.disableTOTP, self, account, api.StepUp(),
		accountDoc("Turn off two-step sign-in; refused while the panel requires it of the account"), noContent)
	r.Handle("POST /api/v1/me/recovery-codes", m.regenerateRecoveryCodes, self, account, api.StepUp(), accountDoc("Replace my recovery codes"), api.NoBody(),
		api.Returns(200, recoveryCodesResponse{}))
	r.Handle("GET /api/v1/me/tokens", m.listTokens, self, account,
		accountDoc("List my API tokens, with the token policy of the security settings and which tokens went unused for too long"),
		api.Returns(200, tokensResponse{}))
	r.Handle("POST /api/v1/me/tokens", m.createToken, self, account, api.StepUp(), accountDoc("Create an API token (shown once)"),
		api.Body(createTokenRequest{}), api.Returns(201, createTokenResponse{}))
	r.Handle("POST /api/v1/me/tokens/{id}/reenable", m.reenableToken, self, account, api.StepUp(),
		accountDoc("Take an API token that went unused for too long back into use: its idle time counts from now"),
		api.NoBody(), noContent)
	r.Handle("DELETE /api/v1/me/tokens/{id}", m.deleteToken, self, account, accountDoc("Revoke one of my API tokens"), noContent)

	r.Handle("GET /api/v1/settings", m.getSettings, api.Require(authz.SettingsRead), settingsDoc("Panel settings"),
		api.Returns(200, settingsResponse{}))
	r.Handle("GET /api/v1/setup/wizard", m.getWizard, self, settingsDoc("Whether the first-login wizard is still to be shown"),
		api.Returns(200, wizardBody{}))
	r.Handle("PUT /api/v1/setup/wizard", m.putWizard, api.Require(authz.SettingsManage), api.Body(wizardBody{}),
		settingsDoc("Mark the first-login wizard finished, skipped or pending again"), api.Returns(200, wizardBody{}))
	r.Handle("PUT /api/v1/settings/default-locale", m.setDefaultLocale, api.Require(authz.SettingsManage),
		settingsDoc("Change the panel default language"), api.Body(localeRequest{}), noContent)
	r.Handle("PUT /api/v1/settings/step-up", m.setStepUp, api.Require(authz.SettingsManage), api.StepUp(),
		settingsDoc("Turn re-authentication for sensitive operations on or off (API tokens stay refused on step-up routes)"),
		api.Body(stepUpBody{}), api.Returns(200, stepUpResponse{}))
	r.Handle("GET /api/v1/settings/security", m.getSecurity, api.Require(authz.SettingsRead),
		settingsDoc("The security settings (sessions and re-authentication, sign-in limits, accounts, API tokens, access, proxies): each one's value, default and range; durations in seconds"),
		api.Returns(200, securityResponse{}))
	r.Handle("PUT /api/v1/settings/security", m.setSecurity, api.Require(authz.SettingsManage), api.StepUp(),
		settingsDoc("Change security settings, all or none: a whole number of seconds for a duration, a boolean for a switch, "+
			"a string for a choice, null for the default (API tokens are refused)"),
		api.Body(securityBody{}), api.Returns(200, securityResponse{}))
	m.followCheckupCache()
	r.Handle("GET /api/v1/security/checkup", m.getCheckup, api.Require(authz.SettingsRead),
		settingsDoc("The outward security check-up: each finding with its status (ok, warn, bad, or unknown when the caller may not read it "+
			"or it cannot be had) and where it is dealt with; nothing is changed. The helper's answers are reused for 30 seconds unless fresh=1"),
		api.Returns(200, checkupResponse{}))
	m.brandingRoutes(r, settingsDoc)

	r.Handle("GET /api/v1/settings/entry", m.getEntry, api.Require(authz.SettingsManage), account,
		settingsDoc("The panel's secret entry path (empty: none) and how many hours a browser keeps access once it opened it"),
		api.Returns(200, entryResponse{}))
	r.Handle("PUT /api/v1/settings/entry", m.setEntry, api.Require(authz.SettingsManage), account, api.StepUp(),
		settingsDoc("Set the panel's secret entry path, or remove it with an empty one; the old path and every browser's entry cookie stop working at once"),
		api.Body(entryBody{}), api.Returns(200, entryResponse{}))
	r.Handle("PUT /api/v1/settings/entry-hours", m.setEntryHours, api.Require(authz.SettingsManage), account, api.StepUp(),
		settingsDoc("Set how many hours (1 to 720) a browser keeps access once it opened the entry path or signed in; applies to browsers that opened it before too"),
		api.Body(entryHoursBody{}), api.Returns(200, entryHoursBody{}))
	r.Handle("GET /api/v1/settings/basic-auth", m.getBasicAuth, api.Require(authz.SettingsManage), account,
		settingsDoc("Whether browsers are asked for a Basic Auth user name and password behind the entry path, and the user name"),
		api.Returns(200, basicAuthResponse{}))
	r.Handle("PUT /api/v1/settings/basic-auth", m.setBasicAuth, api.Require(authz.SettingsManage), account, api.StepUp(),
		settingsDoc("Turn Basic Auth on, or give it a new user name and password; every browser's Basic Auth cookie but this one's stops working at once. "+
			"API tokens pass without it"),
		api.Body(basicAuthBody{}), api.Returns(200, basicAuthResponse{}))
	r.Handle("DELETE /api/v1/settings/basic-auth", m.deleteBasicAuth, api.Require(authz.SettingsManage), account, api.StepUp(),
		settingsDoc("Turn Basic Auth off"), api.NoBody(), api.Returns(200, basicAuthResponse{}))

	r.Handle("GET /api/v1/overview", m.overview, self, api.Doc("meta", "The overview page: services, checks and notices of the modules the caller may read"),
		api.Returns(200, module.Overview{}))
	r.Handle("GET /api/v1/ui/nav", m.nav, self, enrolment, api.Doc("meta", "Menu entries of the enabled modules the caller may open"),
		api.Returns(200, navResponse{}))
	r.Handle("GET /api/v1/modules", m.listModules, api.Require(authz.SettingsRead), settingsDoc("Modules and whether they are on"),
		api.Returns(200, modulesResponse{}))
	r.Handle("PUT /api/v1/modules/{id}", m.setModule, api.Require(authz.SettingsManage), api.StepUp(),
		settingsDoc("Turn an optional module on or off"), api.Body(moduleRequest{}), api.Returns(200, moduleResponse{}))
	m.panelPortRoutes(r)
	m.panelListenRoutes(r)
}

// loginResponse documents both shapes of a successful POST /auth/login.
type loginResponse struct {
	userResponse
	SessionKey     string `json:"sessionKey,omitempty"`
	DeviceKey      string `json:"deviceKey,omitempty"`
	ElevatedUntil  int64  `json:"elevatedUntil,omitempty"`
	StepUpRequired bool   `json:"stepUpRequired,omitempty"`
	MFARequired    bool   `json:"mfaRequired,omitempty"`
	MFAToken       string `json:"mfaToken,omitempty"`
}

// Authenticator resolves a browser session, or an API token presented as
// "Authorization: Bearer", to a principal. Token requests never consult
// cookies.
//
// A session takes the cookie and the session key in its header, both: the
// cookie also reaches whatever else answers on the panel's host name (a
// website on another port), the key does not. On the routes that take
// tickets, a one-time ticket in the address may stand in for the key.
// Whatever is missing or wrong, the answer says nothing about the other
// half.
//
// The session lifetimes, the token policy and the sign-in limits in force
// come from settings.
func Authenticator(db *sql.DB, settings *Settings) api.Authenticator {
	inner := authenticator(db, settings)
	return func(r *http.Request) (*api.Principal, error) {
		p, err := inner(r)
		// For the security check-up: a request of an administrator's
		// browser session through a proxy that is not trusted. Only
		// theirs: they are the ones the hint is for, and the ones who
		// reach the panel through their own proxy; another role or a
		// token must not be able to raise it.
		if err == nil && p != nil && p.Role == string(authz.Admin) && !p.IsToken() && p.SessionID != "" {
			settings.clients.NoteForwarded(r)
		}
		return p, err
	}
}

func authenticator(db *sql.DB, settings *Settings) api.Authenticator {
	lifetimes := settings.Lifetimes
	return func(r *http.Request) (*api.Principal, error) {
		if api.IsBearer(r) {
			return tokenPrincipal(r, db, settings)
		}
		c, err := r.Cookie(auth.CookieName)
		if err != nil || c.Value == "" {
			return nil, api.ErrUnauthenticated
		}
		var s *auth.Session
		var u *auth.User
		key := r.Header.Get(api.SessionHeader)
		ticket := ""
		if key == "" && api.TakesTicket(r.Context()) {
			ticket = r.URL.Query().Get(api.TicketParam)
		}
		switch {
		case key != "":
			s, u, err = auth.LookupSession(r.Context(), db, lifetimes(), c.Value, key)
		case ticket != "":
			s, u, err = auth.RedeemTicket(r.Context(), db, lifetimes(), c.Value, ticket, auth.TicketTarget(r.URL.Path, r.URL.Query(), api.TicketParam))
		default:
			return nil, api.ErrUnauthenticated
		}
		if errors.Is(err, auth.ErrSessionInvalid) {
			return nil, api.NewError(http.StatusUnauthorized, "auth.session_expired", nil)
		}
		if err != nil {
			return nil, err
		}
		return &api.Principal{
			UserID: u.ID, Username: u.Username, Locale: u.Locale, Role: u.Role, TOTPEnabled: u.TOTPEnabled,
			SessionID: s.ID, Token: c.Value, ElevatedUntil: s.ElevatedUntil, Source: "web",
		}, nil
	}
}

// tokenPrincipal authenticates an API token; repeated bad tokens from one
// address are throttled like failed sign-ins. A token refused for going
// unused too long (auth.ErrTokenIdle) is the right secret: it counts as
// no failure, and its holder is told why.
func tokenPrincipal(r *http.Request, db *sql.DB, settings *Settings) (*api.Principal, error) {
	ctx := r.Context()
	keys := addressKeys(r)
	if wait, err := auth.LockedFor(ctx, db, keys...); err != nil {
		return nil, err
	} else if wait > 0 {
		noteTokenFailure(r, signInLocked)
		return nil, modutil.RateLimited(wait)
	}
	policy := settings.TokenPolicy()
	t, u, err := auth.LookupToken(ctx, db, api.BearerToken(r), api.ClientIP(r), policy)
	if errors.Is(err, auth.ErrTokenIdle) {
		// Its owner's automation, not a guess: no failed sign-in line and
		// no probe line, or the owner's host would be banned for a policy
		// the administrator set; the answer says why.
		noteTokenIdle(r)
		return nil, api.NewError(http.StatusUnauthorized, "auth.token_idle", map[string]any{"days": policy.IdleDays})
	}
	if errors.Is(err, auth.ErrTokenInvalid) {
		// Logged once the answer is done (Chain): one that did not come
		// through the entry is a probe instead.
		noteTokenFailure(r, signInToken)
		if err := auth.RecordFailure(ctx, db, settings.Throttle(), keys...); err != nil {
			return nil, err
		}
		return nil, modutil.MapError(err, nil)
	}
	if err != nil {
		return nil, err
	}
	scopes := append([]string{}, t.Permissions...) // non-nil marks a token principal
	return &api.Principal{
		UserID: u.ID, Username: u.Username, Locale: u.Locale, Role: u.Role, TOTPEnabled: u.TOTPEnabled,
		Scopes: scopes, Source: "api",
	}, nil
}

// attempt takes an attempt slot on the throttle keys before credentials
// are checked (see auth.Attempt): the attempt already counts as a failure,
// so a failed check needs nothing more than failed.
func (m *Module) attempt(r *http.Request, keys ...string) error {
	wait, err := auth.Attempt(r.Context(), m.DB, m.Settings.Throttle(), keys...)
	if err != nil {
		return err
	}
	if wait > 0 {
		return modutil.RateLimited(wait)
	}
	return nil
}

// signInAttempt is attempt for a sign-in as username: one refused because
// a key is locked is a failed sign-in for the log (logFailedSignIn).
func (m *Module) signInAttempt(r *http.Request, username string, keys ...string) error {
	err := m.attempt(r, keys...)
	var ae *api.Error
	if errors.As(err, &ae) && ae.Status == http.StatusTooManyRequests {
		m.logFailedSignIn(r, username, signInLocked)
	}
	return err
}

// Why a sign-in failed, in its log line.
const (
	// signInCredentials: a wrong password or no such (enabled) account,
	// which the panel does not tell apart.
	signInCredentials = "credentials"
	// signInCode: a wrong two-step or recovery code.
	signInCode = "code"
	// signInLocked: refused unchecked, the address or the account being
	// locked after too many failures.
	signInLocked = "locked"
	// signInBasic: a wrong Basic Auth user name or password (the gate in
	// front of the panel, see CheckBasic).
	signInBasic = "basic"
	// signInToken: an API token that does not exist (or no longer),
	// expired, or not allowed from the address; nothing of it is logged.
	signInToken = "token"
)

// FailedSignInMessage is the message of the log line of a failed sign-in.
const FailedSignInMessage = "sign-in failed"

// logFailedSignIn writes one line to cairn-web's log (the system journal
// under systemd) for each failed sign-in, for tools that block addresses,
// such as fail2ban. The line keeps this form, with the address before
// anything the client chose:
//
//	level=WARN msg="sign-in failed" remote=<address> reason=<credentials|code|basic|token|locked> user=<name>
//
// The name is the one tried, cut short and cleaned like in the audit log,
// and quoted when it holds spaces, quotes or "=". Passwords and codes are
// never logged.
func (m *Module) logFailedSignIn(r *http.Request, username, reason string) {
	writeFailedSignIn(m.Log, r, username, reason)
}

// writeFailedSignIn writes the line of logFailedSignIn to log.
func writeFailedSignIn(log *slog.Logger, r *http.Request, username, reason string) {
	log.Warn(FailedSignInMessage, "remote", api.ClientIP(r), "reason", reason, "user", logName(username))
}

// failed announces a lockout when the failed check (counted by attempt)
// locked one of the keys. One notice per address: the name tried is the
// sender's to choose, and a new one for every attempt must not make each
// a new notice.
func (m *Module) failed(r *http.Request, username string, keys ...string) {
	wait, err := auth.LockedFor(r.Context(), m.DB, keys...)
	if err == nil && wait > 0 {
		ip := api.ClientIP(r)
		m.Events.Publish(events.Event{
			Type: events.SecurityLockout, Level: events.Warning, DedupeKey: "lockout:" + auth.IPKey(ip),
			Params: map[string]any{"username": logName(username), "ip": ip, "minutes": int(wait.Round(time.Minute) / time.Minute)},
		})
	}
}

// maxLogName bounds a username as tried, where it is recorded.
const maxLogName = 64

// logName is a username someone tried, as recorded in the audit log and a
// lockout notice: any text an anonymous client sent, so cut short and
// without control characters (line breaks, terminal escapes).
func logName(name string) string {
	return clip(name, maxLogName)
}

// clip makes text a client sent fit for a record or a message: valid
// UTF-8 without control characters, at most limit bytes.
func clip(s string, limit int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, "\uFFFD"))
	if len(s) <= limit {
		return s
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// finishTimeout bounds what a sign-in still does once its credentials are
// checked: a few database writes.
const finishTimeout = 15 * time.Second

// finish gives what is left of a request whose credentials have been
// checked a context of its own. A client that goes away now, or half-closes
// its connection to end the request's context, must leave the attempt
// audited, the lockout announced and the throttle up to date; and with the
// right password it must not get an error where a wrong one gets an
// answer, which would tell the two apart.
func finish(r *http.Request) (*http.Request, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), finishTimeout)
	return r.WithContext(ctx), cancel
}

// knownDevice reports whether this browser signed in as username before:
// it sends the device cookie and, in its header, the device key.
func (m *Module) knownDevice(r *http.Request, username string) (bool, error) {
	c, err := r.Cookie(auth.DeviceCookieName)
	if err != nil {
		return false, nil
	}
	return auth.KnownDevice(r.Context(), m.DB, c.Value, r.Header.Get(api.DeviceHeader), username)
}

// signInKeys are the throttle keys of a sign-in as username: the address,
// and the username unless this browser signed in as it before (a known
// device), whose owner others must not be able to lock out.
func (m *Module) signInKeys(r *http.Request, username string) ([]string, error) {
	keys := addressKeys(r)
	known, err := m.knownDevice(r, username)
	if err != nil {
		return nil, err
	}
	if !known {
		keys = append(keys, auth.UserKey(username))
	}
	return keys, nil
}

// maxDeviceText bounds the browser's description (its User-Agent) in a
// sign-in notice, as the session list keeps it.
const maxDeviceText = 256

// announceLogin publishes a completed sign-in, before it is audited and
// before signIn records the browser as a known device of the account.
// From a known browser and a network the account signed in from recently
// it is security.login at info level. From any other browser it is
// security.login_new_device, with the browser's description; from a
// known browser on a network the account did not sign in from within
// auth.SignInMemory, security.login_new_network, with the network. Both
// are at warning level, so that a channel with the default minimum level
// hears of them. First-run setup announces nothing, makes its browser
// known and is in the audit log with its address, so the first sign-in
// after it from there is neither.
func (m *Module) announceLogin(r *http.Request, u *auth.User) {
	ip := api.ClientIP(r)
	known, err := m.knownDevice(r, u.Username)
	if err != nil {
		// Rather a warning too many than a new device unannounced.
		m.Log.Error("checking for a known device failed", "user", u.Username, "remote", ip, "err", err)
	}
	if !known {
		m.Events.Publish(events.Event{Type: events.SecurityLoginNewDevice, Level: events.Warning,
			Params: map[string]any{"username": u.Username, "ip": ip, "device": clip(r.UserAgent(), maxDeviceText)}})
		return
	}
	if network, fresh := m.newNetwork(r.Context(), u, ip); fresh {
		m.Events.Publish(events.Event{Type: events.SecurityLoginNewNetwork, Level: events.Warning,
			Params: map[string]any{"username": u.Username, "ip": ip, "network": network}})
		return
	}
	m.Events.Publish(events.Event{Type: events.SecurityLogin, Level: events.Info,
		Params: map[string]any{"username": u.Username, "ip": ip}})
}

// newNetwork reports whether the account did not sign in from the network
// of ip (auth.SignInNetwork) within auth.SignInMemory, as the audit log
// has its sign-ins, and names that network. An address that is not an IP
// address has no network to compare.
func (m *Module) newNetwork(ctx context.Context, u *auth.User, ip string) (string, bool) {
	network, ok := auth.SignInNetwork(ip)
	if !ok {
		return "", false
	}
	addrs, err := audit.SignInAddresses(ctx, m.DB, u.ID, time.Now().Add(-auth.SignInMemory).Unix())
	if err != nil {
		// Rather a warning too many than a new network unannounced.
		m.Log.Error("looking up earlier sign-ins failed", "user", u.Username, "remote", ip, "err", err)
		return network.String(), true
	}
	for _, addr := range addrs {
		if p, ok := auth.SignInNetwork(addr); ok && p == network {
			return "", false
		}
	}
	return network.String(), true
}

func (m *Module) audit(r *http.Request, who modutil.Actor, action, result string, params map[string]any) {
	modutil.Audit(r, m.DB, m.Log, who, action, result, params)
}

type metaResponse struct {
	Version       string   `json:"version"`
	SetupRequired bool     `json:"setupRequired"`
	DefaultLocale string   `json:"defaultLocale"`
	Locales       []string `json:"locales"`
	// Branding is what the page shows before anyone signs in too: the
	// panel's titles and logo (and what the sidebar's server card shows).
	Branding Branding `json:"branding"`
}

func (m *Module) meta(w http.ResponseWriter, r *http.Request) error {
	n, err := auth.CountUsers(r.Context(), m.DB)
	if err != nil {
		return err
	}
	return api.WriteJSON(w, http.StatusOK, metaResponse{
		Version:       buildinfo.Version,
		SetupRequired: n == 0,
		DefaultLocale: m.Settings.DefaultLocale(),
		Locales:       i18n.Supported,
		Branding:      m.Settings.Branding(),
	})
}

type userResponse struct {
	User        *auth.User `json:"user"`
	Permissions []string   `json:"permissions"`
}

func userBody(u *auth.User) userResponse {
	return userResponse{User: u, Permissions: authz.PermissionsOf(u.Role)}
}

// sessionResponse answers a completed sign-in. Only this answer carries the
// session key, and the device key of a browser not seen before; neither is
// logged or audited. The step-up state comes with it, as /auth/me reports
// it, so the page knows it without asking.
type sessionResponse struct {
	userResponse
	SessionKey string `json:"sessionKey"`
	DeviceKey  string `json:"deviceKey,omitempty"`
	stepUpState
	accountState
}

// accountState is where the account stands with the account policies of
// the security settings: the two-step sign-in requirement (the page sends
// an account that has to set it up to the enrolment page, and shows the
// days left before), and the shortest new password.
type accountState struct {
	SecondFactor      auth.SecondFactorState `json:"secondFactor"`
	PasswordMinLength int                    `json:"passwordMinLength"`
}

func (m *Module) accountOf(ctx context.Context, userID int64) (accountState, error) {
	st, err := m.secondFactorOf(ctx, userID)
	if err != nil {
		return accountState{}, err
	}
	return accountState{SecondFactor: st, PasswordMinLength: m.Settings.Accounts().MinPassword}, nil
}

// stepUpState is the step-up state of a session: until when it is
// re-authenticated (Unix seconds, 0 when not), and whether sensitive
// operations ask for that at all (the panel's step-up switch).
type stepUpState struct {
	ElevatedUntil  int64 `json:"elevatedUntil"`
	StepUpRequired bool  `json:"stepUpRequired"`
}

func (m *Module) stepUpOf(elevatedUntil int64) stepUpState {
	if elevatedUntil <= time.Now().Unix() {
		elevatedUntil = 0
	}
	return stepUpState{ElevatedUntil: elevatedUntil, StepUpRequired: m.Settings.StepUpRequired()}
}

type setupRequest struct {
	Token    string `json:"token"`
	Username string `json:"username"`
	Password string `json:"password"`
	Locale   string `json:"locale"`
}

func (m *Module) setup(w http.ResponseWriter, r *http.Request) error {
	var req setupRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		return err
	}
	if req.Locale != "" && !i18n.IsSupported(req.Locale) {
		return localeError(req.Locale)
	}
	done := api.NewError(http.StatusConflict, "setup.already_completed", nil)
	if n, err := auth.CountUsers(r.Context(), m.DB); err != nil {
		return err
	} else if n > 0 {
		return done
	}
	// Tokens are tried like passwords: counted per address, and each wrong
	// one audited without the rest of what was sent.
	keys := addressKeys(r)
	if err := m.attempt(r, keys...); err != nil {
		return err
	}
	if err := auth.CheckNewPassword(req.Password, m.Settings.Accounts().MinPassword); err != nil {
		return modutil.MapError(err, nil)
	}
	u, err := auth.CompleteSetup(r.Context(), m.DB, req.Token, req.Username, req.Password, req.Locale)
	switch {
	case errors.Is(err, auth.ErrSetupDone):
		return done
	case errors.Is(err, auth.ErrSetupToken):
		m.audit(r, modutil.Actor{}, "auth.setup", "setup.invalid_token", nil)
		return api.NewError(http.StatusBadRequest, "setup.invalid_token", nil)
	case err != nil:
		return modutil.MapError(err, nil)
	}
	r, cancel := finish(r)
	defer cancel()
	if err := auth.ResetFailures(r.Context(), m.DB, keys...); err != nil {
		return err
	}
	m.audit(r, modutil.Actor{UserID: u.ID, Username: u.Username}, "auth.setup", "ok", nil)
	// The password was entered a moment ago: the new session starts
	// re-authenticated, so that the first-run wizard's settings (the
	// step-up switch among them) save without asking for it again.
	return m.signIn(w, r, u, true)
}

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type mfaResponse struct {
	MFARequired bool   `json:"mfaRequired"`
	MFAToken    string `json:"mfaToken"`
}

func required(field string) error {
	return api.NewError(http.StatusBadRequest, "validation.invalid", map[string]any{"field": field, "rule": "required"})
}

func (m *Module) login(w http.ResponseWriter, r *http.Request) error {
	var req loginRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		return err
	}
	if req.Username == "" {
		return required("username")
	}
	if req.Password == "" {
		return required("password")
	}
	// A name no account can have is wrong credentials like any other, but
	// gets no throttle key of its own: anyone could make up any number of
	// them, of any size.
	keys := addressKeys(r)
	if auth.ValidateUsername(req.Username) == nil {
		var err error
		if keys, err = m.signInKeys(r, req.Username); err != nil {
			return err
		}
	}
	if err := m.signInAttempt(r, req.Username, keys...); err != nil {
		return err
	}
	// The password check waits for a hashing slot only as long as the
	// client does; what follows it is finished either way.
	u, err := auth.Authenticate(r.Context(), m.DB, req.Username, req.Password)
	r, cancel := finish(r)
	defer cancel()
	ctx := r.Context()
	if errors.Is(err, auth.ErrInvalidCredentials) {
		m.logFailedSignIn(r, req.Username, signInCredentials)
		m.failed(r, req.Username, keys...)
		m.audit(r, modutil.Actor{Username: logName(req.Username)}, "auth.login", "auth.invalid_credentials", nil)
		return api.NewError(http.StatusUnauthorized, "auth.invalid_credentials", nil)
	}
	if err != nil {
		return modutil.MapError(err, nil)
	}
	if u.TOTPEnabled {
		// Password accepted; the attempt stays counted until the second
		// step succeeds.
		token, err := auth.CreateMFAChallenge(ctx, m.DB, u.ID, api.ClientIP(r))
		if err != nil {
			return err
		}
		return api.WriteJSON(w, http.StatusOK, mfaResponse{MFARequired: true, MFAToken: token})
	}
	if err := auth.ResetFailures(ctx, m.DB, keys...); err != nil {
		return err
	}
	// Announced before it is audited: the sign-ins it is compared with are
	// the ones before it.
	m.announceLogin(r, u)
	m.audit(r, modutil.Actor{UserID: u.ID, Username: u.Username}, "auth.login", "ok", nil)
	return m.signIn(w, r, u, false)
}

type loginMFARequest struct {
	MFAToken     string `json:"mfaToken"`
	Code         string `json:"code"`
	RecoveryCode string `json:"recoveryCode"`
}

func (m *Module) loginMFA(w http.ResponseWriter, r *http.Request) error {
	var req loginMFARequest
	if err := api.DecodeJSON(r, &req); err != nil {
		return err
	}
	ctx := r.Context()
	userID, err := auth.MFAChallengeUser(ctx, m.DB, req.MFAToken)
	if err != nil {
		return modutil.MapError(err, nil)
	}
	u, err := auth.UserByID(ctx, m.DB, userID)
	if err != nil || u.Disabled {
		return modutil.MapError(auth.ErrMFAChallengeExpired, nil)
	}
	// The throttle first: a refused attempt does not use up the challenge.
	keys, err := m.signInKeys(r, u.Username)
	if err != nil {
		return err
	}
	if err := m.signInAttempt(r, u.Username, keys...); err != nil {
		return err
	}
	// Claiming spends one of the challenge's attempts before the code is
	// checked, atomically.
	if _, err := auth.ClaimMFAChallenge(ctx, m.DB, req.MFAToken); err != nil {
		return modutil.MapError(err, nil)
	}
	r, cancel := finish(r)
	defer cancel()
	ctx = r.Context()
	method := "totp"
	if req.Code == "" {
		method = "recovery"
	}
	err = auth.VerifySecondFactor(ctx, m.DB, m.Box, u.ID, req.Code, req.RecoveryCode)
	if errors.Is(err, auth.ErrMFAInvalidCode) || errors.Is(err, auth.ErrMFARequired) {
		m.logFailedSignIn(r, u.Username, signInCode)
		m.failed(r, u.Username, keys...)
		m.audit(r, modutil.Actor{UserID: u.ID, Username: u.Username}, "auth.login_mfa", modutil.ErrorCode(err), map[string]any{"method": method})
		return modutil.MapError(err, nil)
	}
	if err != nil {
		return err
	}
	if err := auth.EndMFAChallenge(ctx, m.DB, req.MFAToken); err != nil {
		return err
	}
	if err := auth.ResetFailures(ctx, m.DB, keys...); err != nil {
		return err
	}
	m.announceLogin(r, u) // before the audit, as in login
	m.audit(r, modutil.Actor{UserID: u.ID, Username: u.Username}, "auth.login_mfa", "ok", map[string]any{"method": method})
	return m.signIn(w, r, u, false)
}

func (m *Module) logout(w http.ResponseWriter, r *http.Request) error {
	p, _ := api.PrincipalFrom(r.Context())
	if err := auth.DeleteSession(r.Context(), m.DB, p.Token); err != nil {
		return err
	}
	m.audit(r, modutil.ActorOf(r), "auth.logout", "ok", nil)
	clearCookie(w)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

type meResponse struct {
	userResponse
	stepUpState
	accountState
}

func (m *Module) me(w http.ResponseWriter, r *http.Request) error {
	p, _ := api.PrincipalFrom(r.Context())
	u, err := auth.UserByID(r.Context(), m.DB, p.UserID)
	if err != nil {
		return err
	}
	acc, err := m.accountOf(r.Context(), u.ID)
	if err != nil {
		return err
	}
	return api.WriteJSON(w, http.StatusOK, meResponse{userResponse: userBody(u), stepUpState: m.stepUpOf(p.ElevatedUntil), accountState: acc})
}

type elevateRequest struct {
	// Password re-authenticates an account without two-step sign-in.
	Password string `json:"password,omitempty"`
	// Code is the current TOTP code, which re-authenticates an account
	// with two-step sign-in (recovery codes are not taken).
	Code string `json:"code,omitempty"`
}

type elevateResponse struct {
	ElevatedUntil int64 `json:"elevatedUntil"`
}

// elevate re-authenticates the session for sensitive operations: with the
// current TOTP code when the account has two-step sign-in, otherwise with
// the password. One factor is enough: the session was signed in with all
// of the account's factors, and step-up guards against someone using it
// without the owner, who would need the authenticator (or the password)
// as well. Recovery codes are not taken: they are for signing in after
// losing the authenticator, not for every sensitive action.
func (m *Module) elevate(w http.ResponseWriter, r *http.Request) error {
	var req elevateRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		return err
	}
	ctx := r.Context()
	p, _ := api.PrincipalFrom(ctx)
	if p.IsToken() || p.SessionID == "" {
		// Step-up belongs to interactive sessions; tokens cannot elevate.
		return api.ErrForbidden
	}
	// Asking for the wrong factor is no attempt: the page shows the
	// field the server names and asks again.
	method := "password"
	if p.TOTPEnabled {
		method = "totp"
		if req.Code == "" {
			return modutil.MapError(auth.ErrMFARequired, nil)
		}
	} else if req.Password == "" {
		return required("password")
	}
	// Failures count for this session only: whoever knows the username
	// must not be able to lock its owner out of step-up.
	keys := []string{auth.SessionKey(p.SessionID)}
	if err := m.attempt(r, keys...); err != nil {
		return err
	}
	params := map[string]any{"method": method}
	// The password check waits for a hashing slot only as long as the
	// client does; what follows it is finished either way.
	var err error
	if !p.TOTPEnabled {
		err = auth.CheckPassword(ctx, m.DB, p.UserID, req.Password)
	}
	r, cancel := finish(r)
	defer cancel()
	ctx = r.Context()
	if p.TOTPEnabled {
		err = auth.VerifySecondFactor(ctx, m.DB, m.Box, p.UserID, req.Code, "")
	}
	switch {
	case errors.Is(err, auth.ErrWrongPassword), errors.Is(err, auth.ErrMFAInvalidCode):
		m.failed(r, p.Username, keys...)
		m.audit(r, modutil.ActorOf(r), "auth.elevate", modutil.ErrorCode(err), params)
		return modutil.MapError(err, nil)
	case err != nil:
		return modutil.MapError(err, nil)
	}
	until, err := auth.Elevate(ctx, m.DB, m.Settings.Lifetimes(), p.SessionID)
	if err != nil {
		return err
	}
	if err := auth.ResetFailures(ctx, m.DB, keys...); err != nil {
		return err
	}
	m.audit(r, modutil.ActorOf(r), "auth.elevate", "ok", params)
	return api.WriteJSON(w, http.StatusOK, elevateResponse{ElevatedUntil: until})
}

// signIn starts a session and answers the sign-in: the cookie, and in the
// body the session key that every later request has to send with it. With
// elevated, the session starts re-authenticated (first-run setup).
func (m *Module) signIn(w http.ResponseWriter, r *http.Request, u *auth.User, elevated bool) error {
	lt := m.Settings.Lifetimes()
	token, key, err := auth.CreateSession(r.Context(), m.DB, lt, u.ID, api.ClientIP(r), r.UserAgent())
	if err != nil {
		return err
	}
	if err := auth.TouchLogin(r.Context(), m.DB, u.ID); err != nil {
		return err
	}
	var until int64
	if elevated {
		if until, err = auth.Elevate(r.Context(), m.DB, lt, auth.SessionID(token)); err != nil {
			return err
		}
	}
	acc, err := m.accountOf(r.Context(), u.ID)
	if err != nil {
		return err
	}
	resp := sessionResponse{userResponse: userBody(u), SessionKey: key, stepUpState: m.stepUpOf(until), accountState: acc}
	// The cookie lasts as long as the session was given.
	http.SetCookie(w, &http.Cookie{
		Name: auth.CookieName, Value: token, Path: "/",
		MaxAge: int(lt.Absolute / time.Second), Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
	// The browser came in through the entry path: its access through it
	// starts anew with the session, so that it does not run out midway.
	if m.Entry != nil {
		m.Entry.Renew(w, r)
	}
	// This browser is now a known device of the account (see signInKeys).
	known, err := m.knownDevice(r, u.Username)
	if err != nil {
		return err
	}
	if !known {
		device, deviceKey, err := auth.RememberDevice(r.Context(), m.DB, u.ID)
		if err != nil {
			return err
		}
		http.SetCookie(w, &http.Cookie{
			Name: auth.DeviceCookieName, Value: device, Path: "/",
			MaxAge: int(auth.DeviceLifetime / time.Second), Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
		})
		resp.DeviceKey = deviceKey
	}
	if m.SignedIn != nil {
		m.SignedIn(r, u.Username, u.Role)
	}
	return api.WriteJSON(w, http.StatusOK, resp)
}

type ticketRequest struct {
	// Path is the request the ticket is for: the path and query of a GET
	// that takes tickets, as it will be sent (without the ticket).
	Path string `json:"path"`
}

type ticketResponse struct {
	Ticket string `json:"ticket"`
	// ExpiresIn is how many seconds the ticket waits to be used.
	ExpiresIn int `json:"expiresIn"`
}

// maxTicketPath bounds the address a ticket is asked for; file paths make
// the longest ones.
const maxTicketPath = 16 << 10

// issueTicket trades the session key (this request carried it) for a
// one-time ticket for one request the browser will make by itself. What
// that request needs otherwise (permission, step-up) is checked when the
// ticket is used.
func (m *Module) issueTicket(w http.ResponseWriter, r *http.Request) error {
	var req ticketRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		return err
	}
	p, _ := api.PrincipalFrom(r.Context())
	bad := api.NewError(http.StatusBadRequest, "validation.invalid", map[string]any{"field": "path", "rule": "ticket_path"})
	if req.Path == "" || len(req.Path) > maxTicketPath {
		return bad
	}
	u, err := url.Parse(req.Path)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil || u.Fragment != "" || u.Opaque != "" ||
		!strings.HasPrefix(u.Path, "/") || path.Clean(u.Path) != u.Path || !m.router.TicketRoute(u) {
		return bad
	}
	ticket, err := auth.IssueTicket(r.Context(), m.DB, p.SessionID, auth.TicketTarget(u.Path, u.Query(), api.TicketParam))
	if err != nil {
		return modutil.MapError(err, nil)
	}
	return api.WriteJSON(w, http.StatusOK, ticketResponse{Ticket: ticket, ExpiresIn: int(auth.TicketTTL / time.Second)})
}

func clearCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: auth.CookieName, Value: "", Path: "/", MaxAge: -1, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
}

func localeError(locale string) error {
	return api.NewError(http.StatusBadRequest, "locale.unsupported", map[string]any{"locale": locale})
}
