package runtime

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	goruntime "runtime"
	"sync"

	"github.com/ncruces/go-sqlite3"
	"github.com/pkg/errors"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/experimental"
)

var precompileOnce sync.Once

// precompileSQLite compiles the SQLite WASM build through an on-disk cache, so
// that only the first command on a machine pays for the compilation (0.5 to 1.3
// seconds, most of the runtime of a short command). It must run once the build
// is selected (see sqlitevec.EnsureVecWASM) and before the first SQLite
// connection; go-sqlite3 compiles once per process, hence the once.
//
// It never fails: without a usable cache, go-sqlite3 compiles the build itself.
func precompileSQLite(ctx context.Context) {
	precompileOnce.Do(func() {
		// The user's cache directory and not the workspace: the cache holds
		// native code executed as is, and a workspace may come from someone
		// else's repository.
		root, err := os.UserCacheDir()
		if err != nil {
			slog.DebugContext(ctx, "sqlite wasm cache disabled", slog.Any("error", err))
			return
		}

		// RuntimeConfig is never nil here: importing sqlitevec sets it.
		cfg, err := cachedRuntimeConfig(ctx, filepath.Join(root, "amoxtli", "wasm"), sqlite3.RuntimeConfig, sqlite3.Binary)
		if err != nil {
			slog.DebugContext(ctx, "sqlite wasm cache disabled", slog.Any("error", err))
			return
		}

		sqlite3.RuntimeConfig = cfg
	})
}

// cachedRuntimeConfig returns base backed by a compilation cache which
// already holds binary. dir must be dedicated to the
// cache: it is deleted when its content is unusable.
//
// Compiling here rather than leaving it to go-sqlite3 matters because wazero
// reports a cache failure (truncated entry, full disk) as a compilation
// failure, which would make every SQLite connection fail.
func cachedRuntimeConfig(ctx context.Context, dir string, base wazero.RuntimeConfig, binary []byte) (wazero.RuntimeConfig, error) {
	ctx = experimental.WithCompilationWorkers(ctx, goruntime.GOMAXPROCS(0))

	compile := func() (wazero.RuntimeConfig, error) {
		cache, err := wazero.NewCompilationCacheWithDir(dir)
		if err != nil {
			return nil, errors.WithStack(err)
		}

		cfg := base.WithCompilationCache(cache)

		// Neither the runtime nor the module is closed: the cache also keeps
		// the compiled module in memory, where go-sqlite3 finds it.
		if _, err = wazero.NewRuntimeWithConfig(ctx, cfg).CompileModule(ctx, binary); err != nil {
			// When only writing the entry failed, the module is in memory
			// nonetheless and compiling again succeeds.
			_, err = wazero.NewRuntimeWithConfig(ctx, cfg).CompileModule(ctx, binary)
		}
		if err != nil {
			return nil, errors.WithStack(err)
		}

		return cfg, nil
	}

	cfg, err := compile()
	if err == nil {
		return cfg, nil
	}

	// An interrupted compilation says nothing about the cache.
	if ctx.Err() != nil {
		return nil, err
	}

	// Failing to write the entry (full disk, read-only directory) does not lead
	// here, see compile: what remains is an entry that cannot be read. wazero
	// does not delete it, so start over from an empty cache. Other processes
	// have the module in memory and at worst compile it again.
	slog.DebugContext(ctx, "resetting the sqlite wasm cache", slog.String("dir", dir), slog.Any("error", err))

	if err := os.RemoveAll(dir); err != nil {
		return nil, errors.WithStack(err)
	}

	return compile()
}
