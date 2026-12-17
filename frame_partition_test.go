package gobi

import (
	"context"
	"encoding/base64"
	"errors"
	"math"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/memory"
)

// frameT builds a Frame from series, releasing each caller reference
// and the Frame at test cleanup.
func frameT(t *testing.T, series ...Series) *Frame {
	t.Helper()
	f, err := NewFrameFromSeries(series...)
	for _, s := range series {
		if s.Column() != nil {
			s.Column().Release()
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Release)
	return f
}

func ints(t *testing.T, f *Frame, col string) []int64 {
	t.Helper()
	s, err := f.Column(col)
	if err != nil {
		t.Fatal(err)
	}
	v, err := s.Int64s()
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestFrameSlice(t *testing.T) {
	f := frameT(t, NewInt64Series("x", []int64{0, 1, 2, 3, 4}, nil))
	for _, tc := range []struct {
		off, n int
		want   []int64
	}{{1, 2, []int64{1, 2}}, {3, 99, []int64{3, 4}}, {5, 1, []int64{}}, {0, 0, []int64{}}} {
		s, err := f.Slice(tc.off, tc.n)
		if err != nil {
			t.Fatalf("Slice(%d, %d): %v", tc.off, tc.n, err)
		}
		if got := ints(t, s, "x"); !slices.Equal(got, tc.want) {
			t.Errorf("Slice(%d, %d) = %v, want %v", tc.off, tc.n, got, tc.want)
		}
		s.Release()
	}
	for _, bad := range [][2]int{{-1, 1}, {6, 0}, {0, -1}} {
		if _, err := f.Slice(bad[0], bad[1]); !errors.Is(err, ErrRowOutOfRange) {
			t.Errorf("Slice%v: err = %v", bad, err)
		}
	}
	// The slice outlives the source frame's release.
	g, _ := NewFrameFromSeries(NewInt64Series("x", []int64{7, 8, 9}, nil))
	s, _ := g.Slice(1, 2)
	g.Release()
	if got := ints(t, s, "x"); !slices.Equal(got, []int64{8, 9}) {
		t.Errorf("after source release: %v", got)
	}
	s.Release()
}

func TestPartitionBy(t *testing.T) {
	f := frameT(t,
		NewStringSeries("k", []string{"b", "a", "b", "", "a", "c"}, []bool{true, true, true, false, true, true}),
		NewInt64Series("n", []int64{2, 1, 2, 9, 1, 3}, nil),
		NewInt64Series("row", []int64{0, 1, 2, 3, 4, 5}, nil),
	)
	parts, err := f.PartitionBy("k")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		for _, p := range parts {
			p.Frame.Release()
		}
	}()
	type got struct {
		key  any
		rows []int64
	}
	var all []got
	for _, p := range parts {
		all = append(all, got{p.Keys[0], ints(t, p.Frame, "row")})
	}
	want := []got{{"a", []int64{1, 4}}, {"b", []int64{0, 2}}, {"c", []int64{5}}, {nil, []int64{3}}}
	if len(all) != len(want) {
		t.Fatalf("partitions %v, want %v", all, want)
	}
	for i := range want {
		if all[i].key != want[i].key || !slices.Equal(all[i].rows, want[i].rows) {
			t.Errorf("partition %d = %v, want %v", i, all[i], want[i])
		}
	}

	// Two keys; keys stay usable after every partition is released.
	two, err := f.PartitionBy("k", "n")
	if err != nil {
		t.Fatal(err)
	}
	keys := make([][]any, len(two))
	for i, p := range two {
		keys[i] = p.Keys
		p.Frame.Release()
	}
	if len(keys) != 4 || keys[0][0] != "a" || keys[0][1] != int64(1) || keys[3][0] != nil {
		t.Errorf("two-key partitions: %v", keys)
	}

	// NaN keys form one partition, after the numbers.
	nf := frameT(t, NewFloat64Series("x", []float64{math.NaN(), 1, math.NaN(), 1}, nil))
	np, err := nf.PartitionBy("x")
	if err != nil {
		t.Fatal(err)
	}
	if len(np) != 2 || np[0].Keys[0] != 1.0 || np[0].Frame.NumRows() != 2 || np[1].Frame.NumRows() != 2 {
		t.Errorf("NaN partitions: %d", len(np))
	}
	for _, p := range np {
		p.Frame.Release()
	}

	if _, err := f.PartitionBy(); err == nil {
		t.Error("no keys: no error")
	}
	if _, err := f.PartitionBy("nope"); !errors.Is(err, ErrColumnNotFound) {
		t.Errorf("missing key: err = %v", err)
	}
	empty, _ := f.Slice(0, 0)
	defer empty.Release()
	if p, err := empty.PartitionBy("k"); err != nil || len(p) != 0 {
		t.Errorf("empty: %v, %v", p, err)
	}
}

func TestCast_Timestamp(t *testing.T) {
	db := array.NewDate32Builder(memory.DefaultAllocator)
	db.Append(arrow.Date32FromTime(time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)))
	db.AppendNull()
	date := SeriesFromArray(arrow.Field{Name: "d", Type: arrow.FixedWidthTypes.Date32, Nullable: true}, db.NewArray())
	db.Release()
	far, err := NewTimestampSeriesUnit("far", []time.Time{time.Date(3000, 1, 1, 0, 0, 0, 0, time.UTC), {}}, []bool{true, false}, arrow.Second)
	if err != nil {
		t.Fatal(err)
	}
	fine, err := NewTimestampSeriesUnit("fine", []time.Time{time.Unix(1, 999_999), time.Unix(-1, -999_999)}, nil, arrow.Nanosecond)
	if err != nil {
		t.Fatal(err)
	}
	f := frameT(t, NewInt64Series("i", []int64{1_700_000_000_123, 0}, []bool{true, false}), date, far, fine)

	cast := func(col string, unit arrow.TimeUnit, tz string) ([]time.Time, []bool, error) {
		out, err := f.Lazy().Select(Col(col).Cast(&arrow.TimestampType{Unit: unit, TimeZone: tz})).Collect()
		if err != nil {
			return nil, nil, err
		}
		defer out.Release()
		s, _ := out.Column(out.ColumnNames()[0])
		if tt := s.DataType().(*arrow.TimestampType); tt.Unit != unit || tt.TimeZone != tz {
			t.Errorf("%s: type %s", col, tt)
		}
		v, nulls, err := s.AsTimes()
		return v, nulls, err
	}
	v, nulls, err := cast("i", arrow.Millisecond, "UTC")
	if err != nil || v[0].UnixMilli() != 1_700_000_000_123 || !nulls[1] {
		t.Errorf("Int64 → ms: %v %v %v", v, nulls, err)
	}
	v, nulls, err = cast("d", arrow.Microsecond, "")
	if err != nil || !v[0].Equal(time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)) || !nulls[1] {
		t.Errorf("Date32 → us: %v %v %v", v, nulls, err)
	}
	v, _, err = cast("far", arrow.Millisecond, "America/New_York")
	if err != nil || !v[0].Equal(time.Date(3000, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("s → ms, relabeled zone keeps the instant: %v %v", v, err)
	}
	if _, _, err := cast("far", arrow.Nanosecond, "UTC"); !errors.Is(err, ErrExprTypeMismatch) {
		t.Errorf("s → ns overflow: err = %v", err)
	}
	// ns → ms truncates toward zero.
	v, _, err = cast("fine", arrow.Millisecond, "")
	if err != nil || v[0].UnixMilli() != 1000 || v[1].UnixMilli() != -1000 {
		t.Errorf("ns → ms: %v %v", v, err)
	}

	s := frameT(t, NewStringSeries("s", []string{"2024-01-01"}, nil), NewFloat64Series("x", []float64{1}, nil))
	for col, hint := range map[string]string{"s": "StrToTime", "x": "Timestamp targets take"} {
		_, err := s.Lazy().Select(Col(col).Cast(&arrow.TimestampType{Unit: arrow.Second})).Collect()
		if !errors.Is(err, ErrExprTypeMismatch) || !strings.Contains(err.Error(), hint) {
			t.Errorf("%s → Timestamp: err = %v", col, err)
		}
	}
}

func TestCollectChunksFunc(t *testing.T) {
	const n = 3*defaultBatchRows + 17
	vals := make([]int64, n)
	for i := range vals {
		vals[i] = int64(i)
	}
	f := frameT(t, NewInt64Series("x", vals, nil))
	lf := f.Lazy().Filter(Col("x").Ge(Lit(int64(10)))).WithColumn("y", Col("x").Mul(Lit(int64(2))))

	rows, batches := 0, 0
	var sum int64
	if err := lf.CollectChunksFunc(func(b *Frame) error {
		batches++
		rows += b.NumRows()
		for _, y := range ints(t, b, "y") {
			sum += y
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want := int64(0)
	for i := int64(10); i < n; i++ {
		want += 2 * i
	}
	if rows != n-10 || sum != want || batches < 2 {
		t.Errorf("rows %d sum %d batches %d; want %d rows, sum %d, >1 batch", rows, sum, batches, n-10, want)
	}

	stop := errors.New("stop")
	if err := lf.CollectChunksFunc(func(*Frame) error { return stop }); !errors.Is(err, ErrChunksAborted) || !errors.Is(err, stop) {
		t.Errorf("abort: err = %v", err)
	}
	if err := f.Lazy().SelectCols("nope").CollectChunksFunc(func(*Frame) error { return nil }); !errors.Is(err, ErrColumnNotFound) {
		t.Errorf("plan error: err = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := lf.CollectChunksFuncContext(ctx, func(*Frame) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled: err = %v", err)
	}
}

// TestPartitionBy_EverySortableType — every key type SortBy accepts
// partitions too: two distinct values (one repeated) and a null give
// three partitions, with a non-nil key for each value.
func TestPartitionBy_EverySortableType(t *testing.T) {
	pool := memory.DefaultAllocator
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	for _, tc := range []struct {
		dt   arrow.DataType
		a, b string // JSON literals, a < b
	}{
		{arrow.PrimitiveTypes.Int8, "1", "2"},
		{arrow.PrimitiveTypes.Int16, "1", "2"},
		{arrow.PrimitiveTypes.Int32, "1", "2"},
		{arrow.PrimitiveTypes.Int64, "1", "2"},
		{arrow.PrimitiveTypes.Uint8, "1", "2"},
		{arrow.PrimitiveTypes.Uint16, "1", "2"},
		{arrow.PrimitiveTypes.Uint32, "1", "2"},
		{arrow.PrimitiveTypes.Uint64, "1", "2"},
		{arrow.PrimitiveTypes.Float32, "1.5", "2.5"},
		{arrow.PrimitiveTypes.Float64, "1.5", "2.5"},
		{arrow.FixedWidthTypes.Float16, "1.5", "2.5"},
		{arrow.FixedWidthTypes.Boolean, "false", "true"},
		{arrow.BinaryTypes.String, `"a"`, `"b"`},
		{arrow.BinaryTypes.LargeString, `"a"`, `"b"`},
		{arrow.BinaryTypes.StringView, `"a"`, `"b"`},
		{arrow.BinaryTypes.Binary, `"` + b64("a") + `"`, `"` + b64("b") + `"`},
		{arrow.BinaryTypes.LargeBinary, `"` + b64("a") + `"`, `"` + b64("b") + `"`},
		{arrow.BinaryTypes.BinaryView, `"` + b64("a") + `"`, `"` + b64("b") + `"`},
		{&arrow.FixedSizeBinaryType{ByteWidth: 1}, `"` + b64("a") + `"`, `"` + b64("b") + `"`},
		{arrow.FixedWidthTypes.Date32, `"2024-01-01"`, `"2024-01-02"`},
		{arrow.FixedWidthTypes.Date64, `"2024-01-01"`, `"2024-01-02"`},
		{arrow.FixedWidthTypes.Time32s, `"01:00:00"`, `"02:00:00"`},
		{arrow.FixedWidthTypes.Time64us, `"01:00:00"`, `"02:00:00"`},
		{arrow.FixedWidthTypes.Duration_ms, "1", "2"},
		{&arrow.TimestampType{Unit: arrow.Second, TimeZone: "UTC"}, `"2024-01-01T00:00:00Z"`, `"2024-01-02T00:00:00Z"`},
		{&arrow.Decimal128Type{Precision: 10, Scale: 2}, `"1.50"`, `"2.50"`},
		{&arrow.Decimal256Type{Precision: 40, Scale: 2}, `"1.50"`, `"2.50"`},
		{&arrow.DictionaryType{IndexType: arrow.PrimitiveTypes.Int8, ValueType: arrow.BinaryTypes.String}, `"a"`, `"b"`},
	} {
		js := "[" + tc.b + "," + tc.a + ",null," + tc.b + "]"
		arr, _, err := array.FromJSON(pool, tc.dt, strings.NewReader(js))
		if err != nil {
			t.Errorf("%s: build: %v", tc.dt, err)
			continue
		}
		f := frameT(t, SeriesFromArray(arrow.Field{Name: "k", Type: tc.dt, Nullable: true}, arr), NewInt64Series("row", []int64{0, 1, 2, 3}, nil))
		parts, err := f.PartitionBy("k")
		if err != nil {
			t.Errorf("%s: %v", tc.dt, err)
			continue
		}
		var rows [][]int64
		for _, p := range parts {
			rows = append(rows, ints(t, p.Frame, "row"))
			p.Frame.Release()
		}
		if len(parts) != 3 || parts[0].Keys[0] == nil || parts[1].Keys[0] == nil || parts[2].Keys[0] != nil ||
			!slices.Equal(rows[0], []int64{1}) || !slices.Equal(rows[1], []int64{0, 3}) || !slices.Equal(rows[2], []int64{2}) {
			t.Errorf("%s: partitions rows %v", tc.dt, rows)
		}
	}
}

// TestPartitionBy_DictionaryNullEncodings — a null dictionary index
// and a valid index pointing at a null entry are the same key: with a
// second key they must not come back as duplicate partitions.
func TestPartitionBy_DictionaryNullEncodings(t *testing.T) {
	pool := memory.DefaultAllocator
	db := array.NewStringBuilder(pool)
	db.Append("a")
	db.AppendNull() // entry 1 is null
	dict := db.NewArray()
	db.Release()
	ib := array.NewInt32Builder(pool)
	// rows: entry-null, index-null, entry-null, index-null, "a"
	ib.Append(1)
	ib.AppendNull()
	ib.Append(1)
	ib.AppendNull()
	ib.Append(0)
	idx := ib.NewArray()
	ib.Release()
	dt := &arrow.DictionaryType{IndexType: arrow.PrimitiveTypes.Int32, ValueType: arrow.BinaryTypes.String}
	darr := array.NewDictionaryArray(dt, idx, dict)
	idx.Release()
	dict.Release()
	f := frameT(t,
		SeriesFromArray(arrow.Field{Name: "k", Type: dt, Nullable: true}, darr),
		NewInt64Series("n", []int64{1, 1, 2, 2, 1}, nil),
		NewInt64Series("row", []int64{0, 1, 2, 3, 4}, nil),
	)
	parts, err := f.PartitionBy("k", "n")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[[2]any]bool{}
	var rows [][]int64
	for _, p := range parts {
		key := [2]any{p.Keys[0], p.Keys[1]}
		if seen[key] {
			t.Errorf("duplicate partition for key %v", key)
		}
		seen[key] = true
		rows = append(rows, ints(t, p.Frame, "row"))
		p.Frame.Release()
	}
	want := [][]int64{{4}, {0, 1}, {2, 3}}
	if len(rows) != 3 || !slices.Equal(rows[0], want[0]) || !slices.Equal(rows[1], want[1]) || !slices.Equal(rows[2], want[2]) {
		t.Errorf("partitions %v, want %v", rows, want)
	}

	// SortBy agrees: both null encodings tie, so the second key orders them.
	sorted, err := f.SortBy(SortKey{Column: "k"}, SortKey{Column: "n", Descending: true})
	if err != nil {
		t.Fatal(err)
	}
	defer sorted.Release()
	if got := ints(t, sorted, "row"); !slices.Equal(got, []int64{4, 2, 3, 0, 1}) {
		t.Errorf("SortBy rows %v, want [4 2 3 0 1]", got)
	}
}

// TestCollectChunksFuncContext_CancelAtEnd — canceling in the callback
// on the last batch is still a cancellation, not success.
func TestCollectChunksFuncContext_CancelAtEnd(t *testing.T) {
	f := frameT(t, NewInt64Series("x", []int64{1, 2, 3}, nil))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	err := f.Lazy().Limit(1).CollectChunksFuncContext(ctx, func(*Frame) error {
		calls++
		cancel()
		return nil
	})
	if calls != 1 || !errors.Is(err, context.Canceled) {
		t.Errorf("calls %d, err = %v; want 1 call and context.Canceled", calls, err)
	}
}

// selectsBatch is a context for which a scan's select always takes
// the batch channel: Done never fires, and Err reports what the test
// set. A real context gets there by chance, when cancellation and the
// scan's last batch are ready together; this makes that deterministic.
// inSelect receives once per Done call, which the scan makes as it
// enters its select, after its own Err check.
type selectsBatch struct {
	context.Context
	canceled atomic.Bool
	inSelect chan struct{}
}

func (c *selectsBatch) Done() <-chan struct{} {
	c.inSelect <- struct{}{}
	return nil
}

func (c *selectsBatch) Err() error {
	if c.canceled.Load() {
		return context.Canceled
	}
	return nil
}

// TestCollectChunksFuncContext_CancelWithNoRows — a plan canceled
// while it runs, whose result is then empty, reports the cancellation:
// with no batch to hand over, the end of the stream is the only place
// left to notice it.
func TestCollectChunksFuncContext_CancelWithNoRows(t *testing.T) {
	f := frameT(t,
		NewInt64Series("k", []int64{1, 1, 2}, nil),
		NewInt64Series("x", []int64{1, 2, 3}, nil))
	for _, tc := range []struct {
		name string
		cond Expr
	}{
		{"streaming filter", Col("x").Lt(Lit(int64(0)))},
		{"materialized filter", Col("x").Sum().Over("k").Lt(Lit(int64(0)))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := &selectsBatch{Context: context.Background(), inSelect: make(chan struct{}, 16)}
			// The scan hands over its one batch, waits until the plan
			// has come back for more (the second select), and only then
			// cancels and ends: every check the operators make on the
			// way in has already passed.
			scan := NewScanNode("test", f.Schema(), nil, WithStreamRead(func(cb func(*Frame) error) error {
				if err := cb(f); err != nil {
					return err
				}
				for range 2 {
					select {
					case <-ctx.inSelect:
					case <-time.After(10 * time.Second):
						return errors.New("the plan never asked for a second batch")
					}
				}
				ctx.canceled.Store(true)
				return nil
			}))
			calls := 0
			err := NewLazyFrame(scan).Filter(tc.cond).CollectChunksFuncContext(ctx, func(*Frame) error {
				calls++
				return nil
			})
			if calls != 0 || !errors.Is(err, context.Canceled) {
				t.Errorf("calls %d, err = %v; want no calls and context.Canceled", calls, err)
			}
		})
	}
}
