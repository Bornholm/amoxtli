// Package ontology describes what a corpus talks about — its types of
// entities, the relations between them — and the dated facts its documents
// state.
//
// The package knows no domain: a Schema declares the types and relations of
// one corpus, Extractor implementations read facts from its documents, and
// Extract runs them and checks what they produce against the schema.
//
// # Time
//
// A fact is dated twice. Fact.Valid is when it is true ("since September
// 2014"), Fact.ObservedAt is when a document states it. Both are usually
// partial: a document rarely tells when a fact started, or ended, and a year is
// not the first of January. Asking whether a fact holds at a given date
// therefore answers with a Certainty — No, Possible or Certain — rather than a
// boolean, see Extent.
//
// Facts are never rewritten when a later one contradicts them. Schema.Timeline
// derives what the facts imply on each other from the whole set, so removing a
// document removes its effects with it.
package ontology
