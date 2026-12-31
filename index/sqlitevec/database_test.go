package sqlitevec

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/ncruces/go-sqlite3"
	"github.com/pkg/errors"
)

// An initialization that was interrupted runs again on the next use.
func TestInitializationIsTriedAgain(t *testing.T) {
	conn, err := sqlite3.Open(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}
	defer conn.Close()

	getConn := createGetConn(conn, "model", 4)

	interrupted, cancel := context.WithCancel(context.Background())
	cancel()
	conn.SetInterrupt(interrupted)
	if _, err := getConn(context.Background()); err == nil {
		t.Fatal("interrupted connection: no error")
	}

	conn.SetInterrupt(context.Background())
	if _, err := getConn(context.Background()); err != nil {
		t.Errorf("connection in use again: %+v", err)
	}
}

// An upgrade of the former schema that fails leaves nothing behind: the next
// one would copy the same rows again.
func TestFailedUpgradeLeavesNothing(t *testing.T) {
	conn, err := sqlite3.Open(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}
	defer conn.Close()

	// The vectors have not the size of the index: they cannot be copied.
	for _, sql := range []string{
		`CREATE TABLE embeddings ( id INTEGER NOT NULL PRIMARY KEY, source TEXT, section_id TEXT, chunk_index INTEGER DEFAULT 0 );`,
		`CREATE TABLE embeddings_collections ( embeddings_id INTEGER, collection_id TEXT NOT NULL );`,
		`CREATE VIRTUAL TABLE embeddings_vec USING vec0(embedding float[3]);`,
		`INSERT INTO embeddings (id, source, section_id) VALUES (1, 'mem://a', 'a');`,
		`INSERT INTO embeddings_vec (rowid, embedding) VALUES (1, '[1, 0, 0]');`,
	} {
		if err := conn.Exec(sql); err != nil {
			t.Fatalf("%s: %+v", sql, errors.WithStack(err))
		}
	}

	getConn := createGetConn(conn, "model", 4)
	for range 2 {
		if _, err := getConn(context.Background()); err == nil {
			t.Fatal("vectors of another size: no error")
		}
	}

	if exists, err := tableExists(conn, "embeddings_vec_map"); err != nil || exists {
		t.Errorf("the failed upgrade left its tables: %v, %+v", exists, err)
	}
	if exists, err := tableExists(conn, "embeddings_vec"); err != nil || !exists {
		t.Errorf("the former vectors are gone: %v, %+v", exists, err)
	}
}

// Before the upgrade was a transaction, an interrupted one left a part of the
// copy next to the former table.
func TestUpgradeStartsOverAfterAnInterruptedOne(t *testing.T) {
	conn, err := sqlite3.Open(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}
	defer conn.Close()

	statements := append([]string{
		`CREATE TABLE embeddings ( id INTEGER NOT NULL PRIMARY KEY, source TEXT, section_id TEXT, chunk_index INTEGER DEFAULT 0 );`,
		`CREATE TABLE embeddings_collections ( embeddings_id INTEGER, collection_id TEXT NOT NULL );`,
		`CREATE VIRTUAL TABLE embeddings_vec USING vec0(embedding float[4]);`,
		`INSERT INTO embeddings (id, source, section_id) VALUES (1, 'mem://a', 'a');`,
		`INSERT INTO embeddings_vec (rowid, embedding) VALUES (1, '[1, 0, 0, 0]');`,
	}, v2Statements(4)...)
	statements = append(statements,
		`INSERT INTO embeddings_vec_map (embeddings_id, collection_id) VALUES (1, '');`,
		`INSERT INTO embeddings_vec2 (rowid, embedding, collection_id) VALUES (1, '[1, 0, 0, 0]', '');`,
	)
	for _, sql := range statements {
		if err := conn.Exec(sql); err != nil {
			t.Fatalf("%s: %+v", sql, errors.WithStack(err))
		}
	}

	if _, err := createGetConn(conn, "model", 4)(context.Background()); err != nil {
		t.Fatalf("%+v", err)
	}

	for _, table := range []string{"embeddings_vec_map", "embeddings_vec2"} {
		stmt, _, err := conn.Prepare("SELECT count(*) FROM " + table)
		if err != nil {
			t.Fatalf("%+v", errors.WithStack(err))
		}
		if stmt.Step(); stmt.ColumnInt(0) != 1 {
			t.Errorf("%s: got %d rows, want 1", table, stmt.ColumnInt(0))
		}
		if err := stmt.Close(); err != nil {
			t.Fatalf("%+v", errors.WithStack(err))
		}
	}
}
