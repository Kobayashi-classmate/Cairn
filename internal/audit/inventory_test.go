// SPDX-License-Identifier: AGPL-3.0-only

package audit

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// flagParams are the parameters whose names say they are secret but whose
// values are flags today, which are kept: the database user's
// "password changed" in db.user_update and sshd's PasswordAuthentication in
// ssh.settings.
var flagParams = []string{"password", "passwordAuthentication"}

// inventory finds, in the source of the server (../../cmd and
// ../../internal, without tests), the names of the parameters callers put
// into audit entries:
//
//   - The audit wrappers are modutil.Audit and, found until none is added,
//     every function with a map parameter that calls a wrapper: the
//     modules' audit, audited, auditedStorage, start, startOp, startJob,
//     lineJob, apply, change. The map parameter (the first one) is where
//     the parameters go.
//   - At a call of a wrapper, the keys of that argument are collected: of
//     a map literal (nested ones too), of a variable from the map literals
//     assigned to it and its v["key"] = … assignments in the same
//     function, and of a call of a function of the same package (a
//     builder such as createParams) from every map literal and v["key"]
//     assignment in its body, and from the map literals of its arguments.
//   - So are the keys of the Params of every audit.Entry literal, and of
//     the map literals in the function literals given to a function whose
//     parameter is a function returning a map (the files module's audited
//     and decodeInto, which build their parameters that way).
//
// Parameters copied from another map (for k, v := range params) and those
// a callee from another package builds are not seen; their own call sites
// are. It returns each name with one place that uses it, and the number
// of call sites found.
func inventory(t *testing.T) (map[string]string, int) {
	t.Helper()
	type file struct {
		path string
		f    *ast.File
	}
	fset := token.NewFileSet()
	var files []file
	for _, root := range []string{"../../cmd", "../../internal"} {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			switch {
			case err != nil:
				return err
			case d.IsDir() && d.Name() == "testdata":
				return filepath.SkipDir
			case d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go"):
				return nil
			}
			f, err := parser.ParseFile(fset, p, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			files = append(files, file{p, f})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	// The functions of each package, by name ("dir|name"), and where their
	// map parameter (or their function parameter returning a map) is.
	funcs := map[string]*ast.FuncDecl{}
	mapParam := map[string]int{}
	funcParam := map[string]int{}
	for _, fl := range files {
		dir := filepath.Dir(fl.path)
		for _, d := range fl.f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			key := dir + "|" + fd.Name.Name
			funcs[key] = fd
			i := 0
			for _, field := range fd.Type.Params.List {
				for range max(1, len(field.Names)) {
					if _, ok := mapParam[key]; !ok && isMap(field.Type) {
						mapParam[key] = i
					}
					if ft, ok := field.Type.(*ast.FuncType); ok && ft.Results != nil && len(ft.Results.List) > 0 && isMap(ft.Results.List[0].Type) {
						funcParam[key] = i
					}
					i++
				}
			}
		}
	}
	wrappers := map[string]int{}
	for key, fd := range funcs {
		if dir, _, _ := strings.Cut(key, "|"); filepath.Base(dir) == "modutil" && fd.Name.Name == "Audit" && fd.Recv == nil {
			wrappers["*|Audit"] = mapParam[key]
		}
	}
	if _, ok := wrappers["*|Audit"]; !ok {
		t.Fatal("modutil.Audit not found")
	}
	wrapperAt := func(dir string, c *ast.CallExpr) (int, bool) {
		name := funcName(c.Fun)
		if i, ok := wrappers[dir+"|"+name]; ok {
			return i, true
		}
		i, ok := wrappers["*|"+name]
		return i, ok
	}
	for added := true; added; {
		added = false
		for key, fd := range funcs {
			idx, ok := mapParam[key]
			if _, done := wrappers[key]; done || !ok {
				continue
			}
			dir, _, _ := strings.Cut(key, "|")
			calls := false
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if c, ok := n.(*ast.CallExpr); ok {
					if _, ok := wrapperAt(dir, c); ok {
						calls = true
					}
				}
				return !calls
			})
			if calls {
				wrappers[key] = idx
				added = true
			}
		}
	}

	names := map[string]string{}
	add := func(at string) func(string) {
		return func(k string) {
			if _, ok := names[k]; !ok {
				names[k] = at
			}
		}
	}
	sites := 0
	for _, fl := range files {
		dir := filepath.Dir(fl.path)
		for _, d := range fl.f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if n == nil {
					return false
				}
				pos := fset.Position(n.Pos())
				at := strings.TrimPrefix(filepath.ToSlash(pos.Filename), "../../") + ":" + strconv.Itoa(pos.Line)
				switch n := n.(type) {
				case *ast.CallExpr:
					if i, ok := wrapperAt(dir, n); ok && i < len(n.Args) {
						sites++
						exprKeys(n.Args[i], fd, dir, funcs, add(at))
					}
					if i, ok := funcParam[dir+"|"+funcName(n.Fun)]; ok && i < len(n.Args) {
						if fn, ok := n.Args[i].(*ast.FuncLit); ok {
							sites++
							bodyKeys(fn.Body, add(at))
						}
					}
				case *ast.CompositeLit:
					if sel, ok := n.Type.(*ast.SelectorExpr); ok && sel.Sel.Name == "Entry" {
						for _, el := range n.Elts {
							if kv, ok := el.(*ast.KeyValueExpr); ok {
								if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "Params" {
									sites++
									exprKeys(kv.Value, fd, dir, funcs, add(at))
								}
							}
						}
					}
				}
				return true
			})
		}
	}
	return names, sites
}

// funcName is the name a call calls: f, x.f, f[T].
func funcName(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return e.Sel.Name
	case *ast.IndexExpr:
		return funcName(e.X)
	case *ast.IndexListExpr:
		return funcName(e.X)
	}
	return ""
}

func isMap(e ast.Expr) bool {
	_, ok := e.(*ast.MapType)
	return ok
}

// exprKeys gives the keys of the parameters e stands for, in the function
// fd of the package in dir (see inventory).
func exprKeys(e ast.Expr, fd *ast.FuncDecl, dir string, funcs map[string]*ast.FuncDecl, add func(string)) {
	switch e := e.(type) {
	case *ast.CompositeLit:
		litKeys(e, add)
	case *ast.Ident:
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			if as, ok := n.(*ast.AssignStmt); ok {
				for i, l := range as.Lhs {
					if id, ok := l.(*ast.Ident); ok && id.Name == e.Name && i < len(as.Rhs) {
						if cl, ok := as.Rhs[i].(*ast.CompositeLit); ok {
							litKeys(cl, add)
						}
					}
					indexKey(l, e.Name, add)
				}
			}
			return true
		})
	case *ast.CallExpr:
		if callee, ok := funcs[dir+"|"+funcName(e.Fun)]; ok {
			bodyKeys(callee.Body, add)
		}
		for _, a := range e.Args {
			if cl, ok := a.(*ast.CompositeLit); ok {
				litKeys(cl, add)
			}
		}
	}
}

// bodyKeys gives the keys of every map literal in body and every
// v["key"] = … assignment there.
func bodyKeys(body ast.Node, add func(string)) {
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CompositeLit:
			litKeys(n, add)
			return false
		case *ast.AssignStmt:
			for _, l := range n.Lhs {
				indexKey(l, "", add)
			}
		}
		return true
	})
}

// indexKey gives "key" when l is name["key"] (any name when name is "").
func indexKey(l ast.Expr, name string, add func(string)) {
	ix, ok := l.(*ast.IndexExpr)
	if !ok {
		return
	}
	if id, ok := ix.X.(*ast.Ident); !ok || name != "" && id.Name != name {
		return
	}
	if bl, ok := ix.Index.(*ast.BasicLit); ok && bl.Kind == token.STRING {
		if k, err := strconv.Unquote(bl.Value); err == nil {
			add(k)
		}
	}
}

// litKeys gives the string keys of a map literal and of the map literals
// nested in it (also in lists, and with their type left out).
func litKeys(cl *ast.CompositeLit, add func(string)) {
	asMap := cl.Type == nil || isMap(cl.Type)
	for _, el := range cl.Elts {
		v := el
		if kv, ok := el.(*ast.KeyValueExpr); ok {
			if bl, ok := kv.Key.(*ast.BasicLit); ok && bl.Kind == token.STRING && asMap {
				if k, err := strconv.Unquote(bl.Value); err == nil {
					add(k)
				}
			}
			v = kv.Value
		}
		if u, ok := v.(*ast.UnaryExpr); ok {
			v = u.X
		}
		if inner, ok := v.(*ast.CompositeLit); ok {
			litKeys(inner, add)
		}
	}
}

// No parameter a caller puts into an audit entry today is masked, but for
// the flags of flagParams (which stay as flags), and each is stored as it
// was given.
func TestCallSiteParamsKept(t *testing.T) {
	names, sites := inventory(t)
	// The walk must have found the callers, or it proves nothing.
	if sites < 150 || len(names) < 120 {
		t.Fatalf("found %d call sites and %d parameter names; the walk is broken", sites, len(names))
	}
	t.Logf("%d call sites, %d parameter names", sites, len(names))
	for _, name := range slices.Sorted(maps.Keys(names)) {
		at := names[name]
		if slices.Contains(flagParams, name) {
			if !secretName(name) {
				t.Errorf("%s (%s) is in flagParams but not secret", name, at)
			}
			if data, err := encodeParams(map[string]any{name: true}); err != nil || !bytes.Contains(data, []byte(":true")) {
				t.Errorf("flag %s stored as %s", name, data)
			}
			continue
		}
		if secretName(name) {
			t.Errorf("parameter %q (%s) would be masked: rename it, or add it to flagParams if its value is a flag", name, at)
			continue
		}
		params := map[string]any{name: "x"}
		want, _ := json.Marshal(params)
		if got, err := encodeParams(params); err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s (%s): stored %s, want %s (%v)", name, at, got, want, err)
		}
	}
	// The walk sees parameters the former hand-kept list missed ("note",
	// "set"), those of builders (createParams: "command", "env", "cpus";
	// forwardParams: "toPort"), of function literals (the files module:
	// "root") and of the flags. (Other names that list was found to miss,
	// such as "max", "detail" or "actual", are those of error codes, which
	// are not audited.)
	for _, name := range []string{"note", "set", "password", "passwordAuthentication", "command", "env", "cpus", "toPort", "root"} {
		if _, ok := names[name]; !ok {
			t.Errorf("the walk did not find %q", name)
		}
	}
}
