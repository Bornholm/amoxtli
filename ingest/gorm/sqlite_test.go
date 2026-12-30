package gorm

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"path/filepath"
	"sync"
	"testing"

	"github.com/pkg/errors"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// Every connection of the pool gets the pragmas, and reads run in parallel.
func TestSQLitePoolAppliesPragmas(t *testing.T) {
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "pool.sqlite"))
	if err != nil {
		t.Fatalf("NewSQLiteStore: %+v", errors.WithStack(err))
	}
	defer store.Close()

	db := store.DB()
	sqlDB, _ := db.DB()
	if sqlDB.Stats().MaxOpenConnections < 2 {
		t.Fatalf("expected a pool, got %d connections", sqlDB.Stats().MaxOpenConnections)
	}

	// Hold several connections at once, each checking its own pragmas.
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := db.WithContext(context.Background()).Connection(func(conn *gorm.DB) error {
				<-start
				var mode string
				var timeout int
				if err := conn.Raw("PRAGMA journal_mode").Scan(&mode).Error; err != nil {
					return err
				}
				if err := conn.Raw("PRAGMA busy_timeout").Scan(&timeout).Error; err != nil {
					return err
				}
				if mode != "wal" || timeout != 5000 {
					t.Errorf("unexpected pragmas: journal_mode=%s busy_timeout=%d", mode, timeout)
				}
				return nil
			})
			if err != nil {
				t.Errorf("Connection: %+v", err)
			}
		}()
	}
	close(start)
	wg.Wait()
}

// Documents saved at the same time wait for each other: none is refused, then
// retried after a pause, because another one was written in between.
func TestSQLiteConcurrentSaves(t *testing.T) {
	ctx := context.Background()

	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "saves.sqlite"))
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}
	defer store.Close()

	coll, err := store.CreateCollection(ctx, "saves")
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}

	// log.Logger serializes the writes.
	var buf bytes.Buffer
	store.DB().Logger = quietLogger{
		Interface: gormlogger.New(log.New(&buf, "", 0), gormlogger.Config{LogLevel: gormlogger.Error, IgnoreRecordNotFoundError: true}),
	}

	var wg sync.WaitGroup
	for writer := range 4 {
		wg.Go(func() {
			for i := range 15 {
				doc := newWalkedDocument(t, fmt.Sprintf("file:///%d/%d.md", writer, i), coll)
				if err := store.SaveDocuments(ctx, doc); err != nil {
					t.Errorf("%+v", errors.WithStack(err))
				}
			}
		})
	}
	wg.Wait()

	if buf.Len() > 0 {
		t.Errorf("unexpected errors: %.500s", buf.String())
	}
}

func TestWithTxLock(t *testing.T) {
	for dsn, want := range map[string]string{
		"file:a.db?_pragma=x":                  "file:a.db?_pragma=x&_txlock=immediate",
		"file:a.db?_txlock=deferred&_pragma=x": "file:a.db?_txlock=deferred&_pragma=x",
		"file:a.db":                            "file:a.db?_txlock=immediate",
		"file:a_txlock=b.db?_pragma=x":         "file:a_txlock=b.db?_pragma=x&_txlock=immediate",
		"file:a.db?my_txlock=x":                "file:a.db?my_txlock=x&_txlock=immediate",
	} {
		if got := withTxLock(dsn, "immediate"); got != want {
			t.Errorf("expected %q, got %q", want, got)
		}
	}
}
