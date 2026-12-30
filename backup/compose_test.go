package backup

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/davecgh/go-spew/spew"
	"github.com/pkg/errors"
)

func TestCompose(t *testing.T) {
	expectedRestoration := 4
	restored := 0

	d1 := &dummySnapshot{data: "d1", onRestore: func(d []byte) {
		defer func() {
			restored++
		}()
		if e, g := "d1", string(d); e != g {
			t.Errorf("d1: expected '%v', got '%v'", e, g)
		}
	}}

	d2 := &dummySnapshot{data: "d2", onRestore: func(d []byte) {
		defer func() {
			restored++
		}()
		if e, g := "d2", string(d); e != g {
			t.Errorf("d2: expected '%v', got '%v'", e, g)
		}
	}}

	d3 := ComposeSnapshots("sub-boundary",
		WithSnapshotID("d3.1", &dummySnapshot{data: "d3.1", onRestore: func(d []byte) {
			defer func() {
				restored++
			}()

			if e, g := "d3.1", string(d); e != g {
				t.Errorf("d3.1: expected '%v', got '%v'", e, g)
			}
		}}),
		WithSnapshotID("d3.2", &dummySnapshot{data: "d3.2", onRestore: func(d []byte) {
			defer func() {
				restored++
			}()

			if e, g := "d3.2", string(d); e != g {
				t.Errorf("d3.2: expected '%v', got '%v'", e, g)
			}
		}}),
	)

	composite := ComposeSnapshots("main-boundary",
		WithSnapshotID("d1", d1),
		WithSnapshotID("d2", d2),
		WithSnapshotID("d3", d3),
	)

	ctx := context.TODO()

	snapshot, err := composite.GenerateSnapshot(ctx)
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}

	defer func() {
		if err := snapshot.Close(); err != nil {
			t.Errorf("%+v", errors.WithStack(err))
		}
	}()

	data, err := io.ReadAll(snapshot)
	if err != nil {
		t.Errorf("%+v", errors.WithStack(err))
	}

	t.Logf("Snapshot: %s", spew.Sdump(data))

	if err := composite.RestoreSnapshot(ctx, bytes.NewBuffer(data)); err != nil {
		t.Errorf("%+v", errors.WithStack(err))
	}

	if e, g := expectedRestoration, restored; e != g {
		t.Errorf("restored: expected '%d', got '%d'", e, g)
	}
}

type dummySnapshot struct {
	data      string
	onRestore func(d []byte)
}

// GenerateSnapshot implements port.Snapshotable.
func (d *dummySnapshot) GenerateSnapshot(ctx context.Context) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(d.data)), nil
}

// RestoreSnapshot implements port.Snapshotable.
func (d *dummySnapshot) RestoreSnapshot(ctx context.Context, r io.Reader) error {
	data, err := io.ReadAll(r)
	if err != nil && !errors.Is(err, io.EOF) {
		return errors.WithStack(err)
	}

	if d.onRestore != nil {
		d.onRestore(data)
	}

	return nil
}

var _ Snapshotable = &dummySnapshot{}

func TestRestoreSnapshotWarnsAboutMissingParts(t *testing.T) {
	ctx := context.Background()
	first := WithSnapshotID("first", &dummySnapshot{data: "1", onRestore: func([]byte) {}})
	second := WithSnapshotID("second", &dummySnapshot{data: "2", onRestore: func([]byte) {}})

	restore := func(saved, restored *Composite) string {
		t.Helper()
		reader, err := saved.GenerateSnapshot(ctx)
		if err != nil {
			t.Fatalf("%+v", errors.WithStack(err))
		}
		defer reader.Close()

		var logs bytes.Buffer
		previous := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
		defer slog.SetDefault(previous)

		if err := restored.RestoreSnapshot(ctx, reader); err != nil {
			t.Fatalf("%+v", errors.WithStack(err))
		}
		return logs.String()
	}

	both := ComposeSnapshots("b", first, second)
	if logs := restore(both, both); logs != "" {
		t.Errorf("unexpected logs: %s", logs)
	}
	if logs := restore(ComposeSnapshots("b", first), both); strings.Count(logs, "nothing to restore") != 1 || !strings.Contains(logs, "snapshotID=second") {
		t.Errorf("unexpected logs: %s", logs)
	}
}
