package runtime

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/ncruces/go-sqlite3"
	"github.com/tetratelabs/wazero"
)

// minimalWASM is a module exporting a function "f" returning 42.
var minimalWASM = []byte{
	0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00, // magic, version
	0x01, 0x05, 0x01, 0x60, 0x00, 0x01, 0x7f, // type: () -> i32
	0x03, 0x02, 0x01, 0x00, // function 0 has type 0
	0x07, 0x05, 0x01, 0x01, 'f', 0x00, 0x00, // export "f"
	0x0a, 0x06, 0x01, 0x04, 0x00, 0x41, 0x2a, 0x0b, // body: i32.const 42
}

// assertRuns checks that the module compiles and runs under cfg, the way
// go-sqlite3 uses it afterwards.
func assertRuns(t *testing.T, cfg wazero.RuntimeConfig) {
	t.Helper()

	ctx := context.Background()

	mod, err := wazero.NewRuntimeWithConfig(ctx, cfg).Instantiate(ctx, minimalWASM)
	if err != nil {
		t.Fatalf("could not instantiate: %+v", err)
	}

	res, err := mod.ExportedFunction("f").Call(ctx)
	if err != nil {
		t.Fatalf("could not call: %+v", err)
	}

	if len(res) != 1 || res[0] != 42 {
		t.Errorf("f() = %v, want [42]", res)
	}
}

func cacheEntries(t *testing.T, dir string) []string {
	t.Helper()

	entries, err := filepath.Glob(filepath.Join(dir, "wazero-*", "*"))
	if err != nil {
		t.Fatal(err)
	}

	return entries
}

func TestCachedRuntimeConfig(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "wasm")

	for _, pass := range []string{"cold", "warm"} {
		cfg, err := cachedRuntimeConfig(ctx, dir, wazero.NewRuntimeConfig(), minimalWASM)
		if err != nil {
			t.Fatalf("%s: %+v", pass, err)
		}

		assertRuns(t, cfg)

		if entries := cacheEntries(t, dir); len(entries) != 1 {
			t.Errorf("%s: cache entries = %v, want one", pass, entries)
		}
	}
}

func TestCachedRuntimeConfigRepairsCorruptedEntry(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "wasm")

	if _, err := cachedRuntimeConfig(ctx, dir, wazero.NewRuntimeConfig(), minimalWASM); err != nil {
		t.Fatalf("%+v", err)
	}

	entries := cacheEntries(t, dir)
	if len(entries) != 1 {
		t.Skipf("no compiler on this platform: cache entries = %v", entries)
	}

	valid, err := os.ReadFile(entries[0])
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(entries[0], valid[:len(valid)/2], 0o600); err != nil {
		t.Fatal(err)
	}

	// The entry of another build, which another process may be using.
	other := filepath.Join(filepath.Dir(entries[0]), "other")
	if err := os.WriteFile(other, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := cachedRuntimeConfig(ctx, dir, wazero.NewRuntimeConfig(), minimalWASM)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	assertRuns(t, cfg)

	repaired, err := os.ReadFile(entries[0])
	if err != nil {
		t.Fatal(err)
	}

	if len(repaired) != len(valid) {
		t.Errorf("entry size = %d after repair, want %d", len(repaired), len(valid))
	}

	if _, err := os.Stat(other); err != nil {
		t.Errorf("the repair removed another entry: %v", err)
	}

	assertOnlyCache(t, filepath.Dir(dir))
}

// TestCachedRuntimeConfigSurvivesFailedRepair corrupts an entry of a cache that
// cannot be written: the configuration must work nonetheless.
func TestCachedRuntimeConfigSurvivesFailedRepair(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}

	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "wasm")

	if _, err := cachedRuntimeConfig(ctx, dir, wazero.NewRuntimeConfig(), minimalWASM); err != nil {
		t.Fatalf("%+v", err)
	}

	entries := cacheEntries(t, dir)
	if len(entries) != 1 {
		t.Skipf("no compiler on this platform: cache entries = %v", entries)
	}

	if err := os.Truncate(entries[0], 10); err != nil {
		t.Fatal(err)
	}

	versioned := filepath.Dir(entries[0])
	if err := os.Chmod(versioned, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(versioned, 0o700) })

	cfg, err := cachedRuntimeConfig(ctx, dir, wazero.NewRuntimeConfig(), minimalWASM)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	assertRuns(t, cfg)

	if remaining := cacheEntries(t, dir); len(remaining) != 1 {
		t.Errorf("cache entries = %v, want the former one", remaining)
	}

	assertOnlyCache(t, filepath.Dir(dir))
}

// TestCachedRuntimeConfigSweepsKilledRepairs follows a repair killed by a signal:
// the next command keeps its directory, too recent, and a later one, which has
// nothing to repair, removes it.
func TestCachedRuntimeConfigSweepsKilledRepairs(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "wasm")

	orphan := filepath.Join(root, "wasm-123", "wazero")
	if err := os.MkdirAll(orphan, 0o700); err != nil {
		t.Fatal(err)
	}

	run := func() {
		t.Helper()
		if _, err := cachedRuntimeConfig(context.Background(), dir, wazero.NewRuntimeConfig(), minimalWASM); err != nil {
			t.Fatalf("%+v", err)
		}
	}

	run()
	if _, err := os.Stat(orphan); err != nil {
		t.Errorf("a recent repair was removed: %v", err)
	}

	old := time.Now().Add(-2 * staleRepairAge)
	if err := os.Chtimes(filepath.Dir(orphan), old, old); err != nil {
		t.Fatal(err)
	}

	run()
	assertOnlyCache(t, root)
}

func TestRemoveStaleRepairs(t *testing.T) {
	root := t.TempDir()
	old := time.Now().Add(-2 * staleRepairAge)

	for name, modTime := range map[string]time.Time{
		"wasm":     old, // the cache itself
		"wasm-old": old,
		"wasm-new": time.Now(),
		"other":    old,
	} {
		path := filepath.Join(root, name)
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, modTime, modTime); err != nil {
			t.Fatal(err)
		}
	}

	removeStaleRepairs(context.Background(), filepath.Join(root, "wasm"))

	siblings, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}

	var names []string
	for _, sibling := range siblings {
		names = append(names, sibling.Name())
	}

	if want := []string{"other", "wasm", "wasm-new"}; !slices.Equal(names, want) {
		t.Errorf("remaining directories = %v, want %v", names, want)
	}
}

// A full disk takes the same path as a read-only cache: both make wazero fail to
// write the entry. It was checked by hand, on a 2 MB tmpfs mounted in a user
// namespace (unshare -rm), which is too small for the SQLite build.
func TestCachedRuntimeConfigSurvivesReadOnlyCache(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}

	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "wasm")

	if _, err := cachedRuntimeConfig(ctx, dir, wazero.NewRuntimeConfig(), minimalWASM); err != nil {
		t.Fatalf("%+v", err)
	}

	entries := cacheEntries(t, dir)
	if len(entries) != 1 {
		t.Skipf("no compiler on this platform: cache entries = %v", entries)
	}

	if err := os.Remove(entries[0]); err != nil {
		t.Fatal(err)
	}

	versioned := filepath.Dir(entries[0])
	if err := os.Chmod(versioned, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(versioned, 0o700) })

	cfg, err := cachedRuntimeConfig(ctx, dir, wazero.NewRuntimeConfig(), minimalWASM)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	assertRuns(t, cfg)
}

func TestCachedRuntimeConfigWithoutDirectory(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := cachedRuntimeConfig(context.Background(), filepath.Join(file, "wasm"), wazero.NewRuntimeConfig(), minimalWASM); err == nil {
		t.Error("expected an error when the directory cannot be created")
	}
}

// TestCachedRuntimeConfigKeepsTheCacheOnOtherFailures checks that a compilation
// failing for a reason of its own leaves the shared cache alone.
func TestCachedRuntimeConfigKeepsTheCacheOnOtherFailures(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()

	for name, tc := range map[string]struct {
		ctx    context.Context
		binary []byte
	}{
		// The SQLite build is not in the cache, so it has to be compiled.
		"interrupted":    {ctx: canceled, binary: sqlite3.Binary},
		"invalid module": {ctx: context.Background(), binary: minimalWASM[:len(minimalWASM)-1]},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "wasm")

			if _, err := cachedRuntimeConfig(context.Background(), dir, wazero.NewRuntimeConfig(), minimalWASM); err != nil {
				t.Fatalf("%+v", err)
			}

			entries := cacheEntries(t, dir)
			if len(entries) != 1 {
				t.Skipf("no compiler on this platform: cache entries = %v", entries)
			}

			if _, err := cachedRuntimeConfig(tc.ctx, dir, wazero.NewRuntimeConfig(), tc.binary); err == nil {
				t.Error("expected an error")
			}

			if _, err := os.Stat(entries[0]); err != nil {
				t.Errorf("the cache was reset: %v", err)
			}

			assertOnlyCache(t, root)
		})
	}
}

// assertOnlyCache checks that no temporary directory is left next to the cache.
func assertOnlyCache(t *testing.T, root string) {
	t.Helper()

	siblings, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}

	if len(siblings) != 1 {
		t.Errorf("the cache directory has siblings: %v", siblings)
	}
}
