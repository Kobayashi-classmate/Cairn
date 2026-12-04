// SPDX-License-Identifier: AGPL-3.0-only

package tlsutil

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// A panel that listens on this machine only (config: ListenScopeLocal) is
// reached through an SSH tunnel at https://localhost:<port>/, so its
// self-signed certificate is made for that address: the name localhost,
// covering 127.0.0.1 and ::1 as well. That is this mode's access address,
// not the fixed set of loopback names every certificate had before: a
// panel that listens outside never gets them.
//
// The name the certificate had before is kept in LocalPrevNameFile while
// the panel listens locally, and goes back when it listens outside again.
// A name given to the certificate meanwhile (on the certificates page or
// with cairn reset-panel-cert --name) is the administrator's choice and is
// kept either way.
const (
	// LocalName is the name of the certificate for the tunnel.
	LocalName = "localhost"
	// LocalPrevNameFile holds the name the certificate had before it was
	// made for localhost: one line, empty for the host name.
	LocalPrevNameFile = "self-signed-name.before-local"
)

// FollowListenScope makes the self-signed pair in dir fit the scope the
// panel listens in. local: unless that was done already, the name in use
// is kept aside and a pair for localhost is made. Not local: when a pair
// was made for localhost that way and still has that name, a pair with
// the name kept aside is made again. changed reports a new pair. Only the
// self-signed pair is touched: a deployed certificate (ACME or uploaded)
// stays as it is, and is served before it.
func FollowListenScope(dir string, local bool, fallback string, log *slog.Logger) (changed bool, err error) {
	prevFile := filepath.Join(dir, LocalPrevNameFile)
	data, err := os.ReadFile(prevFile) //nolint:gosec // G304: inside the configured data directory.
	switch {
	case err != nil && !errors.Is(err, os.ErrNotExist):
		return false, err
	case local && err == nil:
		// Done before; or the administrator named the certificate since.
		return false, nil
	case local:
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return false, err
		}
		if err := writeAtomic(prevFile, []byte(StoredName(dir)+"\n"), 0o600); err != nil {
			return false, err
		}
		if _, err := RegenerateSelfSigned(dir, LocalName, fallback, log); err != nil {
			return false, err
		}
		return true, nil
	case err != nil:
		// Not local, and nothing was kept aside: nothing to undo.
		return false, nil
	}
	if strings.EqualFold(StoredName(dir), LocalName) {
		prev, err := CleanName(string(data))
		if err != nil {
			prev = ""
		}
		// Put back as it was, without CheckName: a name kept from an
		// earlier version (one that only CleanName passed) is the
		// administrator's as well.
		name := filepath.Join(dir, NameFile)
		if prev == "" {
			err = os.Remove(name)
			if errors.Is(err, os.ErrNotExist) {
				err = nil
			}
		} else {
			err = writeAtomic(name, []byte(prev+"\n"), 0o600)
		}
		if err != nil {
			return false, err
		}
		if _, err := newSelfSigned(dir, prev, fallback, log); err != nil {
			return false, err
		}
		changed = true
	}
	if err := os.Remove(prevFile); err != nil && !errors.Is(err, os.ErrNotExist) {
		return changed, err
	}
	return changed, nil
}

// FollowListenScope is the package's FollowListenScope for the holder's
// directory; a new pair is served at once.
func (h *Holder) FollowListenScope(local bool) (bool, error) {
	h.regen.Lock()
	defer h.regen.Unlock()
	changed, err := FollowListenScope(h.dir, local, h.fallback, h.log)
	if err != nil || !changed {
		return changed, err
	}
	return true, h.reload(true)
}
