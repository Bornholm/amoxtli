package query

import (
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
		out := RenderedRow{Values: make([]any, len(r.Values)), Certainty: r.Certainty.String(), Evidence: []RenderedEvidence{}}

		for j, value := range r.Values {
			out.Values[j] = renderValue(value)
		}

		seen := map[RenderedEvidence]bool{}
		for _, e := range r.Evidence {
			evidence := RenderedEvidence{Source: e.Source.String(), Section: string(e.Section)}
			if seen[evidence] {
				continue
			}
			seen[evidence] = true
			if maxEvidence > 0 && len(out.Evidence) == maxEvidence {
				out.OmittedEvidence++
				continue
			}
			out.Evidence = append(out.Evidence, evidence)
		}

		rendered.Rows[i] = out
	}

	return rendered
}

func renderValue(value ontology.Value) any {
	switch value := value.(type) {
	case nil:
		return nil
	case ontology.EntityRef:
		return RenderedEntity{Type: value.Type, ID: value.ID, Label: value.String()}
	case ontology.Number:
		return float64(value)
	case ontology.Bool:
		return bool(value)
	default:
		return value.String()
	}
}
