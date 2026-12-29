package extract

import (
	"path"
	"strings"

	"github.com/bornholm/amoxtli/index"
	"github.com/bornholm/amoxtli/model"
	"github.com/pkg/errors"
)

// Matcher selects the documents a rule applies to.
type Matcher interface {
	Match(doc model.Document) bool
}

// SourceGlob selects documents by the path of their source. "*" and "?" stop at
// slashes, "**" stands for any number of directories.
//
// Sources are usually absolute, so the pattern may start at any directory:
// "projects/**/*.md" matches "/home/ada/corpus/projects/a/b.md". A leading
// slash makes it start at the root.
type SourceGlob string

// Match implements Matcher.
func (g SourceGlob) Match(doc model.Document) bool {
	source := doc.Source()
	if source == nil {
		return false
	}

	target := source.Path
	if target == "" {
		// A source without hierarchy, such as "urn:isbn:0451450523".
		target = source.Opaque
	}

	pattern, anchored := strings.CutPrefix(string(g), "/")
	segments := strings.Split(strings.TrimPrefix(target, "/"), "/")

	if anchored {
		return matchSegments(strings.Split(pattern, "/"), segments)
	}

	return matchSegments(append([]string{"**"}, strings.Split(pattern, "/")...), segments)
}

// Validate implements Validator.
func (g SourceGlob) Validate() error {
	if strings.Trim(string(g), "/") == "" {
		return errors.New("empty source pattern")
	}
	for segment := range strings.SplitSeq(string(g), "/") {
		if _, err := path.Match(segment, ""); err != nil {
			return errors.Wrapf(err, "source pattern %q", string(g))
		}
	}
	return nil
}

// matchSegments matches path segments against a pattern. reachable[i] tells
// whether the pattern read so far may cover the first i segments, which keeps
// the cost proportional to both lengths whatever the number of "**".
func matchSegments(pattern, segments []string) bool {
	reachable := make([]bool, len(segments)+1)
	reachable[0] = true

	for _, p := range pattern {
		next := make([]bool, len(segments)+1)

		if p == "**" {
			covered := false
			for i, r := range reachable {
				covered = covered || r
				next[i] = covered
			}
		} else {
			for i, segment := range segments {
				if reachable[i] {
					// The pattern was checked by Validate.
					next[i+1], _ = path.Match(p, segment)
				}
			}
		}

		reachable = next
	}

	return reachable[len(segments)]
}

// AllMatcher selects the documents that all its matchers do.
type AllMatcher struct {
	Matchers []Matcher
}

// All selects the documents that all the matchers do.
func All(matchers ...Matcher) AllMatcher {
	return AllMatcher{Matchers: matchers}
}

// Match implements Matcher.
func (m AllMatcher) Match(doc model.Document) bool {
	for _, matcher := range m.Matchers {
		if !matcher.Match(doc) {
			return false
		}
	}
	return true
}

// Validate implements Validator.
func (m AllMatcher) Validate() error {
	for _, matcher := range m.Matchers {
		if matcher == nil {
			return errors.New("all: nil matcher")
		}
		if err := validatePart(matcher); err != nil {
			return errors.Wrap(err, "all")
		}
	}
	return nil
}

// MetadataMatcher selects documents by their metadata.
type MetadataMatcher struct {
	Filter index.Filter
}

// Where selects the documents whose metadata satisfy every condition.
func Where(conditions ...index.Condition) MetadataMatcher {
	return MetadataMatcher{Filter: conditions}
}

// Match implements Matcher.
func (m MetadataMatcher) Match(doc model.Document) bool {
	return m.Filter.Matches(model.Metadata(doc))
}

// Validate implements Validator.
func (m MetadataMatcher) Validate() error {
	return errors.WithStack(m.Filter.Validate())
}
