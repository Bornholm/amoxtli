package amoxtli

import (
	"bytes"
	"context"
	"io"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bornholm/amoxtli/index"
	gormStore "github.com/bornholm/amoxtli/ingest/gorm"
	"github.com/bornholm/amoxtli/model"
	"github.com/bornholm/amoxtli/sourcecode"
	"github.com/bornholm/amoxtli/task"
	"github.com/pkg/errors"
)

// The embedded field cannot have the name of a method.
type otherMethods = index.Index

// textIndex keeps the text of the sections it is given, by source.
type textIndex struct {
	otherMethods
	texts map[string][]string
}

func (i *textIndex) Index(ctx context.Context, d model.Document, funcs ...index.OptionFunc) error {
	source := d.Source().String()

	return errors.WithStack(model.WalkSections(d, func(s model.Section) error {
		content, err := s.Content()
		i.texts[source] = append(i.texts[source], strings.TrimSpace(string(content)))
		return errors.WithStack(err)
	}))
}

func (i *textIndex) DeleteBySource(ctx context.Context, source *url.URL) error {
	delete(i.texts, source.String())
	return nil
}

// RestoreDocuments implements backup.Restorable.
func (i *textIndex) RestoreDocuments(ctx context.Context, documents []model.Document) error {
	for _, d := range documents {
		if err := i.Index(ctx, d); err != nil {
			return errors.WithStack(err)
		}
	}
	return nil
}

func newTextCodex(t *testing.T) (*Codex, *textIndex) {
	t.Helper()

	store, err := gormStore.NewSQLiteStore(filepath.Join(t.TempDir(), "data.sqlite"))
	if err != nil {
		t.Fatalf("could not open store: %+v", errors.WithStack(err))
	}
	t.Cleanup(func() { store.Close() })

	registry := sourcecode.DefaultRegistry()
	golang, _ := registry.Lookup(".go")
	registry.Register(".slate", golang)

	idx := &textIndex{texts: map[string][]string{}}
	codex, err := New(context.Background(), WithStore(store), WithIndex(idx), WithSourceCode(registry), WithDisableHyDE(), WithDisableJudge())
	if err != nil {
		t.Fatalf("could not create codex: %+v", errors.WithStack(err))
	}
	t.Cleanup(func() { codex.Close() })

	return codex, idx
}

// Whatever indexes a stored document again gives the indexes the text they had
// the first time: another one would miss the embeddings cache, and make the
// data of the embedded images searchable.
func TestCodexIndexesTheSameTextAgain(t *testing.T) {
	ctx := context.Background()
	codex, idx := newTextCodex(t)

	collID, err := codex.CreateCollection(ctx, "test")
	if err != nil {
		t.Fatalf("CreateCollection: %+v", errors.WithStack(err))
	}
	otherID, err := codex.CreateCollection(ctx, "other")
	if err != nil {
		t.Fatalf("CreateCollection: %+v", errors.WithStack(err))
	}

	const code = "package roof\n\n// Slate   covers | the roof\nfunc Slate() {\n\tx := `\n# not a title\n* a\n`\n\t_ = x\n}\n"
	const works = "# Works\n\n| part | stone |\n|---|---|\n| the whole roof | slate |\n\n## Plan\n\n![plan](data:image/png;base64,QUJDREVG) *drawn*\n"

	files := []struct{ source, name, content string }{
		{"https://example.net/works.md", "works.md", works},
		// Without a final line break, the root covers the whole document.
		{"https://example.net/short.md", "short.md", strings.TrimSpace(works)},
		{"https://example.net/passed-off.md", "passed-off.md", "---\ntype: code\nlanguage: fr\n---\n" + works},
		{"https://example.net/passed-off", "passed-off.md", "---\nlanguage: fr\n---\n" + strings.TrimSpace(works)},
		{"https://example.net/passed-off-short.md", "passed-off.md", "---\ntype: code\nlanguage: go\n---\n" + strings.TrimSpace(works)},
		{"https://example.net/roof.go", "roof.go", code},
		{"https://example.net/roof.slate", "roof.slate", code},
		{"https://example.net/raw?file=roof", "roof.go", code},
	}
	for _, f := range files {
		source, _ := url.Parse(f.source)
		if err := codex.IndexFileSync(ctx, collID, f.name, strings.NewReader(f.content), WithIndexFileSource(source)); err != nil {
			t.Fatalf("IndexFileSync: %+v", errors.WithStack(err))
		}
	}

	// The metadata no longer tells that these are source code.
	for _, source := range []string{"https://example.net/roof.go", "https://example.net/roof.slate"} {
		if err := codex.UpdateDocumentMetadata(ctx, documentIDBySource(t, codex, collID, source), map[string]any{"team": "roofers"}); err != nil {
			t.Fatalf("UpdateDocumentMetadata: %+v", errors.WithStack(err))
		}
	}

	want := map[string][]string{}
	for source, texts := range idx.texts {
		want[source] = slices.Clone(texts)
	}
	if text := want["https://example.net/works.md"][0]; strings.Contains(text, "QUJDREVG") || !strings.Contains(text, "| the whole roof | slate |") {
		t.Fatalf("unexpected text: %q", text)
	}

	check := func(operation string, got map[string][]string) {
		t.Helper()
		for _, f := range files {
			if !slices.Equal(got[f.source], want[f.source]) {
				t.Errorf("%s of %s: expected the texts\n%q, got\n%q", operation, f.source, want[f.source], got[f.source])
			}
		}
	}

	for _, f := range files {
		if err := codex.SetDocumentCollections(ctx, documentIDBySource(t, codex, collID, f.source), otherID); err != nil {
			t.Fatalf("SetDocumentCollections: %+v", errors.WithStack(err))
		}
	}
	check("change of collection", idx.texts)

	clear(idx.texts)
	taskID, err := codex.Reindex(ctx)
	if err != nil {
		t.Fatalf("Reindex: %+v", errors.WithStack(err))
	}
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(5 * time.Millisecond) {
		state, err := codex.TaskState(ctx, taskID)
		if err != nil {
			t.Fatalf("TaskState: %+v", errors.WithStack(err))
		}
		if state.Status == task.StatusSucceeded {
			break
		}
		if state.Status == task.StatusFailed || time.Now().After(deadline) {
			t.Fatalf("reindexing: %v %v", state.Status, state.Error)
		}
	}
	check("reindexing", idx.texts)

	backup, err := codex.Backup(ctx)
	if err != nil {
		t.Fatalf("Backup: %+v", errors.WithStack(err))
	}
	defer backup.Close()
	snapshot, err := io.ReadAll(backup)
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}
	restored, restoredIdx := newTextCodex(t)
	if err := restored.Restore(ctx, bytes.NewReader(snapshot)); err != nil {
		t.Fatalf("Restore: %+v", errors.WithStack(err))
	}
	check("restoration", restoredIdx.texts)
}
