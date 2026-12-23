package runtime

import (
	"context"
	"log/slog"
	"math/bits"
	"os"
	"path/filepath"
	goruntime "runtime"
	"sync"

	"github.com/ncruces/go-sqlite3"
	"github.com/pkg/errors"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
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

		cfg, err := cachedRuntimeConfig(ctx, filepath.Join(root, "amoxtli", "wasm"), sqlite3.RuntimeConfig, sqlite3.Binary)
		if err != nil {
			slog.DebugContext(ctx, "sqlite wasm cache disabled", slog.Any("error", err))
			return
		}

		sqlite3.RuntimeConfig = cfg
	})
}

// cachedRuntimeConfig returns base (go-sqlite3's defaults when nil) backed by a
// compilation cache which already holds binary. dir must be dedicated to the
// cache: it is deleted when its content is unusable.
//
// Compiling here rather than leaving it to go-sqlite3 matters because wazero
// reports a cache failure (truncated entry, full disk) as a compilation
// failure, which would make every SQLite connection fail.
func cachedRuntimeConfig(ctx context.Context, dir string, base wazero.RuntimeConfig, binary []byte) (wazero.RuntimeConfig, error) {
	if base == nil {
		base = defaultRuntimeConfig()
	}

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

	// wazero does not delete a corrupted entry: start over from an empty cache.
	slog.DebugContext(ctx, "resetting the sqlite wasm cache", slog.String("dir", dir), slog.Any("error", err))

	if err := os.RemoveAll(dir); err != nil {
		return nil, errors.WithStack(err)
	}

	return compile()
}

// defaultRuntimeConfig mirrors the configuration go-sqlite3 v0.23.0 applies
// when sqlite3.RuntimeConfig is nil.
func defaultRuntimeConfig() wazero.RuntimeConfig {
	pages := uint32(4096) // 256MB
	if bits.UintSize < 64 {
		pages = 512 // 32MB
	}

	return wazero.NewRuntimeConfig().
		WithMemoryLimitPages(pages).
		WithCoreFeatures(api.CoreFeaturesV2)
}
