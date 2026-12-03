// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/Kobayashi-classmate/Cairn/internal/execx"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// termDirEnv is a system with a site (shop, owned by cw-shop), another
// site's directory (blog), an ordinary user (alice) and root, and links in
// the site that stay in it or lead out of it.
func termDirEnv(t *testing.T) *filesEnv {
	t.Helper()
	e := newFilesEnv(t)
	e.put("/etc/passwd", strings.Join([]string{
		"root:x:0:0:root:/root:/bin/bash",
		"alice:x:1000:1000:Alice:/home/alice:/bin/bash",
		"cw-shop:x:997:997::/srv/www/shop:/usr/sbin/nologin",
	}, "\n"))
	e.put("/bin/bash", "#!binary")
	e.put("/srv/www/shop/index.php", "")
	for _, d := range []string{"/srv/www/shop/app/sub", "/srv/www/blog/public", "/home/alice/work", "/home/alice/closed", "/root"} {
		if err := os.MkdirAll(filepath.Join(e.f.Root, d), 0o755); err != nil { //nolint:gosec // G301: directories others may enter
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{
		"/srv/www/shop/inner":  "app/sub",        // stays in the site
		"/srv/www/shop/up":     "../../../etc",   // out of the site
		"/srv/www/shop/other":  "../blog/public", // into another site
		"/srv/www/shop/abs":    "/",              // absolute: never followed in a site
		"/srv/www/shop/broken": "nowhere",
	} {
		if err := os.Symlink(target, filepath.Join(e.f.Root, link)); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

// A terminal starts in the directory asked for where its user may start:
// a site's owner in its own site only (links followed where they stay in
// it), anyone but root only where the kernel lets them in. Anything else
// starts no shell and says why.
func TestTerminalStartsInADirectory(t *testing.T) {
	e := termDirEnv(t)
	oldStart, oldSystemd, oldEnter := startTerminal, systemdRunning, enterAs
	t.Cleanup(func() { startTerminal, systemdRunning, enterAs = oldStart, oldSystemd, oldEnter })
	systemdRunning = func() bool { return false }
	var started *execx.Terminal
	startTerminal = func(term execx.Terminal) (*os.File, *exec.Cmd, error) {
		started = &term
		cmd := exec.Command("/bin/true") //nolint:forbidigo // a stand-in for the shell
		if err := cmd.Start(); err != nil {
			return nil, nil, err
		}
		r, _, _ := os.Pipe()
		return r, cmd, nil
	}
	// The kernel's answer: alice may not enter closed.
	var entered []string
	enterAs = func(_ context.Context, dir string, as execx.RunAs) error {
		entered = append(entered, strings.TrimPrefix(dir, e.f.Root))
		if as.Uid == 0 {
			t.Errorf("root's access to %s checked", dir)
		}
		if strings.HasSuffix(dir, "/closed") {
			return &fs.PathError{Op: "fork/exec", Path: "/usr/bin/true", Err: syscall.EACCES}
		}
		return nil
	}
	open := func(user, dir string) (helperapi.TermSession, error) {
		started, entered = nil, nil
		s, f, err := e.f.termOpen(context.Background(), helperapi.Caller{Username: "admin"}, helperapi.TermOpenRequest{User: user, Cols: 80, Rows: 24, Dir: dir})
		if f != nil {
			_ = f.Close()
		}
		if err != nil && started != nil {
			t.Errorf("%s in %s: a shell started although it failed: %v", user, dir, err)
		}
		return s, err
	}

	// Its own site, a folder in it, a link that stays in it.
	for _, dir := range []string{"/srv/www/shop", "/srv/www/shop/app/sub", "/srv/www/shop/inner"} {
		s, err := open("cw-shop", dir)
		if err != nil {
			t.Fatalf("cw-shop in %s: %v", dir, err)
		}
		// HOME stays the user's; only the working directory moves.
		if started == nil || started.Dir != dir || started.Home != "/srv/www/shop" || started.Uid != 997 || s.Dir != dir || s.Home != "/srv/www/shop" {
			t.Fatalf("cw-shop in %s: started %+v, session %+v", dir, started, s)
		}
		if len(entered) != 1 || entered[0] != dir {
			t.Fatalf("cw-shop in %s: access checked for %q", dir, entered)
		}
	}
	// No directory asked for: the home, as before, unchecked.
	if s, err := open("cw-shop", ""); err != nil || started.Dir != "" || started.Home != "/srv/www/shop" || s.Dir != "" || len(entered) != 0 {
		t.Fatalf("home: %v %+v %+v %q", err, started, s, entered)
	}
	for _, c := range []struct{ user, dir, code string }{
		// Outside its site, also next to it and through links.
		{"cw-shop", "/etc", helperapi.CodeTermDirOutside},
		{"cw-shop", "/srv/www", helperapi.CodeTermDirOutside},
		{"cw-shop", "/srv/www/blog/public", helperapi.CodeTermDirOutside},
		{"cw-shop", "/srv/www/shopping", helperapi.CodeTermDirOutside},
		{"cw-shop", "/srv/www/shop/up", helperapi.CodeTermDirOutside},
		{"cw-shop", "/srv/www/shop/other", helperapi.CodeTermDirOutside},
		{"cw-shop", "/srv/www/shop/abs", helperapi.CodeTermDirOutside},
		// Missing, or not a directory.
		{"cw-shop", "/srv/www/shop/missing", helperapi.CodeTermDirNotFound},
		{"cw-shop", "/srv/www/shop/broken", helperapi.CodeTermDirNotFound},
		{"cw-shop", "/srv/www/shop/index.php", helperapi.CodeTermDirNotDir},
		{"cw-shop", "/srv/www/shop/index.php/x", helperapi.CodeTermDirNotFound},
		{"alice", "/home/alice/missing", helperapi.CodeTermDirNotFound},
		{"alice", "/etc/passwd", helperapi.CodeTermDirNotDir},
		{"alice", "/etc/passwd/x", helperapi.CodeTermDirNotFound},
		// One the user may not enter.
		{"alice", "/home/alice/closed", helperapi.CodeTermDirDenied},
	} {
		_, err := open(c.user, c.dir)
		if errCode(err) != c.code {
			t.Errorf("%s in %s: %v, want %s", c.user, c.dir, err, c.code)
		}
		if he, ok := helperapi.AsError(err); ok && he.Params["dir"] != c.dir {
			t.Errorf("%s in %s: params %v", c.user, c.dir, he.Params)
		}
	}
	if _, err := open("cw-shop", "/etc"); errCode(err) == helperapi.CodeTermDirOutside {
		he, _ := helperapi.AsError(err)
		if he.Params["home"] != "/srv/www/shop" || he.Params["user"] != "cw-shop" {
			t.Errorf("outside: params %v", he.Params)
		}
	}
	// Others than site owners start anywhere they may enter, links followed.
	for _, dir := range []string{"/home/alice/work", "/srv/www/shop/up", "/"} {
		if s, err := open("alice", dir); err != nil || started.Dir != dir || started.Home != "/home/alice" || s.Dir != dir {
			t.Fatalf("alice in %s: %v %+v %+v", dir, err, started, s)
		}
	}
	// Root may enter anything: not checked.
	if _, err := call[helperapi.AccessSettings](t, e.r, helperapi.ActionAccessSet, helperapi.AccessSettings{RootTerminal: true}); err != nil {
		t.Fatal(err)
	}
	if s, err := open("root", "/home/alice/closed"); err != nil || started.Uid != 0 || started.Dir != "/home/alice/closed" || s.Dir != "/home/alice/closed" || len(entered) != 0 {
		t.Fatalf("root: %v %+v %q", err, started, entered)
	}
	if _, err := open("root", "/home/alice/missing"); errCode(err) != helperapi.CodeTermDirNotFound {
		t.Fatalf("root in a missing directory: %v", err)
	}

	// A path that is not absolute and clean is refused before anything is
	// looked at.
	for _, dir := range []string{"srv/www/shop", "/srv/www/shop/", "/srv/www/shop/../blog", "/srv/./www/shop", "//srv/www/shop", "/srv/www/shop\x00", "/" + strings.Repeat("a/", 2100) + "a"} {
		started = nil
		if _, err := call[helperapi.TermSession](t, e.r, helperapi.ActionTermOpen, helperapi.TermOpenRequest{User: "cw-shop", Cols: 80, Rows: 24, Dir: dir, MaxRuntime: 46800}); errCode(err) != "validation.invalid" {
			t.Errorf("%q: %v", dir, err)
		}
		if started != nil {
			t.Errorf("%q started a shell", dir)
		}
	}
}

// Under systemd the unit starts in the directory.
func TestTerminalUnitStartsInADirectory(t *testing.T) {
	e := termDirEnv(t)
	oldSystemd, oldUnit, oldQuery, oldEnter := systemdRunning, startTerminalUnit, queryCommand, enterAs
	t.Cleanup(func() {
		systemdRunning, startTerminalUnit, queryCommand, enterAs = oldSystemd, oldUnit, oldQuery, oldEnter
	})
	systemdRunning = func() bool { return true }
	queryCommand = func(context.Context, string, ...string) (string, error) { return "", nil }
	enterAs = func(context.Context, string, execx.RunAs) error { return nil }
	var started execx.Terminal
	startTerminalUnit = func(_ context.Context, term execx.Terminal, _ string) (*os.File, error) {
		started = term
		r, _, err := os.Pipe()
		return r, err
	}
	s, f, err := e.f.termOpen(context.Background(), helperapi.Caller{}, helperapi.TermOpenRequest{User: "cw-shop", Cols: 80, Rows: 24, Dir: "/srv/www/shop/app"})
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if started.Dir != "/srv/www/shop/app" || started.Home != "/srv/www/shop" || s.Dir != "/srv/www/shop/app" || s.Unit == "" {
		t.Fatalf("started %+v, session %+v", started, s)
	}
	args := strings.Join(execx.TerminalUnitArgs(started, s.Unit, "/dev/pts/0"), " ")
	if !strings.Contains(args, "--working-directory=/srv/www/shop/app ") || !strings.Contains(args, "--setenv=HOME=/srv/www/shop ") {
		t.Fatalf("unit %s", args)
	}
}

// The kernel decides who may enter a directory: enterAs runs as the user,
// with the user's groups, and is refused where the user may not go, also
// below a directory closed to them.
func TestEnterAs(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("switching to another user needs root")
	}
	base := openWayTo(t, t.TempDir())
	for d, mode := range map[string]os.FileMode{"open": 0o755, "closed": 0o700, "group": 0o750} {
		if err := os.Mkdir(filepath.Join(base, d), mode); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(base, "closed", "inner"), 0o755); err != nil { //nolint:gosec // G301: open, but below a closed one
		t.Fatal(err)
	}
	if err := os.Chown(filepath.Join(base, "group"), 0, 4242); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	someone := execx.RunAs{Uid: 4241, Gid: 4241}
	member := execx.RunAs{Uid: 4241, Gid: 4241, Groups: []uint32{4242}}
	if err := enterAs(ctx, filepath.Join(base, "open"), someone); err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := enterAs(ctx, filepath.Join(base, "group"), member); err != nil {
		t.Fatalf("a member of the group: %v", err)
	}
	for dir, who := range map[string]execx.RunAs{"closed": someone, "closed/inner": someone, "group": someone} {
		if err := enterAs(ctx, filepath.Join(base, dir), who); !errors.Is(err, syscall.EACCES) {
			t.Errorf("%s: %v", dir, err)
		}
	}
	if err := enterAs(ctx, filepath.Join(base, "missing"), someone); !errors.Is(err, syscall.ENOENT) {
		t.Errorf("missing: %v", err)
	}
}

// With the real check, a terminal does not start in a directory its user
// may not enter, while one the user may enter is fine.
func TestTerminalDirectoryTheUserMayNotEnter(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("switching to another user needs root")
	}
	e := termDirEnv(t)
	openWayTo(t, e.f.Root)
	// As on a server: /srv/www and /home are open to everyone, a site's
	// directory to its owner.
	for _, d := range []string{"/srv", "/srv/www", "/srv/www/shop", "/srv/www/shop/app", "/home", "/home/alice", "/home/alice/work"} {
		if err := os.Chmod(filepath.Join(e.f.Root, d), 0o755); err != nil { //nolint:gosec // G302: directories others may enter
			t.Fatal(err)
		}
	}
	if err := os.Chmod(filepath.Join(e.f.Root, "/home/alice/closed"), 0o700); err != nil { //nolint:gosec // G302: a directory closed to all but root
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(e.f.Root, "/srv/www/shop/app/sub"), 0o700); err != nil { //nolint:gosec // G302: a directory closed to all but root
		t.Fatal(err)
	}
	oldStart, oldSystemd := startTerminal, systemdRunning
	t.Cleanup(func() { startTerminal, systemdRunning = oldStart, oldSystemd })
	systemdRunning = func() bool { return false }
	var started *execx.Terminal
	startTerminal = func(term execx.Terminal) (*os.File, *exec.Cmd, error) {
		started = &term
		cmd := exec.Command("/bin/true") //nolint:forbidigo // a stand-in for the shell
		if err := cmd.Start(); err != nil {
			return nil, nil, err
		}
		r, _, _ := os.Pipe()
		return r, cmd, nil
	}
	for _, c := range []struct{ user, dir, code string }{
		{"alice", "/home/alice/work", ""},
		{"alice", "/home/alice/closed", helperapi.CodeTermDirDenied},
		{"cw-shop", "/srv/www/shop/app", ""},
		{"cw-shop", "/srv/www/shop/app/sub", helperapi.CodeTermDirDenied},
	} {
		started = nil
		_, f, err := e.f.termOpen(context.Background(), helperapi.Caller{}, helperapi.TermOpenRequest{User: c.user, Cols: 80, Rows: 24, Dir: c.dir})
		if f != nil {
			_ = f.Close()
		}
		if errCode(err) != c.code && (c.code != "" || err != nil) {
			t.Errorf("%s in %s: %v, want %q", c.user, c.dir, err, c.code)
		}
		if (started != nil) != (c.code == "") {
			t.Errorf("%s in %s: started %+v", c.user, c.dir, started)
		}
	}
}

// openWayTo makes the directories down to dir (those a test made: from
// the system's temporary directory on) open to everyone, so that another
// user can reach what is below, as on a server. It returns dir.
func openWayTo(t *testing.T, dir string) string {
	t.Helper()
	tmp, d := filepath.Clean(os.TempDir()), filepath.Clean(dir)
	if !strings.HasPrefix(d, tmp+"/") {
		t.Fatalf("%s is not below %s", dir, tmp)
	}
	for ; d != tmp; d = filepath.Dir(d) {
		if err := os.Chmod(d, 0o755); err != nil { //nolint:gosec // G302: directories others may enter
			t.Fatal(err)
		}
	}
	return dir
}
