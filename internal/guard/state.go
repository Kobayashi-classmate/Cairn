// SPDX-License-Identifier: AGPL-3.0-only

package guard

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// historyMax bounds the ended bans kept, however many days of them
// Tuning.HistoryDays asks for.
const historyMax = 10000

// Why a ban ended.
const (
	EndExpired  = "expired"
	EndUnbanned = "unbanned"
	// EndAllowed: its address was put on the list of those never banned,
	// or its source was switched off.
	EndAllowed = "allowed"
)

// Ban is one address blocked for a time.
type Ban struct {
	// Seq numbers the bans as they are made, for readers that want the
	// ones they have not seen.
	Seq uint64 `json:"seq"`
	// Key is the address, or the IPv6 /64, in CIDR form; Set where it is
	// blocked: on every port ("all") or on a service's ("ssh", "panel").
	Key    string `json:"key"`
	Set    string `json:"set"`
	Source string `json:"source"`
	// Start and End are Unix seconds.
	Start int64 `json:"start"`
	End   int64 `json:"end"`
	// Offence counts this address's bans by this source, this one
	// included.
	Offence int    `json:"offence"`
	Reason  string `json:"reason,omitempty"`
	User    string `json:"user,omitempty"`
}

// Record is a ban that ended.
type Record struct {
	Ban
	Ended     int64  `json:"ended"`
	EndReason string `json:"end_reason"`
}

// offence remembers an address's bans by one source.
type offence struct {
	Count int `json:"count"`
	// LastStart is when the last ban began: failures up to then are part
	// of it and never count again (the journal is read again after a
	// restart). LastEnd is when it ends or ended.
	LastStart int64 `json:"last_start"`
	LastEnd   int64 `json:"last_end"`
}

// state is what the daemon keeps on disk.
type state struct {
	Seq      uint64             `json:"seq"`
	Bans     []Ban              `json:"bans"`
	History  []Record           `json:"history"`
	Offences map[string]offence `json:"offences"`
	// Since is the configuration's EnabledSince the bans on record belong
	// to: a configuration with another one starts without them.
	Since int64 `json:"since,omitempty"`
	// Exempt and ExemptSSH keep the exemptions (the key, until when, Unix
	// seconds), also for a while after they ran out: the journal is read
	// again after a restart, and what an address did while it was exempt
	// must not be counted then either.
	Exempt    map[string]int64 `json:"exempt,omitempty"`
	ExemptSSH map[string]int64 `json:"exempt_ssh,omitempty"`
	// Allow is the list of addresses never banned as the last
	// configuration had it, and Unlisted when each network that left it
	// did (Unix seconds): what an address did while it was on the list
	// did not count, and must not when the journal is read again.
	Allow    []string         `json:"allow,omitempty"`
	Unlisted map[string]int64 `json:"unlisted,omitempty"`
	// Made counts the bans made in each hour (hourOf) of the last 30
	// days.
	Made map[int64]int `json:"made,omitempty"`
}

func offenceKey(source, key string) string { return source + "|" + key }

// loadState reads the state; a missing file is an empty state. A file
// that cannot be read as one is an error: the caller starts empty and
// says so, since refusing to start would leave the server unguarded.
func loadState(path string) (state, error) {
	st := state{Offences: map[string]offence{}}
	data, err := os.ReadFile(path) //nolint:gosec // G304: the daemon's own state file.
	if errors.Is(err, fs.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	var read state
	if err := json.Unmarshal(data, &read); err != nil {
		return st, err
	}
	if read.Offences == nil {
		read.Offences = map[string]offence{}
	}
	return read, nil
}

// saveState writes the state so that a crash leaves the old file or the
// new one, never half of one.
func saveState(path string, st state) error {
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".state-*")
	if err != nil {
		return err
	}
	// Gone after the rename; left behind by a failure.
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
