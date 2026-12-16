package gobi

import (
	"bytes"
	"fmt"
	"math"
	"strings"

	"github.com/apache/arrow-go/v18/arrow"
)

// Slice returns the length rows starting at offset, sharing f's
// buffers (no copy). A length running past the end stops at the last
// row, as Head does; offset must be in [0, NumRows] and length >= 0,
// else ErrRowOutOfRange. Release the result when done, independently
// of f.
func (f *Frame) Slice(offset, length int) (*Frame, error) {
	if offset < 0 || offset > f.NumRows() || length < 0 {
		return nil, fmt.Errorf("%w: Slice(%d, %d) on %d rows", ErrRowOutOfRange, offset, length, f.NumRows())
	}
	end := offset + min(length, f.NumRows()-offset)
	return f.slice(int64(offset), int64(end)), nil
}

// Partition is one group of rows from PartitionBy: the key values the
// rows share (one per key column, in key order; nil for a null key)
// and the rows themselves.
type Partition struct {
	Keys  []any
	Frame *Frame
}

// PartitionBy splits f into one Frame per distinct combination of the
// key columns' values (Polars' partition_by). Partitions come in
// ascending key order, nulls last; within one, rows keep f's order.
// Keys are kept as columns.
//
// The cost is one copy of f, not one per partition: f is sorted once
// by the keys (stable), and each partition is a zero-copy slice of
// that sorted copy. Each Partition.Frame holds its own references, so
// release every one; the sorted copy is freed with the last of them.
//
// To write one Parquet file per key, or one row group per key, hand
// each partition to parquetio (Write / NewWriter + EndRowGroup):
//
//	parts, err := f.PartitionBy("h3_0")
//	for _, p := range parts {
//	    err = w.Write(p.Frame)
//	    w.EndRowGroup()
//	    p.Frame.Release()
//	}
//
// Key columns can be of any type SortBy accepts. NaN keys form one
// partition (after the other values), as do null keys.
func (f *Frame) PartitionBy(keys ...string) ([]Partition, error) {
	if len(keys) == 0 {
		return nil, fmt.Errorf("gobi: PartitionBy requires at least one key")
	}
	if f.NumRows() == 0 {
		return nil, nil
	}
	sortKeys := make([]SortKey, len(keys))
	for i, k := range keys {
		sortKeys[i] = SortKey{Column: k}
	}
	sorted, err := f.SortBy(sortKeys...)
	if err != nil {
		return nil, fmt.Errorf("gobi: PartitionBy: %w", err)
	}
	defer sorted.Release()

	keyChunks := make([][]arrow.Array, len(keys))
	for i, k := range keys {
		s, err := sorted.Column(k)
		if err != nil {
			return nil, err
		}
		keyChunks[i] = s.col.Data().Chunks()
	}
	rowKey := func(row int) ([]any, error) {
		vals := make([]any, len(keys))
		for i, chunks := range keyChunks {
			arr, local := locateChunk(chunks, row)
			v, err := readArrayScalar(arr, local)
			if err != nil {
				return nil, fmt.Errorf("gobi: PartitionBy key %q row %d: %w", keys[i], row, err)
			}
			// Strings and bytes alias the Arrow buffer; Keys must
			// outlive the partitions' release, so copy them.
			switch x := v.(type) {
			case string:
				v = strings.Clone(x)
			case []byte:
				v = bytes.Clone(x)
			}
			vals[i] = v
		}
		return vals, nil
	}

	var out []Partition
	release := func() {
		for _, p := range out {
			p.Frame.Release()
		}
	}
	start := 0
	cur, err := rowKey(0)
	if err != nil {
		return nil, err
	}
	n := sorted.NumRows()
	for row := 1; row <= n; row++ {
		var next []any
		if row < n {
			if next, err = rowKey(row); err != nil {
				release()
				return nil, err
			}
			if keysEqual(cur, next) {
				continue
			}
		}
		out = append(out, Partition{Keys: cur, Frame: sorted.slice(int64(start), int64(row))})
		start, cur = row, next
	}
	return out, nil
}

// locateChunk maps a row across chunks laid end to end to (chunk,
// local row). Partition keys come from a sorted (single-chunk) copy,
// so this is a direct hit in practice.
func locateChunk(chunks []arrow.Array, row int) (arrow.Array, int) {
	for _, c := range chunks {
		if row < c.Len() {
			return c, row
		}
		row -= c.Len()
	}
	return chunks[len(chunks)-1], row
}

// keysEqual compares two rows' key values for partitioning: nil (null)
// equals nil, NaN equals NaN, and []byte compares by content.
func keysEqual(a, b []any) bool {
	for i := range a {
		if !keyValueEqual(a[i], b[i]) {
			return false
		}
	}
	return true
}

func keyValueEqual(a, b any) bool {
	switch x := a.(type) {
	case nil:
		return b == nil
	case []byte:
		y, ok := b.([]byte)
		return ok && bytes.Equal(x, y)
	case float64:
		y, ok := b.(float64)
		return ok && (x == y || (math.IsNaN(x) && math.IsNaN(y)))
	case float32:
		y, ok := b.(float32)
		return ok && (x == y || (x != x && y != y))
	}
	return a == b
}
