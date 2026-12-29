package ontology

import (
	"context"
	"math"
	"regexp"
	"strings"

	"github.com/pkg/errors"
)

var (
	// ErrInvalidSchema is returned by NewSchema for inconsistent declarations.
	ErrInvalidSchema = errors.New("invalid schema")
	// ErrInvalidFact is returned by Schema.Validate for a fact the schema does
	// not allow.
	ErrInvalidFact = errors.New("invalid fact")
	// ErrUnknownEntity is returned by Schema.Resolve when a mention designates
	// no entity: nothing is left of it once normalized, or its type is closed
	// and does not know it.
	ErrUnknownEntity = errors.New("unknown entity")
)

// namePattern restricts the names of types and relations to identifiers, so
// that a query language can hold them without quoting.
var namePattern = regexp.MustCompile(`^[\p{L}_][\p{L}\p{N}_]*$`)

// TypeDef is a declared type of entities.
type TypeDef struct {
	Name string
	// Parent is the type this one specializes, empty for none.
	Parent string
	// Closed types only hold the entities their resolver knows.
	Closed bool

	resolver Resolver
}

// RelationDef is a declared relation.
type RelationDef struct {
	Name string
	// From is the type of the subjects.
	From string
	// Kind is the kind of the objects.
	Kind Kind
	// To is the type of the objects when Kind is KindEntity.
	To string
	// SingleValued relations hold with one object at a time.
	SingleValued bool
}

// Schema holds the types and relations of a corpus. It is immutable, and safe
// for concurrent use as long as its resolvers are.
type Schema struct {
	types     map[string]*TypeDef
	relations map[string]*RelationDef
	// Declaration order, for the listings.
	typeNames     []string
	relationNames []string
}

// Declaration is an element of a schema: Type, Relation or Attribute.
type Declaration func(s *Schema) error

// TypeOption configures a type.
type TypeOption func(t *TypeDef) error

// RelationOption configures a relation or an attribute.
type RelationOption func(r *RelationDef)

// Type declares a type of entities.
func Type(name string, funcs ...TypeOption) Declaration {
	return func(s *Schema) error {
		if err := validateName("type", name); err != nil {
			return err
		}
		if _, exists := s.types[name]; exists {
			return errors.Wrapf(ErrInvalidSchema, "type %q is declared twice", name)
		}

		def := &TypeDef{Name: name}
		for _, fn := range funcs {
			if err := fn(def); err != nil {
				return errors.Wrapf(err, "type %q", name)
			}
		}

		s.types[name] = def
		s.typeNames = append(s.typeNames, name)

		return nil
	}
}

// SubtypeOf makes the type a specialization of another one: its entities are
// accepted wherever the parent is.
func SubtypeOf(parent string) TypeOption {
	return func(t *TypeDef) error {
		t.Parent = parent
		return nil
	}
}

// WithResolver sets how the mentions of the entities of the type are resolved.
func WithResolver(resolver Resolver) TypeOption {
	return func(t *TypeDef) error {
		if t.resolver != nil {
			return errors.Wrap(ErrInvalidSchema, "more than one resolver")
		}
		t.resolver = resolver
		return nil
	}
}

// WithEntities declares known entities of the type, resolved by identifier,
// label or alias.
func WithEntities(entities ...Entity) TypeOption {
	return func(t *TypeDef) error {
		resolver, err := NewStaticResolver(entities...)
		if err != nil {
			return errors.WithStack(err)
		}
		return WithResolver(resolver)(t)
	}
}

// Closed rejects the mentions the type cannot resolve, instead of making them
// new entities.
func Closed() TypeOption {
	return func(t *TypeDef) error {
		t.Closed = true
		return nil
	}
}

// Relation declares a relation between the entities of two types.
func Relation(name, from, to string, funcs ...RelationOption) Declaration {
	return declareRelation(RelationDef{Name: name, From: from, Kind: KindEntity, To: to}, funcs)
}

// Attribute declares a relation between the entities of a type and a literal.
func Attribute(name, from string, kind Kind, funcs ...RelationOption) Declaration {
	return declareRelation(RelationDef{Name: name, From: from, Kind: kind}, funcs)
}

func declareRelation(def RelationDef, funcs []RelationOption) Declaration {
	return func(s *Schema) error {
		if err := validateName("relation", def.Name); err != nil {
			return err
		}
		if _, exists := s.relations[def.Name]; exists {
			return errors.Wrapf(ErrInvalidSchema, "relation %q is declared twice", def.Name)
		}

		relation := def
		for _, fn := range funcs {
			fn(&relation)
		}

		s.relations[def.Name] = &relation
		s.relationNames = append(s.relationNames, def.Name)

		return nil
	}
}

// SingleValued declares that the relation holds with one object at a time: a
// later one implies that the previous one ended (see Schema.Timeline).
func SingleValued() RelationOption {
	return func(r *RelationDef) {
		r.SingleValued = true
	}
}

// NewSchema builds a schema. Declarations may refer to each other in any order.
func NewSchema(declarations ...Declaration) (*Schema, error) {
	schema := &Schema{
		types:     map[string]*TypeDef{},
		relations: map[string]*RelationDef{},
	}

	for _, declare := range declarations {
		if err := declare(schema); err != nil {
			return nil, errors.WithStack(err)
		}
	}

	if err := schema.check(); err != nil {
		return nil, errors.WithStack(err)
	}

	return schema, nil
}

func validateName(what, name string) error {
	if !namePattern.MatchString(name) {
		return errors.Wrapf(ErrInvalidSchema, "%s name %q (expected %s)", what, name, namePattern)
	}
	return nil
}

// check verifies what only the whole set of declarations can tell.
func (s *Schema) check() error {
	for _, name := range s.typeNames {
		// Walking up more parents than there are types means a cycle.
		current := s.types[name]
		for range s.types {
			if current.Parent == "" {
				break
			}
			parent, exists := s.types[current.Parent]
			if !exists {
				return errors.Wrapf(ErrInvalidSchema, "type %q: unknown parent type %q", current.Name, current.Parent)
			}
			current = parent
		}
		if current.Parent != "" {
			return errors.Wrapf(ErrInvalidSchema, "type %q: cyclic parents", name)
		}
	}

	for _, name := range s.typeNames {
		if s.types[name].Closed && len(s.resolvers(name)) == 0 {
			return errors.Wrapf(ErrInvalidSchema, "type %q is closed but has neither entities nor a resolver", name)
		}
	}

	for _, name := range s.relationNames {
		relation := s.relations[name]

		if _, exists := s.types[relation.From]; !exists {
			return errors.Wrapf(ErrInvalidSchema, "relation %q: unknown subject type %q", name, relation.From)
		}

		switch relation.Kind {
		case KindEntity:
			if _, exists := s.types[relation.To]; !exists {
				return errors.Wrapf(ErrInvalidSchema, "relation %q: unknown object type %q", name, relation.To)
			}
		case KindText, KindNumber, KindBool, KindDate:
		default:
			return errors.Wrapf(ErrInvalidSchema, "relation %q: unknown kind %q", name, relation.Kind)
		}
	}

	return nil
}

// Types returns the declared types, in declaration order.
func (s *Schema) Types() []TypeDef {
	types := make([]TypeDef, len(s.typeNames))
	for i, name := range s.typeNames {
		types[i] = *s.types[name]
	}
	return types
}

// Relations returns the declared relations, in declaration order.
func (s *Schema) Relations() []RelationDef {
	relations := make([]RelationDef, len(s.relationNames))
	for i, name := range s.relationNames {
		relations[i] = *s.relations[name]
	}
	return relations
}

// Relation returns the relation declared under a name.
func (s *Schema) Relation(name string) (RelationDef, bool) {
	relation, exists := s.relations[name]
	if !exists {
		return RelationDef{}, false
	}
	return *relation, true
}

// IsA reports whether a type is another one, or specializes it.
func (s *Schema) IsA(name, ancestor string) bool {
	for current, exists := s.types[name]; exists; current, exists = s.types[current.Parent] {
		if current.Name == ancestor {
			return true
		}
	}
	return false
}

// typedResolver is a resolver with the type it was declared on.
type typedResolver struct {
	Resolver
	typeName string
}

// resolvers returns the resolvers of a type and of its subtypes, its own first.
func (s *Schema) resolvers(typeName string) []typedResolver {
	var resolvers []typedResolver

	if own := s.types[typeName].resolver; own != nil {
		resolvers = append(resolvers, typedResolver{own, typeName})
	}

	for _, name := range s.typeNames {
		if resolver := s.types[name].resolver; name != typeName && resolver != nil && s.IsA(name, typeName) {
			resolvers = append(resolvers, typedResolver{resolver, name})
		}
	}

	return resolvers
}

// ask returns the entity a resolver knows under a name, once checked.
func (s *Schema) ask(ctx context.Context, resolver typedResolver, mention string) (EntityRef, bool, error) {
	ref, found, err := resolver.Resolve(ctx, mention)
	if err != nil {
		return EntityRef{}, false, errors.Wrapf(err, "could not resolve %s %q", resolver.typeName, mention)
	}
	if !found {
		return EntityRef{}, false, nil
	}

	if ref.Type == "" {
		ref.Type = resolver.typeName
	}
	if ref.ID == "" || !s.IsA(ref.Type, resolver.typeName) {
		return EntityRef{}, false, errors.Errorf("the resolver of type %q returned an invalid entity %q of type %q for %q", resolver.typeName, ref.ID, ref.Type, mention)
	}

	return ref, true, nil
}

// Resolve returns the entity of the given type a text designates.
//
// The resolver of the type is asked first, then those of its subtypes in
// declaration order: a mention of a Software may turn out to be a Database. A
// text none of them knows designates a new entity identified by its Slug,
// unless the type is closed.
func (s *Schema) Resolve(ctx context.Context, typeName, mention string) (EntityRef, error) {
	def, exists := s.types[typeName]
	if !exists {
		return EntityRef{}, errors.Wrapf(ErrUnknownEntity, "unknown type %q", typeName)
	}

	mention = strings.Join(strings.Fields(mention), " ")

	for _, resolver := range s.resolvers(typeName) {
		if ref, found, err := s.ask(ctx, resolver, mention); err != nil || found {
			return ref, err
		}
	}

	if def.Closed {
		return EntityRef{}, errors.Wrapf(ErrUnknownEntity, "%s %q", typeName, mention)
	}

	id := Slug(mention)
	if id == "" {
		return EntityRef{}, errors.Wrapf(ErrUnknownEntity, "%s %q", typeName, mention)
	}

	return EntityRef{Type: typeName, ID: id, Label: mention}, nil
}

// Validate reports whether the schema allows a fact.
func (s *Schema) Validate(fact Fact) error {
	relation, exists := s.relations[fact.Relation]
	if !exists {
		return errors.Wrapf(ErrInvalidFact, "unknown relation %q", fact.Relation)
	}

	if err := s.validateRef(fact.Subject, relation.From); err != nil {
		return errors.Wrapf(err, "subject of %q", fact.Relation)
	}

	if fact.Object == nil {
		return errors.Wrapf(ErrInvalidFact, "relation %q has no object", fact.Relation)
	}
	if kind := fact.Object.Kind(); kind != relation.Kind {
		return errors.Wrapf(ErrInvalidFact, "object of %q: expected a value of kind %s, got %s", fact.Relation, relation.Kind, kind)
	}

	switch object := fact.Object.(type) {
	case EntityRef:
		if err := s.validateRef(object, relation.To); err != nil {
			return errors.Wrapf(err, "object of %q", fact.Relation)
		}
	case Number:
		if math.IsNaN(float64(object)) || math.IsInf(float64(object), 0) {
			return errors.Wrapf(ErrInvalidFact, "object of %q: %v is not a number", fact.Relation, object)
		}
	case Date:
		if object.IsZero() {
			return errors.Wrapf(ErrInvalidFact, "object of %q: unknown date", fact.Relation)
		}
	}

	if err := fact.Valid.Validate(); err != nil {
		return errors.Wrapf(err, "relation %q", fact.Relation)
	}

	if fact.Evidence.Source == nil {
		return errors.Wrapf(ErrInvalidFact, "relation %q has no source", fact.Relation)
	}

	return nil
}

// maxIDLength bounds the identifiers of the entities, which the stores index. A
// longer one is a paragraph rather than a name.
const maxIDLength = 512

func (s *Schema) validateRef(ref EntityRef, typeName string) error {
	if !s.IsA(ref.Type, typeName) {
		return errors.Wrapf(ErrInvalidFact, "expected an entity of type %q, got %q", typeName, ref.Type)
	}
	if ref.ID == "" {
		return errors.Wrapf(ErrInvalidFact, "entity of type %q without identifier", ref.Type)
	}
	if len(ref.ID) > maxIDLength {
		return errors.Wrapf(ErrInvalidFact, "entity of type %q with an identifier of %d bytes (at most %d)", ref.Type, len(ref.ID), maxIDLength)
	}
	return nil
}
