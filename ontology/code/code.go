// Package code is a ready-made ontology about source code: the files, what they
// import and declare, and which functions call which. An application adds its
// own declarations and extractors to it.
//
// The facts are read in the syntax of each file alone, without compiling
// anything: what a file does not tell is left out rather than guessed.
package code

import (
	"cmp"
	"context"
	"net/url"
	"slices"
	"strings"

	"github.com/bornholm/amoxtli/model"
	"github.com/bornholm/amoxtli/ontology"
	"github.com/pkg/errors"
)

// The types and relations of the model.
const (
	TypeFile    = "File"
	TypeModule  = "Module"
	TypePackage = "Package"
	TypeSymbol  = "Symbol"

	RelationPath      = "path"
	RelationInModule  = "in_module"
	RelationInPackage = "in_package"
	RelationImports   = "imports"
	RelationDeclares  = "declares"
	RelationKind      = "kind"
	RelationShortName = "short_name"
	RelationMemberOf  = "member_of"
	RelationCalls     = "calls"
)

// The kinds of symbols, in the attribute RelationKind.
const (
	KindFunction = "function"
	KindMethod   = "method"
	KindType     = "type"
	KindVariable = "variable"
	KindConstant = "constant"
)

// Declarations returns the types and relations of the model, for
// ontology.NewSchema.
//
// Case matters in code, and many symbols share a name: entities are identified
// by their exact full name, "example.net/app/store.Open". Find a symbol by its
// short_name, "Open", when its package is not known.
func Declarations() []ontology.Declaration {
	exact := func(typeName string, accepts func(mention string) bool) ontology.Declaration {
		return ontology.Type(typeName, ontology.Closed(), ontology.WithResolver(ontology.ResolverFunc(
			func(_ context.Context, mention string) (ontology.EntityRef, bool, error) {
				if strings.Contains(mention, " ") || !accepts(mention) {
					return ontology.EntityRef{}, false, nil
				}
				return entity(typeName, mention), true, nil
			},
		)))
	}
	isName := func(mention string) bool { return mention != "" && !strings.Contains(mention, ":") }

	return []ontology.Declaration{
		exact(TypeFile, func(mention string) bool { return strings.Contains(mention, ":") }),
		exact(TypeModule, isName),
		exact(TypePackage, isName),
		exact(TypeSymbol, func(mention string) bool { return isName(mention) && strings.Contains(mention, ".") }),

		ontology.Attribute(RelationPath, TypeFile, ontology.KindText),
		ontology.Relation(RelationInModule, TypeFile, TypeModule),
		ontology.Relation(RelationInPackage, TypeFile, TypePackage),
		ontology.Relation(RelationImports, TypeFile, TypePackage),
		ontology.Relation(RelationDeclares, TypeFile, TypeSymbol),
		ontology.Attribute(RelationKind, TypeSymbol, ontology.KindText),
		ontology.Attribute(RelationShortName, TypeSymbol, ontology.KindText),
		ontology.Relation(RelationMemberOf, TypeSymbol, TypeSymbol),
		ontology.Relation(RelationCalls, TypeSymbol, TypeSymbol),
	}
}

// entity is shown by its identifier: a shorter name would be ambiguous, and
// useless to write a query.
func entity(typeName, id string) ontology.EntityRef {
	return ontology.EntityRef{Type: typeName, ID: id, Label: id}
}

// Language reads the files of a programming language. It must be safe for
// concurrent use.
type Language interface {
	// Name is the name of the language in the metadata of the documents, see
	// sourcecode.Language.
	Name() string
	// Read returns what a file tells. An error is reported without failing the
	// document; the file returned with it, if any, is what could still be read.
	Read(source *url.URL, content []byte) (*File, error)
}

// File is what a source file tells. Symbols are named in full, in a form that
// is the same in every file.
type File struct {
	// Module and Package are empty when unknown.
	Module  string
	Package string
	Imports []Import
	Symbols []Symbol
	Calls   []Call
}

// Passage delimits a part of a file, in bytes.
type Passage struct {
	Start, End int
}

// Import is a package a file imports.
type Import struct {
	Package string
	Passage
}

// Symbol is what a file declares.
type Symbol struct {
	Name      string
	ShortName string
	// Kind is one of the kinds above, or one of the language's own.
	Kind string
	// Parent is the type a method belongs to, empty for none.
	Parent string
	Passage
}

// Call is a call from the body of a symbol to another one, which may be
// declared anywhere.
type Call struct {
	Caller, Callee string
	Passage
}

// Extractor returns the extractor reading the model in the files of some
// languages. Other documents are ignored.
func Extractor(languages ...Language) ontology.Extractor {
	byName := make(map[string]Language, len(languages))
	for _, language := range languages {
		byName[language.Name()] = language
	}

	return ontology.ExtractorFunc(func(ctx context.Context, _ *ontology.Schema, doc model.Document, emit func(ontology.Fact) error) error {
		metadata := model.Metadata(doc)
		name, _ := metadata["language"].(string)
		language := byName[name]
		if metadata["type"] != "code" || language == nil {
			return nil
		}

		content, err := doc.Content()
		if err != nil {
			return errors.WithStack(err)
		}

		file, readErr := language.Read(doc.Source(), content)
		if file != nil {
			if err := file.emit(doc, emit); err != nil {
				return err
			}
		}
		if readErr != nil {
			return ontology.Issues{{Err: errors.Wrapf(readErr, "could not read all of the %s file", name)}}
		}

		return nil
	})
}

func (f *File) emit(doc model.Document, emit func(ontology.Fact) error) error {
	sections := readSections(doc)

	var failure error
	state := func(subject ontology.EntityRef, relation string, object ontology.Value, at Passage) {
		if failure != nil {
			return
		}
		failure = emit(ontology.Fact{
			Subject: subject, Relation: relation, Object: object,
			Evidence: ontology.Evidence{Section: sections.at(at), Start: at.Start, End: at.End},
		})
	}

	file, whole := entity(TypeFile, doc.Source().String()), Passage{}

	state(file, RelationPath, ontology.Text(doc.Source().Path), whole)
	if f.Module != "" {
		state(file, RelationInModule, entity(TypeModule, f.Module), whole)
	}
	if f.Package != "" {
		state(file, RelationInPackage, entity(TypePackage, f.Package), whole)
	}
	for _, i := range f.Imports {
		state(file, RelationImports, entity(TypePackage, i.Package), i.Passage)
	}
	for _, s := range f.Symbols {
		symbol := entity(TypeSymbol, s.Name)
		state(file, RelationDeclares, symbol, s.Passage)
		state(symbol, RelationKind, ontology.Text(s.Kind), s.Passage)
		state(symbol, RelationShortName, ontology.Text(s.ShortName), s.Passage)
		if s.Parent != "" {
			state(symbol, RelationMemberOf, entity(TypeSymbol, s.Parent), s.Passage)
		}
	}
	for _, c := range f.Calls {
		state(entity(TypeSymbol, c.Caller), RelationCalls, entity(TypeSymbol, c.Callee), c.Passage)
	}

	return errors.WithStack(failure)
}

// sections are those of a document, the narrowest first.
type sections []model.Section

func readSections(doc model.Document) sections {
	var all sections
	// The callback returns no error, so neither does the walk.
	_ = model.WalkSections(doc, func(s model.Section) error {
		all = append(all, s)
		return nil
	})
	slices.SortStableFunc(all, func(a, b model.Section) int {
		return cmp.Compare(a.End()-a.Start(), b.End()-b.Start())
	})
	return all
}

// at returns the narrowest section holding the start of a passage.
func (s sections) at(p Passage) model.SectionID {
	if p == (Passage{}) {
		return ""
	}
	for _, section := range s {
		if section.Start() <= p.Start && p.Start < section.End() {
			return section.ID()
		}
	}
	return ""
}
