package parquetio_test

import (
	"bytes"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/memory"
	"github.com/apache/arrow-go/v18/parquet/file"
	"github.com/apache/arrow-go/v18/parquet/metadata"

	"github.com/zoobst/gobi"
	"github.com/zoobst/gobi/geometry"
	"github.com/zoobst/gobi/parquetio"
)

// arraysFrame builds a Frame from one array per field, taking over
// the arrays, and releases it at test cleanup.
func arraysFrame(t *testing.T, fields []arrow.Field, arrs []arrow.Array) *gobi.Frame {
	t.Helper()
	cols := make([]arrow.Column, len(fields))
	for i, a := range arrs {
		ch := arrow.NewChunked(a.DataType(), []arrow.Array{a})
		a.Release()
		cols[i] = *arrow.NewColumn(fields[i], ch)
		ch.Release()
	}
	f, err := gobi.NewFrame(arrow.NewSchema(fields, nil), cols) // takes over cols
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Release)
	return f
}

// pageIndexRows is what pageIndexFrame's columns hold, row by row, so
// a test can work out what each page's entry should say.
type pageIndexRows struct {
	id    []int64
	v     []float64 // NaN where the row is NaN
	vNull []bool
}

// pageIndexFrame is n rows of: id (ascending int64), v (float64 with
// nulls and NaNs, no order), name (1000 repeating strings), ts
// (ascending timestamp[us]) and a point geometry.
func pageIndexFrame(t *testing.T, n int) (*gobi.Frame, pageIndexRows) {
	t.Helper()
	pool := memory.DefaultAllocator
	idB := array.NewInt64Builder(pool)
	defer idB.Release()
	vB := array.NewFloat64Builder(pool)
	defer vB.Release()
	nameB := array.NewStringBuilder(pool)
	defer nameB.Release()
	tsType := &arrow.TimestampType{Unit: arrow.Microsecond, TimeZone: "UTC"}
	tsB := array.NewTimestampBuilder(pool, tsType)
	defer tsB.Release()
	gB := array.NewBinaryBuilder(pool, arrow.BinaryTypes.Binary)
	defer gB.Release()

	rows := pageIndexRows{id: make([]int64, n), v: make([]float64, n), vNull: make([]bool, n)}
	for i := range n {
		rows.id[i] = int64(i) * 3
		idB.Append(rows.id[i])
		switch {
		case i%7 == 3:
			rows.vNull[i] = true
			vB.AppendNull()
		case i%11 == 5:
			rows.v[i] = math.NaN()
			vB.Append(rows.v[i])
		default:
			rows.v[i] = math.Sin(float64(i)*0.37)*1000 + 0.5
			vB.Append(rows.v[i])
		}
		nameB.Append(fmt.Sprintf("name-%04d", (i*7919)%1000))
		tsB.Append(arrow.Timestamp(1_700_000_000_000_000 + int64(i)*1_000_000))
		gB.Append(geometry.WKB(geometry.Point{X: float64(i%360) - 180, Y: float64(i%170) - 85}))
	}
	fields := []arrow.Field{
		{Name: "id", Type: arrow.PrimitiveTypes.Int64},
		{Name: "v", Type: arrow.PrimitiveTypes.Float64, Nullable: true},
		{Name: "name", Type: arrow.BinaryTypes.String},
		{Name: "ts", Type: tsType},
		gobi.GeometryField("geometry", int32(geometry.WGS84.EPSG)),
	}
	f := arraysFrame(t, fields, []arrow.Array{idB.NewArray(), vB.NewArray(), nameB.NewArray(), tsB.NewArray(), gB.NewArray()})
	return f, rows
}

// chunkIndex is one column chunk's page index as arrow-go's reader
// returns it, plus the number of data pages actually in the chunk.
type chunkIndex struct {
	column    string
	rows      int64
	firstRow  int64 // of the row group, within the file
	col       metadata.ColumnIndex
	off       metadata.OffsetIndex
	dataPages int
}

// readPageIndex opens a file with arrow-go's reader and returns the
// page index of every column chunk, by row group and leaf column.
func readPageIndex(t *testing.T, data []byte) [][]chunkIndex {
	t.Helper()
	rdr, err := file.NewParquetReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	defer rdr.Close()
	sc := rdr.MetaData().Schema
	out := make([][]chunkIndex, rdr.NumRowGroups())
	var firstRow int64
	for g := range out {
		rg := rdr.RowGroup(g)
		pi, err := rdr.GetPageIndexReader().RowGroup(g)
		if err != nil {
			t.Fatal(err)
		}
		out[g] = make([]chunkIndex, rg.NumColumns())
		for c := range out[g] {
			ci := chunkIndex{column: sc.Column(c).Path(), rows: rg.NumRows(), firstRow: firstRow}
			if pi != nil {
				if ci.col, err = pi.GetColumnIndex(c); err != nil {
					t.Fatal(err)
				}
				if ci.off, err = pi.GetOffsetIndex(c); err != nil {
					t.Fatal(err)
				}
			}
			pages, err := rg.GetColumnPageReader(c)
			if err != nil {
				t.Fatal(err)
			}
			for pages.Next() {
				switch pages.Page().(type) {
				case *file.DataPageV1, *file.DataPageV2:
					ci.dataPages++
				}
			}
			if err := pages.Err(); err != nil {
				t.Fatal(err)
			}
			out[g][c] = ci
		}
		firstRow += rg.NumRows()
	}
	return out
}

// checkOffsetIndex verifies a chunk's offset index against the chunk:
// one entry per data page, starting at row 0, rows and offsets rising.
// It returns each page's first row, with the chunk's row count last.
func checkOffsetIndex(t *testing.T, g int, ci chunkIndex) []int64 {
	t.Helper()
	if ci.off == nil {
		t.Fatalf("row group %d, %s: no offset index", g, ci.column)
	}
	locs := ci.off.GetPageLocations()
	if len(locs) != ci.dataPages {
		t.Fatalf("row group %d, %s: offset index lists %d pages, the chunk has %d data pages", g, ci.column, len(locs), ci.dataPages)
	}
	bounds := make([]int64, 0, len(locs)+1)
	for i, l := range locs {
		switch {
		case i == 0 && l.FirstRowIndex != 0:
			t.Errorf("row group %d, %s: first page starts at row %d", g, ci.column, l.FirstRowIndex)
		case i > 0 && (l.FirstRowIndex <= locs[i-1].FirstRowIndex || l.Offset <= locs[i-1].Offset):
			t.Errorf("row group %d, %s: page %d (row %d, offset %d) doesn't follow page %d (row %d, offset %d)",
				g, ci.column, i, l.FirstRowIndex, l.Offset, i-1, locs[i-1].FirstRowIndex, locs[i-1].Offset)
		}
		if l.CompressedPageSize <= 0 || l.FirstRowIndex >= ci.rows {
			t.Errorf("row group %d, %s: page %d has size %d, first row %d of %d", g, ci.column, i, l.CompressedPageSize, l.FirstRowIndex, ci.rows)
		}
		bounds = append(bounds, l.FirstRowIndex)
	}
	return append(bounds, ci.rows)
}

// sameValues fails unless a and b hold the same columns, in order,
// with the same values (NaN equal to NaN). Values are compared, not
// their layout: chunking and dictionary order may differ.
func sameValues(t *testing.T, a, b *gobi.Frame) {
	t.Helper()
	if fmt.Sprint(a.ColumnNames()) != fmt.Sprint(b.ColumnNames()) || a.NumRows() != b.NumRows() {
		t.Fatalf("%v (%d rows) and %v (%d rows)", a.ColumnNames(), a.NumRows(), b.ColumnNames(), b.NumRows())
	}
	at, bt := a.Table(), b.Table()
	defer at.Release()
	defer bt.Release()
	for i := range int(at.NumCols()) {
		ac, bc := at.Column(i).Data(), bt.Column(i).Data()
		if arrow.TypeEqual(ac.DataType(), bc.DataType()) &&
			array.ChunkedApproxEqual(ac, bc, array.WithNaNsEqual(true), array.WithAbsTolerance(0)) {
			continue
		}
		av, bv := valueStrings(ac), valueStrings(bc)
		for r := range av {
			if av[r] != bv[r] {
				t.Errorf("column %s differs at row %d: %s and %s", at.Column(i).Name(), r, av[r], bv[r])
				break
			}
		}
	}
}

// valueStrings renders each row of c, with dictionaries resolved to
// their values.
func valueStrings(c *arrow.Chunked) []string {
	out := make([]string, 0, c.Len())
	for _, chunk := range c.Chunks() {
		for r := range chunk.Len() {
			out = append(out, chunk.ValueStr(r))
		}
	}
	return out
}

func writeBytes(t *testing.T, f *gobi.Frame, opts *parquetio.WriteOptions) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := parquetio.Write(f, &buf, opts); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func readBytes(t *testing.T, data []byte) *gobi.Frame {
	t.Helper()
	f, err := parquetio.ReadReader(bytes.NewReader(data), int64(len(data)), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Release)
	return f
}

// TestWrite_PageIndex — with PageIndex every column chunk carries an
// offset index that matches its data pages and a column index whose
// per-page min, max and null count are those of the rows in the page.
func TestWrite_PageIndex(t *testing.T) {
	const n, perGroup = 150_000, 50_000
	f, rows := pageIndexFrame(t, n)
	data := writeBytes(t, f, &parquetio.WriteOptions{
		PageIndex:        true,
		DataPageSize:     64 << 10,
		RowGroupRows:     perGroup,
		SkipBboxCovering: true,
	})
	index := readPageIndex(t, data)
	if len(index) != 3 {
		t.Fatalf("%d row groups, want 3", len(index))
	}
	for g, chunks := range index {
		if len(chunks) != 5 {
			t.Fatalf("row group %d: %d columns, want 5", g, len(chunks))
		}
		for _, ci := range chunks {
			bounds := checkOffsetIndex(t, g, ci)
			pages := len(bounds) - 1
			if ci.col == nil {
				t.Errorf("row group %d, %s: no column index", g, ci.column)
				continue
			}
			if got := len(ci.col.GetNullPages()); got != pages {
				t.Errorf("row group %d, %s: column index has %d pages, offset index %d", g, ci.column, got, pages)
				continue
			}
			// 64 KiB pages of 8-byte values: several pages per chunk,
			// or the index would say nothing a row group doesn't.
			if ci.column == "id" || ci.column == "v" || ci.column == "ts" {
				if pages < 4 {
					t.Errorf("row group %d, %s: %d pages; DataPageSize had no effect", g, ci.column, pages)
				}
			}
			switch ci.column {
			case "id":
				idx, ok := ci.col.(*metadata.TypedColumnIndex[int64])
				if !ok {
					t.Fatalf("id: column index is %T", ci.col)
				}
				if ci.col.GetBoundaryOrder() != metadata.Ascending {
					t.Errorf("row group %d, id: boundary order %v, want ascending", g, ci.col.GetBoundaryOrder())
				}
				mins, maxs := idx.MinValues(), idx.MaxValues()
				for p := range pages {
					lo, hi := ci.firstRow+bounds[p], ci.firstRow+bounds[p+1]
					if mins[p] != rows.id[lo] || maxs[p] != rows.id[hi-1] {
						t.Errorf("row group %d, id page %d: [%d, %d], rows hold [%d, %d]", g, p, mins[p], maxs[p], rows.id[lo], rows.id[hi-1])
					}
				}
			case "v":
				idx, ok := ci.col.(*metadata.TypedColumnIndex[float64])
				if !ok {
					t.Fatalf("v: column index is %T", ci.col)
				}
				if !ci.col.IsSetNullCounts() {
					t.Fatalf("row group %d, v: no null counts", g)
				}
				mins, maxs, nulls := idx.MinValues(), idx.MaxValues(), ci.col.GetNullCounts()
				for p := range pages {
					lo, hi := ci.firstRow+bounds[p], ci.firstRow+bounds[p+1]
					wantMin, wantMax, wantNulls := math.Inf(1), math.Inf(-1), int64(0)
					for r := lo; r < hi; r++ {
						switch {
						case rows.vNull[r]:
							wantNulls++
						case !math.IsNaN(rows.v[r]):
							wantMin, wantMax = min(wantMin, rows.v[r]), max(wantMax, rows.v[r])
						}
					}
					if mins[p] != wantMin || maxs[p] != wantMax || nulls[p] != wantNulls {
						t.Errorf("row group %d, v page %d: [%v, %v] %d nulls, rows hold [%v, %v] %d nulls",
							g, p, mins[p], maxs[p], nulls[p], wantMin, wantMax, wantNulls)
					}
				}
			}
		}
	}

	// The rows are the same with and without the index, and gobi's
	// reader takes either file.
	plain := writeBytes(t, f, &parquetio.WriteOptions{DataPageSize: 64 << 10, RowGroupRows: perGroup, SkipBboxCovering: true})
	sameValues(t, f, readBytes(t, data))
	sameValues(t, f, readBytes(t, plain))
	// The index takes the place of the statistics in the page headers,
	// so the two files are close to the same size.
	if bytes.Equal(data, plain) {
		t.Error("PageIndex changed nothing in the file")
	}
	if diff := math.Abs(float64(len(data)-len(plain))) / float64(len(plain)); diff > 0.01 {
		t.Errorf("file with page index is %d bytes, without %d: %.2f%% apart", len(data), len(plain), diff*100)
	}
}

// TestWrite_PageIndexOffByDefault — nil options and zero options write
// no page index, and neither does DataPageSize alone.
func TestWrite_PageIndexOffByDefault(t *testing.T) {
	f, _ := pageIndexFrame(t, 20_000)
	for name, opts := range map[string]*parquetio.WriteOptions{
		"nil":           nil,
		"zero":          {},
		"page size set": {DataPageSize: 32 << 10},
	} {
		for g, chunks := range readPageIndex(t, writeBytes(t, f, opts)) {
			for _, ci := range chunks {
				if ci.col != nil || ci.off != nil {
					t.Errorf("%s: row group %d, %s has a page index", name, g, ci.column)
				}
			}
		}
	}
	if def, zero := writeBytes(t, f, nil), writeBytes(t, f, &parquetio.WriteOptions{}); !bytes.Equal(def, zero) {
		t.Error("zero options write a different file than nil options")
	}
}

// TestWrite_DataPageSize — the page size is a target per column, with
// or without a page index, and a negative one is an error everywhere.
func TestWrite_DataPageSize(t *testing.T) {
	f, _ := pageIndexFrame(t, 150_000)
	idPages := func(opts *parquetio.WriteOptions) int {
		t.Helper()
		data := writeBytes(t, f, opts)
		sameValues(t, f, readBytes(t, data))
		return readPageIndex(t, data)[0][0].dataPages
	}
	// 150k int64 values are 1.2 MB: two pages at the 1 MiB default.
	def := idPages(nil)
	small := idPages(&parquetio.WriteOptions{DataPageSize: 128 << 10})
	smaller := idPages(&parquetio.WriteOptions{DataPageSize: 32 << 10, PageIndex: true})
	if def != 2 || small < 8 || small > 11 || smaller < 32 || smaller > 40 {
		t.Errorf("id pages: default %d (want 2), 128 KiB %d (want 8-11), 32 KiB %d (want 32-40)", def, small, smaller)
	}
	// Below one batch of values, a page is one batch: 1024 values.
	if tiny := idPages(&parquetio.WriteOptions{DataPageSize: 1}); tiny != (150_000+1023)/1024 {
		t.Errorf("id pages at DataPageSize 1: %d, want %d", tiny, (150_000+1023)/1024)
	}

	neg := &parquetio.WriteOptions{DataPageSize: -1}
	if err := parquetio.Write(f, &bytes.Buffer{}, neg); err == nil || !strings.Contains(err.Error(), "DataPageSize") {
		t.Errorf("Write: err = %v", err)
	}
	if _, err := parquetio.NewWriter(&bytes.Buffer{}, f.Schema(), neg); err == nil || !strings.Contains(err.Error(), "DataPageSize") {
		t.Errorf("NewWriter: err = %v", err)
	}
	if _, err := parquetio.Sink(f.Lazy(), &bytes.Buffer{}, neg); err == nil || !strings.Contains(err.Error(), "DataPageSize") {
		t.Errorf("Sink: err = %v", err)
	}
}

// TestWriterAndSink_PageIndex — the streaming writers write the index
// too, for every row group, however the groups were cut.
func TestWriterAndSink_PageIndex(t *testing.T) {
	f, _ := pageIndexFrame(t, 50_000)
	opts := &parquetio.WriteOptions{PageIndex: true, DataPageSize: 16 << 10, SkipBboxCovering: true}
	check := func(name string, data []byte, groups int) {
		t.Helper()
		index := readPageIndex(t, data)
		if len(index) != groups {
			t.Errorf("%s: %d row groups, want %d", name, len(index), groups)
		}
		for g, chunks := range index {
			for _, ci := range chunks {
				bounds := checkOffsetIndex(t, g, ci)
				if ci.col == nil || len(ci.col.GetNullPages()) != len(bounds)-1 {
					t.Errorf("%s: row group %d, %s: column index missing or the wrong length", name, g, ci.column)
				}
			}
		}
		sameValues(t, f, readBytes(t, data))
	}

	var buf bytes.Buffer
	w, err := parquetio.NewWriter(&buf, f.Schema(), opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range [][2]int{{0, 20_000}, {20_000, 5_000}, {25_000, 25_000}} {
		s, err := f.Slice(part[0], part[1])
		if err != nil {
			t.Fatal(err)
		}
		err = w.Write(s)
		s.Release()
		if err == nil {
			err = w.EndRowGroup()
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.Close(); err != nil {
		t.Fatal(err)
	}
	check("Writer", buf.Bytes(), 3)

	buf.Reset()
	sinkOpts := *opts
	sinkOpts.RowGroupRows = 30_000
	sinkOpts.RequiredColumns = []string{"id", "name", "ts", "geometry"}
	if _, err := parquetio.Sink(f.Lazy(), &buf, &sinkOpts); err != nil {
		t.Fatal(err)
	}
	check("Sink", buf.Bytes(), 2)
}

// TestWrite_PageIndexWithOtherOptions — per-column dictionary settings
// and bloom filters don't switch a column's page index off, and the
// generated bbox covering columns get one as well.
func TestWrite_PageIndexWithOtherOptions(t *testing.T) {
	f, _ := pageIndexFrame(t, 40_000)
	data := writeBytes(t, f, &parquetio.WriteOptions{
		PageIndex:          true,
		DataPageSize:       16 << 10,
		Codec:              parquetio.CodecZstd,
		DictionaryColumns:  map[string]bool{"name": true, "id": false},
		BloomFilterColumns: []string{"name"},
		CoerceTimestamps:   parquetio.TimestampMillis,
	})
	index := readPageIndex(t, data)
	seen := map[string]bool{}
	for g, chunks := range index {
		for _, ci := range chunks {
			seen[ci.column] = true
			bounds := checkOffsetIndex(t, g, ci)
			if ci.col == nil || len(ci.col.GetNullPages()) != len(bounds)-1 {
				t.Errorf("row group %d, %s: column index missing or the wrong length", g, ci.column)
			}
		}
	}
	for _, want := range []string{"id", "v", "name", "ts", "geometry", "geometry_bbox_xmin", "geometry_bbox_ymax"} {
		if !seen[want] {
			t.Errorf("no column %s in the file (have %v)", want, seen)
		}
	}
	rdr, err := file.NewParquetReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	defer rdr.Close()
	bloom, err := rdr.GetBloomFilterReader().RowGroup(0)
	if err != nil {
		t.Fatal(err)
	}
	nameCol := rdr.MetaData().Schema.ColumnIndexByName("name")
	if bf, err := bloom.GetColumnBloomFilter(nameCol); err != nil || bf == nil {
		t.Errorf("name: bloom filter %v, err %v", bf, err)
	}
	back := readBytes(t, data)
	if back.NumRows() != f.NumRows() {
		t.Errorf("read back %d rows, want %d", back.NumRows(), f.NumRows())
	}
}

// TestWrite_PageIndexEdgeCases — columns a column index can't
// describe lose only that: the offset index stays, the file is valid
// and the rows come back.
func TestWrite_PageIndexEdgeCases(t *testing.T) {
	pool := memory.DefaultAllocator
	const n = 3000
	longB := array.NewStringBuilder(pool)
	defer longB.Release()
	nanB := array.NewFloat64Builder(pool)
	defer nanB.Release()
	nullB := array.NewInt64Builder(pool)
	defer nullB.Release()
	listB := array.NewListBuilder(pool, arrow.PrimitiveTypes.Int64)
	defer listB.Release()
	for i := range n {
		// Longer than the 4096-byte limit on a page's min and max.
		longB.Append(strings.Repeat("x", 5000) + fmt.Sprint(i))
		nanB.Append(math.NaN())
		nullB.AppendNull()
		listB.Append(true)
		for j := range i % 5 {
			listB.ValueBuilder().(*array.Int64Builder).Append(int64(i*10 + j))
		}
	}
	fields := []arrow.Field{
		{Name: "long", Type: arrow.BinaryTypes.String},
		{Name: "nan", Type: arrow.PrimitiveTypes.Float64},
		{Name: "null", Type: arrow.PrimitiveTypes.Int64, Nullable: true},
		{Name: "list", Type: arrow.ListOf(arrow.PrimitiveTypes.Int64), Nullable: true},
	}
	f := arraysFrame(t, fields, []arrow.Array{longB.NewArray(), nanB.NewArray(), nullB.NewArray(), listB.NewArray()})
	data := writeBytes(t, f, &parquetio.WriteOptions{PageIndex: true, DataPageSize: 4 << 10})
	sameValues(t, f, readBytes(t, data))

	chunks := readPageIndex(t, data)[0]
	if len(chunks) != 4 {
		t.Fatalf("%d columns, want 4", len(chunks))
	}
	for _, ci := range chunks {
		bounds := checkOffsetIndex(t, 0, ci)
		pages := len(bounds) - 1
		switch ci.column {
		case "long", "nan":
			if ci.col != nil {
				t.Errorf("%s: has a column index, though no page has a usable min and max", ci.column)
			}
		case "null":
			if ci.col == nil {
				t.Errorf("null: no column index")
				break
			}
			for p, isNull := range ci.col.GetNullPages() {
				if !isNull {
					t.Errorf("null: page %d isn't marked all-null", p)
				}
			}
		default: // the list's values
			if ci.col == nil || len(ci.col.GetNullPages()) != pages {
				t.Errorf("%s: column index missing or the wrong length", ci.column)
			}
			if pages < 2 {
				t.Errorf("%s: %d pages; want several, to cover pages cut inside a list column", ci.column, pages)
			}
		}
	}

	// No rows: nothing to index, and still a valid file.
	empty, err := f.Slice(0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer empty.Release()
	if back := readBytes(t, writeBytes(t, empty, &parquetio.WriteOptions{PageIndex: true})); back.NumRows() != 0 {
		t.Errorf("empty frame read back with %d rows", back.NumRows())
	}
}

// TestDataPageSize_IsATarget — the page size is checked after each
// batch of values, and a batch ends with a write call: small frames
// through a Writer make small pages, and a list column's pages are cut
// between rows once it has a page index.
func TestDataPageSize_IsATarget(t *testing.T) {
	f, _ := pageIndexFrame(t, 3)
	var buf bytes.Buffer
	w, err := parquetio.NewWriter(&buf, f.Schema(), &parquetio.WriteOptions{DataPageSize: 1, SkipBboxCovering: true})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		row, err := f.Slice(i, 1)
		if err != nil {
			t.Fatal(err)
		}
		err = w.Write(row)
		row.Release()
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.Close(); err != nil {
		t.Fatal(err)
	}
	index := readPageIndex(t, buf.Bytes())
	if len(index) != 1 || index[0][0].dataPages != 3 {
		t.Errorf("three one-row writes: %d row groups, id in %d pages; want 1 row group of 3 pages", len(index), index[0][0].dataPages)
	}

	// 20k lists of 1 to 7 values. Without the index a page is cut
	// after a batch of values, wherever in a list that falls; with it,
	// only between lists.
	pool := memory.DefaultAllocator
	listB := array.NewListBuilder(pool, arrow.PrimitiveTypes.Int64)
	defer listB.Release()
	const lists = 20_000
	starts := make(map[int64]bool, lists) // value offsets where a list starts
	var values int64
	for i := range lists {
		starts[values] = true
		listB.Append(true)
		for j := range 1 + i%7 {
			listB.ValueBuilder().(*array.Int64Builder).Append(int64(i + j))
			values++
		}
	}
	lf := arraysFrame(t, []arrow.Field{{Name: "l", Type: arrow.ListOf(arrow.PrimitiveTypes.Int64)}}, []arrow.Array{listB.NewArray()})
	pageStarts := func(on bool) (offsets []int64) {
		t.Helper()
		data := writeBytes(t, lf, &parquetio.WriteOptions{PageIndex: on, DataPageSize: 4 << 10})
		sameValues(t, lf, readBytes(t, data))
		rdr, err := file.NewParquetReader(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		defer rdr.Close()
		pages, err := rdr.RowGroup(0).GetColumnPageReader(0)
		if err != nil {
			t.Fatal(err)
		}
		var at int64
		for pages.Next() {
			if p, ok := pages.Page().(*file.DataPageV1); ok {
				offsets = append(offsets, at)
				at += int64(p.NumValues())
			}
		}
		if err := pages.Err(); err != nil {
			t.Fatal(err)
		}
		return offsets
	}
	midList := func(offsets []int64) (n int) {
		for _, o := range offsets {
			if !starts[o] {
				n++
			}
		}
		return n
	}
	// A list longer than a batch is kept whole: 2048-value lists give
	// 2048-value pages, not 1024.
	wideB := array.NewListBuilder(pool, arrow.PrimitiveTypes.Int64)
	defer wideB.Release()
	for i := range 10 {
		wideB.Append(true)
		for j := range 2048 {
			wideB.ValueBuilder().(*array.Int64Builder).Append(int64(i*2048 + j))
		}
	}
	wide := arraysFrame(t, []arrow.Field{{Name: "l", Type: arrow.ListOf(arrow.PrimitiveTypes.Int64)}}, []arrow.Array{wideB.NewArray()})
	wideData := writeBytes(t, wide, &parquetio.WriteOptions{PageIndex: true, DataPageSize: 1})
	sameValues(t, wide, readBytes(t, wideData))
	if ci := readPageIndex(t, wideData)[0][0]; ci.dataPages != 10 {
		t.Errorf("ten 2048-value lists with a page index: %d pages, want 10 (one list each)", ci.dataPages)
	}

	plain, indexed := pageStarts(false), pageStarts(true)
	if midList(indexed) != 0 {
		t.Errorf("with a page index, %d of %d pages start inside a list", midList(indexed), len(indexed))
	}
	if midList(plain) == 0 {
		t.Errorf("without a page index, none of %d pages starts inside a list; the docs say the two files differ", len(plain))
	}
}
