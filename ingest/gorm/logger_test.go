package gorm

import (
	"bytes"
	"context"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/ncruces/go-sqlite3"
	gormlite "github.com/ncruces/go-sqlite3/gormlite"
	"github.com/pkg/errors"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// TestQuietLoggerDropsCancellation locks the shutdown behaviour: closing a
// workspace cancels the context the task runner polls with, and the resulting
// trace must not be printed after a command has already succeeded.
func TestQuietLoggerDropsCancellation(t *testing.T) {
	testCases := []struct {
		Name     string
		Err      error
		Expected bool
	}{
		{"cancelled", context.Canceled, false},
		{"wrapped cancellation", errors.Wrap(context.Canceled, "querying tasks"), false},
		{"deadline exceeded", context.DeadlineExceeded, true},
		{"real error", errors.New("no such table"), true},
	}

	for _, tc := range testCases {
		t.Run(tc.Name, func(t *testing.T) {
			var buf bytes.Buffer

			logger := quietLogger{
				Interface: gormlogger.New(
					log.New(&buf, "", 0),
					gormlogger.Config{LogLevel: gormlogger.Error},
				),
			}

			logger.Trace(context.Background(), time.Now(),
				func() (string, int64) { return "SELECT 1", 0 },
				tc.Err,
			)

			if logged := buf.Len() > 0; logged != tc.Expected {
				t.Errorf("logged = %v, expected %v (output: %q)", logged, tc.Expected, buf.String())
			}
		})
	}
}

// A query stopped halfway by SQLite is logged unless its context was cancelled:
// one that outran its deadline is stopped in the same way.
func TestQuietLoggerInterruptedQuery(t *testing.T) {
	const endless = "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n) SELECT count(*) FROM n"

	testCases := []struct {
		Name     string
		Stop     func(ctx context.Context) (context.Context, context.CancelFunc)
		Expected bool
	}{
		{"cancelled", func(ctx context.Context) (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(ctx)
			time.AfterFunc(300*time.Millisecond, cancel)
			return ctx, cancel
		}, false},
		{"deadline exceeded", func(ctx context.Context) (context.Context, context.CancelFunc) {
			return context.WithTimeout(ctx, 300*time.Millisecond)
		}, true},
	}

	for _, tc := range testCases {
		t.Run(tc.Name, func(t *testing.T) {
			var buf bytes.Buffer

			db, err := gorm.Open(gormlite.Open("file::memory:"), &gorm.Config{Logger: quietLogger{
				Interface: gormlogger.New(log.New(&buf, "", 0), gormlogger.Config{LogLevel: gormlogger.Error}),
			}})
			if err != nil {
				t.Fatalf("%+v", errors.WithStack(err))
			}

			conn, err := db.DB()
			if err != nil {
				t.Fatalf("%+v", errors.WithStack(err))
			}
			defer conn.Close()

			ctx, cancel := tc.Stop(context.Background())
			defer cancel()

			var count int64
			if err := db.WithContext(ctx).Raw(endless).Scan(&count).Error; !errors.Is(err, sqlite3.INTERRUPT) {
				t.Fatalf("expected an interrupted query, got %v", err)
			}

			if logged := buf.Len() > 0; logged != tc.Expected {
				t.Errorf("logged = %v, expected %v (output: %q)", logged, tc.Expected, buf.String())
			}
		})
	}
}

// TestQuietLoggerSurvivesLogMode covers the decoration gorm rebuilds when it
// derives a session logger: losing it there would bring the noise back.
func TestQuietLoggerSurvivesLogMode(t *testing.T) {
	var buf bytes.Buffer

	logger := quietLogger{
		Interface: gormlogger.New(
			log.New(&buf, "", 0),
			gormlogger.Config{LogLevel: gormlogger.Error},
		),
	}

	derived := logger.LogMode(gormlogger.Error)

	if _, ok := derived.(quietLogger); !ok {
		t.Fatalf("LogMode must keep the decoration, got %T", derived)
	}

	derived.Trace(context.Background(), time.Now(),
		func() (string, int64) { return "SELECT 1", 0 },
		context.Canceled,
	)

	if buf.Len() > 0 {
		t.Errorf("expected no output, got %q", buf.String())
	}

	// A real error still goes through the derived logger.
	derived.Trace(context.Background(), time.Now(),
		func() (string, int64) { return "SELECT 1", 0 },
		errors.New("boom"),
	)

	if !strings.Contains(buf.String(), "boom") {
		t.Errorf("expected the real error to be logged, got %q", buf.String())
	}

}
