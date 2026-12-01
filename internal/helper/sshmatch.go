// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// Match blocks ------------------------------------------------------------
//
// sshd -T prints the settings of a connection no Match block applies to.
// A block such as
//
//	Match User deploy
//	    PasswordAuthentication yes
//
// lets deploy sign in with a password while sshd -T, and the panel with
// it, says passwords are off. To find such blocks the panel reads sshd's
// files the way sshd does: sshd_config, and the files its Include lines
// name where they stand.

const (
	// sshConfigDepth is how deep Include lines are followed (sshd's limit).
	sshConfigDepth = 16
	// sshConfigFiles bounds the files read for one look, sshConfigSize
	// what is read of each.
	sshConfigFiles = 256
	sshConfigSize  = 1 << 20
	// sshMatchMax bounds the blocks reported, sshCriteriaMax the text of
	// one block's criteria.
	sshMatchMax    = 20
	sshCriteriaMax = 200
)

// sshConfigLine splits a line of sshd's configuration into its keyword
// (in lower case) and its arguments; the keyword is "" for a blank line or
// a comment. As sshd reads it, "=" may stand between the keyword and the
// arguments, and an argument starting with "#" starts a comment.
func sshConfigLine(line string) (string, []string) {
	line = strings.TrimSpace(line)
	if line == "" || line[0] == '#' {
		return "", nil
	}
	end := strings.IndexFunc(line, func(r rune) bool { return r == '=' || unicode.IsSpace(r) })
	if end < 0 {
		return strings.ToLower(line), nil
	}
	key := strings.ToLower(line[:end])
	rest := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line[end:]), "="))
	var args []string
	for _, f := range strings.Fields(rest) {
		if strings.HasPrefix(f, "#") {
			break
		}
		args = append(args, strings.Trim(f, `"`))
	}
	return key, args
}

// passwordMatches lists the Match blocks that let passwords in: those
// that turn PasswordAuthentication on, or keyboard-interactive while sshd
// asks for passwords through PAM (usePAM; UsePAM itself cannot be set in
// a Match block).
func (s *SSH) passwordMatches(usePAM bool) []helperapi.SSHPasswordMatch {
	w := sshMatchWalk{s: s, usePAM: usePAM, found: []helperapi.SSHPasswordMatch{}}
	w.file(sshMainConfig, nil, 0)
	return w.found
}

type sshMatchWalk struct {
	s      *SSH
	usePAM bool
	read   int
	found  []helperapi.SSHPasswordMatch
}

// file reads one file of sshd's configuration. block is the Match block
// the Include line that names the file stands in (nil outside one): the
// file's lines belong to it until a Match line of the file's own, and a
// block started in the file ends with it.
func (w *sshMatchWalk) file(name string, block *helperapi.SSHPasswordMatch, depth int) {
	if depth > sshConfigDepth || w.read >= sshConfigFiles {
		return
	}
	w.read++
	p := w.s.path(name)
	// Only files: opening a FIFO would wait for a writer.
	if info, err := os.Stat(p); err != nil || !info.Mode().IsRegular() {
		return
	}
	f, err := os.Open(p) //nolint:gosec // G304: the files sshd's own configuration names.
	if err != nil {
		return
	}
	data, err := io.ReadAll(io.LimitReader(f, sshConfigSize))
	_ = f.Close()
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(data), "\n") {
		key, args := sshConfigLine(line)
		switch key {
		case "match":
			criteria := strings.Join(args, " ")
			if len(criteria) > sshCriteriaMax {
				criteria = strings.ToValidUTF8(criteria[:sshCriteriaMax], "") + "..."
			}
			block = &helperapi.SSHPasswordMatch{File: name, Criteria: criteria}
		case "include":
			for _, pattern := range args {
				for _, included := range w.s.includes(pattern) {
					w.file(included, block, depth+1)
				}
			}
		case "passwordauthentication":
			w.yes(block, args)
		case "kbdinteractiveauthentication", "challengeresponseauthentication":
			if w.usePAM {
				w.yes(block, args)
			}
		}
	}
}

// yes records block when the setting in it is turned on.
func (w *sshMatchWalk) yes(block *helperapi.SSHPasswordMatch, args []string) {
	if block == nil || len(args) == 0 || !strings.EqualFold(args[0], "yes") || len(w.found) >= sshMatchMax {
		return
	}
	for _, m := range w.found {
		if m == *block {
			return
		}
	}
	w.found = append(w.found, *block)
}

// includes are the files an Include pattern names, in the order sshd
// reads them (sorted); a relative pattern is under /etc/ssh.
func (s *SSH) includes(pattern string) []string {
	if !path.IsAbs(pattern) {
		pattern = path.Join("/etc/ssh", pattern)
	}
	matches, err := filepath.Glob(s.path(pattern))
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		rel := strings.TrimPrefix(m, s.Root)
		if !strings.HasPrefix(rel, "/") {
			rel = "/" + rel
		}
		out = append(out, rel)
	}
	return out
}
