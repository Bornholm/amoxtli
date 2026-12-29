package cli

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/bornholm/amoxtli"
	"github.com/bornholm/amoxtli/index/filterexpr"
	"github.com/bornholm/amoxtli/internal/cli/runtime"
	"github.com/bornholm/amoxtli/ontology"
	"github.com/bornholm/amoxtli/ontology/query"
	"github.com/bornholm/amoxtli/ontology/suggest"
	"github.com/bornholm/amoxtli/ontology/yamlconfig"
	"github.com/pkg/errors"
	"github.com/spf13/cobra"
)

func newFactsCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "facts",
		Short: "Query the facts extracted from the documents",
		Long:  "Queries the facts that the rules of the ontology read in the documents\n(ontology.path in config.yaml, see docs/ontology.md).",
	}

	cmd.AddCommand(
		newFactsQueryCommand(opts),
		newFactsSchemaCommand(opts),
		newFactsEntitiesCommand(opts),
		newFactsRebuildCommand(opts),
		newFactsSuggestCommand(opts),
	)

	return cmd
}

// withFacts runs fn on a workspace that must have an ontology.
func withFacts(opts *rootOptions, cmd *cobra.Command, fn func(rt *runtime.Runtime) error) error {
	return withRuntime(opts, cmd, func(rt *runtime.Runtime) error {
		if rt.Codex.Ontology() == nil {
			return errors.New("no ontology: set ontology.path in config.yaml")
		}
		return fn(rt)
	})
}

// factScope holds the flags restricting the documents facts are read from.
type factScope struct {
	collections []string
	filters     []string
}

func (s *factScope) register(cmd *cobra.Command) {
	cmd.Flags().StringArrayVarP(&s.collections, "collection", "c", nil, "only read the documents of these collections (label or ID, repeatable)")
	cmd.Flags().StringArrayVar(&s.filters, "filter", nil, "only read the documents matching this metadata filter (see search, repeatable)")
}

func (s *factScope) options(cmd *cobra.Command, rt *runtime.Runtime) (amoxtli.FactOptions, error) {
	conditions, err := filterexpr.ParseFilters(s.filters)
	if err != nil {
		return amoxtli.FactOptions{}, err
	}
	collections, err := rt.ResolveCollections(cmd.Context(), s.collections, false)
	if err != nil {
		return amoxtli.FactOptions{}, err
	}
	return amoxtli.FactOptions{Collections: collections, Filter: conditions}, nil
}

func newFactsQueryCommand(opts *rootOptions) *cobra.Command {
	var scope factScope

	cmd := &cobra.Command{
		Use:   "query <query>",
		Short: "Find facts with a subset of Cypher",
		Long:  "Finds facts with a subset of Cypher:\n\n" + query.Syntax + "\n\nA \"possible\" row is one the dates of the facts neither prove nor exclude.",
		Example: `  amoxtli facts query 'MATCH (p:Project)-[:client]->({name: "Acme"}) RETURN p'
  amoxtli facts query 'MATCH (p)-[m:manager]->(who) WHERE at(m, "2021") RETURN p, who, m.from'`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			q, err := query.Parse(args[0])
			if err != nil {
				return err
			}

			return withFacts(opts, cmd, func(rt *runtime.Runtime) error {
				factOptions, err := scope.options(cmd, rt)
				if err != nil {
					return err
				}

				result, err := rt.Codex.QueryFacts(cmd.Context(), q, factOptions)
				if err != nil {
					return errors.WithStack(err)
				}

				if opts.json {
					return printJSON(cmd.OutOrStdout(), query.Render(result, 0))
				}

				return printFacts(cmd.OutOrStdout(), result)
			})
		},
	}

	scope.register(cmd)

	return cmd
}

func printFacts(out io.Writer, result *query.Result) error {
	if len(result.Rows) == 0 {
		_, err := fmt.Fprintln(out, "No facts.")
		return errors.WithStack(err)
	}

	// Texts come from the documents, and may hold tabs or line breaks.
	flat := func(text string) string { return strings.Join(strings.Fields(text), " ") }

	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)

	_, _ = fmt.Fprintln(w, strings.ToUpper(strings.Join(result.Columns, "\t"))+"\tCERTAINTY\tSOURCES")
	for _, row := range result.Rows {
		for _, value := range row.Values {
			text := "-"
			if value != nil {
				text = flat(value.String())
			}
			_, _ = fmt.Fprint(w, text+"\t")
		}

		var sources []string
		seen := map[string]bool{}
		for _, evidence := range row.Evidence {
			if source := evidence.Source.String(); !seen[source] {
				seen[source] = true
				sources = append(sources, source)
			}
		}
		_, _ = fmt.Fprintln(w, row.Certainty.String()+"\t"+strings.Join(sources, " "))
	}

	if err := w.Flush(); err != nil {
		return errors.WithStack(err)
	}

	if len(result.Rows) < result.Total {
		_, _ = fmt.Fprintf(out, "\n%d rows out of %d.\n", len(result.Rows), result.Total)
	}

	return nil
}

func newFactsSchemaCommand(opts *rootOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "schema",
		Short: "Show the types and relations facts are made of",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return withFacts(opts, cmd, func(rt *runtime.Runtime) error {
				schema := rt.Codex.Ontology()

				if opts.json {
					return printJSON(cmd.OutOrStdout(), schemaOutput(schema))
				}

				_, err := fmt.Fprint(cmd.OutOrStdout(), query.Describe(schema))
				return errors.WithStack(err)
			})
		},
	}
}

type schemaType struct {
	Name   string `json:"name"`
	Parent string `json:"parent,omitempty"`
}

type schemaRelation struct {
	Name         string `json:"name"`
	From         string `json:"from"`
	Kind         string `json:"kind"`
	To           string `json:"to,omitempty"`
	SingleValued bool   `json:"single_valued"`
}

func schemaOutput(schema *ontology.Schema) any {
	output := struct {
		Types     []schemaType     `json:"types"`
		Relations []schemaRelation `json:"relations"`
	}{Types: []schemaType{}, Relations: []schemaRelation{}}

	for _, t := range schema.Types() {
		output.Types = append(output.Types, schemaType{Name: t.Name, Parent: t.Parent})
	}
	for _, r := range schema.Relations() {
		output.Relations = append(output.Relations, schemaRelation{Name: r.Name, From: r.From, Kind: string(r.Kind), To: r.To, SingleValued: r.SingleValued})
	}

	return output
}

func newFactsEntitiesCommand(opts *rootOptions) *cobra.Command {
	var (
		scope    factScope
		typeName string
		search   string
		limit    int
	)

	cmd := &cobra.Command{
		Use:   "entities",
		Short: "List the entities facts are about, most cited first",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return withFacts(opts, cmd, func(rt *runtime.Runtime) error {
				factOptions, err := scope.options(cmd, rt)
				if err != nil {
					return err
				}

				entities, total, err := rt.Codex.Entities(cmd.Context(), amoxtli.EntityOptions{
					FactOptions: factOptions, Type: typeName, Search: search, Limit: limit,
				})
				if err != nil {
					return errors.WithStack(err)
				}

				out := cmd.OutOrStdout()

				if opts.json {
					type entity struct {
						Type  string `json:"type"`
						ID    string `json:"id"`
						Label string `json:"label"`
						Facts int    `json:"facts"`
					}
					listed := make([]entity, len(entities))
					for i, e := range entities {
						listed[i] = entity{Type: e.Type, ID: e.ID, Label: e.Label, Facts: e.Facts}
					}
					return printJSON(out, map[string]any{"entities": listed, "total": total})
				}

				w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
				_, _ = fmt.Fprintln(w, "TYPE\tID\tLABEL\tFACTS")
				for _, e := range entities {
					_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%d\n", e.Type, e.ID, strings.Join(strings.Fields(e.Label), " "), e.Facts)
				}
				if err := w.Flush(); err != nil {
					return errors.WithStack(err)
				}
				if len(entities) < total {
					_, _ = fmt.Fprintf(out, "\n%d entities out of %d (see --limit).\n", len(entities), total)
				}

				return nil
			})
		},
	}

	scope.register(cmd)
	flags := cmd.Flags()
	flags.StringVar(&typeName, "type", "", "only entities of this type, its subtypes included")
	flags.StringVar(&search, "search", "", "only entities whose name contains this text")
	flags.IntVarP(&limit, "limit", "n", 50, "maximum number of entities (0 = no limit)")

	return cmd
}

// maxPrintedIssues bounds the issues listed after a rebuild.
const maxPrintedIssues = 20

func newFactsRebuildCommand(opts *rootOptions) *cobra.Command {
	var collections []string

	cmd := &cobra.Command{
		Use:   "rebuild",
		Short: "Extract the facts of the stored documents again",
		Long:  "Extracts the facts of the stored documents again, after a change of the\nontology. Files are not read again and the search index is left alone. Values\nthat gave no fact are listed.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return withFacts(opts, cmd, func(rt *runtime.Runtime) error {
				ids, err := rt.ResolveCollections(cmd.Context(), collections, false)
				if err != nil {
					return err
				}

				report, err := rt.Codex.RebuildFacts(cmd.Context(), ids...)
				if err != nil {
					return errors.WithStack(err)
				}

				type issue struct {
					Source string `json:"source"`
					Error  string `json:"error"`
				}
				issues := make([]issue, len(report.Issues))
				for i, found := range report.Issues {
					issues[i] = issue{Source: found.Evidence.Source.String(), Error: found.Err.Error()}
				}

				out := cmd.OutOrStdout()

				if opts.json {
					return printJSON(out, map[string]any{"documents": report.Documents, "facts": report.Facts, "issues": issues})
				}

				_, _ = fmt.Fprintf(out, "%d facts extracted from %d documents.\n", report.Facts, report.Documents)
				if len(issues) > 0 {
					_, _ = fmt.Fprintf(out, "\n%d values gave no fact:\n", len(issues))
				}
				for i, found := range issues {
					if i == maxPrintedIssues {
						_, _ = fmt.Fprintf(out, "  … and %d more (--json lists them all)\n", len(issues)-i)
						break
					}
					_, _ = fmt.Fprintf(out, "  %s: %s\n", found.Source, found.Error)
				}

				return nil
			})
		},
	}

	cmd.Flags().StringArrayVarP(&collections, "collection", "c", nil, "only the documents of these collections (label or ID, repeatable)")

	return cmd
}

func newFactsSuggestCommand(opts *rootOptions) *cobra.Command {
	var (
		scope        factScope
		minDocuments int
		output       string
	)

	cmd := &cobra.Command{
		Use:   "suggest",
		Short: "Draft an ontology from what the documents have in common",
		Long: "Drafts an ontology from what the indexed documents have in common: the keys of\n" +
			"their front matter, the lists under the same heading, the columns of their\n" +
			"tables. It uses no LLM, and only knows the structure of the documents: rename\n" +
			"and prune the result, then set ontology.path in config.yaml and run\n\"amoxtli facts rebuild\".",
		Example: `  amoxtli facts suggest
  amoxtli facts suggest -c projects -o .amoxtli/ontology.yaml`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return withRuntime(opts, cmd, func(rt *runtime.Runtime) error {
				factOptions, err := scope.options(cmd, rt)
				if err != nil {
					return err
				}

				draft, err := rt.Codex.SuggestOntology(cmd.Context(), factOptions, suggest.Options{
					MinDocuments: minDocuments, IgnoredKeys: fileMetadataKeys,
				})
				if err != nil {
					return errors.WithStack(err)
				}

				if len(draft.Rules) == 0 {
					return errors.Errorf("nothing in common found in %d documents: write the rules by hand, or use \"extends: documents\" (see docs/ontology.md)", draft.Documents)
				}

				if output == "" {
					return yamlconfig.WriteDraft(cmd.OutOrStdout(), draft)
				}

				// Written at once, for a failure to leave no partial file.
				var content bytes.Buffer
				if err := yamlconfig.WriteDraft(&content, draft); err != nil {
					return err
				}

				// An ontology may have been edited by hand.
				file, err := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
				if errors.Is(err, os.ErrExist) {
					return errors.Errorf("%s already exists", output)
				}
				if err != nil {
					return errors.WithStack(err)
				}
				_, err = content.WriteTo(file)
				if closeErr := file.Close(); err == nil {
					err = closeErr
				}
				if err != nil {
					_ = os.Remove(output)
					return errors.WithStack(err)
				}

				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Wrote %s: %d types, %d relations, %d rules, to be reviewed.\n", output, len(draft.Types), len(draft.Relations), len(draft.Rules))

				return nil
			})
		},
	}

	scope.register(cmd)
	cmd.Flags().IntVar(&minDocuments, "min-documents", 3, "number of documents that must share a key or a heading")
	cmd.Flags().StringVarP(&output, "output", "o", "", "write to a new file instead of the standard output")

	return cmd
}
