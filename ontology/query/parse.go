package query

import (
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/bornholm/amoxtli/ontology"
	"github.com/pkg/errors"
)

// ErrSyntax is returned by Parse for a text that is not a query. Wrapped errors
// match it with errors.Is.
var ErrSyntax = errors.New("syntax error")

// Syntax describes what Parse reads, for the tools that present it.
const Syntax = `MATCH (a:Type {name: "Label or alias"})-[r:relation]->(b:Type), (b)<-[:relation|other]-(c)
WHERE condition AND condition
RETURN a, b.name, r.from AS since ORDER BY since DESC LIMIT 10

Everything but MATCH and RETURN is optional, as are the variable and the type of a node. Patterns sharing a variable are about the same entity.
Fields: a.name, a.id, a.type, and a.<relation> for any relation starting from a; r.from, r.to (period), r.observed (date of the document), type(r).
Conditions: = <> < <= > >= CONTAINS between a field and a literal (text, number, true, false, date() for today); a <> b between two nodes.
Conditions on the time a fact r holds: at(r, "2024-05"), during(r, "2019", "2021") with null for an open side, overlaps(r, s), since(r, s) for r holding at some point after s started. Dates are ISO 8601 and may be partial: "2024", "2024-05".
Not supported: OR, NOT, OPTIONAL MATCH, WITH, aggregates, variable-length relations. Rows are distinct.`

// Describe lists the types and relations of a schema as patterns, for whoever
// has to write a query.
func Describe(schema *ontology.Schema) string {
	var b strings.Builder

	b.WriteString("Types:")
	for i, def := range schema.Types() {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(" " + def.Name)
		if def.Parent != "" {
			b.WriteString(" (a " + def.Parent + ")")
		}
	}

	b.WriteString("\nRelations:\n")
	for _, relation := range schema.Relations() {
		object := relation.To
		if relation.Kind != ontology.KindEntity {
			object = string(relation.Kind)
		}
		b.WriteString("(" + relation.From + ")-[:" + relation.Name + "]->(" + object + ")")
		if relation.SingleValued {
			b.WriteString(" one at a time")
		}
		b.WriteByte('\n')
	}

	return b.String()
}

// Parse reads a query written in the subset of openCypher described by Syntax.
func Parse(text string) (Query, error) {
	tokens, err := scan(text)
	if err != nil {
		return Query{}, err
	}

	p := &parser{tokens: tokens}

	return p.query()
}

type tokenKind int

const (
	tokenEnd tokenKind = iota
	tokenName
	tokenText
	tokenNumber
	tokenSymbol
)

type token struct {
	kind tokenKind
	text string
	// position is that of the first character, from 1.
	position int
}

func (t token) String() string {
	if t.kind == tokenEnd {
		return "the end"
	}
	return strconv.Quote(t.text)
}

func syntaxError(position int, format string, args ...any) error {
	return errors.Wrapf(ErrSyntax, "character "+strconv.Itoa(position)+": "+format, args...)
}

// symbols are tried in order: the longest first.
var symbols = []string{"<>", "<=", ">=", "<-", "->", "(", ")", "[", "]", "{", "}", ":", ",", ".", "|", "-", "<", ">", "=", ";", "*"}

func scan(text string) ([]token, error) {
	var tokens []token

	position := 1
	for text != "" {
		r, _ := utf8.DecodeRuneInString(text)
		length := 0

		switch {
		case unicode.IsSpace(r):
			length = utf8.RuneLen(r)

		case r == '"' || r == '\'':
			value, read, err := scanText(text, position)
			if err != nil {
				return nil, err
			}
			tokens = append(tokens, token{tokenText, value, position})
			length = read

		case unicode.IsDigit(r):
			length = len(text) - len(strings.TrimLeftFunc(text, func(r rune) bool { return unicode.IsDigit(r) || r == '.' }))
			tokens = append(tokens, token{tokenNumber, text[:length], position})

		case unicode.IsLetter(r) || r == '_':
			length = len(text) - len(strings.TrimLeftFunc(text, func(r rune) bool {
				return unicode.IsLetter(r) || unicode.IsNumber(r) || r == '_'
			}))
			tokens = append(tokens, token{tokenName, text[:length], position})

		default:
			for _, symbol := range symbols {
				if strings.HasPrefix(text, symbol) {
					tokens = append(tokens, token{tokenSymbol, symbol, position})
					length = len(symbol)
					break
				}
			}
			if length == 0 {
				return nil, syntaxError(position, "unexpected %q", r)
			}
		}

		position += utf8.RuneCountInString(text[:length])
		text = text[length:]
	}

	return append(tokens, token{kind: tokenEnd, position: position}), nil
}

// scanText reads a quoted text, a backslash keeping the character after it.
func scanText(text string, position int) (value string, length int, err error) {
	quote := rune(text[0])

	var b strings.Builder
	escaped := false

	for i, r := range text[1:] {
		switch {
		case escaped:
			b.WriteRune(r)
			escaped = false
		case r == '\\':
			escaped = true
		case r == quote:
			return b.String(), i + 2, nil
		default:
			b.WriteRune(r)
		}
	}

	return "", 0, syntaxError(position, "unterminated text")
}

type parser struct {
	tokens []token
	parsed Query
	// anonymous counts the nodes named to hold a condition.
	anonymous int
}

func (p *parser) peek() token { return p.tokens[0] }

func (p *parser) take() token {
	t := p.tokens[0]
	if t.kind != tokenEnd {
		p.tokens = p.tokens[1:]
	}
	return t
}

func (p *parser) isSymbol(symbol string) bool {
	t := p.peek()
	return t.kind == tokenSymbol && t.text == symbol
}

func (p *parser) acceptSymbol(symbol string) bool {
	if !p.isSymbol(symbol) {
		return false
	}
	p.take()
	return true
}

func (p *parser) expectSymbol(symbol string) error {
	if t := p.peek(); !p.acceptSymbol(symbol) {
		return syntaxError(t.position, "expected %q, got %s", symbol, t)
	}
	return nil
}

func (p *parser) isKeyword(keyword string) bool {
	t := p.peek()
	return t.kind == tokenName && strings.EqualFold(t.text, keyword)
}

func (p *parser) acceptKeyword(keyword string) bool {
	if !p.isKeyword(keyword) {
		return false
	}
	p.take()
	return true
}

func (p *parser) expectKeyword(keyword string) error {
	if t := p.peek(); !p.acceptKeyword(keyword) {
		return syntaxError(t.position, "expected %s, got %s", keyword, t)
	}
	return nil
}

func (p *parser) name(what string) (string, error) {
	t := p.take()
	if t.kind != tokenName {
		return "", syntaxError(t.position, "expected %s, got %s", what, t)
	}
	return t.text, nil
}

func (p *parser) query() (Query, error) {
	if err := p.expectKeyword("MATCH"); err != nil {
		return Query{}, err
	}
	for {
		if err := p.path(); err != nil {
			return Query{}, err
		}
		if !p.acceptSymbol(",") && !p.acceptKeyword("MATCH") {
			break
		}
	}

	if p.acceptKeyword("WHERE") {
		for {
			if err := p.condition(); err != nil {
				return Query{}, err
			}
			if !p.acceptKeyword("AND") {
				break
			}
		}
	}

	if err := p.expectKeyword("RETURN"); err != nil {
		return Query{}, err
	}
	p.acceptKeyword("DISTINCT")
	for {
		field, err := p.returned()
		if err != nil {
			return Query{}, err
		}
		column := Column{Field: field}
		if p.acceptKeyword("AS") {
			if column.Alias, err = p.name("an alias"); err != nil {
				return Query{}, err
			}
		}
		p.parsed.Return = append(p.parsed.Return, column)
		if !p.acceptSymbol(",") {
			break
		}
	}

	if p.acceptKeyword("ORDER") {
		if err := p.expectKeyword("BY"); err != nil {
			return Query{}, err
		}
		for {
			field, err := p.returned()
			if err != nil {
				return Query{}, err
			}
			order := Order{Field: field}
			if p.acceptKeyword("DESC") {
				order.Desc = true
			} else {
				p.acceptKeyword("ASC")
			}
			p.parsed.OrderBy = append(p.parsed.OrderBy, order)
			if !p.acceptSymbol(",") {
				break
			}
		}
	}

	if p.acceptKeyword("LIMIT") {
		t := p.take()
		limit, err := strconv.Atoi(t.text)
		if t.kind != tokenNumber || err != nil || limit < 1 {
			return Query{}, syntaxError(t.position, "expected a positive number, got %s", t)
		}
		p.parsed.Limit = limit
	}

	p.acceptSymbol(";")
	if t := p.peek(); t.kind != tokenEnd {
		return Query{}, syntaxError(t.position, "unexpected %s", t)
	}

	return p.parsed, nil
}

// path reads (a)-[r:x]->(b)<-[:y]-(c).
func (p *parser) path() error {
	left, err := p.node()
	if err != nil {
		return err
	}

	start := p.peek()
	count := 0

	for p.isSymbol("-") || p.isSymbol("<-") {
		reversed := p.take().text == "<-"

		pattern := Pattern{}
		if err := p.relation(&pattern); err != nil {
			return err
		}

		if reversed {
			err = p.expectSymbol("-")
		} else if t := p.peek(); !p.acceptSymbol("->") {
			err = syntaxError(t.position, "expected \"->\", got %s: a relation has a direction", t)
		}
		if err != nil {
			return err
		}

		right, err := p.node()
		if err != nil {
			return err
		}
		// A node between two relations is the same one in both.
		if right.Var == "" && (p.isSymbol("-") || p.isSymbol("<-")) {
			right.Var = p.anonymousVar()
		}

		pattern.Subject, pattern.Object = left, right
		if reversed {
			pattern.Subject, pattern.Object = right, left
		}
		p.parsed.Match = append(p.parsed.Match, pattern)

		left = right
		count++
	}

	if count == 0 {
		return syntaxError(start.position, "expected a relation such as -[:relation]->, got %s", start)
	}

	return nil
}

func (p *parser) anonymousVar() string {
	p.anonymous++
	// No query can hold this name.
	return "@" + strconv.Itoa(p.anonymous)
}

func (p *parser) relation(pattern *Pattern) error {
	if !p.acceptSymbol("[") {
		return nil
	}

	if p.peek().kind == tokenName {
		pattern.Fact = p.take().text
	}

	if p.acceptSymbol(":") {
		for {
			name, err := p.name("a relation")
			if err != nil {
				return err
			}
			pattern.Relations = append(pattern.Relations, name)
			if !p.acceptSymbol("|") {
				break
			}
			p.acceptSymbol(":")
		}
	}

	if t := p.peek(); p.isSymbol("*") {
		return syntaxError(t.position, "variable-length relations are not supported")
	}

	return p.expectSymbol("]")
}

func (p *parser) node() (Node, error) {
	var node Node

	if err := p.expectSymbol("("); err != nil {
		return node, err
	}

	if p.peek().kind == tokenName {
		node.Var = p.take().text
	}

	if p.acceptSymbol(":") {
		name, err := p.name("a type")
		if err != nil {
			return node, err
		}
		node.Type = name
	}

	if p.acceptSymbol("{") {
		for {
			if err := p.property(&node); err != nil {
				return node, err
			}
			if !p.acceptSymbol(",") {
				break
			}
		}
		if err := p.expectSymbol("}"); err != nil {
			return node, err
		}
	}

	return node, p.expectSymbol(")")
}

func (p *parser) property(node *Node) error {
	name, err := p.name("a property")
	if err != nil {
		return err
	}
	if err := p.expectSymbol(":"); err != nil {
		return err
	}

	position := p.peek().position
	value, err := p.literal()
	if err != nil {
		return err
	}

	if name != "name" && name != "id" {
		if node.Var == "" {
			node.Var = p.anonymousVar()
		}
		p.parsed.Where = append(p.parsed.Where, Compare{Field: Field{node.Var, name}, Op: Equal, Value: value})
		return nil
	}

	text, ok := value.(ontology.Text)
	if !ok || text == "" {
		return syntaxError(position, "expected a text for %q", name)
	}
	if name == "name" {
		node.Name = string(text)
	} else {
		node.ID = string(text)
	}

	return nil
}

func (p *parser) condition() error {
	for _, keyword := range []string{"NOT", "EXISTS"} {
		if t := p.peek(); p.isKeyword(keyword) {
			return syntaxError(t.position, "%s is not supported", keyword)
		}
	}

	t := p.peek()
	name, err := p.name("a condition")
	if err != nil {
		return err
	}

	if p.acceptSymbol("(") {
		return p.function(t, name)
	}

	field := Field{Var: name}
	if p.acceptSymbol(".") {
		if field.Name, err = p.name("a field"); err != nil {
			return err
		}
	}

	compare := Compare{Field: field}
	negative := false

	switch t := p.take(); {
	case t.kind == tokenName && strings.EqualFold(t.text, string(Contains)):
		compare.Op = Contains
	case t.kind == tokenSymbol && t.text == "<-":
		// "x <-5" compares to a negative number.
		compare.Op, negative = Less, true
	case t.kind == tokenSymbol && strings.ContainsAny(t.text, "<>=") && t.text != "->":
		compare.Op = Op(t.text)
	default:
		return syntaxError(t.position, "expected a comparison, got %s", t)
	}

	if t := p.peek(); !negative && t.kind == tokenName && !isLiteralName(t.text) {
		compare.With = p.take().text
		if p.isSymbol(".") {
			return syntaxError(t.position, "a field can only be compared to a literal")
		}
	} else {
		value, err := p.literal()
		if err != nil {
			return err
		}
		if negative {
			number, ok := value.(ontology.Number)
			if !ok {
				return syntaxError(t.position, "expected a number, got %s", t)
			}
			value = -number
		}
		compare.Value = value
	}

	p.parsed.Where = append(p.parsed.Where, compare)

	if t := p.peek(); p.isKeyword("OR") {
		return syntaxError(t.position, "OR is not supported")
	}

	return nil
}

func isLiteralName(name string) bool {
	return strings.EqualFold(name, "true") || strings.EqualFold(name, "false") || strings.EqualFold(name, "date")
}

// function reads the arguments of a condition on time.
func (p *parser) function(t token, name string) error {
	fact, err := p.name("the variable of a fact")
	if err != nil {
		return err
	}
	if err := p.expectSymbol(","); err != nil {
		return err
	}

	var condition Condition

	switch strings.ToLower(name) {
	case "at":
		date, err := p.date()
		if err != nil {
			return err
		}
		condition = During{Fact: fact, From: date, To: date}

	case "during":
		from, err := p.dateOrNull()
		if err != nil {
			return err
		}
		if err := p.expectSymbol(","); err != nil {
			return err
		}
		to, err := p.dateOrNull()
		if err != nil {
			return err
		}
		condition = During{Fact: fact, From: from, To: to}

	case "overlaps", "since":
		other, err := p.name("the variable of a fact")
		if err != nil {
			return err
		}
		condition = Overlaps{Fact: fact, Other: other}
		if strings.EqualFold(name, "since") {
			condition = Since{Fact: fact, Other: other}
		}

	default:
		return syntaxError(t.position, "unknown function %q (known: at, during, overlaps, since)", name)
	}

	p.parsed.Where = append(p.parsed.Where, condition)

	return p.expectSymbol(")")
}

func (p *parser) dateOrNull() (ontology.Date, error) {
	if p.acceptKeyword("null") {
		return ontology.Date{}, nil
	}
	return p.date()
}

func (p *parser) date() (ontology.Date, error) {
	t := p.peek()
	value, err := p.literal()
	if err != nil {
		return ontology.Date{}, err
	}

	switch value := value.(type) {
	case ontology.Date:
		return value, nil
	case ontology.Text:
		date, err := ontology.ParseDate(string(value))
		if err != nil {
			return ontology.Date{}, syntaxError(t.position, "%s", err)
		}
		return date, nil
	default:
		return ontology.Date{}, syntaxError(t.position, "expected a date such as \"2024-05\", got %s", t)
	}
}

func (p *parser) literal() (ontology.Value, error) {
	negative := p.acceptSymbol("-")

	t := p.take()

	switch {
	case t.kind == tokenNumber:
		number, err := strconv.ParseFloat(t.text, 64)
		if err != nil {
			return nil, syntaxError(t.position, "%s is not a number", t)
		}
		if negative {
			number = -number
		}
		return ontology.Number(number), nil
	case negative:
	case t.kind == tokenText:
		return ontology.Text(t.text), nil
	case t.kind == tokenName && strings.EqualFold(t.text, "true"):
		return ontology.Bool(true), nil
	case t.kind == tokenName && strings.EqualFold(t.text, "false"):
		return ontology.Bool(false), nil
	case t.kind == tokenName && strings.EqualFold(t.text, "date"):
		if err := p.expectSymbol("("); err != nil {
			return nil, err
		}
		if p.acceptSymbol(")") {
			year, month, day := time.Now().Date()
			return ontology.Day(year, month, day), nil
		}
		date, err := p.date()
		if err != nil {
			return nil, err
		}
		return date, p.expectSymbol(")")
	}

	return nil, syntaxError(t.position, "expected a literal, got %s", t)
}

// returned reads a field, or type(r).
func (p *parser) returned() (Field, error) {
	t := p.peek()
	name, err := p.name("a variable")
	if err != nil {
		return Field{}, err
	}

	if p.acceptSymbol("(") {
		if !strings.EqualFold(name, "type") {
			return Field{}, syntaxError(t.position, "function %q is not supported (known: type); the number of rows is always given", name)
		}
		fact, err := p.name("the variable of a fact")
		if err != nil {
			return Field{}, err
		}
		return Field{Var: fact, Name: "relation"}, p.expectSymbol(")")
	}

	field := Field{Var: name}
	if p.acceptSymbol(".") {
		if field.Name, err = p.name("a field"); err != nil {
			return Field{}, err
		}
	}

	return field, nil
}
