package extract_test

import (
	"context"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bornholm/amoxtli/markdown"
	"github.com/bornholm/amoxtli/ontology"
	"github.com/bornholm/amoxtli/ontology/extract"
)

// corpus is a set of documents with what an application would declare to read
// it. The corpora have nothing in common, and none needs any code of its own:
// that is what makes the package generic.
type corpus struct {
	declarations []ontology.Declaration
	rules        extract.Rules
	facts        []string
	// issues are parts of the expected messages.
	issues []string
}

var corpora = map[string]corpus{
	"projets": {
		declarations: []ontology.Declaration{
			ontology.Type("Projet"),
			ontology.Type("Organisation", ontology.WithEntities(
				ontology.Entity{ID: "osl", Label: "Office du Sel"},
			)),
			ontology.Type("Logiciel"),
			ontology.Type("BaseDeDonnees", ontology.SubtypeOf("Logiciel"), ontology.WithEntities(
				ontology.Entity{Label: "PostgreSQL", Aliases: []string{"Postgres"}},
			)),
			ontology.Relation("client", "Projet", "Organisation"),
			ontology.Relation("utilise", "Projet", "Logiciel"),
		},
		rules: extract.Rules{{
			Name:    "réalisations",
			Match:   extract.SourceGlob("realisations/**/*.md"),
			Subject: extract.Entity("Projet", extract.First(extract.Metadata("title"), extract.Heading(1))),
			Facts: []extract.FactRule{
				{Relation: "client", Values: extract.Metadata("partenaires")},
				{Relation: "utilise", Values: extract.Split(extract.ListUnder("Technologies utilisées"), ",")},
			},
			ObservedAt: extract.Metadata("date"),
		}},
		facts: []string{
			"Projet:austral client Organisation:osl",
			"Projet:austral client Organisation:ville-de-nulle-part",
			"Projet:austral utilise Logiciel:go",
			"Projet:boreal client Organisation:osl @2021-06-02T07:00:00Z",
			"Projet:boreal utilise BaseDeDonnees:postgresql @2021-06-02T07:00:00Z",
			"Projet:boreal utilise Logiciel:go @2021-06-02T07:00:00Z",
			"Projet:boreal utilise Logiciel:html5 @2021-06-02T07:00:00Z",
			"Projet:boreal utilise Logiciel:typescript @2021-06-02T07:00:00Z",
		},
		issues: []string{"no Projet found"},
	},

	"recettes": {
		declarations: []ontology.Declaration{
			ontology.Type("Recette"),
			ontology.Type("Allergene"),
			ontology.Type("Ingredient"),
			ontology.Relation("contient", "Recette", "Ingredient"),
			ontology.Relation("allergene", "Ingredient", "Allergene"),
			ontology.Attribute("quantite", "Ingredient", ontology.KindNumber),
			ontology.Attribute("repos", "Recette", ontology.KindNumber),
			ontology.Attribute("origine", "Recette", ontology.KindText),
		},
		rules: extract.Rules{
			{
				Name:    "ingrédients",
				Each:    extract.Rows("Ingrédient"),
				Subject: extract.Entity("Recette", extract.Heading(1)),
				Facts:   []extract.FactRule{{Relation: "contient", Values: extract.Field("Ingrédient")}},
			},
			{
				Name:    "détail",
				Each:    extract.Rows("Ingrédient"),
				Subject: extract.Entity("Ingredient", extract.Field("Ingrédient")),
				Facts: []extract.FactRule{
					{Relation: "allergene", Values: extract.Field("allergène")},
					{Relation: "quantite", Values: extract.Field("Quantité")},
				},
			},
			{
				Name:    "préparation",
				Each:    extract.Matches(`(?i)reposer (?P<minutes>\d+) minutes`),
				Subject: extract.Entity("Recette", extract.Heading(1)),
				Facts: []extract.FactRule{
					{Relation: "repos", Values: extract.Field("minutes")},
					{Relation: "origine", Values: extract.Const("famille")},
				},
			},
		},
		facts: []string{
			"Ingredient:farine allergene Allergene:gluten",
			"Ingredient:farine quantite 250",
			"Ingredient:lait allergene Allergene:lait",
			"Ingredient:œufs allergene Allergene:œuf",
			"Ingredient:œufs quantite 4",
			"Recette:crepes contient Ingredient:farine",
			"Recette:crepes contient Ingredient:lait",
			"Recette:crepes contient Ingredient:sel",
			"Recette:crepes contient Ingredient:œufs",
			"Recette:crepes origine famille",
			"Recette:crepes repos 30",
		},
		issues: []string{`"un bol" is not a number`},
	},

	"contrats": {
		declarations: []ontology.Declaration{
			ontology.Type("Contrat"),
			ontology.Type("Partie"),
			ontology.Relation("lie", "Contrat", "Partie"),
			ontology.Attribute("prend_effet", "Contrat", ontology.KindDate),
			ontology.Attribute("type", "Contrat", ontology.KindText),
		},
		rules: extract.Rules{
			{
				Name:    "parties",
				Each:    extract.Matches(`(?:la société|Mme|M\.) (?P<partie>\p{Lu}[\p{L} ]+?) \(`),
				Subject: extract.Entity("Contrat", extract.Heading(1)),
				Facts:   []extract.FactRule{{Relation: "lie", Values: extract.Field("partie")}},
			},
			{
				Name:    "effet",
				Each:    extract.Matches(`prend effet le (?P<debut>[\d/]+)(?: et expire le (?P<fin>[\d/]+))?`),
				Subject: extract.Entity("Contrat", extract.Heading(1)),
				Facts: []extract.FactRule{
					{Relation: "prend_effet", Values: extract.Field("debut")},
					{Relation: "type", Values: extract.SourcePath(`([^/]+)\.md$`), From: extract.Field("debut"), To: extract.Field("fin")},
				},
				DateLayouts: []string{"02/01/2006"},
			},
		},
		facts: []string{
			"Contrat:bail-n-42 lie Partie:ada-byron",
			"Contrat:bail-n-42 lie Partie:alpha-immobilier",
			"Contrat:bail-n-42 prend_effet 2020-03-01",
			"Contrat:bail-n-42 type bail [2020-03-01, 2029-02-28]",
			"Contrat:maintenance-n-7 lie Partie:alpha-immobilier",
			"Contrat:maintenance-n-7 lie Partie:beta-services",
			"Contrat:maintenance-n-7 prend_effet 2021-06-15",
			"Contrat:maintenance-n-7 type maintenance [2021-06-15, ?]",
		},
	},

	"evolution": {
		declarations: []ontology.Declaration{
			ontology.Type("Projet"),
			ontology.Type("Personne"),
			ontology.Type("Logiciel"),
			ontology.Relation("responsable", "Projet", "Personne", ontology.SingleValued()),
			ontology.Relation("utilise", "Projet", "Logiciel"),
		},
		rules: extract.Rules{
			{
				Name:    "responsables",
				Each:    extract.Rows("Projet", "Responsable"),
				Subject: extract.Entity("Projet", extract.Field("Projet")),
				Facts: []extract.FactRule{{
					Relation: "responsable", Values: extract.Field("Responsable"),
					From: extract.Field("Début"), To: extract.Field("Fin"), OngoingTexts: []string{"En cours"},
				}},
				ObservedAt: extract.Metadata("date"),
			},
			{
				Name:       "adoption",
				Each:       extract.Matches(`(?P<projet>\p{Lu}\p{L}+) utilise (?P<logiciel>\p{L}+)`),
				Subject:    extract.Entity("Projet", extract.Field("projet")),
				Facts:      []extract.FactRule{{Relation: "utilise", Values: extract.Field("logiciel"), Ongoing: true}},
				ObservedAt: extract.Metadata("date"),
			},
			{
				Name:       "abandon",
				Each:       extract.Matches(`(?P<projet>\p{Lu}\p{L}+) n['’]utilise plus (?P<logiciel>\p{L}+) depuis (?P<fin>[\d-]+)`),
				Subject:    extract.Entity("Projet", extract.Field("projet")),
				Facts:      []extract.FactRule{{Relation: "utilise", Values: extract.Field("logiciel"), To: extract.Field("fin")}},
				ObservedAt: extract.Metadata("date"),
			},
		},
		facts: []string{
			"Projet:austral responsable Personne:grace [?, 2018-06] @2019-05-10",
			"Projet:boreal responsable Personne:ada [2017, ...] @2019-05-10",
			"Projet:boreal responsable Personne:linus [2021-09, ...] @2022-03-01",
			"Projet:boreal utilise Logiciel:oracle [?, ...] @2019-05-10",
			"Projet:boreal utilise Logiciel:oracle [?, 2020] @2022-03-01",
			"Projet:boreal utilise Logiciel:postgresql [?, ...] @2022-03-01",
		},
		issues: []string{`"hier"`},
	},
}

// readCorpus extracts the facts and issues of every document of a corpus.
func readCorpus(t *testing.T, name string) (*ontology.Schema, []ontology.Fact, []ontology.Issue) {
	t.Helper()

	corpus := corpora[name]

	schema, err := ontology.NewSchema(corpus.declarations...)
	if err != nil {
		t.Fatalf("unexpected error: %+v", err)
	}

	var facts []ontology.Fact
	var issues []ontology.Issue

	root := filepath.Join("testdata", name)
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}

		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}

		doc, err := markdown.Parse(content)
		if err != nil {
			return err
		}
		doc.SetSource(&url.URL{Scheme: "file", Path: "/corpus/" + filepath.ToSlash(strings.TrimPrefix(path, root+string(filepath.Separator)))})

		extraction, err := ontology.Extract(context.Background(), schema, doc, corpus.rules)
		if err != nil {
			return err
		}

		facts = append(facts, extraction.Facts...)
		issues = append(issues, extraction.Issues...)

		return nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %+v", err)
	}

	return schema, facts, issues
}

func describe(fact ontology.Fact) string {
	identify := func(value ontology.Value) string {
		if ref, ok := value.(ontology.EntityRef); ok {
			return ref.Type + ":" + ref.ID
		}
		return value.String()
	}

	text := fmt.Sprintf("%s %s %s", identify(fact.Subject), fact.Relation, identify(fact.Object))

	if !fact.Valid.IsZero() {
		from, to := fact.Valid.From.String(), fact.Valid.To.String()
		if from == "" {
			from = "?"
		}
		if fact.Valid.Ongoing {
			to = "..."
		} else if to == "" {
			to = "?"
		}
		text += fmt.Sprintf(" [%s, %s]", from, to)
	}

	if !fact.ObservedAt.IsZero() {
		text += " @" + fact.ObservedAt.String()
	}

	return text
}

func TestCorpora(t *testing.T) {
	for name, corpus := range corpora {
		t.Run(name, func(t *testing.T) {
			_, facts, issues := readCorpus(t, name)

			var got []string
			for _, fact := range facts {
				got = append(got, describe(fact))
			}
			slices.Sort(got)

			if !slices.Equal(got, corpus.facts) {
				t.Errorf("expected:\n  %s\ngot:\n  %s", strings.Join(corpus.facts, "\n  "), strings.Join(got, "\n  "))
			}

			if len(issues) != len(corpus.issues) {
				t.Fatalf("expected %d issues, got %v", len(corpus.issues), issues)
			}
			for i, want := range corpus.issues {
				if !strings.Contains(issues[i].Err.Error(), want) {
					t.Errorf("expected an issue about %s, got %v", want, issues[i].Err)
				}
			}
		})
	}
}

// TestEvolution asks the corpus whose facts change what held at a given time.
func TestEvolution(t *testing.T) {
	schema, facts, _ := readCorpus(t, "evolution")
	timeline := schema.Timeline(facts)

	at := func(relation, object string, date ontology.Date) ontology.Certainty {
		best := ontology.No
		for _, fact := range timeline {
			if ref, ok := fact.Object.(ontology.EntityRef); ok && fact.Subject.ID == "boreal" && fact.Relation == relation && ref.ID == object {
				best = max(best, fact.When.At(date))
			}
		}
		return best
	}

	for _, tc := range []struct {
		relation, object string
		date             ontology.Date
		want             ontology.Certainty
	}{
		{"responsable", "ada", ontology.Year(2018), ontology.Certain},
		// Replaced in September 2021, nothing tells until when Ada stayed.
		{"responsable", "ada", ontology.Year(2020), ontology.Possible},
		{"responsable", "ada", ontology.Year(2022), ontology.No},
		{"responsable", "linus", ontology.Year(2020), ontology.No},
		{"responsable", "linus", ontology.Year(2021), ontology.Certain},
		{"utilise", "oracle", ontology.Year(2019), ontology.Certain},
		{"utilise", "oracle", ontology.Year(2021), ontology.No},
		{"utilise", "postgresql", ontology.Year(2022), ontology.Certain},
		{"utilise", "postgresql", ontology.Year(2019), ontology.Possible},
	} {
		if got := at(tc.relation, tc.object, tc.date); got != tc.want {
			t.Errorf("%s %s in %s: expected %s, got %s", tc.relation, tc.object, tc.date, tc.want, got)
		}
	}
}
