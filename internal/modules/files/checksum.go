// SPDX-License-Identifier: AGPL-3.0-only

package files

import (
	"crypto/md5"  //nolint:gosec // G501: matches the MD5 sums download sites publish; not used for security.
	"crypto/sha1" //nolint:gosec // G505: matches the SHA-1 sums download sites publish; not used for security.
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"io"
	"net/http"
	"strings"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
)

// A download from a URL can be checked against the checksum its publisher
// gives. SHA-256 is the default; SHA-1 and MD5 are accepted because many
// sites still publish them, but they only show that the transfer went
// right: whoever can change the file can make it match them.

// checksumAlgorithm is a digest a download can be checked against.
type checksumAlgorithm struct {
	id     string // as the API names it
	name   string // as the job log and messages show it
	hexLen int
	new    func() hash.Hash
}

// The hex lengths differ, so a digest's length tells its algorithm.
var checksumAlgorithms = []checksumAlgorithm{
	{id: "sha256", name: "SHA-256", hexLen: 2 * sha256.Size, new: sha256.New},
	{id: "sha1", name: "SHA-1", hexLen: 2 * sha1.Size, new: sha1.New},
	{id: "md5", name: "MD5", hexLen: 2 * md5.Size, new: md5.New},
}

// expectedChecksum is the digest a download must have.
type expectedChecksum struct {
	alg    checksumAlgorithm
	digest string // lower-case hex
}

// parseChecksum reads the checksum a download request asks for: a hex
// digest of the length its algorithm gives; without an algorithm the
// length picks one. ok is false when none is asked for.
func parseChecksum(algorithm, digest string) (want expectedChecksum, ok bool, err error) {
	invalid := func(field, rule string) error {
		return api.NewError(http.StatusBadRequest, "validation.invalid", map[string]any{"field": field, "rule": rule})
	}
	if digest == "" {
		if algorithm != "" {
			return want, false, invalid("checksum", "required")
		}
		return want, false, nil
	}
	digest = strings.ToLower(digest)
	if _, err := hex.DecodeString(digest); err != nil {
		return want, false, invalid("checksum", "checksum")
	}
	for _, alg := range checksumAlgorithms {
		if algorithm != alg.id && (algorithm != "" || len(digest) != alg.hexLen) {
			continue
		}
		if len(digest) != alg.hexLen {
			return want, false, invalid("checksum", "checksum")
		}
		return expectedChecksum{alg: alg, digest: digest}, true, nil
	}
	if algorithm != "" {
		return want, false, invalid("algorithm", "oneof")
	}
	return want, false, invalid("checksum", "checksum")
}

// downloadHashes hashes a download as it is written: always SHA-256, for
// the job log, and the expected checksum's algorithm when there is one.
type downloadHashes struct {
	sha256 hash.Hash
	check  hash.Hash // nil without an expected checksum; sha256 for SHA-256
	want   expectedChecksum
}

func newDownloadHashes(want expectedChecksum, ok bool) *downloadHashes {
	h := &downloadHashes{sha256: sha256.New(), want: want}
	switch {
	case !ok:
	case want.alg.id == "sha256":
		h.check = h.sha256
	default:
		h.check = want.alg.new()
	}
	return h
}

// writer is what the download is copied to besides the file.
func (h *downloadHashes) writer() io.Writer {
	if h.check == nil || h.check == h.sha256 {
		return h.sha256
	}
	return io.MultiWriter(h.sha256, h.check)
}

// verify logs the download's SHA-256 and compares the expected checksum,
// if any: file.checksum_mismatch when it differs.
func (h *downloadHashes) verify(logf func(string, ...any)) error {
	logf("SHA-256: %s\n", hex.EncodeToString(h.sha256.Sum(nil)))
	if h.check == nil {
		return nil
	}
	got := hex.EncodeToString(h.check.Sum(nil))
	if got != h.want.digest {
		logf("The %s checksum does not match: expected %s, got %s. The file is not saved.\n", h.want.alg.name, h.want.digest, got)
		return api.NewError(http.StatusUnprocessableEntity, "file.checksum_mismatch",
			map[string]any{"algorithm": h.want.alg.name, "expected": h.want.digest, "actual": got})
	}
	logf("The %s checksum matches.\n", h.want.alg.name)
	return nil
}
