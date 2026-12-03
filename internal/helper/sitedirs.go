// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
	"syscall"

	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// The folders inside a site's app directory: the web root and an app's
// working directory are chosen among them, made when a site is created,
// and must exist as real directories when a site's settings name them.

// maxSiteDirScan caps the entries site.dirs looks through in one folder.
const maxSiteDirScan = 20000

func dirMissing(p string) error {
	return siteErr(helperapi.CodeSiteDirMissing, map[string]any{"path": p})
}

// realDir refuses p (relative to root, "" for root itself) unless every
// part of it is a real directory: a link anywhere on the way, the last
// part included, is refused like a missing directory.
func realDir(root *os.Root, p string) error {
	if p == "" {
		return nil
	}
	parts := strings.Split(p, "/")
	for i := range parts {
		info, err := root.Lstat(strings.Join(parts[:i+1], "/"))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return dirMissing(p)
		case err != nil:
			return err
		case !info.IsDir():
			return dirMissing(p)
		}
	}
	return nil
}

// ownerDirs makes the parts of p (relative to root) that are missing, for
// the site's owner with the app directory's mode, and reports whether p
// itself was made. Anything on the way that is not a real directory stops
// it quietly: what the owner put there stays as it is.
func ownerDirs(root *os.Root, p string, uid, gid int) (bool, error) {
	if p == "" {
		return false, nil
	}
	parts := strings.Split(p, "/")
	made := false
	for i := range parts {
		q := strings.Join(parts[:i+1], "/")
		info, err := root.Lstat(q)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			if err := root.Mkdir(q, 0o750); err != nil {
				return false, fmt.Errorf("directory %s: %w", p, err)
			}
			if err := root.Lchown(q, uid, gid); err != nil {
				return false, err
			}
			if err := root.Chmod(q, 0o750|os.ModeSetgid); err != nil {
				return false, err
			}
			made = true
		case err != nil:
			return false, err
		case !info.IsDir():
			return false, nil
		default:
			made = false
		}
	}
	return made, nil
}

// siteDirs implements site.dirs. Everything goes through an os.Root of the
// app directory, so no link leads outside it; links are not listed, and a
// folder reached through one is refused.
func (st *Sites) siteDirs(req helperapi.SiteDirsRequest) (helperapi.SiteDirsResponse, error) {
	out := helperapi.SiteDirsResponse{Dirs: []string{}}
	app := st.path(path.Join(siteDirOf(req.Code), "app"))
	// The site directory is root's: its owner cannot put a link in the
	// place of app/.
	info, err := os.Lstat(app)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		out.AppMissing = true
		return out, nil
	case err != nil:
		return out, err
	case !info.IsDir():
		return out, dirMissing(req.Path)
	}
	root, err := os.OpenRoot(app)
	if err != nil {
		return out, err
	}
	defer func() { _ = root.Close() }()
	if err := realDir(root, req.Path); err != nil {
		return out, err
	}
	name := req.Path
	if name == "" {
		name = "."
	}
	dir, err := root.Open(name)
	if errors.Is(err, fs.ErrNotExist) {
		return out, dirMissing(req.Path)
	}
	if err != nil {
		return out, err
	}
	defer func() { _ = dir.Close() }()
	for scanned := 0; ; {
		batch, err := dir.ReadDir(256)
		for _, e := range batch {
			// The type is the entry's own: a link to a directory is a link.
			// Names a site's settings cannot hold are of no use here.
			if e.Type().IsDir() && helperapi.ValidRelPath(e.Name()) {
				out.Dirs = append(out.Dirs, e.Name())
			}
		}
		scanned += len(batch)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return out, err
		}
		if len(batch) == 0 {
			break
		}
		if scanned >= maxSiteDirScan {
			out.Truncated = true
			break
		}
	}
	sort.Strings(out.Dirs)
	if len(out.Dirs) > helperapi.MaxSiteDirs {
		out.Dirs, out.Truncated = out.Dirs[:helperapi.MaxSiteDirs], true
	}
	return out, nil
}

// writePlaceholder puts the page a new site shows into its web root. The
// owner has had the directories for a moment: a new file only, never one
// (or a link) put there meanwhile.
func writePlaceholder(root *os.Root, spec helperapi.SiteSpec, appDir string, uid, gid int) error {
	where := ""
	if spec.Root != "" {
		where = fmt.Sprintf(" This page is in the web root, %s.", path.Join(appDir, spec.Root))
	}
	html := fmt.Sprintf("<!doctype html>\n<meta charset=\"utf-8\">\n<title>%s</title>\n<p>%s is ready. Put the site's files in %s.%s</p>\n",
		spec.Domains[0], spec.Domains[0], appDir, where)
	page, err := root.OpenFile(path.Join(spec.Root, "index.html"), os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o640)
	switch {
	case errors.Is(err, fs.ErrExist):
		return nil
	case err != nil:
		return err
	}
	_, werr := page.Write([]byte(html))
	cerr := page.Chown(uid, gid)
	return errors.Join(werr, cerr, page.Close())
}
