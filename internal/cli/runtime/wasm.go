package runtime

import (
	"context"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"time"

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
// already holds binary. An entry of dir that cannot be read is replaced.
//
// Compiling here rather than leaving it to go-sqlite3 matters because wazero
// reports a cache failure (truncated entry, full disk) as a compilation
// failure, which would make every SQLite connection fail.
func cachedRuntimeConfig(ctx context.Context, dir string, base wazero.RuntimeConfig, binary []byte) (wazero.RuntimeConfig, error) {
	ctx = experimental.WithCompilationWorkers(ctx, goruntime.GOMAXPROCS(0))

	removeStaleRepairs(ctx, dir)

	cfg, err := compileCached(ctx, dir, base, binary)
	if err == nil {
		return cfg, nil
	}

	// wazero does not replace a corrupted entry. Compile into an empty cache and
	// move the result over it: other processes share dir, so nothing is
	// deleted, and nothing moves when the failure has another cause
	// (interruption, lack of memory).
	slog.DebugContext(ctx, "repairing the sqlite wasm cache", slog.String("dir", dir), slog.Any("error", err))

	fresh, err := os.MkdirTemp(filepath.Dir(dir), filepath.Base(dir)+"-")
	if err != nil {
		return nil, errors.WithStack(err)
	}
	defer os.RemoveAll(fresh)

	cfg, err = compileCached(ctx, fresh, base, binary)
	if err != nil {
		return nil, err
	}

	// cfg does not need the files anymore, see compileCached.
	if err := moveEntries(fresh, dir); err != nil {
		slog.WarnContext(ctx, "could not repair the sqlite wasm cache, delete it to speed up the next commands", slog.String("dir", dir), slog.Any("error", err))
	}

	return cfg, nil
}

// staleRepairAge is far beyond the duration of a repair, about a second.
const staleRepairAge = time.Hour

// removeStaleRepairs deletes the temporary directories left by killed repairs.
// The recent ones may belong to a running process and are left to a later
// command, hence a sweep on every start rather than on repair: the command that
// follows a killed repair completes it, and there may never be another one.
func removeStaleRepairs(ctx context.Context, dir string) {
	siblings, err := os.ReadDir(filepath.Dir(dir))
	if err != nil {
		slog.DebugContext(ctx, "could not list the sqlite wasm cache repairs", slog.Any("error", err))
		return
	}

	for _, sibling := range siblings {
		if !strings.HasPrefix(sibling.Name(), filepath.Base(dir)+"-") {
			continue
		}

		info, err := sibling.Info()
		if err != nil || time.Since(info.ModTime()) < staleRepairAge {
			continue
		}

		if err := os.RemoveAll(filepath.Join(filepath.Dir(dir), sibling.Name())); err != nil {
			slog.DebugContext(ctx, "could not remove a stale sqlite wasm cache repair", slog.Any("error", err))
		}
	}
}

// moveEntries moves the files of a compilation cache into another one, on the
// same filesystem. Each rename atomically replaces the entry of the same name.
func moveEntries(from, to string) error {
	return filepath.WalkDir(from, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return errors.WithStack(err)
		}

		name, err := filepath.Rel(from, path)
		if err != nil {
			return errors.WithStack(err)
		}

		target := filepath.Join(to, name)
		if entry.IsDir() {
			return errors.WithStack(os.MkdirAll(target, 0o700))
		}

		return errors.WithStack(os.Rename(path, target))
	})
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
