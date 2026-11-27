// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"golang.org/x/sys/unix"
)

// SELinux labels kept by inode, and the label a file made in a directory
// gets (what the policy would give it), in place of the real attribute.
type fakeLabels struct {
	byInode map[uint64][]byte
	newIn   map[string][]byte
	sets    int
}

func inodeOf(fd int) uint64 {
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil {
		return 0
	}
	return st.Ino
}

func pathInode(t *testing.T, p string) uint64 {
	t.Helper()
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	return inodeOf(int(f.Fd()))
}

func useFakeLabels(t *testing.T) *fakeLabels {
	t.Helper()
	l := &fakeLabels{byInode: map[uint64][]byte{}, newIn: map[string][]byte{}}
	oldOf, oldSet := labelOf, setLabel
	t.Cleanup(func() { labelOf, setLabel = oldOf, oldSet })
	labelOf = func(fd int) []byte {
		if label, ok := l.byInode[inodeOf(fd)]; ok {
			return label
		}
		p, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", fd))
		if err != nil {
			return nil
		}
		return l.newIn[filepath.Dir(p)]
	}
	setLabel = func(fd int, label []byte) error {
		l.sets++
		l.byInode[inodeOf(fd)] = label
		return nil
	}
	return l
}

// An upload renamed out of the panel's directory gets the label a file
// made where it goes gets, not the panel directory's; one that is not
// placed keeps its own. Without SELinux no label is set.
func TestPlaceUploadSELinuxLabel(t *testing.T) {
	const (
		varLib  = "system_u:object_r:var_lib_t:s0"
		content = "system_u:object_r:httpd_sys_content_t:s0"
	)
	e := newFilesEnv(t)
	l := useFakeLabels(t)
	app, err := filepath.EvalSymlinks(filepath.Join(e.f.Root, "/srv/www/shop/app"))
	if err != nil {
		t.Fatal(err)
	}
	l.byInode[pathInode(t, app)] = []byte(content)
	l.newIn[app] = []byte(content)
	id := strings.Repeat("cd", 16)
	upload := "/var/lib/cairn/uploads/" + id + ".part"
	put := func(s string) uint64 {
		e.put(upload, s)
		ino := pathInode(t, filepath.Join(e.f.Root, upload))
		l.byInode[ino] = []byte(varLib)
		return ino
	}

	ino := put("labelled")
	op, _, log := e.run(helperapi.ActionFilePlace, helperapi.FilePlaceRequest{Upload: id, Root: "sites", Dir: "shop/app", Name: "l.txt"})
	if op.State != helperapi.OpSucceeded || e.read("/srv/www/shop/app/l.txt") != "labelled" {
		t.Fatalf("place: %+v\n%s", op, log)
	}
	if got := string(l.byInode[ino]); got != content {
		t.Fatalf("the placed upload's label: %q", got)
	}
	entries, _ := os.ReadDir(app)
	for _, en := range entries {
		if strings.HasPrefix(en.Name(), ".cairn-") {
			t.Fatalf("left behind: %s", en.Name())
		}
	}

	// Not placed (the name is taken): the upload has its label back.
	ino = put("again")
	if op, _, _ := e.run(helperapi.ActionFilePlace, helperapi.FilePlaceRequest{Upload: id, Root: "sites", Dir: "shop/app", Name: "l.txt"}); op.State != helperapi.OpFailed || op.Error.Code != helperapi.CodeFileExists {
		t.Fatalf("place over a file: %+v", op)
	}
	if got := string(l.byInode[ino]); got != varLib {
		t.Fatalf("the upload not placed has the label %q", got)
	}

	// Without SELinux (no labels at all) nothing is set.
	clear(l.byInode)
	clear(l.newIn)
	l.sets = 0
	put("plain")
	clear(l.byInode)
	if op, _, _ := e.run(helperapi.ActionFilePlace, helperapi.FilePlaceRequest{Upload: id, Root: "sites", Dir: "shop/app", Name: "p.txt"}); op.State != helperapi.OpSucceeded || l.sets != 0 {
		t.Fatalf("without SELinux: %+v, %d labels set", op, l.sets)
	}
}
