// SPDX-License-Identifier: AGPL-3.0-only

// Package audit records who did what. Entries are structured (an action code
// plus parameters) so they can be rendered in the viewer's language later.
// Callers must never put secrets into Params; Record still masks the values
// of parameters whose names say they are secrets and the passwords of URLs,
// in case one does, and bounds what an entry stores (see encodeParams).
package audit

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// Redacted stands for the value of a parameter whose name says it is
	// a secret, and for the password of a URL (MaskURL).
	Redacted = "[redacted]"
	// maxString is the most bytes of a string value an entry keeps; a
	// longer one is cut on a character boundary and ends in
	// truncatedMark.
	maxString     = 2000
	truncatedMark = "…[truncated]"
	// maxParams bounds the encoded parameters of an entry. Parameters
	// still larger once their strings are cut are replaced by a summary
	// (see summarize).
	maxParams = 16 << 10
)

// A parameter's name is read as words: split at every character that is
// not a letter or a digit and where lower case (or a digit) turns to upper
// case, an acronym ending where a capitalized word starts ("APIToken" is
// "api" and "token"); digits stay with the word before them ("sha256",
// "password2"). Words are compared in lower case without trailing digits
// and without a plural "s" or "es".
//
// A name is secret when one of its words is (secretWord) or two of its
// words in a row are (secretPairs), unless it is about a secret rather
// than the secret (metaWords).
//
// suffixWords are the words that make a name secret wherever they stand:
// "password", "newPassword", "password_new", "apiToken", "Set-Cookie",
// "secretKey", "privateKey". A word that ends in one of them counts too,
// for names written in lower case in one word ("apitoken", "newpassword").
var suffixWords = []string{"password", "passwd", "passphrase", "secret", "token", "credential", "authorization",
	"cookie", "private", "hash"}

// wholeWords make a name secret as words of their own only: they end too
// many harmless words to count as an ending ("monkey", "hotkey", "bypass",
// "compass", "spin", "gossip"). "dbPass", "DB_PWD", "MYSQL_PWD", "otp",
// "PIN", "basicAuth", "bearer", "jwt", "seed" (of a wallet or a generator),
// "recovery" (as in recovery codes). A name that holds such a word inside
// another ("author", "oauth", "pinned") is not secret: "oauth" names a
// protocol, and what it carries is called a token, which is secret.
//
// "key" is one of them, but "key" alone (or "keys") is not secret: it is
// the key of a setting in the audit of security settings ({"key":
// "security.session_idle"}) and a count of Redis keys ({"keys": 3}).
var wholeWords = []string{"key", "pass", "pwd", "otp", "totp", "hotp", "pin", "seed", "dsn", "jwt", "bearer", "auth",
	"recovery"}

// secretPairs are two words that make a name secret together, in a row
// ("connectionString", "CONN_STR", "otpCode") or written as one word in
// lower case ("connectionstring", "apikey", "requirepass", the Redis
// password directive, and "masterauth", that of its replicas). "code"
// alone is not secret: the audit uses it for result and error codes
// ("code", "errorCode", "exitCode", "statusCode"); a code that signs in
// or recovers an account is.
var secretPairs = [][2]string{
	{"api", "key"}, {"access", "key"}, {"private", "key"}, {"secret", "key"}, {"session", "key"}, {"device", "key"},
	{"signing", "key"}, {"encryption", "key"}, {"master", "key"}, {"ssh", "key"}, {"auth", "key"}, {"license", "key"},
	{"connection", "string"}, {"conn", "str"}, {"db", "pass"}, {"db", "pwd"}, {"require", "pass"}, {"master", "auth"},
	{"otp", "code"}, {"totp", "code"}, {"recovery", "code"}, {"verification", "code"}, {"auth", "code"}, {"mfa", "code"},
	{"backup", "code"}, {"reset", "code"}, {"pass", "code"},
}

// metaWords, as the last word of a name of more than one word, make it
// name something about a secret rather than the secret: "tokenId",
// "token_name", "keyType", "keyPrefix", "keySha256" (the Redis audit names
// a key by its hash), "secretChanged", "passwordSet", "privateKeyPath",
// "authMethod", "authProvider", "authRequired", "authUser".
var metaWords = []string{"id", "name", "type", "kind", "prefix", "fingerprint", "sha", "md", "length", "len", "size",
	"count", "changed", "set", "enabled", "expiry", "expire", "created", "updated", "at", "ttl", "policy", "mode",
	"file", "path", "version", "algorithm", "method", "scheme", "provider", "source", "status", "state", "required",
	"user", "username"}

// SecretName reports whether a name reads as secret material, by the rule
// the audit log masks parameters with (secretName): for callers that
// record text holding names and values of their own, such as a command
// line's KEY=value arguments.
func SecretName(name string) bool { return secretName(name) }

// EndsInSecret reports whether a name ends in secret material: its last
// word, or its last two words, are secret by the rule of SecretName. This
// is how a command-line flag that takes a secret is named ("--password",
// "--db-password", "--api-key", "--requirepass"), unlike one that takes
// something else about it ("--password-file", "--key-file") or none
// ("--password-stdin"). "key" alone does not end in a secret, as it is no
// secret name either.
func EndsInSecret(name string) bool {
	words := splitName(name)
	n := len(words)
	switch {
	case n == 0, n == 1 && isWord(words[0], "key"):
		return false
	case secretWord(words[n-1]):
		return true
	}
	return n > 1 && secretPair(words[n-2], words[n-1])
}

// secretName reports whether the parameter k names secret material.
func secretName(k string) bool {
	words := splitName(k)
	switch {
	case len(words) == 0:
		return false
	case len(words) == 1 && isWord(words[0], "key"):
		return false
	case len(words) > 1 && slices.ContainsFunc(metaWords, func(m string) bool { return isWord(words[len(words)-1], m) }):
		return false
	}
	for i, w := range words {
		if secretWord(w) || i > 0 && secretPair(words[i-1], w) {
			return true
		}
	}
	return false
}

// secretWord reports whether the word w is secret on its own: one of
// wholeWords, ending in one of suffixWords, or one of secretPairs written
// as one word.
func secretWord(w string) bool {
	if slices.ContainsFunc(wholeWords, func(x string) bool { return isWord(w, x) }) ||
		slices.ContainsFunc(secretPairs, func(p [2]string) bool { return isWord(w, p[0]+p[1]) }) {
		return true
	}
	for _, s := range forms(w) {
		if slices.ContainsFunc(suffixWords, func(x string) bool { return strings.HasSuffix(s, x) }) {
			return true
		}
	}
	return false
}

// secretPair reports whether the words a and b, in this order, are one of
// secretPairs.
func secretPair(a, b string) bool {
	return slices.ContainsFunc(secretPairs, func(p [2]string) bool { return isWord(a, p[0]) && isWord(b, p[1]) })
}

// MaskURL replaces the password of every URL in s that carries one
// ("postgres://user:pw@host/db", "redis://:pw@host:6379") by Redacted and
// keeps the rest as written ("postgres://user:[redacted]@host/db"). It
// reports whether it replaced one. A URL with a user and no password
// ("ssh://git@host/") stays. A URL is a scheme (a letter, then letters,
// digits, "+", "-" or "."), "://" and an authority that ends at the first
// "/", "?", "#" or space, as URL parsers read it: a password holding one
// of these unescaped is not recognised.
func MaskURL(s string) (string, bool) {
	if !strings.Contains(s, "://") {
		return s, false
	}
	var b strings.Builder
	changed := false
	rest := s
	for {
		i := strings.Index(rest, "://")
		if i < 0 {
			break
		}
		start := i + len("://")
		j := i
		for j > 0 && schemeChar(rest[j-1]) {
			j--
		}
		for j < i && !isASCIILetter(rest[j]) {
			j++
		}
		end := strings.IndexFunc(rest[start:], func(r rune) bool { return r == '/' || r == '?' || r == '#' || unicode.IsSpace(r) })
		if end < 0 {
			end = len(rest) - start
		}
		authority := rest[start : start+end]
		if at := strings.LastIndex(authority, "@"); j < i && at >= 0 {
			if user, pw, ok := strings.Cut(authority[:at], ":"); ok && pw != "" && pw != Redacted {
				b.WriteString(rest[:start])
				b.WriteString(user)
				b.WriteString(":" + Redacted)
				rest = rest[start+at:]
				changed = true
				continue
			}
		}
		b.WriteString(rest[:start])
		rest = rest[start:]
	}
	if !changed {
		return s, false
	}
	b.WriteString(rest)
	return b.String(), true
}

func schemeChar(c byte) bool {
	return isASCIILetter(c) || '0' <= c && c <= '9' || c == '+' || c == '-' || c == '.'
}

func isASCIILetter(c byte) bool { return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' }

// splitName splits a parameter name into its words, in lower case.
func splitName(name string) []string {
	var words []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			words = append(words, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	rs := []rune(name)
	for i, r := range rs {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush()
			continue
		}
		if unicode.IsUpper(r) && len(cur) > 0 {
			prev := cur[len(cur)-1]
			acronymEnd := unicode.IsUpper(prev) && i+1 < len(rs) && unicode.IsLower(rs[i+1])
			if !unicode.IsUpper(prev) || acronymEnd {
				flush()
			}
		}
		cur = append(cur, r)
	}
	flush()
	return words
}

// forms are the ways a word is compared: without trailing digits, and
// that also without a plural "s" or "es".
func forms(w string) []string {
	w = strings.TrimRightFunc(w, unicode.IsDigit)
	out := []string{w}
	if s, ok := strings.CutSuffix(w, "s"); ok && s != "" {
		out = append(out, s)
		if es, ok := strings.CutSuffix(w, "es"); ok && es != "" {
			out = append(out, es)
		}
	}
	return out
}

// isWord reports whether the word w is want, in one of its forms.
func isWord(w, want string) bool {
	return slices.Contains(forms(w), want)
}

// encodeParams encodes parameters for storing:
//
//   - The values of secret names (secretName) are masked, at any depth, in
//     maps and lists, typed maps and structs alike: strings, numbers (a PIN
//     or a one-time code is one), lists and objects. A flag, null or an
//     empty string of that name stays ("password": true records that one
//     was set); a count is named as one ("tokenCount", not "tokens").
//   - The password of a URL in any string, under any name, is masked
//     (MaskURL).
//   - A string longer than maxString bytes is cut and marked (truncate).
//   - Parameters still longer than maxParams once encoded are replaced by a
//     summary (summarize).
//
// Parameters that need none of this are stored exactly as json.Marshal
// encodes them. Otherwise they are encoded again from their decoded form:
// values keep their bytes, but the fields of a struct come in the order of
// their names, as those of a map do.
func encodeParams(params map[string]any) ([]byte, error) {
	data, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	// Decoded again, so that structs and typed maps are seen by the names
	// they are stored under; numbers keep their digits.
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v map[string]any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if _, changed := scrub(v); changed {
		if data, err = json.Marshal(v); err != nil {
			return nil, err
		}
	}
	if len(data) > maxParams {
		return summarize(v, len(data))
	}
	return data, nil
}

// scrub masks the values of secret names and the passwords of URLs and
// cuts long strings in v, in place where v is a map or a list, and returns
// v as it is now and whether it changed.
func scrub(v any) (any, bool) {
	changed := false
	switch v := v.(type) {
	case map[string]any:
		for k, e := range v {
			if secretName(k) && holdsValue(e) {
				v[k] = Redacted
				changed = true
				continue
			}
			if n, c := scrub(e); c {
				v[k] = n
				changed = true
			}
		}
	case []any:
		for i, e := range v {
			if n, c := scrub(e); c {
				v[i] = n
				changed = true
			}
		}
	case string:
		s, c := MaskURL(v)
		if len(s) > maxString {
			s, c = truncate(s), true
		}
		return s, c
	}
	return v, changed
}

// truncate cuts s to at most maxString bytes, not inside a character, and
// marks the cut.
func truncate(s string) string {
	n := maxString
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + truncatedMark
}

// summarize stands for parameters too large to store: {"_truncated": true,
// "_bytes": <their encoded size>} and, in the order of their names, as
// many of their top-level flags, numbers and strings (already cut) as fit
// in maxParams. Lists and maps are left out whole: what a reader needs to
// tell the entry from others (a name, an ID, a path) is a scalar.
func summarize(v map[string]any, size int) ([]byte, error) {
	out := map[string]any{"_truncated": true, "_bytes": size}
	keys := make([]string, 0, len(v))
	for k := range v {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if _, taken := out[k]; taken {
			continue
		}
		switch e := v[k].(type) {
		case nil, bool, json.Number, string:
			out[k] = e
			data, err := json.Marshal(out)
			if err != nil {
				return nil, err
			}
			if len(data) > maxParams {
				delete(out, k)
			}
		}
	}
	return json.Marshal(out)
}

// holdsValue reports whether a parameter's value could be a secret: not a
// flag or nothing. A number can be (a PIN, a one-time code).
func holdsValue(v any) bool {
	switch v := v.(type) {
	case nil, bool:
		return false
	case string:
		return v != ""
	}
	return true
}

// Entry is one audit record.
type Entry struct {
	ID       int64          `json:"id"`
	TS       int64          `json:"ts"`
	UserID   int64          `json:"userId"`
	Username string         `json:"username"`
	Action   string         `json:"action"`
	Params   map[string]any `json:"params"`
	Result   string         `json:"result"` // "ok" or an error code
	Remote   string         `json:"remote"`
	Source   string         `json:"source"` // web | cli | helper
}

// Record stores e. Failing to audit is reported to the caller, which decides
// whether the surrounding operation may proceed.
func Record(ctx context.Context, db *sql.DB, e Entry) error {
	params := []byte("{}")
	if len(e.Params) > 0 {
		var err error
		if params, err = encodeParams(e.Params); err != nil {
			return err
		}
	}
	if e.Source == "" {
		e.Source = "web"
	}
	var uid any
	if e.UserID > 0 {
		uid = e.UserID
	}
	_, err := db.ExecContext(ctx,
		`INSERT INTO audit_log(ts, user_id, username, action, params, result, remote_addr, source)
		 VALUES(?, ?, ?, ?, ?, ?, ?, ?)`,
		time.Now().Unix(), uid, e.Username, e.Action, string(params), e.Result, e.Remote, e.Source)
	return err
}

// Filter narrows a listing. Zero values mean "no filter".
type Filter struct {
	Before       int64  // only entries with id < Before
	Username     string // exact match
	ActionPrefix string // e.g. "auth." or "users.create"
	// Result is "ok" (succeeded) or "failed" (any error code).
	Result string
	Since  int64 // only entries at or after this Unix time
	Until  int64 // only entries before this Unix time
	Limit  int   // 1..200, default 50
}

// List returns entries newest first, plus the cursor for the next page
// (0 when there are no more entries).
func List(ctx context.Context, db *sql.DB, f Filter) ([]Entry, int64, error) {
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var where []string
	var args []any
	if f.Before > 0 {
		where = append(where, "id < ?")
		args = append(args, f.Before)
	}
	if f.Username != "" {
		where = append(where, "username = ?")
		args = append(args, f.Username)
	}
	if f.ActionPrefix != "" {
		where = append(where, `action LIKE ? ESCAPE '\'`)
		args = append(args, escapeLike(f.ActionPrefix)+"%")
	}
	switch f.Result {
	case "ok":
		where = append(where, "result = 'ok'")
	case "failed":
		where = append(where, "result <> 'ok'")
	}
	if f.Since > 0 {
		where = append(where, "ts >= ?")
		args = append(args, f.Since)
	}
	if f.Until > 0 {
		where = append(where, "ts < ?")
		args = append(args, f.Until)
	}
	query := `SELECT id, ts, COALESCE(user_id, 0), username, action, params, result, remote_addr, source FROM audit_log`
	if len(where) > 0 {
		// Only the fixed clause literals above are joined; every value is a
		// bound parameter.
		query += " WHERE " + strings.Join(where, " AND ") //nolint:gosec // G202: see above.
	}
	query += " ORDER BY id DESC LIMIT ?"
	args = append(args, limit+1)

	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []Entry{}
	for rows.Next() {
		var e Entry
		var params string
		if err := rows.Scan(&e.ID, &e.TS, &e.UserID, &e.Username, &e.Action, &params, &e.Result, &e.Remote, &e.Source); err != nil {
			return nil, 0, err
		}
		if err := json.Unmarshal([]byte(params), &e.Params); err != nil || e.Params == nil {
			e.Params = map[string]any{}
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	var next int64
	if len(out) > limit {
		out = out[:limit]
		next = out[limit-1].ID
	}
	return out, next, nil
}

// Get returns one entry, or ok false when there is none with that id.
func Get(ctx context.Context, db *sql.DB, id int64) (Entry, bool, error) {
	entries, _, err := List(ctx, db, Filter{Before: id + 1, Limit: 1})
	if err != nil || len(entries) == 0 || entries[0].ID != id {
		return Entry{}, false, err
	}
	return entries[0], true, nil
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// signInQuery finds the addresses of SignInAddresses. Its conditions on
// action and result are those of the partial index audit_log_signins,
// word for word, so that it uses the index.
const signInQuery = `SELECT DISTINCT remote_addr FROM audit_log
	WHERE action IN ('auth.setup', 'auth.login', 'auth.login_mfa') AND result = 'ok' AND user_id = ? AND ts >= ?`

// SignInAddresses returns the addresses a user signed in from at or after
// since (Unix seconds), as the audit log records them: completed sign-ins,
// with a password alone or with a second step, and first-run setup, which
// signs its administrator in. Each address once, in no particular order.
func SignInAddresses(ctx context.Context, db *sql.DB, userID, since int64) ([]string, error) {
	rows, err := db.QueryContext(ctx, signInQuery, userID, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var addr string
		if err := rows.Scan(&addr); err != nil {
			return nil, err
		}
		out = append(out, addr)
	}
	return out, rows.Err()
}
