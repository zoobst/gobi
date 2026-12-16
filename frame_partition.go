package gobi

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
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
// rows share (one per key column, in key order) and the rows
// themselves.
//
// A key is nil for a null, else a Go value that owns its memory:
// int8…int64 / uint8…uint64, float32 / float64, bool, string, []byte
// (binary types), and Arrow's value types for the rest —
// arrow.Timestamp, arrow.Date32 / Date64, arrow.Time32 / Time64,
// arrow.Duration, float16.Num, decimal128.Num / decimal256.Num.
// Dictionary-encoded keys give their dictionary's value.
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
// Key columns can be of any type SortBy accepts, and rows share a
// partition exactly when SortBy's comparison ties them: NaN keys form
// one partition (after the other values), as do null keys.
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

	// Group with the comparators the sort used, so "same key" means
	// exactly what the sort meant by it — for every type SortBy
	// accepts, and for nulls and NaNs however they are encoded.
	arrs := make([]arrow.Array, len(keys))
	cmps := make([]rowComparator, len(keys))
	for i, k := range keys {
		s, err := sorted.Column(k)
		if err != nil {
			return nil, err
		}
		arr, release, err := seriesAsArray(s)
		if err != nil {
			return nil, fmt.Errorf("gobi: PartitionBy key %q: %w", k, err)
		}
		defer release()
		if cmps[i], err = arrayComparator(arr, false); err != nil {
			return nil, fmt.Errorf("gobi: PartitionBy key %q: %w", k, err)
		}
		arrs[i] = arr
	}
	sameKey := func(a, b int) bool {
		for _, cmp := range cmps {
			if cmp(a, b) != 0 {
				return false
			}
		}
		return true
	}

	var out []Partition
	n := sorted.NumRows()
	start := 0
	for row := 1; row <= n; row++ {
		if row < n && sameKey(row-1, row) {
			continue
		}
		vals := make([]any, len(keys))
		for i, arr := range arrs {
			v, err := partitionKeyValue(arr, start)
			if err != nil {
				for _, p := range out {
					p.Frame.Release()
				}
				return nil, fmt.Errorf("gobi: PartitionBy key %q: %w", keys[i], err)
			}
			vals[i] = v
		}
		out = append(out, Partition{Keys: vals, Frame: sorted.slice(int64(start), int64(row))})
		start = row
	}
	return out, nil
}

// partitionKeyValue reads row i of a key column as a Go value that
// owns its memory: nil for a null (including a dictionary index that
// points at a null entry). Covers every type arrayComparator sorts.
func partitionKeyValue(arr arrow.Array, i int) (any, error) {
	arr, i = resolveDictionary(arr, i)
	if arr.IsNull(i) {
		return nil, nil
	}
	switch a := arr.(type) {
	case *array.String:
		return strings.Clone(a.Value(i)), nil
	case *array.LargeString:
		return strings.Clone(a.Value(i)), nil
	case *array.StringView:
		return strings.Clone(a.Value(i)), nil
	case *array.Binary:
		return bytes.Clone(a.Value(i)), nil
	case *array.LargeBinary:
		return bytes.Clone(a.Value(i)), nil
	case *array.BinaryView:
		return bytes.Clone(a.Value(i)), nil
	case *array.FixedSizeBinary:
		return bytes.Clone(a.Value(i)), nil
	case *array.Date32:
		return a.Value(i), nil
	case *array.Date64:
		return a.Value(i), nil
	case *array.Time32:
		return a.Value(i), nil
	case *array.Time64:
		return a.Value(i), nil
	case *array.Duration:
		return a.Value(i), nil
	case *array.Float16:
		return a.Value(i), nil
	case *array.Decimal128:
		return a.Value(i), nil
	case *array.Decimal256:
		return a.Value(i), nil
	case *array.Null:
		return nil, nil
	}
	return readArrayScalar(arr, i)
}
