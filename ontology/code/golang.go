package code

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/pkg/errors"
)

// GoModule is a Go module, and the source of the directory of its go.mod.
type GoModule struct {
	Path string
	Root *url.URL
}

// GoModules returns a function finding the module of a file among a list, the
// innermost one when they are nested.
func GoModules(modules ...GoModule) func(source *url.URL) (GoModule, bool) {
	return func(source *url.URL) (GoModule, bool) {
		var found GoModule
		for _, m := range modules {
			if _, ok := m.directory(source); ok && (found.Root == nil || len(m.Root.Path) > len(found.Root.Path)) {
				found = m
			}
		}
		return found, found.Root != nil
	}
}

// directory returns the path of the directory of a file from the root of the
// module, and false for a file out of it.
func (m GoModule) directory(source *url.URL) (string, bool) {
	if m.Root == nil || source.Scheme != m.Root.Scheme || source.Host != m.Root.Host {
		return "", false
	}
	relative, ok := strings.CutPrefix(source.Path, strings.TrimSuffix(m.Root.Path, "/")+"/")
	if !ok {
		return "", false
	}
	return path.Dir(relative), true
}

// Go reads Go files. A file does not tell its import path: moduleOf gives its
// module (see GoModules). Without it, or for a file it does not know, a package
// is named after its directory, "/app/store", and cannot be related to the
// files importing it.
//
// The callee of a call is known when the file tells the package or the type it
// belongs to: that of a parameter, of a variable declared with its type, of a
// field of a type of the same file. Other calls to methods are left out, as are
// those to functions held by a variable. A conversion to a type declared in
// another file, "time.Duration(n)", cannot be told from a call. A method or a
// field promoted from an embedded type is named after the type it is used on.
func Go(moduleOf func(source *url.URL) (GoModule, bool)) Language {
	return golang{moduleOf}
}

type golang struct {
	moduleOf func(source *url.URL) (GoModule, bool)
}

// Name implements Language.
func (golang) Name() string { return "go" }

// Read implements Language.
func (g golang) Read(source *url.URL, content []byte) (*File, error) {
	files := token.NewFileSet()
	// The deprecated resolution of the parser is what tells a local variable
	// from a package of the same name, without the files of the other packages
	// that go/types would need.
	syntax, err := parser.ParseFile(files, "", content, 0)
	if syntax == nil || syntax.Name == nil || syntax.Name.Name == "" || syntax.Name.Name == "_" {
		if err == nil {
			err = errors.New("invalid package name")
		}
		return nil, errors.WithStack(err)
	}

	r := &goReader{File: &File{}, syntax: syntax, position: files.File(syntax.FileStart), named: map[string]string{}}

	directory := path.Dir(source.Path)
	r.Package = directory
	if g.moduleOf != nil {
		if module, ok := g.moduleOf(source); ok {
			if inside, ok := module.directory(source); ok {
				r.Module, r.Package = module.Path, path.Join(module.Path, inside)
			}
		}
	}
	if strings.HasSuffix(source.Path, "_test.go") && strings.HasSuffix(syntax.Name.Name, "_test") {
		r.Package += "_test"
	}

	r.imports()
	for _, declaration := range syntax.Decls {
		r.declaration(declaration)
	}

	return r.File, errors.WithStack(err)
}

type goReader struct {
	*File
	syntax   *ast.File
	position *token.File
	// named holds the packages imported under an explicit name.
	named map[string]string
	// unnamed holds those whose name can only be guessed from their path.
	unnamed []string
	// open tells that names of other packages may be used without theirs.
	open bool
}

func (r *goReader) passage(node ast.Node) Passage {
	return Passage{Start: r.position.Offset(node.Pos()), End: r.position.Offset(node.End())}
}

func (r *goReader) imports() {
	for _, spec := range r.syntax.Imports {
		imported, err := strconv.Unquote(spec.Path.Value)
		// "C" is no package but the preamble of cgo.
		if err != nil || imported == "" || imported == "C" {
			continue
		}
		r.Imports = append(r.Imports, Import{Package: imported, Passage: r.passage(spec)})

		switch {
		case spec.Name == nil:
			r.unnamed = append(r.unnamed, imported)
		case spec.Name.Name == ".":
			r.open = true
		case spec.Name.Name != "_":
			r.named[spec.Name.Name] = imported
		}
	}
}

var (
	goVersion   = regexp.MustCompile(`^v\d+$`)
	goSeparator = regexp.MustCompile(`[-._]`)
)

// imported returns the package a name stands for. The name of a package is
// usually the last element of its path, or a part of it: "yaml" for
// "gopkg.in/yaml.v3", "sqlite3" for "example.net/go-sqlite3".
func (r *goReader) imported(name string) (string, bool) {
	if imported, ok := r.named[name]; ok {
		return imported, true
	}

	var likely []string
	for _, imported := range r.unnamed {
		last := path.Base(imported)
		if goVersion.MatchString(last) && path.Dir(imported) != "." {
			last = path.Base(path.Dir(imported))
		}
		if last == name {
			return imported, true
		}
		parts := goSeparator.Split(last, -1)
		if slices.Contains(parts, name) || strings.Join(parts, "") == name {
			likely = append(likely, imported)
		}
	}
	if len(likely) == 1 {
		return likely[0], true
	}
	return "", false
}

func (r *goReader) symbol(name *ast.Ident, kind, parent string, node ast.Node) string {
	if name == nil || name.Name == "_" || name.Name == "" {
		return ""
	}
	full := r.Package + "." + name.Name
	if parent != "" {
		full = parent + "." + name.Name
	}
	r.Symbols = append(r.Symbols, Symbol{Name: full, ShortName: name.Name, Kind: kind, Parent: parent, Passage: r.passage(node)})
	return full
}

func (r *goReader) declaration(declaration ast.Decl) {
	switch d := declaration.(type) {
	case *ast.FuncDecl:
		kind, parent := KindFunction, ""
		if d.Recv != nil {
			if len(d.Recv.List) == 0 {
				return
			}
			var ok bool
			if parent, ok = r.typeName(d.Recv.List[0].Type); !ok {
				return
			}
			kind = KindMethod
		}
		r.calls(r.symbol(d.Name, kind, parent, d), d.Body)

	case *ast.GenDecl:
		for _, spec := range d.Specs {
			switch s := spec.(type) {
			case *ast.TypeSpec:
				name := r.symbol(s.Name, KindType, "", s)
				if methods, ok := s.Type.(*ast.InterfaceType); ok && name != "" {
					for _, method := range methods.Methods.List {
						// Embedded interfaces have no name.
						if len(method.Names) == 1 {
							r.symbol(method.Names[0], KindMethod, name, method)
						}
					}
				}

			case *ast.ValueSpec:
				kind := KindVariable
				if d.Tok == token.CONST {
					kind = KindConstant
				}
				names := make([]string, len(s.Names))
				for i, name := range s.Names {
					names[i] = r.symbol(name, kind, "", s)
				}
				for i, value := range s.Values {
					// A single call may give the values of all the names.
					if i < len(names) {
						r.calls(names[i], value)
					}
				}
			}
		}
	}
}

// calls reads the calls of a node, those of the functions it holds included.
func (r *goReader) calls(caller string, node ast.Node) {
	if caller == "" {
		return
	}
	if body, ok := node.(*ast.BlockStmt); ok && body == nil {
		return
	}
	ast.Inspect(node, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if callee, ok := r.callee(call.Fun); ok {
				r.Calls = append(r.Calls, Call{Caller: caller, Callee: callee, Passage: r.passage(call)})
			}
		}
		return true
	})
}

func (r *goReader) callee(fun ast.Expr) (string, bool) {
	switch f := fun.(type) {
	case *ast.ParenExpr:
		return r.callee(f.X)
	case *ast.IndexExpr:
		// Either a generic function or an element of a list.
		if !r.isType(f.Index) {
			return "", false
		}
		return r.callee(f.X)
	case *ast.IndexListExpr:
		return r.callee(f.X)
	case *ast.Ident:
		if f.Obj != nil {
			return r.Package + "." + f.Name, f.Obj.Kind == ast.Fun
		}
		return r.elsewhere(f.Name)
	case *ast.SelectorExpr:
		if owner, ok := r.packageOf(f.X); ok {
			return owner + "." + f.Sel.Name, true
		}
		if owner, ok := r.typeOf(f.X); ok {
			return owner + "." + f.Sel.Name, true
		}
	}
	return "", false
}

// elsewhere names what the file uses without declaring it: it is in another
// file of the package, unless it is part of the language.
func (r *goReader) elsewhere(name string) (string, bool) {
	if r.open || name == "_" || types.Universe.Lookup(name) != nil {
		return "", false
	}
	return r.Package + "." + name, true
}

func (r *goReader) packageOf(x ast.Expr) (string, bool) {
	name, ok := x.(*ast.Ident)
	if !ok || name.Obj != nil {
		return "", false
	}
	return r.imported(name.Name)
}

// typeName names a type, or the type a pointer leads to.
func (r *goReader) typeName(x ast.Expr) (string, bool) {
	switch t := x.(type) {
	case *ast.StarExpr:
		return r.typeName(t.X)
	case *ast.ParenExpr:
		return r.typeName(t.X)
	case *ast.IndexExpr:
		return r.typeName(t.X)
	case *ast.IndexListExpr:
		return r.typeName(t.X)
	case *ast.Ident:
		if t.Obj != nil {
			// Neither a type parameter nor a type declared in a function.
			return r.Package + "." + t.Name, t.Obj.Kind == ast.Typ && r.syntax.Scope.Lookup(t.Name) == t.Obj
		}
		return r.elsewhere(t.Name)
	case *ast.SelectorExpr:
		if owner, ok := r.packageOf(t.X); ok {
			return owner + "." + t.Sel.Name, true
		}
	}
	return "", false
}

// isType reports whether an expression can only be a type.
func (r *goReader) isType(x ast.Expr) bool {
	switch t := x.(type) {
	case *ast.ArrayType, *ast.MapType, *ast.ChanType, *ast.FuncType, *ast.StructType, *ast.InterfaceType:
		return true
	case *ast.StarExpr:
		return r.isType(t.X)
	case *ast.SelectorExpr:
		_, ofPackage := r.packageOf(t.X)
		return ofPackage
	case *ast.Ident:
		if t.Obj != nil {
			return t.Obj.Kind == ast.Typ
		}
		_, isType := types.Universe.Lookup(t.Name).(*types.TypeName)
		return isType
	}
	return false
}

// typeOf names the type of a value, when the file tells it.
func (r *goReader) typeOf(x ast.Expr) (string, bool) {
	declared := r.declaredType(x, 0)
	if declared == nil {
		return "", false
	}
	return r.typeName(declared)
}

// maxFollowed bounds the variables and fields followed to find a type: "var a =
// a" is no valid program, but it can be read.
const maxFollowed = 10

// declaredType returns the type of a value as it is written, or nil.
func (r *goReader) declaredType(x ast.Expr, followed int) ast.Expr {
	if followed == maxFollowed {
		return nil
	}
	switch v := x.(type) {
	case *ast.ParenExpr:
		return r.declaredType(v.X, followed+1)
	case *ast.CompositeLit:
		return v.Type
	case *ast.TypeAssertExpr:
		return v.Type
	case *ast.UnaryExpr:
		if literal, ok := v.X.(*ast.CompositeLit); ok {
			return literal.Type
		}
	case *ast.CallExpr:
		if fun, ok := v.Fun.(*ast.Ident); ok && fun.Name == "new" && fun.Obj == nil && len(v.Args) == 1 {
			return v.Args[0]
		}
	case *ast.SelectorExpr:
		return r.fieldType(v, followed+1)
	case *ast.Ident:
		if v.Obj == nil {
			return nil
		}
		switch d := v.Obj.Decl.(type) {
		case *ast.Field:
			return d.Type
		case *ast.TypeSpec:
			// A method taken from its type: Store.Close(s).
			return v
		case *ast.ValueSpec:
			if d.Type != nil {
				return d.Type
			}
			for i, name := range d.Names {
				if name.Name == v.Name && len(d.Values) == len(d.Names) {
					return r.declaredType(d.Values[i], followed+1)
				}
			}
		case *ast.AssignStmt:
			for i, left := range d.Lhs {
				name, ok := left.(*ast.Ident)
				if !ok || name.Name != v.Name {
					continue
				}
				if len(d.Rhs) == len(d.Lhs) {
					return r.declaredType(d.Rhs[i], followed+1)
				}
				// The value of "v, ok := x.(T)".
				if assertion, ok := d.Rhs[0].(*ast.TypeAssertExpr); ok && i == 0 && len(d.Rhs) == 1 {
					return assertion.Type
				}
			}
		}
	}
	return nil
}

// fieldType returns the type of a field of a structure declared in the file.
func (r *goReader) fieldType(x *ast.SelectorExpr, followed int) ast.Expr {
	declared := r.declaredType(x.X, followed)
	if star, ok := declared.(*ast.StarExpr); ok {
		declared = star.X
	}
	name, ok := declared.(*ast.Ident)
	if !ok || name.Obj == nil {
		return nil
	}
	spec, ok := name.Obj.Decl.(*ast.TypeSpec)
	if !ok {
		return nil
	}
	structure, ok := spec.Type.(*ast.StructType)
	if !ok {
		return nil
	}
	for _, field := range structure.Fields.List {
		if slices.ContainsFunc(field.Names, func(n *ast.Ident) bool { return n.Name == x.Sel.Name }) {
			return field.Type
		}
	}
	return nil
}
