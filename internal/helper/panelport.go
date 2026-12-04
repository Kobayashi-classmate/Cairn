// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/config"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// Moving the panel to another port -------------------------------------------
//
// The panel's port is the listen address in the configuration, which
// cairn-web reads when it starts. A move is made at once and then waits for
// the browser to confirm it from the new address (see helperapi's
// panelport.go):
//
//  1. The move is written down as pending, with the old listen address and
//     the hash of the token that confirms it, and its rollback timer is
//     started (a transient unit of its own, like a firewall change's),
//     before anything changes. From then on the panel's ports are both
//     the old and the new one (Ports): the firewall lets both in, as far as
//     panel access allows, the port guard guards both, and neither can be
//     given to an app, a stream, SSH or a port forward.
//  2. The firewall is brought up to date, and the new port goes into the
//     configuration.
//  3. cairn-web is restarted, the way an online update restarts it, and
//     listens on the new port only.
//
// The browser is sent to the new address, where the page confirms the move
// with the token (the session key of a tab belongs to its origin, port
// included, so the page there has none). Confirmed, the old port is the
// panel's no more: the firewall stops letting it in and the guard lets it
// go. Not confirmed in time, the timer puts the old listen address back,
// restarts cairn-web on it and records the rollback; the firewall and the
// guard follow. A move found pending when the helper starts or the system
// boots is taken over (Recover): one cut short while it was applied, or
// whose time is up, is rolled back at once, one with time left gets its
// timer again. Every step is written down before the next one, so that
// whatever stops it, the panel ends up on one port with everything else
// following it.
//
// SELinux: cairn-web runs as an unconfined service (its program is bin_t),
// which may listen on any port, so a new port needs no label; the
// installer does not label the port it draws either. A random port avoids
// the ports SELinux gives other services all the same.

const (
	panelPortFile  = "panel-port.json"
	panelPortLock  = "panel-port.lock"
	panelPortUnit  = "cairn-panel-port-"
	panelPortWait  = helperapi.PanelPortConfirmSeconds * time.Second
	panelRandomMin = 30000
	panelRandomMax = 39999
)

// Random panel ports are drawn from 30000-39999: 20000-29999 is where apps
// get their ports from (the installer's draw for the first port may land
// there), and the kernel's range for the local end of outgoing connections
// (32768-60999 by default) is avoided where another port is left: a port
// an outgoing connection holds cannot be listened on. Within the range a
// port is never drawn when something listens on it (TCP or UDP), it is an
// SSH port, an app's, a layer-4 proxy's or the panel's, a port forward
// takes it, a firewall rule names it, or SELinux gives it to another
// service; it is avoided where possible when /etc/services names it.

// PanelPort moves the panel to another port.
type PanelPort struct {
	// ConfigPath is the panel's configuration, whose listen address is
	// the panel's port.
	ConfigPath string
	StateDir   string
	// Firewall lets the panel's ports in (nil: none).
	Firewall *Firewall
	// Sites guards the panel's ports and knows the ports of apps and
	// streams (nil: none).
	Sites      *Sites
	Executable string
	// Root prefixes system paths (tests).
	Root string
	Log  *slog.Logger

	mu     sync.Mutex
	timers map[string]*time.Timer // pending rollbacks without systemd
	now    func() time.Time
}

// panelPortState is what the helper keeps about moves of the panel.
type panelPortState struct {
	Pending      *panelPortPending            `json:"pending,omitempty"`
	LastRollback *helperapi.PanelPortRollback `json:"lastRollback,omitempty"`
	// Listen is a switch of the listen scope waiting for confirmation
	// (panellisten.go); it and Pending never wait at the same time.
	Listen             *panelListenPending            `json:"listen,omitempty"`
	LastListenRollback *helperapi.PanelListenRollback `json:"lastListenRollback,omitempty"`
	// ListenRestart is a restart of cairn-web owed since a switch of the
	// listen scope was made (confirmed, or from the console): written
	// before the restart is tried, cleared once cairn-web is seen
	// listening per the new scope (settleRestart).
	ListenRestart *panelListenRestart `json:"listenRestart,omitempty"`
}

// panelPortPending is a move waiting for its confirmation.
type panelPortPending struct {
	helperapi.PanelPortPending
	// OldListen is the listen address before the move, which a rollback
	// puts back as it was.
	OldListen string `json:"oldListen"`
	// TokenHash is the SHA-256 of the token that confirms the move.
	TokenHash string `json:"tokenHash"`
	// Applying is set until the move is in place: a move found so was cut
	// short, and is rolled back, never confirmed.
	Applying bool `json:"applying,omitempty"`
}

// panelRestart restarts cairn-web without waiting for it (tests replace
// it). The request that moved the panel is still being answered: systemd
// stops cairn-web gracefully, which lets it finish. Without systemd it
// restarts nothing and says so with errPanelNoSystemd: a move of the port
// goes on as before (whoever runs cairn-web by hand restarts it), a
// switch of where the panel listens takes it for a failure, never for
// success (panellisten.go).
var panelRestart = func(ctx context.Context, log io.Writer) error {
	if !systemdRunning() {
		_, _ = fmt.Fprintf(log, "No systemd: %s is not restarted; restart it for it to listen on the new port.\n", panelUnit)
		return errPanelNoSystemd
	}
	ctx, cancel := detached(ctx, fwCommandLimit)
	defer cancel()
	// After a crash loop systemd refuses to start it again for a while.
	_, _ = queryCommand(ctx, "systemctl", "reset-failed", panelUnit)
	return runCommand(ctx, log, "systemctl", "--no-block", "restart", panelUnit)
}

// RegisterPanelPort adds the actions that move the panel.
func RegisterPanelPort(r *Registry, p *PanelPort) {
	Register(r, helperapi.ActionPanelPortStatus, func(context.Context, helperapi.Caller, helperapi.Empty) (helperapi.PanelPortStatus, error) {
		return p.Status(), nil
	})
	Register(r, helperapi.ActionPanelPortRandom, p.random)
	Register(r, helperapi.ActionPanelPortSet, p.set)
	Register(r, helperapi.ActionPanelPortConfirm, p.confirm)
}

func (p *PanelPort) clock() time.Time {
	if p.now != nil {
		return p.now()
	}
	return time.Now()
}

func (p *PanelPort) logf(log io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(log, format+"\n", args...)
}

// lock keeps moves apart, within the helper and across processes (the
// rollback timer runs in a process of its own).
func (p *PanelPort) lock() (func(), error) {
	p.mu.Lock()
	if err := os.MkdirAll(p.StateDir, 0o700); err != nil {
		p.mu.Unlock()
		return nil, err
	}
	fh, err := os.OpenFile(filepath.Join(p.StateDir, panelPortLock), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		p.mu.Unlock()
		return nil, err
	}
	if err := syscall.Flock(int(fh.Fd()), syscall.LOCK_EX); err != nil {
		_ = fh.Close()
		p.mu.Unlock()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(fh.Fd()), syscall.LOCK_UN)
		_ = fh.Close()
		p.mu.Unlock()
	}, nil
}

func (p *PanelPort) load() (panelPortState, error) {
	var st panelPortState
	data, err := os.ReadFile(filepath.Join(p.StateDir, panelPortFile))
	if errors.Is(err, fs.ErrNotExist) || err == nil && len(strings.TrimSpace(string(data))) == 0 {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	return st, json.Unmarshal(data, &st)
}

func (p *PanelPort) save(st panelPortState) error {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return writeFileMode(filepath.Join(p.StateDir, panelPortFile), data, 0o600)
}

// listenPort splits a listen address into its host and port.
func listenPort(listen string) (string, int, error) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "", 0, err
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return "", 0, fmt.Errorf("listen address %q: bad port", listen)
	}
	return host, n, nil
}

// configured reads the configuration and the port in it.
func (p *PanelPort) configured() (config.Config, string, int, error) {
	cfg, err := config.Load(p.ConfigPath)
	if err != nil {
		return cfg, "", 0, err
	}
	host, port, err := listenPort(cfg.Server.Listen)
	return cfg, host, port, err
}

// saveConfig writes the configuration with the owner and mode the file has.
func (p *PanelPort) saveConfig(cfg config.Config) error {
	info, err := os.Stat(p.ConfigPath)
	if err != nil {
		return err
	}
	uid, gid := -1, -1
	if s, ok := info.Sys().(*syscall.Stat_t); ok {
		uid, gid = int(s.Uid), int(s.Gid)
	}
	return config.Save(p.ConfigPath, cfg, info.Mode().Perm(), uid, gid)
}

// Ports are the ports the panel takes connections on now: the one in the
// configuration (where cairn-web listens) first, then, while a move waits
// for confirmation, the other one of the move. It reads the files every
// time: a move is also rolled back by a process of its own.
func (p *PanelPort) Ports() []int {
	var ports []int
	if _, _, port, err := p.configured(); err == nil {
		ports = append(ports, port)
	}
	if st, err := p.load(); err == nil && st.Pending != nil {
		for _, port := range []int{st.Pending.NewPort, st.Pending.OldPort} {
			if port > 0 && !slices.Contains(ports, port) {
				ports = append(ports, port)
			}
		}
	}
	return ports
}

// Status tells where the panel listens and what is happening to it.
func (p *PanelPort) Status() helperapi.PanelPortStatus {
	var out helperapi.PanelPortStatus
	if _, _, port, err := p.configured(); err == nil {
		out.Port = port
	}
	st, err := p.load()
	if err != nil && p.Log != nil {
		p.Log.Warn("reading the state of the panel's port failed", "err", err)
	}
	if st.Pending != nil {
		pending := st.Pending.PanelPortPending
		out.Pending = &pending
	}
	out.LastRollback = st.LastRollback
	return out
}

// check refuses a port the panel cannot move to (old is where it is).
func (p *PanelPort) check(ctx context.Context, port, old int) error {
	invalid := func(reason string) error {
		return &helperapi.Error{Code: helperapi.CodePanelPortInvalid, Params: map[string]any{"port": port, "reason": reason}}
	}
	inUse := func(by string) error {
		return &helperapi.Error{Code: helperapi.CodePanelPortInUse, Params: map[string]any{"port": port, "by": by}}
	}
	switch {
	case port < helperapi.PanelPortMin || port > 65535:
		return invalid("privileged")
	case port == old:
		return invalid("current")
	case port == 80 || port == 443:
		// The web server's, even while it is not installed yet.
		return invalid("web")
	}
	if procPorts(p.Root, false)[port] {
		return inUse("listener")
	}
	if slices.Contains(sshDetect(ctx, p.Root).Ports, port) || slices.Contains(sshStatePorts(p.StateDir), port) {
		return inUse("ssh")
	}
	if p.Sites != nil && slices.Contains(p.Sites.appAndStreamPorts(), port) {
		return inUse("app")
	}
	if p.Firewall != nil && p.Firewall.forwardsTCP(port) {
		return inUse("forward")
	}
	return nil
}

// newPanelToken makes the token that confirms a move, and its hash.
func newPanelToken() (token, hash string, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", "", err
	}
	token = base64.RawURLEncoding.EncodeToString(b)
	return token, panelTokenHash(token), nil
}

func panelTokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// set moves the panel to q.Port; the move waits for its confirmation.
func (p *PanelPort) set(ctx context.Context, c helperapi.Caller, q helperapi.PanelPortRequest) (helperapi.PanelPortChange, error) {
	ctx = context.WithoutCancel(ctx)
	unlock, err := p.lock()
	if err != nil {
		return helperapi.PanelPortChange{}, err
	}
	defer unlock()
	st, err := p.load()
	if err != nil {
		return helperapi.PanelPortChange{}, err
	}
	if st.Pending != nil {
		return helperapi.PanelPortChange{}, &helperapi.Error{Code: helperapi.CodePanelPortPending, Params: map[string]any{"id": st.Pending.ID}}
	}
	if st.Listen != nil {
		return helperapi.PanelPortChange{}, &helperapi.Error{Code: helperapi.CodePanelListenPending, Params: map[string]any{"id": st.Listen.ID}}
	}
	cfg, host, old, err := p.configured()
	if err != nil {
		return helperapi.PanelPortChange{}, err
	}
	if err := p.check(ctx, q.Port, old); err != nil {
		return helperapi.PanelPortChange{}, err
	}
	if p.Firewall != nil {
		if err := p.Firewall.checkPanelMove(ctx, c, q.Port); err != nil {
			return helperapi.PanelPortChange{}, err
		}
	}
	token, hash, err := newPanelToken()
	if err != nil {
		return helperapi.PanelPortChange{}, err
	}
	pending := &panelPortPending{
		PanelPortPending: helperapi.PanelPortPending{ID: newHexID("p"), OldPort: old, NewPort: q.Port,
			Expires: p.clock().Add(panelPortWait).Unix(), User: c.Username},
		OldListen: cfg.Server.Listen, TokenHash: hash, Applying: true,
	}
	st.Pending = pending
	// Written down first: from here on both ports are the panel's.
	if err := p.save(st); err != nil {
		return helperapi.PanelPortChange{}, err
	}
	// Nothing has changed on the system yet: without a timer, nothing will.
	if err := p.schedule(ctx, pending.ID, panelPortWait); err != nil {
		st.Pending = nil
		return helperapi.PanelPortChange{}, errors.Join(err, p.save(st))
	}
	log := p.logWriter()
	p.logf(log, "Moving the panel from port %d to %d.", old, q.Port)
	if err := p.apply(ctx, log, cfg, host, q.Port); err != nil {
		// The configuration is written last: it still has the old port.
		st.Pending = nil
		serr := p.save(st)
		p.unschedule(ctx, pending.ID)
		p.follow(ctx, log)
		return helperapi.PanelPortChange{}, errors.Join(err, serr)
	}
	if err := panelRestart(ctx, log); err != nil && !errors.Is(err, errPanelNoSystemd) {
		// cairn-web was not restarted and still listens on the old port:
		// the old port goes back into the configuration at once.
		cfg.Server.Listen = pending.OldListen
		cerr := p.saveConfig(cfg)
		if cerr == nil {
			st.Pending = nil
			cerr = p.save(st)
			p.unschedule(ctx, pending.ID)
			p.follow(ctx, log)
		}
		// Should that fail too, the move stays pending and its timer
		// rolls it back.
		return helperapi.PanelPortChange{}, errors.Join(fmt.Errorf("restart %s: %w", panelUnit, err), cerr)
	}
	// The move waits from now on. (Cut short before this, it was never
	// answered: it is rolled back, see Recover.)
	pending.Applying = false
	pending.Expires = p.clock().Add(panelPortWait).Unix()
	if err := p.save(st); err != nil {
		return helperapi.PanelPortChange{}, err
	}
	if p.Log != nil {
		p.Log.Warn("the panel moved to another port; the move is rolled back unless confirmed from the new address", "from", old, "to", q.Port,
			"user", c.Username, "seconds", helperapi.PanelPortConfirmSeconds)
	}
	return helperapi.PanelPortChange{Pending: pending.PanelPortPending, Token: token}, nil
}

// logWriter is where the steps of a move are written: the helper's log.
func (p *PanelPort) logWriter() io.Writer {
	if p.Log == nil {
		return io.Discard
	}
	return slogWriter{p.Log}
}

// slogWriter writes each line as a log entry.
type slogWriter struct{ log *slog.Logger }

func (w slogWriter) Write(b []byte) (int, error) {
	for _, line := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		if line != "" {
			w.log.Info("panel port: " + line)
		}
	}
	return len(b), nil
}

// apply lets the new port in and writes it into the configuration.
func (p *PanelPort) apply(ctx context.Context, log io.Writer, cfg config.Config, host string, port int) error {
	if p.Firewall != nil {
		if err := p.Firewall.RefreshPanel(ctx, log); err != nil {
			return err
		}
	}
	if p.Sites != nil {
		p.Sites.guardApps(ctx, log)
	}
	// Both ports are the panel's from here on (the move is on record as
	// pending): intrusion prevention guards both.
	p.Firewall.syncGuard(ctx)
	cfg.Server.Listen = net.JoinHostPort(host, strconv.Itoa(port))
	p.logf(log, "Writing %s: listen = %q", p.ConfigPath, cfg.Server.Listen)
	return p.saveConfig(cfg)
}

// follow brings the firewall, the port guard and intrusion prevention to
// the panel's ports as they are now. A failure leaves them letting in and
// guarding one port more than needed until their next change; it is
// logged.
func (p *PanelPort) follow(ctx context.Context, log io.Writer) {
	if p.Firewall != nil {
		if err := p.Firewall.RefreshPanel(ctx, log); err != nil {
			p.logf(log, "Warning: the firewall was not brought up to date with the panel's port: %v", err)
			if p.Log != nil {
				p.Log.Warn("the firewall was not brought up to date with the panel's port", "err", err)
			}
		}
	}
	if p.Sites != nil {
		p.Sites.guardApps(ctx, log)
	}
	p.Firewall.syncGuard(ctx)
}

// confirm keeps a move. The web process takes it only from a request that
// came in on the new port; the token shows it came from the page the move
// was made on.
func (p *PanelPort) confirm(ctx context.Context, _ helperapi.Caller, q helperapi.PanelPortConfirmRequest) (helperapi.PanelPortPending, error) {
	ctx = context.WithoutCancel(ctx)
	unlock, err := p.lock()
	if err != nil {
		return helperapi.PanelPortPending{}, err
	}
	defer unlock()
	st, err := p.load()
	if err != nil {
		return helperapi.PanelPortPending{}, err
	}
	pending := st.Pending
	if pending == nil || pending.ID != q.ID || pending.Applying ||
		subtle.ConstantTimeCompare([]byte(panelTokenHash(q.Token)), []byte(pending.TokenHash)) != 1 {
		return helperapi.PanelPortPending{}, &helperapi.Error{Code: helperapi.CodePanelPortNoPending, Params: map[string]any{"id": q.ID}}
	}
	st.Pending = nil
	// The state first: a timer that still fires finds nothing to undo.
	if err := p.save(st); err != nil {
		return helperapi.PanelPortPending{}, err
	}
	p.unschedule(ctx, pending.ID)
	log := p.logWriter()
	p.logf(log, "The move of the panel to port %d was confirmed; port %d is closed.", pending.NewPort, pending.OldPort)
	p.follow(ctx, log)
	return pending.PanelPortPending, nil
}

// Rollback puts the panel back on its old port when the move tx was not
// confirmed in time, or back to its old listen scope for a switch of it
// (panellisten.go). It is what the move's timer runs: the timer is started
// before the move is applied, so it fires that much early and waits for the
// rest once; a rollback that fails is tried again a few times, and stays
// pending for the next start of the helper when it keeps failing.
func (p *PanelPort) Rollback(ctx context.Context, tx string) error {
	ctx = context.WithoutCancel(ctx)
	mayWait := true
	for try := 0; ; {
		wait, err := p.rollback(ctx, tx, mayWait)
		if wait > 0 {
			mayWait = false
			fwSleep(wait)
			continue
		}
		if err == nil || try >= len(fwRollbackRetry) {
			return err
		}
		if p.Log != nil {
			p.Log.Error("putting the panel back on its old port failed; trying again", "tx", tx, "err", err)
		}
		fwSleep(fwRollbackRetry[try])
		try++
	}
}

func (p *PanelPort) rollback(ctx context.Context, tx string, mayWait bool) (time.Duration, error) {
	unlock, err := p.lock()
	if err != nil {
		return 0, err
	}
	defer unlock()
	st, err := p.load()
	if err != nil {
		return 0, err
	}
	if helperapi.ValidPanelListenTxID(tx) {
		return p.rollbackListen(ctx, st, tx, mayWait)
	}
	pending := st.Pending
	if pending == nil || pending.ID != tx {
		return 0, nil // confirmed meanwhile
	}
	delete(p.timers, tx)
	if left := time.Unix(pending.Expires, 0).Sub(p.clock()); mayWait && !pending.Applying && left > 0 {
		return min(left, panelPortWait), nil
	}
	log := p.logWriter()
	p.logf(log, "The move of the panel to port %d was not confirmed in time: back to port %d.", pending.NewPort, pending.OldPort)
	cfg, err := config.Load(p.ConfigPath)
	if err != nil {
		return 0, err
	}
	if cfg.Server.Listen != pending.OldListen {
		cfg.Server.Listen = pending.OldListen
		p.logf(log, "Writing %s: listen = %q", p.ConfigPath, cfg.Server.Listen)
		if err := p.saveConfig(cfg); err != nil {
			return 0, err
		}
	}
	// cairn-web may listen on the new port (also when an earlier try put
	// the old one back into the configuration and failed after that): it
	// is restarted every time, and the move stays pending until it was.
	if err := panelRestart(ctx, log); err != nil && !errors.Is(err, errPanelNoSystemd) {
		return 0, err
	}
	st.Pending = nil
	st.LastRollback = &helperapi.PanelPortRollback{ID: tx, At: p.clock().Unix(), OldPort: pending.OldPort, NewPort: pending.NewPort,
		User: pending.User}
	if err := p.save(st); err != nil {
		return 0, err
	}
	if p.Log != nil {
		p.Log.Warn("the panel's move to another port was rolled back: it was not confirmed from the new address in time",
			"tx", tx, "port", pending.OldPort, "unconfirmed", pending.NewPort, "interrupted", pending.Applying)
	}
	p.follow(ctx, log)
	return 0, nil
}

// Recover takes over a move left pending: the helper stopped while it was
// applied, or the machine was restarted before it was confirmed (its timer
// is a transient unit). One that was cut short or whose time is up is
// rolled back at once; one with time left gets a timer for what is left.
// It runs when the helper starts and once at boot (with the firewall's,
// cairn-firewall-recover.service).
func (p *PanelPort) Recover(ctx context.Context) error {
	ctx = context.WithoutCancel(ctx)
	unlock, err := p.lock()
	if err != nil {
		return err
	}
	st, err := p.load()
	if err == nil && st.Pending == nil && st.Listen == nil {
		err = p.dropStaleListen(ctx, p.logWriter())
	}
	if err != nil || st.Pending == nil && st.Listen == nil {
		unlock()
		if err == nil {
			// A restart of cairn-web owed after a switch of where it
			// listens is tried again.
			p.retryRestart(ctx)
		}
		return err
	}
	// A move of the port, or a switch of the listen scope: never both.
	tx, expires, applying := "", int64(0), false
	if st.Pending != nil {
		tx, expires, applying = st.Pending.ID, st.Pending.Expires, st.Pending.Applying
	} else {
		tx, expires, applying = st.Listen.ID, st.Listen.Expires, st.Listen.Applying
	}
	left := time.Unix(expires, 0).Sub(p.clock())
	if !applying && left > 0 {
		if !p.scheduled(ctx, tx) {
			// Never longer than a move waits: the clock may have been set
			// since.
			err = p.schedule(ctx, tx, min(left, panelPortWait))
			if p.Log != nil {
				p.Log.Warn("a change of where the panel listens was left pending without its rollback timer; the timer is started again",
					"tx", tx, "seconds", int(left/time.Second), "err", err)
			}
		}
		unlock()
		return err
	}
	if p.Log != nil {
		p.Log.Warn("a change of where the panel listens was left pending past its time; rolling it back", "tx", tx,
			"interrupted", applying)
	}
	unlock()
	return p.Rollback(ctx, tx)
}

// schedule starts the rollback timer of a move.
func (p *PanelPort) schedule(ctx context.Context, tx string, delay time.Duration) error {
	if !systemdRunning() {
		if p.timers == nil {
			p.timers = map[string]*time.Timer{}
		}
		p.timers[tx] = time.AfterFunc(delay, func() {
			if err := p.Rollback(context.Background(), tx); err != nil && p.Log != nil {
				p.Log.Error("putting the panel back on its old port failed", "tx", tx, "err", err)
			}
		})
		return nil
	}
	ctx, cancel := detached(ctx, fwCommandLimit)
	defer cancel()
	seconds := max(int((delay+time.Second-1)/time.Second), 1)
	description, command := "--description=Cairn: put the panel back on its old port", "port-rollback"
	if helperapi.ValidPanelListenTxID(tx) {
		description, command = "--description=Cairn: put back where the panel listens", "listen-rollback"
	}
	_, err := queryCommand(ctx, "systemd-run", "--unit="+panelPortUnit+tx, description,
		"--on-active="+strconv.Itoa(seconds), "--timer-property=AccuracySec=1s",
		"--property=CollectMode=inactive-or-failed", "--property=Type=oneshot", p.Executable, "panel", command, tx)
	if err != nil {
		return fmt.Errorf("start the rollback timer: %w", err)
	}
	return nil
}

func (p *PanelPort) unschedule(ctx context.Context, tx string) {
	if t, ok := p.timers[tx]; ok {
		t.Stop()
		delete(p.timers, tx)
	}
	if systemdRunning() {
		ctx, cancel := detached(ctx, fwCommandLimit)
		defer cancel()
		_, _ = queryCommand(ctx, "systemctl", "stop", panelPortUnit+tx+".timer")
	}
}

// scheduled reports whether the rollback of a move is on its way.
func (p *PanelPort) scheduled(ctx context.Context, tx string) bool {
	if _, ok := p.timers[tx]; ok {
		return true
	}
	if !systemdRunning() {
		return false
	}
	ctx, cancel := detached(ctx, fwCommandLimit)
	defer cancel()
	out, _ := queryCommand(ctx, "systemctl", "is-active", panelPortUnit+tx+".timer", panelPortUnit+tx+".service")
	for _, state := range strings.Fields(out) {
		if state == "active" || state == "activating" {
			return true
		}
	}
	return false
}

// random draws a port to move the panel to (see panelRandomMin). It only
// suggests: the move checks the port again.
func (p *PanelPort) random(ctx context.Context, _ helperapi.Caller, _ helperapi.Empty) (helperapi.PanelPortRandom, error) {
	taken := procPorts(p.Root, false)
	for port := range procPorts(p.Root, true) {
		taken[port] = true
	}
	mark := func(ports ...int) {
		for _, port := range ports {
			taken[port] = true
		}
	}
	mark(sshDetect(ctx, p.Root).Ports...)
	mark(sshStatePorts(p.StateDir)...)
	mark(p.Ports()...)
	if p.Sites != nil {
		mark(p.Sites.appAndStreamPorts()...)
	}
	if p.Firewall != nil {
		forwarded, ruled := p.Firewall.portsClaimed(panelRandomMin, panelRandomMax)
		for port := range forwarded {
			taken[port] = true
		}
		for port := range ruled {
			taken[port] = true
		}
	}
	for port := range selinuxTaken(ctx, p.Root, "", panelRandomMin, panelRandomMax) {
		taken[port] = true
	}
	avoided := servicePorts(p.Root)
	if lo, hi, ok := localPortRange(p.Root); ok {
		for port := max(lo, panelRandomMin); port <= min(hi, panelRandomMax); port++ {
			avoided[port] = true
		}
	}
	var free, preferred []int
	for port := panelRandomMin; port <= panelRandomMax; port++ {
		if taken[port] {
			continue
		}
		free = append(free, port)
		if !avoided[port] {
			preferred = append(preferred, port)
		}
	}
	if len(preferred) == 0 {
		preferred = free
	}
	if len(preferred) == 0 {
		return helperapi.PanelPortRandom{}, &helperapi.Error{Code: helperapi.CodePanelPortNoFree,
			Params: map[string]any{"min": panelRandomMin, "max": panelRandomMax}}
	}
	i, err := rand.Int(rand.Reader, big.NewInt(int64(len(preferred))))
	if err != nil {
		return helperapi.PanelPortRandom{}, err
	}
	return helperapi.PanelPortRandom{Port: preferred[i.Int64()]}, nil
}
