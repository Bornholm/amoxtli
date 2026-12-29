// Package documents is a ready-made ontology about the documents themselves:
// their title, authors, topics and date, and the documents they link to. It
// suits any corpus, but knows nothing of what the documents are about. An
// application adds its own declarations and rules to it.
package documents

import (
	"context"
	"strings"

	"github.com/bornholm/amoxtli/index"
	"github.com/bornholm/amoxtli/ontology"
	"github.com/bornholm/amoxtli/ontology/extract"
)

// The types and relations of the model.
const (
	TypeDocument = "Document"
	TypePerson   = "Person"
	TypeTopic    = "Topic"

	RelationTitle  = "title"
	RelationAuthor = "author"
	RelationTopic  = "topic"
	RelationDate   = "date"
	RelationCites  = "cites"
)

// Declarations returns the types and relations of the model, for
// ontology.NewSchema.
//
// A Document is identified by its URL, since several may share a title: find
// one by its title attribute rather than by its name.
func Declarations() []ontology.Declaration {
	return []ontology.Declaration{
		ontology.Type(TypeDocument, ontology.Closed(), ontology.WithResolver(ontology.ResolverFunc(resolveURL))),
		ontology.Type(TypePerson),
		ontology.Type(TypeTopic),

		ontology.Attribute(RelationTitle, TypeDocument, ontology.KindText),
		ontology.Relation(RelationAuthor, TypeDocument, TypePerson),
		ontology.Relation(RelationTopic, TypeDocument, TypeTopic),
		ontology.Attribute(RelationDate, TypeDocument, ontology.KindDate),
		ontology.Relation(RelationCites, TypeDocument, TypeDocument),
	}
}

// resolveURL identifies a document by its exact URL. A slug would not do:
// "a/b.md" and "a-b.md" have the same one.
func resolveURL(_ context.Context, mention string) (ontology.EntityRef, bool, error) {
	if !strings.Contains(mention, ":") {
		return ontology.EntityRef{}, false, nil
	}
	return ontology.EntityRef{ID: mention, Label: mention}, true, nil
}

// Rules returns the rules reading the model in the usual keys of a front matter,
// in English and in French, in the main heading and in the links. Source code
// is left out: it is not markdown.
func Rules() extract.Rules {
	rule := extract.Rule{
		Name:       "documents",
		Match:      extract.Where(index.Or(index.NotExists("type"), index.Ne("type", "code"))),
		Subject:    extract.Entity(TypeDocument, extract.Source()),
		ObservedAt: extract.Metadata("date"),
		Facts: []extract.FactRule{
			{Relation: RelationTitle, Values: extract.First(extract.Metadata("title"), extract.Metadata("titre"), extract.Heading(1))},
			{Relation: RelationDate, Values: extract.Metadata("date")},
			{Relation: RelationCites, Values: extract.Links()},
		},
	}

	for _, key := range []string{"author", "authors", "auteur", "auteurs"} {
		rule.Facts = append(rule.Facts, extract.FactRule{Relation: RelationAuthor, Values: extract.Metadata(key)})
	}
	for _, key := range []string{"tags", "keywords", "categories", "category", "topics"} {
		rule.Facts = append(rule.Facts, extract.FactRule{Relation: RelationTopic, Values: extract.Metadata(key)})
	}

	return extract.Rules{rule}
}
