package query

import (
	"time"

	"github.com/bornholm/amoxtli/ontology"
)

// Rendered is a result to be serialized in JSON.
type Rendered struct {
	Columns []string      `json:"columns"`
	Rows    []RenderedRow `json:"rows"`
	// Total is the number of rows without the limit of the query.
	Total int `json:"total"`
}

// RenderedRow is a row of a Rendered result.
type RenderedRow struct {
	// Values are texts, numbers, booleans or RenderedEntity, nil when unknown.
	Values    []any              `json:"values"`
	Certainty string             `json:"certainty"`
	Evidence  []RenderedEvidence `json:"evidence"`
	// OmittedEvidence is the number of passages left out.
	OmittedEvidence int `json:"omitted_evidence,omitempty"`
}

// RenderedEntity is an entity of a Rendered result.
type RenderedEntity struct {
	Type  string `json:"type"`
	ID    string `json:"id"`
	Label string `json:"label"`
}

// RenderedEvidence tells where a row is stated. The section is empty when it
// comes from the metadata of the document.
type RenderedEvidence struct {
	Source  string `json:"source"`
	Section string `json:"section,omitempty"`
}

// Render prepares a result for JSON, with at most maxEvidence passages for each
// row, or all of them when it is 0.
func Render(result *Result, maxEvidence int) *Rendered {
	rendered := &Rendered{Columns: result.Columns, Rows: make([]RenderedRow, len(result.Rows)), Total: result.Total}

	for i, r := range result.Rows {
		out := RenderedRow{Values: make([]any, len(r.Values)), Certainty: r.Certainty.String()}

		for j, value := range r.Values {
			out.Values[j] = renderValue(value)
		}

		out.Evidence, out.OmittedEvidence = renderEvidence(r.Evidence, maxEvidence)

		rendered.Rows[i] = out
	}

	return rendered
}

func renderValue(value ontology.Value) any {
	switch value := value.(type) {
	case nil:
		return nil
	case ontology.EntityRef:
		return renderEntity(value)
	case ontology.Number:
		return float64(value)
	case ontology.Bool:
		return bool(value)
	default:
		return value.String()
	}
}

func renderEvidence(evidences []ontology.Evidence, limit int) (rendered []RenderedEvidence, omitted int) {
	rendered = []RenderedEvidence{}
	seen := map[RenderedEvidence]bool{}
	for _, e := range evidences {
		evidence := RenderedEvidence{Source: e.Source.String(), Section: string(e.Section)}
		if seen[evidence] {
			continue
		}
		seen[evidence] = true
		if limit > 0 && len(rendered) == limit {
			omitted++
			continue
		}
		rendered = append(rendered, evidence)
	}
	return rendered, omitted
}

// RenderedAbout is an entity named by a text, with its facts, to be serialized
// in JSON.
type RenderedAbout struct {
	Entity RenderedEntity `json:"entity"`
	// Mention is how the text names the entity.
	Mention string         `json:"mention"`
	Facts   []RenderedFact `json:"facts"`
	// Total is the number of facts without the limit.
	Total int `json:"total"`
}

// RenderedFact is a fact to be serialized in JSON. Dates are empty when unknown.
type RenderedFact struct {
	Subject  RenderedEntity `json:"subject"`
	Relation string         `json:"relation"`
	// Object is rendered like the values of a RenderedRow.
	Object any `json:"object"`
	// From, To and Ongoing are what the documents state.
	From    string `json:"from,omitempty"`
	To      string `json:"to,omitempty"`
	Ongoing bool   `json:"ongoing,omitempty"`
	// EndedBy is the day by which the fact had ended according to the other
	// facts, when no document states its end.
	EndedBy string `json:"ended_by,omitempty"`
	// Observed is the date of the most recent document stating the fact.
	Observed        string             `json:"observed,omitempty"`
	Evidence        []RenderedEvidence `json:"evidence"`
	OmittedEvidence int                `json:"omitted_evidence,omitempty"`
}

// RenderAbout prepares the facts of ontology.About for JSON, with at most
// maxEvidence passages for each of them, or all of them when it is 0.
func RenderAbout(about []ontology.EntityFacts, maxEvidence int) []RenderedAbout {
	rendered := make([]RenderedAbout, len(about))

	for i, e := range about {
		rendered[i] = RenderedAbout{
			Entity:  renderEntity(e.Entity),
			Mention: e.Mention,
			Facts:   make([]RenderedFact, len(e.Facts)),
			Total:   e.Total,
		}

		for j, fact := range e.Facts {
			out := RenderedFact{
				Subject:  renderEntity(fact.Subject),
				Relation: fact.Relation,
				Object:   renderValue(fact.Object),
				From:     fact.Valid.From.String(),
				To:       fact.Valid.To.String(),
				Ongoing:  fact.Valid.Ongoing,
				Observed: fact.ObservedAt.String(),
			}
			// An unknown end is billions of years away.
			if _, end := fact.When.End(); out.To == "" && end.Year() < 10_000 {
				out.EndedBy = end.Format(time.DateOnly)
			}
			out.Evidence, out.OmittedEvidence = renderEvidence(fact.Evidences, maxEvidence)
			rendered[i].Facts[j] = out
		}
	}

	return rendered
}

func renderEntity(ref ontology.EntityRef) RenderedEntity {
	return RenderedEntity{Type: ref.Type, ID: ref.ID, Label: ref.String()}
}
