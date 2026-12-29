package ontology

import (
	"context"
	"strings"
	"unicode"

	"github.com/pkg/errors"
	"golang.org/x/text/unicode/norm"
)

// Resolver finds the entity a text designates: a directory, a database, a
// list. It must be safe for concurrent use, documents are indexed in parallel.
type Resolver interface {
	// Resolve returns the entity designated by mention, and false when the
	// resolver does not know it. An empty type is that of the type the resolver
	// is declared on; it may be one of its subtypes. An error means that the
	// answer could not be known, and fails the extraction.
	Resolve(ctx context.Context, mention string) (EntityRef, bool, error)
}

// ResolverFunc is a function implementing Resolver.
type ResolverFunc func(ctx context.Context, mention string) (EntityRef, bool, error)

// Resolve implements Resolver.
func (fn ResolverFunc) Resolve(ctx context.Context, mention string) (EntityRef, bool, error) {
	return fn(ctx, mention)
}

// Entity is a known entity.
type Entity struct {
	// ID identifies the entity among those of its type. When empty, it is the
	// Slug of the label.
	ID    string
	Label string
	// Aliases are the other names of the entity.
	Aliases []string
}

// StaticResolver resolves the mentions of a fixed list of entities. Case,
// accents of the Latin script, punctuation and spacing are ignored (see Slug).
type StaticResolver struct {
	refs map[string]EntityRef
}

// NewStaticResolver returns a resolver for the given entities. A name shared by
// two of them is an error: nothing could tell which one a text designates.
func NewStaticResolver(entities ...Entity) (*StaticResolver, error) {
	resolver := &StaticResolver{refs: map[string]EntityRef{}}

	for _, entity := range entities {
		ref := EntityRef{ID: entity.ID, Label: entity.Label}
		if ref.ID == "" {
			ref.ID = Slug(entity.Label)
		}
		if ref.ID == "" {
			return nil, errors.Wrapf(ErrInvalidSchema, "entity %q has no identifier", entity.Label)
		}
		if ref.Label == "" {
			ref.Label = ref.ID
		}

		for _, name := range append([]string{ref.ID, ref.Label}, entity.Aliases...) {
			key := Slug(name)
			if key == "" {
				return nil, errors.Wrapf(ErrInvalidSchema, "entity %q: name %q holds neither letter nor digit", ref.ID, name)
			}
			if known, exists := resolver.refs[key]; exists && known.ID != ref.ID {
				return nil, errors.Wrapf(ErrInvalidSchema, "%q designates both entities %q and %q", name, known.ID, ref.ID)
			}
			resolver.refs[key] = ref
		}
	}

	return resolver, nil
}

// Resolve implements Resolver.
func (r *StaticResolver) Resolve(_ context.Context, mention string) (EntityRef, bool, error) {
	ref, found := r.refs[Slug(mention)]
	return ref, found, nil
}

var _ Resolver = &StaticResolver{}

// Slug normalizes a name into an identifier: lower case, without the accents of
// the Latin script, every run of other characters than letters, digits, "+" and
// "#" becoming a hyphen. "Établissement Français du Sang" gives
// "etablissement-francais-du-sang", and "C", "C++" and "C#" stay distinct.
//
// Marks are kept outside the Latin script, where they make different letters
// rather than accents.
func Slug(name string) string {
	var b strings.Builder

	latin, pending := false, false

	for _, r := range norm.NFD.String(strings.ToLower(name)) {
		if unicode.Is(unicode.M, r) {
			// A mark belongs to the letter before it.
			if !latin && !pending && b.Len() > 0 {
				b.WriteRune(r)
			}
			continue
		}

		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '+' && r != '#' {
			pending = true
			continue
		}

		if pending && b.Len() > 0 {
			b.WriteByte('-')
		}

		b.WriteRune(r)
		latin, pending = unicode.Is(unicode.Latin, r), false
	}

	return norm.NFC.String(b.String())
}
