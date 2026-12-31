package gorm

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/gormlite"
	"github.com/pkg/errors"
	"gorm.io/gorm"
)

// A store opened while another process holds the write lock works once the lock
// is released.
func TestMigrationIsTriedAgain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "blobs.db")

	other, err := sqlite3.Open(path)
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}
	defer other.Close()
	if err := other.Exec("BEGIN IMMEDIATE"); err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}

	db, err := gorm.Open(gormlite.Open("file:"+path+"?_pragma=busy_timeout(20)"), &gorm.Config{})
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}
	if internalDB, err := db.DB(); err == nil {
		defer internalDB.Close()
	}

	getDatabase := createGetDatabase(db, &Blob{})
	if _, err := getDatabase(context.Background()); !errors.Is(err, sqlite3.BUSY) {
		t.Fatalf("locked database: got %v", err)
	}

	if err := other.Exec("ROLLBACK"); err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}
	if _, err := getDatabase(context.Background()); err != nil {
		t.Errorf("released database: %+v", err)
	}
}
