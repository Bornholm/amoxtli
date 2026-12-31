package postgres

import (
	"context"
	"os"
	"testing"

	"github.com/pkg/errors"
)

// The migrations run with the context of the first caller: when it is
// cancelled, the next one must not get its error.
func TestMigrationsAreTriedAgain(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping: requires docker + postgres")
	}
	if os.Getenv("AMOXTLI_TEST_POSTGRES") == "" {
		t.Skip("set AMOXTLI_TEST_POSTGRES=1 to run (requires docker + postgres)")
	}

	ctx := context.Background()
	pool, err := resetDatabase(t, ctx, startPostgresContainer(t, ctx))
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}

	getPool := createGetPool(pool, migrations(4))

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := getPool(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled caller: got %v", err)
	}
	if _, err := getPool(ctx); err != nil {
		t.Errorf("next caller: %+v", err)
	}
}
