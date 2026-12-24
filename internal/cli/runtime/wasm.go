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
// already holds binary. dir must be dedicated to the cache: it is replaced when
// its content is unusable.
//
// Compiling here rather than leaving it to go-sqlite3 matters because wazero
// reports a cache failure (truncated entry, full disk) as a compilation
// failure, which would make every SQLite connection fail.
func cachedRuntimeConfig(ctx context.Context, dir string, base wazero.RuntimeConfig, binary []byte) (wazero.RuntimeConfig, error) {
	ctx = experimental.WithCompilationWorkers(ctx, goruntime.GOMAXPROCS(0))

	cfg, err := compileCached(ctx, dir, base, binary)
	if err == nil {
		return cfg, nil
	}

	// wazero does not delete a corrupted entry, but the cache is shared and the
	// failure may have another cause (interruption, lack of memory): only
	// replace it once the compilation succeeded with an empty one.
	slog.DebugContext(ctx, "resetting the sqlite wasm cache", slog.String("dir", dir), slog.Any("error", err))

	fresh, err := os.MkdirTemp(filepath.Dir(dir), filepath.Base(dir)+"-")
	if err != nil {
		return nil, errors.WithStack(err)
	}
	defer os.RemoveAll(fresh)

	cfg, err = compileCached(ctx, fresh, base, binary)
	if err != nil {
		return nil, err
	}

	// cfg does not need the directory anymore, see compileCached.
	err = os.RemoveAll(dir)
	if err == nil {
		err = os.Rename(fresh, dir)
	}
	if err != nil {
		slog.DebugContext(ctx, "could not replace the sqlite wasm cache", slog.String("dir", dir), slog.Any("error", err))
	}

	return cfg, nil
}

// compileCached compiles binary through the cache held in dir. The returned
// configuration keeps the compiled module in memory, where go-sqlite3 finds it:
// that is why neither the runtime nor the module is closed.
func compileCached(ctx context.Context, dir string, base wazero.RuntimeConfig, binary []byte) (wazero.RuntimeConfig, error) {
	cache, err := wazero.NewCompilationCacheWithDir(dir)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	cfg := base.WithCompilationCache(cache)

	if _, err = wazero.NewRuntimeWithConfig(ctx, cfg).CompileModule(ctx, binary); err != nil {
		// When only writing the entry failed (full disk, read-only directory),
		// the module is in memory nonetheless and compiling again succeeds.
		_, err = wazero.NewRuntimeWithConfig(ctx, cfg).CompileModule(ctx, binary)
	}
	if err != nil {
		return nil, errors.WithStack(err)
	}

	return cfg, nil
}
