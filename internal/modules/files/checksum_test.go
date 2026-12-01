// SPDX-License-Identifier: AGPL-3.0-only

package files

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
)

// Digests of "remote file".
const (
	remoteSHA256 = "736cf6923460f56b8d6cbae98f1013a53d93e47bca9ef6d76f5a5a3a863217c6"
	remoteSHA1   = "9f2bddcd945d21905499ed4f9ee9085dc2da5ee1"
	remoteMD5    = "bf679f2b2858ae818e5f1207197c416a"
)

func TestParseChecksum(t *testing.T) {
	sha1Hex := strings.Repeat("ab", 20)
	md5Hex := strings.Repeat("0f", 16)
	for _, c := range []struct {
		algorithm, digest string
		want              string // algorithm id, "" for none
		field, rule       string // the validation error, if any
	}{
		{"", "", "", "", ""},
		{"", strings.ToUpper(remoteSHA256), "sha256", "", ""},
		{"sha256", remoteSHA256, "sha256", "", ""},
		{"", sha1Hex, "sha1", "", ""},
		{"sha1", sha1Hex, "sha1", "", ""},
		{"", md5Hex, "md5", "", ""},
		{"md5", md5Hex, "md5", "", ""},
		// The algorithm and the length must agree.
		{"sha256", sha1Hex, "", "checksum", "checksum"},
		{"md5", remoteSHA256, "", "checksum", "checksum"},
		// Lengths of no algorithm, and what is not hex.
		{"", strings.Repeat("a", 63), "", "checksum", "checksum"},
		{"", strings.Repeat("a", 128), "", "checksum", "checksum"},
		{"", strings.Repeat("g", 64), "", "checksum", "checksum"},
		{"", " " + remoteSHA256, "", "checksum", "checksum"},
		{"", "sha256:" + remoteSHA256, "", "checksum", "checksum"},
		{"sha512", strings.Repeat("a", 128), "", "algorithm", "oneof"},
		{"SHA256", remoteSHA256, "", "algorithm", "oneof"},
		{"sha256", "", "", "checksum", "required"},
	} {
		got, ok, err := parseChecksum(c.algorithm, c.digest)
		name := fmt.Sprintf("%q %q", c.algorithm, c.digest)
		if c.field != "" {
			var ae *api.Error
			if !errors.As(err, &ae) || ae.Code != "validation.invalid" || ae.Params["field"] != c.field || ae.Params["rule"] != c.rule {
				t.Errorf("%s: %v, want %s/%s", name, err, c.field, c.rule)
			}
			continue
		}
		if err != nil || ok != (c.want != "") {
			t.Errorf("%s: %v %v", name, ok, err)
			continue
		}
		if ok && (got.alg.id != c.want || got.digest != strings.ToLower(c.digest)) {
			t.Errorf("%s: %s %s", name, got.alg.id, got.digest)
		}
	}
}

func TestDownloadHashes(t *testing.T) {
	check := func(algorithm, digest string) (string, error) {
		t.Helper()
		want, ok, err := parseChecksum(algorithm, digest)
		if err != nil {
			t.Fatal(err)
		}
		h := newDownloadHashes(want, ok)
		if _, err := io.WriteString(h.writer(), "remote file"); err != nil {
			t.Fatal(err)
		}
		var log strings.Builder
		err = h.verify(func(format string, args ...any) { fmt.Fprintf(&log, format, args...) })
		return log.String(), err
	}
	// The SHA-256 is logged with and without a checksum to compare.
	for _, c := range [][2]string{{"", ""}, {"", remoteSHA256}, {"sha256", strings.ToUpper(remoteSHA256)}, {"", remoteSHA1}, {"md5", remoteMD5}} {
		log, err := check(c[0], c[1])
		if err != nil || !strings.Contains(log, "SHA-256: "+remoteSHA256+"\n") {
			t.Errorf("%v: %v\n%s", c, err, log)
		}
		if c[1] != "" && !strings.Contains(log, "checksum matches") {
			t.Errorf("%v: no match logged\n%s", c, log)
		}
	}
	// A wrong checksum fails with what was expected and what arrived.
	wrong := strings.Repeat("0", 40)
	log, err := check("", wrong)
	var ae *api.Error
	if !errors.As(err, &ae) || ae.Code != "file.checksum_mismatch" || ae.Params["algorithm"] != "SHA-1" ||
		ae.Params["expected"] != wrong || ae.Params["actual"] != remoteSHA1 {
		t.Fatalf("mismatch: %v", err)
	}
	if !strings.Contains(log, "SHA-256: "+remoteSHA256) || !strings.Contains(log, "does not match") {
		t.Errorf("mismatch log:\n%s", log)
	}
}
