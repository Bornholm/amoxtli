package runtime

import (
	"context"
	"os"
	"path/filepath"
	"testing"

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
}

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

func TestCachedRuntimeConfigKeepsTheCacheWhenInterrupted(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "wasm")

	if _, err := cachedRuntimeConfig(context.Background(), dir, wazero.NewRuntimeConfig(), minimalWASM); err != nil {
		t.Fatalf("%+v", err)
	}

	entries := cacheEntries(t, dir)
	if len(entries) != 1 {
		t.Skipf("no compiler on this platform: cache entries = %v", entries)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// The SQLite build is not in the cache, so it has to be compiled.
	if _, err := cachedRuntimeConfig(ctx, dir, wazero.NewRuntimeConfig(), sqlite3.Binary); err == nil {
		t.Error("expected an error when the compilation is interrupted")
	}

	if _, err := os.Stat(entries[0]); err != nil {
		t.Errorf("the cache was reset: %v", err)
	}
}
