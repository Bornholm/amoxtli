package sqlitevec

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"math"
	"slices"
	"sync"
	"unsafe"

	"github.com/bornholm/amoxtli/index"
	"github.com/ncruces/go-sqlite3"
	"github.com/pkg/errors"
)

// The exhaustive scan of the vectors runs in Go rather than in sqlite-vec: most
// of the time of a vec0 KNN query goes into reading the vectors back from the
// database, which vec0 does on every query, whereas they are kept in memory
// here.
//
// vec0 remains the storage. It keeps the vectors in blocks (its "chunks") of
// contiguous slots, one row per block in two shadow tables:
//
//   - embeddings_vec2_chunks: the partition, the bitmap of the slots in use
//     (validity) and the rowid held by each slot (rowids);
//   - embeddings_vec2_vector_chunks00: the float32 vectors of the slots.
//
// That layout is internal to sqlite-vec, but its build is embedded (see
// internal/vec), so it only changes along with this package.

// DefaultVectorCacheSize is the default memory budget of the vector cache. It
// holds about 16,000 vectors in 1024 dimensions.
const DefaultVectorCacheSize int64 = 64 << 20

// vecBlock is the content of one vec0 block, reduced to the slots in use. It is
// immutable once cached: concurrent scans share it.
type vecBlock struct {
	// validity and rowIDs are the raw columns the block was read with. rowids
	// come from an AUTOINCREMENT and a vector is never updated in place, so
	// equal columns mean equal vectors.
	validity []byte
	rowIDs   []byte
	// ids holds the rowid of each vector, vectors their concatenation.
	ids     []int64
	vectors []float32
	// lastScan is the last scan that used the block (guarded by the cache).
	lastScan uint64
}

func (b *vecBlock) size() int64 {
	return int64(len(b.validity) + len(b.rowIDs) + 8*cap(b.ids) + 4*cap(b.vectors))
}

// vectorCache keeps blocks in memory within a budget. It needs no invalidation:
// a scan looks blocks up with the columns it has just read in its own
// transaction, and a block modified since, even by another process, misses.
type vectorCache struct {
	mu      sync.Mutex
	maxSize int64
	size    int64
	scan    uint64
	blocks  map[int64]*vecBlock
}

func newVectorCache(maxSize int64) *vectorCache {
	if maxSize == 0 {
		maxSize = DefaultVectorCacheSize
	}

	return &vectorCache{maxSize: maxSize, blocks: map[int64]*vecBlock{}}
}

func (c *vectorCache) startScan() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.scan++

	return c.scan
}

// get returns the cached block, or nil when it is absent or outdated.
func (c *vectorCache) get(scan uint64, id int64, validity, rowIDs []byte) *vecBlock {
	c.mu.Lock()
	defer c.mu.Unlock()

	block, exists := c.blocks[id]
	if !exists || !bytes.Equal(block.validity, validity) || !bytes.Equal(block.rowIDs, rowIDs) {
		return nil
	}

	block.lastScan = max(block.lastScan, scan)

	return block
}

// put caches a block and reports whether it did. To make room it only evicts
// blocks the scan does not use: a scan larger than the budget would otherwise
// evict each block right before the next scan needs it.
func (c *vectorCache) put(scan uint64, id int64, block *vecBlock) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	if previous, exists := c.blocks[id]; exists {
		c.size -= previous.size()
		delete(c.blocks, id)
	}

	for c.size+block.size() > c.maxSize {
		var (
			oldestID int64
			oldest   *vecBlock
		)

		for id, candidate := range c.blocks {
			if candidate.lastScan < scan && (oldest == nil || candidate.lastScan < oldest.lastScan) {
				oldestID, oldest = id, candidate
			}
		}

		if oldest == nil {
			return false
		}

		c.size -= oldest.size()
		delete(c.blocks, oldestID)
	}

	block.lastScan = scan
	c.blocks[id] = block
	c.size += block.size()

	return true
}

// blockRef designates a block to scan; block is nil when the vectors have to be
// read from the database, from the given columns.
type blockRef struct {
	id       int64
	validity []byte
	rowIDs   []byte
	block    *vecBlock
}

// knnLeg returns the k vectors nearest to query (normalized, see
// normalizeQuery), restricted to a collection partition unless partition is
// allPartitions, nearest first. The scan is exhaustive and exact; partitioning
// is what bounds its cost.
//
// It takes several statements to read a block, so conn must be in a transaction
// (see retryOnConn) for them to see the same snapshot: otherwise a slot freed
// and filled again in between would give its vector to the former row.
func (i *Index) knnLeg(ctx context.Context, conn *sqlite3.Conn, query []float32, k int, partition string, filter index.Filter) ([]vecMatch, error) {
	// nil when there is no filter.
	eligible, err := eligibleRows(conn, filter, partition)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	if len(filter) > 0 && len(eligible) == 0 {
		return nil, nil
	}

	scan := i.vectors.startScan()

	refs, err := i.listBlocks(conn, scan, partition)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	nearest := nearestRows{k: k}

	// Reused by the blocks which are not cached.
	var vectors []float32

	for _, ref := range refs {
		if err := ctx.Err(); err != nil {
			return nil, errors.WithStack(err)
		}

		block := ref.block
		cached := block != nil
		if !cached {
			block = &vecBlock{validity: ref.validity, rowIDs: ref.rowIDs, ids: usedRowIDs(ref.validity, ref.rowIDs)}
		}

		if len(block.ids) == 0 || (eligible != nil && !slices.ContainsFunc(block.ids, eligible.has)) {
			continue
		}

		if !cached {
			block.vectors = vectors[:0]
			if err := i.readVectors(conn, ref.id, block); err != nil {
				return nil, errors.WithStack(err)
			}

			if i.vectors.put(scan, ref.id, block) {
				vectors = nil
			} else {
				vectors = block.vectors
			}
		}

		for n, id := range block.ids {
			if eligible != nil && !eligible.has(id) {
				continue
			}

			nearest.add(id, squaredL2(query, block.vectors[n*i.vectorSize:(n+1)*i.vectorSize]))
		}
	}

	return nearest.matches(), nil
}

// listBlocks lists the blocks of a partition, with their vectors when cached.
func (i *Index) listBlocks(conn *sqlite3.Conn, scan uint64, partition string) ([]blockRef, error) {
	sql := "SELECT chunk_id, validity, rowids FROM embeddings_vec2_chunks"
	if partition != allPartitions {
		sql += " WHERE partition00 = ?"
	}
	sql += " ORDER BY chunk_id;"

	stmt, _, err := conn.Prepare(sql)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	defer stmt.Close()

	if partition != allPartitions {
		if err := stmt.BindText(1, partition); err != nil {
			return nil, errors.WithStack(err)
		}
	}

	var refs []blockRef
	for stmt.Step() {
		// The raw columns are only valid until the next call on conn.
		id, validity, rowIDs := stmt.ColumnInt64(0), stmt.ColumnRawBlob(1), stmt.ColumnRawBlob(2)

		if len(rowIDs) != 8*8*len(validity) {
			return nil, errors.Errorf("sqlitevec: malformed vector block %d", id)
		}

		ref := blockRef{id: id, block: i.vectors.get(scan, id, validity, rowIDs)}
		if ref.block == nil {
			ref.validity, ref.rowIDs = bytes.Clone(validity), bytes.Clone(rowIDs)
		}

		refs = append(refs, ref)
	}
	if err := stmt.Err(); err != nil {
		return nil, errors.WithStack(err)
	}

	return refs, nil
}

func slotUsed(validity []byte, slot int) bool {
	return validity[slot/8]&(1<<(slot%8)) != 0
}

// usedRowIDs returns the rowids of the slots in use, in slot order. vec0 stores
// them in little-endian order whatever the host, as WASM memory is.
func usedRowIDs(validity, rowIDs []byte) []int64 {
	ids := make([]int64, 0, len(rowIDs)/8)
	for slot := range len(rowIDs) / 8 {
		if slotUsed(validity, slot) {
			ids = append(ids, int64(binary.LittleEndian.Uint64(rowIDs[8*slot:])))
		}
	}

	return ids
}

// readSlots is the number of vectors read at once from the database. SQLite
// goes through a buffer of its own, which stays in the CPU cache at a few
// hundred kilobytes and would not at the size of a block (4 MB in 1024
// dimensions).
const readSlots = 32

// littleEndian reports whether float32 values have in memory the byte order
// vec0 stores them in.
var littleEndian = binary.NativeEndian.Uint16([]byte{1, 0}) == 1

// readVectors reads the vectors of the slots in use into block.vectors, whose
// capacity is reused.
func (i *Index) readVectors(conn *sqlite3.Conn, id int64, block *vecBlock) error {
	blob, err := conn.OpenBlob("main", "embeddings_vec2_vector_chunks00", "vectors", id, false)
	if err != nil {
		return errors.WithStack(err)
	}
	defer blob.Close()

	// vec0 allocates every slot of a block upfront: stop after the last one in
	// use, which matters for small collections.
	slots := len(block.rowIDs) / 8
	for !slotUsed(block.validity, slots-1) {
		slots--
	}

	if size := slots * i.vectorSize; cap(block.vectors) < size {
		block.vectors = make([]float32, size)
	} else {
		block.vectors = block.vectors[:size]
	}

	// Read straight into the vectors rather than decoding from a buffer: on a
	// first search, decoding costs more than computing the distances.
	encoded := unsafe.Slice((*byte)(unsafe.Pointer(unsafe.SliceData(block.vectors))), 4*len(block.vectors))
	for piece := range slices.Chunk(encoded, readSlots*4*i.vectorSize) {
		if _, err := io.ReadFull(blob, piece); err != nil {
			return errors.WithStack(err)
		}
	}

	if !littleEndian {
		for n := range block.vectors {
			block.vectors[n] = math.Float32frombits(binary.LittleEndian.Uint32(encoded[4*n:]))
		}
	}

	if slots == len(block.ids) {
		return nil
	}

	// Close the gaps left by the free slots.
	next := 0
	for slot := range slots {
		if !slotUsed(block.validity, slot) {
			continue
		}
		copy(block.vectors[next:next+i.vectorSize], block.vectors[slot*i.vectorSize:])
		next += i.vectorSize
	}
	block.vectors = block.vectors[:next]

	return nil
}

// normalizeQuery applies to a query embedding what indexing applies to the
// stored vectors: truncation to the vector size, then normalization. It rejects
// a vector without a direction (zero, or holding a NaN or infinite value), which
// is at no meaningful distance of anything and would silently match nothing.
func (i *Index) normalizeQuery(embedding []float64) ([]float32, error) {
	if len(embedding) < i.vectorSize {
		return nil, errors.Errorf("sqlitevec: the query embedding has %d dimensions, the index expects at least %d", len(embedding), i.vectorSize)
	}

	query := toFloat32(embedding[:i.vectorSize])

	var sum float32
	for _, v := range query {
		sum += v * v
	}

	norm := float32(math.Sqrt(float64(sum)))
	if !(norm > 0) || math.IsInf(float64(norm), 0) {
		return nil, errors.New("sqlitevec: the query embedding cannot be normalized")
	}

	for n := range query {
		query[n] /= norm
	}

	return query, nil
}

// squaredL2 returns the squared euclidean distance of two vectors of the same
// size. Four independent sums let the CPU overlap the additions.
func squaredL2(a, b []float32) float32 {
	var s0, s1, s2, s3 float32

	b = b[:len(a)]

	n := 0
	for ; n+8 <= len(a); n += 8 {
		x, y := a[n:n+8:n+8], b[n:n+8:n+8]
		d0, d1, d2, d3 := x[0]-y[0], x[1]-y[1], x[2]-y[2], x[3]-y[3]
		d4, d5, d6, d7 := x[4]-y[4], x[5]-y[5], x[6]-y[6], x[7]-y[7]
		s0 += d0*d0 + d4*d4
		s1 += d1*d1 + d5*d5
		s2 += d2*d2 + d6*d6
		s3 += d3*d3 + d7*d7
	}

	for ; n < len(a); n++ {
		d := a[n] - b[n]
		s0 += d * d
	}

	return s0 + s1 + s2 + s3
}

type rowDistance struct {
	id      int64
	squared float32
}

// farther orders rows by distance, then by rowid so that results are stable.
func (r rowDistance) farther(other rowDistance) bool {
	return r.squared > other.squared || (r.squared == other.squared && r.id > other.id)
}

// nearestRows keeps the k nearest rows added, as a heap whose root is the
// farthest of them.
type nearestRows struct {
	k    int
	rows []rowDistance
}

func (h *nearestRows) add(id int64, squared float32) {
	row := rowDistance{id: id, squared: squared}

	// A zero vector cannot be normalized and is at distance NaN of everything.
	if h.k <= 0 || squared != squared {
		return
	}

	if len(h.rows) < h.k {
		h.rows = append(h.rows, row)
		for n := len(h.rows) - 1; n > 0; {
			parent := (n - 1) / 2
			if !h.rows[n].farther(h.rows[parent]) {
				break
			}
			h.rows[n], h.rows[parent] = h.rows[parent], h.rows[n]
			n = parent
		}
		return
	}

	if !h.rows[0].farther(row) {
		return
	}

	h.rows[0] = row
	for n := 0; ; {
		child := 2*n + 1
		if child >= len(h.rows) {
			break
		}
		if child+1 < len(h.rows) && h.rows[child+1].farther(h.rows[child]) {
			child++
		}
		if !h.rows[child].farther(h.rows[n]) {
			break
		}
		h.rows[n], h.rows[child] = h.rows[child], h.rows[n]
		n = child
	}
}

// matches returns the rows kept, nearest first. It consumes the heap.
func (h *nearestRows) matches() []vecMatch {
	slices.SortFunc(h.rows, func(a, b rowDistance) int {
		if a.farther(b) {
			return 1
		}
		return -1
	})

	matches := make([]vecMatch, 0, len(h.rows))
	for _, row := range h.rows {
		matches = append(matches, vecMatch{rowID: row.id, distance: math.Sqrt(float64(row.squared))})
	}

	return matches
}
