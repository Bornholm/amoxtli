package code_test

import (
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/bornholm/amoxtli/ontology/code"
)

func parseURL(t testing.TB, text string) *url.URL {
	t.Helper()
	parsed, err := url.Parse(text)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func reader(t testing.TB) code.Language {
	return code.Go(code.GoModules(
		code.GoModule{Path: "example.net/app/tools", Root: parseURL(t, "file:///app/tools/")},
		code.GoModule{Path: "example.net/app", Root: parseURL(t, "file:///app")},
	))
}

// TestGoCalls checks which calls are named, and that the others are left out
// rather than misattributed.
func TestGoCalls(t *testing.T) {
	const header = `package store

import (
	"fmt"
	str "strings"
	"example.net/go-sqlite3"
	"example.net/lru/v2"
	"gopkg.in/yaml.v3"
	"example.net/client"
)

type Store struct {
	db     *client.DB
	parent *Store
	hook   func()
}

func (s *Store) Close() {}
func local()            {}
func generic[T any](T)  {}

`
	const pkg = "example.net/app/store."

	for name, tc := range map[string]struct {
		body string
		want []string
	}{
		"packages":           {`fmt.Println(); str.ToLower(""); sqlite3.Open(); lru.New(); yaml.Marshal(nil)`, []string{"fmt.Println", "strings.ToLower", "example.net/go-sqlite3.Open", "example.net/lru/v2.New", "gopkg.in/yaml.v3.Marshal"}},
		"same package":       {`local(); elsewhere(); (local)()`, []string{pkg + "local", pkg + "elsewhere", pkg + "local"}},
		"generic":            {`generic[int](1); elsewhere[[]string](nil); elsewhere[client.DB](nil); fmt.Append[int, bool]()`, []string{pkg + "generic", pkg + "elsewhere", pkg + "elsewhere", "fmt.Append"}},
		"element of a list":  {`i := 0; elsewhere[i](); elsewhere[0](); elsewhere[index]()`, nil},
		"language":           {`_ = len(""); _ = string([]byte{}); panic(error(nil).Error())`, nil},
		"nested":             {`go func() { defer local() }(); fmt.Println(str.ToLower(""))`, []string{pkg + "local", "fmt.Println", "strings.ToLower"}},
		"receiver":           {`s.Close(); s.parent.Close(); s.db.Query(); s.parent.db.Query(); s.missing.Close(); o.db.Do()`, []string{pkg + "Store.Close", pkg + "Store.Close", "example.net/client.DB.Query", "example.net/client.DB.Query"}},
		"parameters":         {`c.Do(); o.Run(); many.Len(); g.Do(); e.Error()`, []string{"example.net/client.DB.Do", pkg + "Other.Run"}},
		"variables":          {`var a client.DB; a.Do(); b := &Store{}; b.Close(); n := new(Store); n.Close(); d := x.(*client.DB); d.Do(); f, ok := x.(Store); f.Close(); ok.Close()`, []string{"example.net/client.DB.Do", pkg + "Store.Close", pkg + "Store.Close", "example.net/client.DB.Do", pkg + "Store.Close"}},
		"unknown variables":  {`a := client.New(); a.Do(); b, err := f(); b.Do(); err.Error(); for _, v := range many { v.Do() }; z := 1; z.Do(); for i := range (Store{}) { i.Do() }; (elsewhere(Other)).Do(); switch w := x.(type) { default: w.Do() }`, []string{"example.net/client.New", pkg + "f", pkg + "elsewhere"}},
		"values followed":    {`a, b := s, s.db; a.Close(); b.Do(); a = nil; p, q := a, 1; p.parent.Close(); q.Do(); if s := s.parent; s != nil { s.Close() }`, []string{pkg + "Store.Close", "example.net/client.DB.Do", pkg + "Store.Close", pkg + "Store.Close"}},
		"local type":         {`type local struct { db client.DB }; v := local{}; v.db.Do()`, []string{"example.net/client.DB.Do"}},
		"literals":           {`(&Store{}).Close(); client.DB{}.Do(); func() {}()`, []string{pkg + "Store.Close", "example.net/client.DB.Do"}},
		"method of a type":   {`Store.Close(*s)`, []string{pkg + "Store.Close"}},
		"shadowed package":   {`fmt := client.New(); fmt.Println()`, []string{"example.net/client.New"}},
		"shadowed function":  {`local := func() {}; local()`, nil},
		"type of a function": {`type Store struct{}; v := Store{}; v.Close()`, nil},
	} {
		t.Run(name, func(t *testing.T) {
			file, err := reader(t).Read(parseURL(t, "file:///app/store/store.go"),
				[]byte(header+"func (s *Store) Caller(c *client.DB, o Other, many []Store, x any, e error) {\n"+tc.body+"\n}\n"))
			if err != nil {
				t.Fatalf("%+v", err)
			}
			var got []string
			for _, call := range file.Calls {
				if call.Caller != pkg+"Store.Caller" {
					t.Errorf("unexpected caller %q", call.Caller)
				}
				got = append(got, call.Callee)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("expected\n%s\ngot\n%s", strings.Join(tc.want, "\n"), strings.Join(got, "\n"))
			}
		})
	}

	// The names of a package imported with a dot are not those of this one.
	file, err := reader(t).Read(parseURL(t, "file:///app/a.go"), []byte("package a\nimport . \"fmt\"\nfunc known() {}\nfunc a(o Other) { Println(); o.Do(); known() }"))
	if err != nil || len(file.Calls) != 1 || file.Calls[0].Callee != "example.net/app.known" {
		t.Errorf("unexpected calls: %+v, %+v", file, err)
	}

	// Several packages may have the name.
	file, err = reader(t).Read(parseURL(t, "file:///app/a.go"), []byte("package a\nimport (\n\"x.net/go-redis\"\n\"y.net/redis-go\"\n)\nfunc a() { redis.New() }"))
	if err != nil || len(file.Calls) != 0 {
		t.Errorf("unexpected calls: %+v, %+v", file, err)
	}
}

func TestGoSymbols(t *testing.T) {
	const content = `package a

const One, _ = 1, 2

var (
	Err, other = errors.New(""), make()
	a, b       = both()
	_ I        = T{}
)

type I interface {
	fmt.Stringer
	Run()
}

type T[K comparable] struct{ field int }

func (t *T[K]) Run() {}
func (error) Bad()   {}
func init()          { type inner struct{} }
func _()             { call() }
`
	file, err := reader(t).Read(parseURL(t, "file:///app/sub/a.go"), []byte(content))
	if err != nil {
		t.Fatalf("%+v", err)
	}

	var got []string
	for _, s := range file.Symbols {
		short, ok := strings.CutPrefix(s.Name, "example.net/app/sub.")
		if !ok || !strings.HasSuffix(short, s.ShortName) || !strings.Contains(content[s.Start:s.End], s.ShortName) {
			t.Errorf("unexpected symbol: %+v", s)
		}
		got = append(got, s.Kind+" "+short+" "+strings.TrimPrefix(s.Parent, "example.net/app/sub."))
	}
	if want := []string{
		"constant One ", "variable Err ", "variable other ", "variable a ", "variable b ", "type I ", "method I.Run I", "type T ", "method T.Run T", "function init ",
	}; !slices.Equal(got, want) {
		t.Errorf("expected %q, got %q", want, got)
	}
	if len(file.Calls) != 1 || !strings.HasSuffix(file.Calls[0].Caller, ".a") || !strings.HasSuffix(file.Calls[0].Callee, ".both") {
		t.Errorf("unexpected calls: %+v", file.Calls)
	}
}

func TestGoPackage(t *testing.T) {
	for _, tc := range []struct{ source, clause, module, pkg string }{
		{"file:///app/main.go", "main", "example.net/app", "example.net/app"},
		{"file:///app/.ci/x.go", "x", "example.net/app", "example.net/app/.ci"},
		{"file:///app/store/x_test.go", "store_test", "example.net/app", "example.net/app/store_test"},
		{"file:///app/store/x_test.go", "store", "example.net/app", "example.net/app/store"},
		{"file:///app/tools/gen/x.go", "gen", "example.net/app/tools", "example.net/app/tools/gen"},
		{"file:///app/store/x.go", "store_test", "example.net/app", "example.net/app/store"},
		{"file:///application/x.go", "x", "", "/application"},
		{"file://host/app/x.go", "x", "", "/app"},
		{"https://example.net/app/x.go", "x", "", "/app"},
	} {
		file, err := reader(t).Read(parseURL(t, tc.source), []byte("package "+tc.clause))
		if err != nil || file.Module != tc.module || file.Package != tc.pkg {
			t.Errorf("%s: expected %q in %q, got %+v, %+v", tc.source, tc.pkg, tc.module, file, err)
		}
	}
}

func TestGoInvalid(t *testing.T) {
	// What precedes the mistake is read.
	file, err := reader(t).Read(parseURL(t, "file:///app/a.go"), []byte("package a\nfunc fine() {}\nfunc broken( {"))
	if err == nil || file == nil || !slices.ContainsFunc(file.Symbols, func(s code.Symbol) bool { return s.ShortName == "fine" }) {
		t.Errorf("unexpected answer: %+v, %v", file, err)
	}
	for _, content := range []string{"", "Not Go at all.", "package", "package _"} {
		if file, err := reader(t).Read(parseURL(t, "file:///app/a.go"), []byte(content)); err == nil || file != nil {
			t.Errorf("%q: unexpected answer: %+v, %v", content, file, err)
		}
	}
}

// FuzzGo checks that a broken file does not make the reader fail, and that the
// passages stay within it.
func FuzzGo(f *testing.F) {
	f.Add("package a\nimport \"fmt\"\nfunc (s *S[T]) a(x I) { s.b.c(); fmt.d[int](); a, b := x.(T) }")
	f.Add("package a\nvar a, b = c()\ntype I interface { m(); ~int | J }\n//line x:1\nfunc (")
	f.Add("package a; var a, b = b, a.a; func f() { a.b(); type t struct { t }; var c t; c.t.t.t.d() }")
	f.Add("package a; func f() { a = b; x.y().z; [](new(T)).c() ; T{}.d() }")
	f.Fuzz(func(t *testing.T, content string) {
		file, err := reader(t).Read(parseURL(t, "file:///app/a.go"), []byte(content))
		if file == nil {
			if err == nil {
				t.Error("neither a file nor an error")
			}
			return
		}
		check := func(p code.Passage, name string) {
			if p.Start < 0 || p.End < p.Start || p.End > len(content) || strings.HasSuffix(name, ".") {
				t.Errorf("unexpected passage %+v of %q", p, name)
			}
		}
		for _, i := range file.Imports {
			check(i.Passage, i.Package+"/")
		}
		for _, s := range file.Symbols {
			check(s.Passage, s.Name)
		}
		for _, c := range file.Calls {
			check(c.Passage, c.Caller)
			check(c.Passage, c.Callee)
		}
	})
}
