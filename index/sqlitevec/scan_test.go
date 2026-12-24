package sqlitevec

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/bornholm/amoxtli/index"
	"github.com/ncruces/go-sqlite3"
	"github.com/pkg/errors"

	sqlite_vec "github.com/bornholm/amoxtli/index/sqlitevec/internal/vec"
)

const scanTestSize = 12

func openScanIndex(t *testing.T, path string, cacheSize int64) *Index {
	t.Helper()

	idx, err := NewIndexAtPath(path, &keywordClient{},
		WithEmbeddingsModel("mock"),
		WithVectorSize(scanTestSize),
		WithReadPoolSize(1),
		WithVectorCacheSize(cacheSize),
	)
	if err != nil {
		t.Fatalf("could not open index: %+v", err)
	}
	t.Cleanup(func() { _ = idx.Close() })

	return idx
}

func randomVector(r *rand.Rand) []float32 {
	v := make([]float32, scanTestSize)
	for n := range v {
		v[n] = float32(r.NormFloat64())
	}

	return v
}

// insertVectors writes count random vectors in a partition, one source each,
// with the metadata {"parity": "even"|"odd"}.
func insertVectors(t *testing.T, idx *Index, r *rand.Rand, partition string, count int) {
	t.Helper()

	ctx := context.Background()

	err := idx.withLockedRetry(ctx, func(ctx context.Context, conn *sqlite3.Conn) error {
		stmt, _, err := conn.Prepare(idx.insertVecSQL())
		if err != nil {
			return err
		}
		defer stmt.Close()

		for n := range count {
			source := fmt.Sprintf("mem://%s/%d", partition, r.Int63())
			parity := []string{"even", "odd"}[n%2]

			if err := conn.Exec(fmt.Sprintf(`
				INSERT INTO embeddings (source, section_id) VALUES ('%s', 'section');
				INSERT INTO embeddings_vec_map (embeddings_id, collection_id) VALUES (last_insert_rowid(), '%s');
			`, source, partition)); err != nil {
				return err
			}
			rowID := conn.LastInsertRowID()

			if err := writeDocumentMetadata(conn, source, map[string]any{"parity": parity}); err != nil {
				return err
			}

			blob, err := sqlite_vec.SerializeFloat32(randomVector(r))
			if err != nil {
				return err
			}
			if err := bindVecInsert(stmt, rowID, blob, partition, idx.hasCoarse()); err != nil {
				return err
			}
			if err := stmt.Exec(); err != nil {
				return err
			}
			if err := stmt.Reset(); err != nil {
				return err
			}
		}

		return nil
	})
	if err != nil {
		t.Fatalf("could not insert vectors: %+v", err)
	}
}

func execWriter(t *testing.T, idx *Index, sql string) {
	t.Helper()

	err := idx.withLockedRetry(context.Background(), func(ctx context.Context, conn *sqlite3.Conn) error {
		return conn.Exec(sql)
	})
	if err != nil {
		t.Fatalf("%s: %+v", sql, err)
	}
}

// vec0KNN is the reference: the same query answered by sqlite-vec itself.
func vec0KNN(t *testing.T, conn *sqlite3.Conn, query []float32, k int, partition string, parity string) []vecMatch {
	t.Helper()

	sql := "SELECT rowid, distance FROM embeddings_vec2 WHERE embedding MATCH ? AND k = ?"
	if partition != allPartitions {
		sql += fmt.Sprintf(" AND collection_id = '%s'", partition)
	}
	if parity != "" {
		sql += fmt.Sprintf(` AND rowid IN (
			SELECT m.id FROM embeddings_vec_map m
			JOIN embeddings e ON e.id = m.embeddings_id
			JOIN document_metadata dm ON dm.source = e.source
			WHERE json_extract(dm.metadata, '$.parity') = '%s')`, parity)
	}

	stmt, _, err := conn.Prepare(sql + " ORDER BY distance;")
	if err != nil {
		t.Fatal(err)
	}
	defer stmt.Close()

	blob, err := sqlite_vec.SerializeFloat32(query)
	if err != nil {
		t.Fatal(err)
	}
	if err := stmt.BindBlob(1, blob); err != nil {
		t.Fatal(err)
	}
	if err := stmt.BindInt(2, k); err != nil {
		t.Fatal(err)
	}

	var matches []vecMatch
	for stmt.Step() {
		matches = append(matches, vecMatch{rowID: stmt.ColumnInt64(0), distance: stmt.ColumnFloat(1)})
	}
	if err := stmt.Err(); err != nil {
		t.Fatal(err)
	}

	return matches
}

// assertSameAsVec0 compares the Go scan with sqlite-vec on a few queries, for
// each kind of restriction.
func assertSameAsVec0(t *testing.T, idx *Index, r *rand.Rand) {
	t.Helper()

	ctx := context.Background()

	conn, release, err := idx.acquireReader(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	for range 2 {
		embedding := make([]float64, scanTestSize)
		for n, v := range randomVector(r) {
			embedding[n] = float64(v)
		}

		query, err := idx.normalizeQuery(embedding)
		if err != nil {
			t.Fatal(err)
		}

		for _, partition := range []string{allPartitions, "a", "b", "missing"} {
			for _, parity := range []string{"", "odd", "neither"} {
				for _, k := range []int{1, 25, 3000} {
					var filter index.Filter
					if parity != "" {
						filter = index.Filter{index.Eq("parity", parity)}
					}

					got, err := idx.knnLeg(ctx, conn, query, k, partition, filter)
					if err != nil {
						t.Fatalf("scan failed: %+v", err)
					}

					want := vec0KNN(t, conn, query, k, partition, parity)
					name := fmt.Sprintf("partition=%q parity=%q k=%d", partition, parity, k)

					if len(got) != len(want) {
						t.Fatalf("%s: %d matches, want %d", name, len(got), len(want))
					}

					for n := range want {
						// Rows at nearly equal distances may swap: sums are not
						// accumulated in the same order.
						if math.Abs(got[n].distance-want[n].distance) > 1e-5 {
							t.Fatalf("%s: match %d = %+v, want %+v", name, n, got[n], want[n])
						}
						if !slices.ContainsFunc(want, func(m vecMatch) bool { return m.rowID == got[n].rowID }) && got[n].distance < want[len(want)-1].distance-1e-5 {
							t.Fatalf("%s: unexpected row %d", name, got[n].rowID)
						}
					}
				}
			}
		}
	}
}

func TestScanMatchesVec0(t *testing.T) {
	// One full block of 1024 vectors takes about 74 kB.
	for name, cacheSize := range map[string]int64{"cached": 0, "partly cached": 100_000, "uncached": -1} {
		t.Run(name, func(t *testing.T) {
			r := rand.New(rand.NewSource(1))
			idx := openScanIndex(t, filepath.Join(t.TempDir(), "index.sqlite"), cacheSize)

			assertSameAsVec0(t, idx, r) // empty index

			insertVectors(t, idx, r, "a", 2100)
			insertVectors(t, idx, r, "b", 40)
			insertVectors(t, idx, r, "", 40)
			assertSameAsVec0(t, idx, r)
			assertSameAsVec0(t, idx, r)

			// Holes, including a whole block, then slots filled again.
			execWriter(t, idx, "DELETE FROM embeddings_vec2 WHERE rowid % 3 = 0 OR rowid <= 1024;")
			assertSameAsVec0(t, idx, r)

			insertVectors(t, idx, r, "a", 300)
			assertSameAsVec0(t, idx, r)

			execWriter(t, idx, "DELETE FROM embeddings_vec2;")
			assertSameAsVec0(t, idx, r)

			if size := idx.vectors.size; size > max(cacheSize, 0) && cacheSize != 0 {
				t.Errorf("the cache holds %d bytes, over its budget of %d", size, cacheSize)
			}
		})
	}
}

// TestScanSeesOtherWriters checks that a cached index serves the writes made
// through another one, as when two processes share the file.
func TestScanSeesOtherWriters(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	path := filepath.Join(t.TempDir(), "index.sqlite")

	writer, reader := openScanIndex(t, path, 0), openScanIndex(t, path, 0)

	insertVectors(t, writer, r, "a", 50)
	assertSameAsVec0(t, reader, r)

	if len(reader.vectors.blocks) == 0 {
		t.Fatal("the reader did not cache anything")
	}

	insertVectors(t, writer, r, "a", 50)
	execWriter(t, writer, "DELETE FROM embeddings_vec2 WHERE rowid <= 10;")
	assertSameAsVec0(t, reader, r)
}

func TestVectorCacheKeepsTheRunningScan(t *testing.T) {
	block := func() *vecBlock { return &vecBlock{vectors: make([]float32, 25)} } // 100 bytes
	cache := newVectorCache(200)

	first := cache.startScan()
	if !cache.put(first, 1, block()) || !cache.put(first, 2, block()) {
		t.Fatal("blocks within the budget were not cached")
	}
	if cache.put(first, 3, block()) {
		t.Error("a scan evicted its own blocks")
	}

	second := cache.startScan()
	if cache.get(second, 2, nil, nil) == nil {
		t.Fatal("block 2 is missing")
	}
	if !cache.put(second, 3, block()) {
		t.Error("the block of a previous scan was not evicted")
	}
	if cache.get(second, 1, nil, nil) != nil || cache.get(second, 2, nil, nil) == nil {
		t.Error("the wrong block was evicted")
	}
	if cache.size != 200 {
		t.Errorf("size = %d, want 200", cache.size)
	}
}

func TestNormalizeQueryRejectsUnusableEmbedding(t *testing.T) {
	idx := openScanIndex(t, filepath.Join(t.TempDir(), "index.sqlite"), 0)

	withFirst := func(v float64) []float64 {
		embedding := make([]float64, scanTestSize)
		embedding[0] = v
		return embedding
	}

	for name, embedding := range map[string][]float64{
		"short":    make([]float64, scanTestSize-1),
		"zero":     withFirst(0),
		"NaN":      withFirst(math.NaN()),
		"infinite": withFirst(math.Inf(1)),
	} {
		if _, err := idx.normalizeQuery(embedding); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

// TestScanConcurrent runs searches in parallel on a shared cache, as the MCP
// server does, then along with a writer. It is meaningful under the race
// detector.
func TestScanConcurrent(t *testing.T) {
	ctx := context.Background()

	for name, cacheSize := range map[string]int64{"cached": 0, "partly cached": 100_000, "uncached": -1} {
		t.Run(name, func(t *testing.T) {
			r := rand.New(rand.NewSource(1))

			idx, err := NewIndexAtPath(filepath.Join(t.TempDir(), "index.sqlite"), &keywordClient{},
				WithEmbeddingsModel("mock"),
				WithVectorSize(scanTestSize),
				WithReadPoolSize(4),
				WithVectorCacheSize(cacheSize),
			)
			if err != nil {
				t.Fatalf("could not open index: %+v", err)
			}
			t.Cleanup(func() { _ = idx.Close() })

			insertVectors(t, idx, r, "a", 2100)
			insertVectors(t, idx, r, "b", 1100)

			search := func(query []float32, partition string, filter index.Filter) []vecMatch {
				conn, release, err := idx.acquireReader(ctx)
				if err != nil {
					t.Errorf("%+v", err)
					return nil
				}
				defer release()

				var matches []vecMatch
				err = retryOnConn(ctx, conn, func(ctx context.Context, conn *sqlite3.Conn) (err error) {
					matches, err = idx.knnLeg(ctx, conn, query, 25, partition, filter)
					return err
				})
				if err != nil {
					t.Errorf("%+v", err)
				}

				return matches
			}

			var searches []func() []vecMatch
			for _, partition := range []string{allPartitions, "a", "b"} {
				for _, filter := range []index.Filter{nil, {index.Eq("parity", "odd")}} {
					query := randomVector(r)
					searches = append(searches, func() []vecMatch { return search(query, partition, filter) })
				}
			}

			want := make([][]vecMatch, len(searches))
			for n, run := range searches {
				want[n] = run()
			}

			idx.vectors = newVectorCache(cacheSize)

			var wg sync.WaitGroup
			for worker := range 8 {
				wg.Go(func() {
					for n := range 3 * len(searches) {
						n = (n + worker) % len(searches)
						if got := searches[n](); !slices.Equal(got, want[n]) {
							t.Errorf("search %d: the results differ from a sequential run", n)
						}
					}
				})
			}
			wg.Wait()

			for worker := range 4 {
				wg.Go(func() {
					for n := range 2 * len(searches) {
						searches[(n+worker)%len(searches)]()
					}
				})
			}
			insertVectors(t, idx, r, "a", 200)
			wg.Wait()

			var size int64
			for _, block := range idx.vectors.blocks {
				size += block.size()
			}
			if size != idx.vectors.size || size > max(idx.vectors.maxSize, 0) {
				t.Errorf("the cache holds %d bytes, counts %d, for a budget of %d", size, idx.vectors.size, idx.vectors.maxSize)
			}
		})
	}
}

// TestScanReadsOneSnapshot replaces every vector while a search is running: the
// search must keep reading the rows and the vectors it started with.
func TestScanReadsOneSnapshot(t *testing.T) {
	ctx := context.Background()
	r := rand.New(rand.NewSource(1))
	path := filepath.Join(t.TempDir(), "index.sqlite")

	writer, reader := openScanIndex(t, path, -1), openScanIndex(t, path, -1)
	insertVectors(t, writer, r, "a", 100)

	conn, release, err := reader.acquireReader(ctx)
	if err != nil {
		t.Fatalf("%+v", err)
	}
	defer release()

	query := randomVector(r)
	scan := func(conn *sqlite3.Conn) []vecMatch {
		matches, err := reader.knnLeg(ctx, conn, query, 100, "a", nil)
		if err != nil {
			t.Fatalf("%+v", err)
		}
		return matches
	}

	var before []vecMatch

	// The same wrapper as Index.search.
	err = retryOnConn(ctx, conn, func(ctx context.Context, conn *sqlite3.Conn) error {
		before = scan(conn)

		refs, err := reader.listBlocks(conn, 1, "a")
		if err != nil {
			return err
		}

		execWriter(t, writer, "DELETE FROM embeddings_vec2;")
		insertVectors(t, writer, r, "a", 100)

		// The columns were read before the write, the vectors are read after.
		block := &vecBlock{validity: refs[0].validity, rowIDs: refs[0].rowIDs, ids: usedRowIDs(refs[0].validity, refs[0].rowIDs)}
		if err := reader.readVectors(conn, refs[0].id, block); err != nil {
			return err
		}

		nearest := nearestRows{k: 100}
		for n, id := range block.ids {
			nearest.add(id, squaredL2(query, block.vectors[n*scanTestSize:(n+1)*scanTestSize]))
		}
		if !slices.Equal(nearest.matches(), before) {
			t.Error("the vectors do not come from the snapshot of the rows")
		}

		if !slices.Equal(scan(conn), before) {
			t.Error("the search saw a write made after it started")
		}

		return nil
	})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if slices.Equal(scan(conn), before) {
		t.Error("the next search did not see the write")
	}
}

// TestCloseWaitsForSearches closes the index while a search holds a connection.
func TestCloseWaitsForSearches(t *testing.T) {
	ctx := context.Background()
	r := rand.New(rand.NewSource(1))
	idx := openScanIndex(t, filepath.Join(t.TempDir(), "index.sqlite"), 0)
	insertVectors(t, idx, r, "a", 50)

	conn, release, err := idx.acquireReader(ctx)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	closed := make(chan error, 1)
	go func() { closed <- idx.Close() }()
	<-idx.closed

	select {
	case <-closed:
		t.Error("the index was closed under a running search")
	case <-time.After(50 * time.Millisecond):
	}

	matches, err := idx.knnLeg(ctx, conn, randomVector(r), 10, allPartitions, nil)
	if err != nil || len(matches) != 10 {
		t.Errorf("the running search returned %d matches, error %v", len(matches), err)
	}
	release()

	if err := <-closed; err != nil {
		t.Errorf("%+v", err)
	}
	if err := idx.Close(); err != nil {
		t.Errorf("second Close: %+v", err)
	}

	if _, _, err := idx.acquireReader(ctx); !errors.Is(err, ErrClosed) {
		t.Errorf("search after Close: error = %v, want ErrClosed", err)
	}
	if _, err := idx.lockConn(ctx); !errors.Is(err, ErrClosed) {
		t.Errorf("write after Close: error = %v, want ErrClosed", err)
	}
}
