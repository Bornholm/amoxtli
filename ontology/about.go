package ontology

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"unicode"

	"github.com/pkg/errors"
)

const (
	// maxMentionWords bounds the words of a name looked for in a text.
	maxMentionWords = 10
	// maxTextWords bounds the words read in a text: it is a question, and a
	// document pasted in place of it would name everything.
	maxTextWords = 100
	// maxListed bounds the identifiers of a selection, which stores turn into
	// as many parameters.
	maxListed = 500
)

// EntityFacts is an entity named by a text, with what is known of it.
type EntityFacts struct {
	Entity EntityRef
	// Mention is how the text names it.
	Mention string
	// Facts have the entity as subject or as object. Those leading to another
	// entity named by the text come first, then the most recent ones.
	Facts []EntityFact
	// Total is the number of facts before the limit.
	Total int
}

// EntityFact is a fact with every passage stating it.
type EntityFact struct {
	DatedFact
	// Evidences holds that of the fact first.
	Evidences []Evidence
}

// AboutOptions configures About.
type AboutOptions struct {
	// Limit bounds the facts of each entity; 0 means no limit.
	Limit int
	// IsCommon tells the words too common to name an entity, given in lower
	// case. A name made of nothing else is only recognized when it is written
	// exactly like the label of the entity, capitals included: "IT" is a
	// department where "it" is a pronoun.
	IsCommon func(word string) bool
}

// About returns the facts about the entities a text names, in the order of the
// text. Those without any fact are left out.
//
// Names are compared as Slug does, and the resolvers of the schema are asked
// for each group of words of the text: aliases are recognized. The longest name
// wins where several overlap. Nothing else is understood: neither synonyms, nor
// inflections, nor what the text asks about the entities.
//
// As for a query, what the reader leaves out counts as unknown.
func About(ctx context.Context, schema *Schema, reader Reader, text string, opts AboutOptions) ([]EntityFacts, error) {
	mentions, err := schema.mentions(ctx, text, opts.IsCommon)
	if err != nil || len(mentions) == 0 {
		return nil, err
	}

	var ids []string
	for _, m := range mentions {
		ids = append(ids, m.slug)
		for _, ref := range m.resolved {
			ids = append(ids, ref.ID)
		}
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)

	bySubject, err := listFacts(ctx, reader, ids, func(s *Selection, ids []string) { s.Subjects = ids })
	if err != nil {
		return nil, err
	}
	byObject, err := listFacts(ctx, reader, ids, func(s *Selection, ids []string) { s.Objects = ids })
	if err != nil {
		return nil, err
	}

	named := namedEntities(mentions, bySubject, byObject)
	if len(named) == 0 {
		return nil, nil
	}

	// The facts of each entity, by its identity.
	stated := make(map[string][]Fact, len(named))
	for _, e := range named {
		stated[e.Entity.identity()] = nil
	}
	collect := func(ref EntityRef, fact Fact) {
		if facts, exists := stated[ref.identity()]; exists {
			stated[ref.identity()] = append(facts, fact)
		}
	}

	// In a single-valued relation, the other objects of a subject date the fact:
	// those of the subjects are needed whole.
	var subjects []string
	isDated := func(fact Fact) bool {
		return schema.relations[fact.Relation] != nil && schema.relations[fact.Relation].SingleValued
	}

	for _, fact := range bySubject {
		collect(fact.Subject, fact)
	}
	for _, fact := range byObject {
		object, _ := fact.Object.(EntityRef)
		if _, exists := stated[object.identity()]; !exists || object.Is(fact.Subject) {
			continue
		}
		if isDated(fact) {
			subjects = append(subjects, fact.Subject.ID)
			continue
		}
		collect(object, fact)
	}

	if len(subjects) > 0 {
		var relations []string
		for _, name := range schema.relationNames {
			if schema.relations[name].SingleValued {
				relations = append(relations, name)
			}
		}
		slices.Sort(subjects)

		facts, err := listFacts(ctx, reader, slices.Compact(subjects), func(s *Selection, ids []string) {
			s.Relations, s.Subjects = relations, ids
		})
		if err != nil {
			return nil, err
		}

		// Every named object of a subject needs the facts of the others.
		objects := map[string][]EntityRef{}
		group := func(fact Fact) string { return fact.Relation + "\x00" + fact.Subject.identity() }
		for _, fact := range facts {
			object, ok := fact.Object.(EntityRef)
			if _, exists := stated[valueIdentity(object, ok)]; exists && !object.Is(fact.Subject) && !slices.ContainsFunc(objects[group(fact)], object.Is) {
				objects[group(fact)] = append(objects[group(fact)], object)
			}
		}
		for _, fact := range facts {
			for _, object := range objects[group(fact)] {
				if !object.Is(fact.Subject) {
					collect(object, fact)
				}
			}
		}
	}

	for i := range named {
		named[i].Facts = merge(named[i].Entity, schema.Timeline(stated[named[i].Entity.identity()]))
	}
	rank(named)

	for i := range named {
		named[i].Total = len(named[i].Facts)
		if opts.Limit > 0 && named[i].Total > opts.Limit {
			named[i].Facts = named[i].Facts[:opts.Limit]
		}
	}

	return named, nil
}

func valueIdentity(ref EntityRef, ok bool) string {
	if !ok {
		return ""
	}
	return ref.identity()
}

// listFacts reads the facts of many entities, none twice.
func listFacts(ctx context.Context, reader Reader, ids []string, set func(s *Selection, ids []string)) ([]Fact, error) {
	var all []Fact
	for batch := range slices.Chunk(ids, maxListed) {
		var selection Selection
		set(&selection, batch)
		facts, err := reader.ListFacts(ctx, selection)
		if err != nil {
			return nil, errors.WithStack(err)
		}
		all = append(all, facts...)
	}
	return all, nil
}

// mention is a group of words that may name an entity.
type mention struct {
	text, slug string
	// first and last are the positions of its words.
	first, last int
	// common mentions must be written like the label of the entity.
	common bool
	// resolved holds the entities the resolvers know under that name.
	resolved []EntityRef
}

// mentions returns the groups of words of a text that may name an entity, the
// longest first.
func (s *Schema) mentions(ctx context.Context, text string, isCommon func(word string) bool) ([]mention, error) {
	type word struct {
		start, end int
		common     bool
	}

	var words []word
	add := func(start, end int) {
		w := strings.ToLower(text[start:end])
		words = append(words, word{start: start, end: end, common: !strings.ContainsFunc(w, unicode.IsLetter) || isCommon != nil && isCommon(w)})
	}

	// The words are those Slug keeps.
	start := -1
	for i, r := range text {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.Is(unicode.M, r) || r == '+' || r == '#' {
			if start < 0 {
				start = i
			}
			continue
		}
		if start >= 0 {
			add(start, i)
			start = -1
		}
		if len(words) == maxTextWords {
			break
		}
	}
	if start >= 0 {
		add(start, len(text))
	}

	var mentions []mention
	for size := min(maxMentionWords, len(words)); size > 0; size-- {
		for first := range len(words) - size + 1 {
			group := words[first : first+size]
			m := mention{
				text:  strings.Join(strings.Fields(text[group[0].start:group[size-1].end]), " "),
				first: first, last: first + size - 1,
				common: !slices.ContainsFunc(group, func(w word) bool { return !w.common }),
			}
			if m.slug = Slug(m.text); m.slug == "" {
				continue
			}
			// Most words of a question: no need to ask the resolvers for them.
			if m.common && strings.ToLower(m.text) == m.text {
				continue
			}

			for _, name := range s.typeNames {
				resolver := s.types[name].resolver
				if resolver == nil {
					continue
				}
				if err := ctx.Err(); err != nil {
					return nil, errors.WithStack(err)
				}
				ref, found, err := s.ask(ctx, typedResolver{resolver, name}, m.text)
				if err != nil {
					return nil, err
				}
				if found {
					m.resolved = append(m.resolved, ref)
				}
			}

			mentions = append(mentions, m)
		}
	}

	return mentions, nil
}

// names reports whether the mention designates an entity.
func (m mention) names(ref EntityRef) bool {
	if m.common && ref.Label != m.text {
		return false
	}
	return slices.ContainsFunc(m.resolved, ref.Is) || Slug(ref.Label) == m.slug
}

// namedEntities returns the entities of some facts that mentions designate, in
// the order of the text. A name may designate several, of different types.
func namedEntities(mentions []mention, facts ...[]Fact) []EntityFacts {
	// The labels of an entity vary, any of them may be the one mentioned.
	entities := map[string][]EntityRef{}
	add := func(ref EntityRef) {
		if known := entities[ref.ID]; !slices.Contains(known, ref) {
			entities[ref.ID] = append(known, ref)
		}
	}
	for _, list := range facts {
		for _, fact := range list {
			add(fact.Subject)
			if ref, ok := fact.Object.(EntityRef); ok {
				add(ref)
			}
		}
	}

	type position struct {
		EntityFacts
		first int
	}

	var named []position
	taken := map[int]bool{}

	for _, m := range mentions {
		free := true
		for i := m.first; i <= m.last; i++ {
			free = free && !taken[i]
		}
		if !free {
			continue
		}

		ids := []string{m.slug}
		for _, ref := range m.resolved {
			if !slices.Contains(ids, ref.ID) {
				ids = append(ids, ref.ID)
			}
		}

		for _, id := range ids {
			for _, ref := range entities[id] {
				if !m.names(ref) {
					continue
				}
				for i := m.first; i <= m.last; i++ {
					taken[i] = true
				}
				if !slices.ContainsFunc(named, func(p position) bool { return p.Entity.Is(ref) }) {
					named = append(named, position{EntityFacts{Entity: ref, Mention: m.text}, m.first})
				}
			}
		}
	}

	slices.SortStableFunc(named, func(a, b position) int { return cmp.Compare(a.first, b.first) })

	result := make([]EntityFacts, len(named))
	for i, p := range named {
		result[i] = p.EntityFacts
	}
	return result
}

// merge keeps the facts of an entity, once for each period they are stated
// with. The most recent statement is the one kept.
func merge(entity EntityRef, timeline []DatedFact) []EntityFact {
	var merged []EntityFact
	known := map[statement]int{}

	for _, fact := range timeline {
		if !fact.Subject.Is(entity) && !SameValue(fact.Object, entity) {
			continue
		}

		key := fact.statement()
		key.observed = ""

		index, exists := known[key]
		if !exists {
			known[key] = len(merged)
			merged = append(merged, EntityFact{DatedFact: fact, Evidences: []Evidence{fact.Evidence}})
			continue
		}

		kept := &merged[index]
		if fact.ObservedAt.Start().After(kept.ObservedAt.Start()) {
			kept.DatedFact = fact
			kept.Evidences = slices.Insert(kept.Evidences, 0, fact.Evidence)
		} else {
			kept.Evidences = append(kept.Evidences, fact.Evidence)
		}
	}

	return merged
}

// rank sorts the facts of each entity.
func rank(named []EntityFacts) {
	// The entities named by the text that each entity is related to.
	related := map[string]map[int]bool{}
	other := func(entity EntityRef, fact EntityFact) string {
		if !fact.Subject.Is(entity) {
			return valueKey(fact.Subject)
		}
		if ref, ok := fact.Object.(EntityRef); ok {
			return valueKey(ref)
		}
		return ""
	}
	relate := func(key string, index int) {
		if key == "" {
			return
		}
		if related[key] == nil {
			related[key] = map[int]bool{}
		}
		related[key][index] = true
	}

	for i, e := range named {
		relate(valueKey(e.Entity), i)
		for _, fact := range e.Facts {
			relate(other(e.Entity, fact), i)
		}
	}

	date := func(fact EntityFact) Date {
		for _, date := range []Date{fact.Valid.From, fact.Valid.To, fact.ObservedAt} {
			if !date.IsZero() {
				return date
			}
		}
		return Date{}
	}

	for _, e := range named {
		slices.SortStableFunc(e.Facts, func(a, b EntityFact) int {
			return cmp.Or(
				cmp.Compare(len(related[other(e.Entity, b)]), len(related[other(e.Entity, a)])),
				date(b).Start().Compare(date(a).Start()),
				cmp.Compare(slugOf(a), slugOf(b)),
			)
		})
	}
}

func slugOf(fact EntityFact) string {
	return fact.Relation + "\x00" + Slug(fact.Subject.String()) + "\x00" + valueKey(fact.Object)
}
