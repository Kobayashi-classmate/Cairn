// SPDX-License-Identifier: AGPL-3.0-only

package audit

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

// The parameters callers use today are checked by TestCallSiteParamsKept
// (inventory_test.go), which finds them in the source.

func TestSecretName(t *testing.T) {
	for name, want := range map[string]bool{
		// Secret words, in any case and anywhere in the name.
		"password": true, "PASSWORD": true, "Password": true, "passwd": true, "passphrase": true, "secret": true, "token": true,
		"credential": true, "credentials": true, "authorization": true, "Authorization": true, "cookie": true, "cookies": true,
		"private": true, "hash": true, "hashes": true,
		"apiToken": true, "api_token": true, "API_TOKEN": true, "APIToken": true, "mfaToken": true, "secretKey": true,
		"privateKey": true, "private_key": true, "apiKey": true, "X-Api-Key": true, "accessKey": true, "sshKey": true,
		"keyData": true, "password_new": true, "newPassword": true, "password2": true, "passwordHash": true,
		"Set-Cookie": true, "client-secret": true, "s3Secret": true, "secrets": true, "passwords": true,
		// Written in one word in lower case.
		"apitoken": true, "newpassword": true, "apikey": true, "privatekey": true, "apikeys": true,
		// Words that count as words of their own only.
		"pass": true, "dbPass": true, "DB_PASS": true, "pwd": true, "dbPwd": true, "DB_PWD": true, "MYSQL_PWD": true,
		"NAME_PWD": true, "otp": true, "OTP": true, "totp": true, "pin": true, "PIN": true, "pins": true, "seed": true,
		"dsn": true, "DSN": true, "jwt": true, "bearer": true, "auth": true, "basicAuth": true, "BASIC_AUTH": true,
		"recovery": true, "recoveryCode": true, "recoveryCodes": true, "recovery_codes": true,
		// Two words that are secret together, also as one word.
		"connectionString": true, "CONNECTION_STRING": true, "connectionstring": true, "connStr": true, "connstr": true,
		"dbpass": true, "dbpwd": true, "requirepass": true, "masterauth": true, "otpCode": true, "totpCode": true,
		"verificationCode": true, "authCode": true, "mfaCode": true, "MFA_CODE": true, "backupCode": true,
		"backupCodes": true, "resetCode": true, "passcode": true, "recoverycodes": true,
		// A setting's key, a count of keys, names about a secret, and words
		// that merely end in "key" or contain a secret word's letters.
		"key": false, "keys": false, "KEY": false, "tokenId": false, "token_id": false, "keyId": false, "tokenName": false,
		"token_name": false, "keyType": false, "keyPrefix": false, "keySha256": false, "fingerprint": false,
		"secretChanged": false, "passwordSet": false, "privateKeyPath": false, "tokenIds": false, "monkey": false,
		"hotkey": false, "keyboard": false, "tokenizer": false, "passage": false, "": false, "_": false,
		"bypass": false, "compass": false, "spin": false, "spinner": false, "pinned": false, "author": false,
		"oauth": false, "seeds2x": false, "passwordFile": false, "keyFile": false, "pwdFile": false,
		"authMethod": false, "authProvider": false, "auth_required": false, "authUser": false, "otpEnabled": false,
		"recoveryCodeCount": false, "pinLength": false,
		// "code" alone is a result or an error code; so is "url", whose
		// password is masked by its value (MaskURL).
		"code": false, "codes": false, "errorCode": false, "exitCode": false, "statusCode": false, "error_code": false,
		"url": false, "baseUrl": false, "databaseUrl": false,
	} {
		if got := secretName(name); got != want {
			t.Errorf("secretName(%q) = %v, want %v", name, got, want)
		}
		if SecretName(name) != secretName(name) {
			t.Errorf("SecretName(%q) differs", name)
		}
	}
}

// How a flag that takes a secret is named, and how one that does not.
func TestEndsInSecret(t *testing.T) {
	for name, want := range map[string]bool{
		"password": true, "db-password": true, "api-key": true, "API_KEY": true, "token": true, "requirepass": true,
		"masterauth": true, "pwd": true, "db-pass": true, "pass": true, "otp": true, "conn-str": true, "connection-string": true,
		"recovery-code": true, "secret": true, "no-password": true, // the caller reads "no-" as negation
		"password-stdin": false, "password-file": false, "key-file": false, "key": false, "bypass": false, "compass": false,
		"askpass": false, "token-ttl": false, "code": false, "exit-code": false, "port": false, "": false, "-": false,
	} {
		if got := EndsInSecret(name); got != want {
			t.Errorf("EndsInSecret(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestMaskURL(t *testing.T) {
	for in, want := range map[string]string{
		"postgres://u:pw@h/db":                     "postgres://u:" + Redacted + "@h/db",
		"https://u:p@h/":                           "https://u:" + Redacted + "@h/",
		"redis://:pw@h:6379/0":                     "redis://:" + Redacted + "@h:6379/0",
		"mysql://root:p%40ss@db:3306/app?tls=true": "mysql://root:" + Redacted + "@db:3306/app?tls=true",
		"amqp://u:p@ss@h":                          "amqp://u:" + Redacted + "@h",
		"git+ssh://u:p@h/r.git#main":               "git+ssh://u:" + Redacted + "@h/r.git#main",
		"DATABASE_URL=postgres://u:pw@h/db":        "DATABASE_URL=postgres://u:" + Redacted + "@h/db",
		"from https://a:1@x/ to ftp://b:2@y":       "from https://a:" + Redacted + "@x/ to ftp://b:" + Redacted + "@y",
		// Already masked, no password, no userinfo, no scheme, nothing.
		"postgres://u:" + Redacted + "@h/db": "postgres://u:" + Redacted + "@h/db",
		"ssh://git@h/r":                      "ssh://git@h/r",
		"https://u:@h/":                      "https://u:@h/",
		"https://h/a?x=u:p@q":                "https://h/a?x=u:p@q",
		"https://h:8443/":                    "https://h:8443/",
		"://u:p@h":                           "://u:p@h",
		"u:p@h":                              "u:p@h",
		"\u540d://u:p@h":                     "\u540d://u:p@h",
		"":                                   "",
	} {
		got, changed := MaskURL(in)
		if got != want || changed != (in != want) {
			t.Errorf("MaskURL(%q) = %q, %v; want %q", in, got, changed, want)
		}
	}
}

// The examples of the review: a URL's password, a PIN and a one-time code
// given as numbers are masked; a result code and a flag are kept.
func TestEncodeParamsSecretsByValue(t *testing.T) {
	data, err := encodeParams(map[string]any{"url": "https://u:p@h/", "pin": "1234", "code": 123456, "otp": 123456,
		"password": true, "seed": 42, "token": "", "dsn": nil,
		"nested": map[string]any{"list": []any{"postgres://u:pw@h/db", map[string]any{"MYSQL_PWD": "x", "pinned": 3}}}})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("%5B")) {
		t.Errorf("brackets escaped: %s", data)
	}
	got := decode(t, data)
	for k, want := range map[string]any{"url": "https://u:" + Redacted + "@h/", "pin": Redacted, "otp": Redacted, "seed": Redacted,
		"code": json.Number("123456"), "password": true, "token": "", "dsn": nil} {
		if got[k] != want {
			t.Errorf("%s stored as %v, want %v", k, got[k], want)
		}
	}
	list := got["nested"].(map[string]any)["list"].([]any)
	if list[0] != "postgres://u:"+Redacted+"@h/db" {
		t.Errorf("nested URL stored as %v", list[0])
	}
	if m := list[1].(map[string]any); m["MYSQL_PWD"] != Redacted || m["pinned"] != json.Number("3") {
		t.Errorf("nested map stored as %v", m)
	}
}

func TestSplitName(t *testing.T) {
	for name, want := range map[string]string{
		"apiToken": "api token", "APIToken": "api token", "password_new": "password new", "Set-Cookie": "set cookie",
		"keySha256": "key sha256", "s3Secret": "s3 secret", "maxMemoryMb": "max memory mb", "X-Api-Key": "x api key",
		"security.session_idle": "security session idle",
	} {
		if got := strings.Join(splitName(name), " "); got != want {
			t.Errorf("splitName(%q) = %q, want %q", name, got, want)
		}
	}
}

func decode(t *testing.T, data []byte) map[string]any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v map[string]any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("%v: %s", err, data)
	}
	return v
}

// A value that is neither masked nor cut is stored with the bytes it was
// encoded with, also next to one that is.
func TestKeptValuesUnchanged(t *testing.T) {
	params := map[string]any{
		"token":   "hunter2",
		"name":    "<b>& </b> \u540d\u524d",
		"big":     int64(9007199254740993),
		"ratio":   0.1,
		"exp":     1e21,
		"list":    []any{"a", 1, true, nil, map[string]any{"z": 1, "a": "b"}},
		"changes": []map[string]any{{"key": "security.session_idle", "kind": "duration", "old": 3600, "new": 7200, "reset": false}},
		"labels":  map[string]string{"b": "2", "a": "1"},
	}
	data, err := encodeParams(params)
	if err != nil {
		t.Fatal(err)
	}
	var stored map[string]json.RawMessage
	if err := json.Unmarshal(data, &stored); err != nil {
		t.Fatal(err)
	}
	if string(stored["token"]) != `"[redacted]"` {
		t.Errorf("token stored as %s", stored["token"])
	}
	for k, v := range params {
		if k == "token" {
			continue
		}
		want, _ := json.Marshal(v)
		if !bytes.Equal(stored[k], want) {
			t.Errorf("%s stored as %s, want %s", k, stored[k], want)
		}
	}
}

// Long strings are cut on a character boundary, wherever they are; one of
// maxString bytes is not.
func TestLongStringsCut(t *testing.T) {
	exact := strings.Repeat("a", maxString)
	// "é" is two bytes; the 2000th byte is the first half of one.
	long := strings.Repeat("a", maxString-1) + strings.Repeat("é", 100)
	data, err := encodeParams(map[string]any{"exact": exact, "long": long, "nested": map[string]any{"list": []any{long}}})
	if err != nil {
		t.Fatal(err)
	}
	got := decode(t, data)
	if got["exact"] != exact {
		t.Errorf("a string of maxString bytes was changed")
	}
	want := strings.Repeat("a", maxString-1) + truncatedMark
	if got["long"] != want {
		t.Errorf("long stored as %q…", got["long"].(string)[maxString-8:])
	}
	inner := got["nested"].(map[string]any)["list"].([]any)[0].(string)
	if inner != want || !utf8.ValidString(inner) {
		t.Errorf("nested long string stored as %q", inner[maxString-8:])
	}
	// A cut that falls on a boundary keeps maxString bytes.
	if s := truncate(strings.Repeat("é", maxString)); s != strings.Repeat("é", maxString/2)+truncatedMark {
		t.Errorf("cut on a boundary: %d bytes", len(s))
	}
	// A secret is masked rather than cut.
	data, _ = encodeParams(map[string]any{"password": long})
	if got := decode(t, data); got["password"] != Redacted {
		t.Errorf("long secret stored as %v", got["password"])
	}
	// A URL's password is masked before a long string is cut.
	data, _ = encodeParams(map[string]any{"cmd": "https://u:hunter2@h/" + long})
	if bytes.Contains(data, []byte("hunter2")) {
		t.Errorf("a URL's password was kept in a cut string")
	}
}

// Parameters too large even with their strings cut are summarized: the
// marker, their size and the top-level scalars that fit.
func TestParamsBounded(t *testing.T) {
	var list []any
	for range 20 {
		list = append(list, strings.Repeat("x", maxString))
	}
	params := map[string]any{"a_name": "site", "b_count": 3, "c_flag": true, "d_none": nil, "list": list}
	for _, k := range []string{"p1", "p2", "p3", "p4", "p5", "p6", "p7", "p8", "p9"} {
		params[k] = strings.Repeat("y", 5000)
	}
	data, err := encodeParams(params)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) > maxParams {
		t.Fatalf("stored %d bytes", len(data))
	}
	got := decode(t, data)
	if got["_truncated"] != true {
		t.Fatalf("no marker: %s", data[:200])
	}
	if n, _ := got["_bytes"].(json.Number).Int64(); n <= maxParams {
		t.Errorf("_bytes = %d", n)
	}
	if got["a_name"] != "site" || got["b_count"] != json.Number("3") || got["c_flag"] != true {
		t.Errorf("scalars lost: %v %v %v", got["a_name"], got["b_count"], got["c_flag"])
	}
	if v, ok := got["d_none"]; !ok || v != nil {
		t.Errorf("null lost")
	}
	if _, ok := got["list"]; ok {
		t.Errorf("a list was kept")
	}
	// Cut strings of 2000 bytes: some fit, not all nine.
	kept := 0
	for _, k := range []string{"p1", "p2", "p3", "p4", "p5", "p6", "p7", "p8", "p9"} {
		if v, ok := got[k]; ok {
			kept++
			if v != strings.Repeat("y", maxString)+truncatedMark {
				t.Errorf("%s not cut", k)
			}
		}
	}
	if kept == 0 || kept == 9 {
		t.Errorf("%d of 9 long strings kept", kept)
	}
	// The summary never carries a secret either.
	params["password"] = "hunter2"
	params["e_url"] = "https://u:hunter2@h/"
	data, _ = encodeParams(params)
	if bytes.Contains(data, []byte("hunter2")) {
		t.Errorf("a secret was stored in the summary")
	}
}
