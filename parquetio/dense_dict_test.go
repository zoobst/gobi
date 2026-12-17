package parquetio_test

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/memory"
	"github.com/apache/arrow-go/v18/parquet"
	"github.com/apache/arrow-go/v18/parquet/file"
	"github.com/apache/arrow-go/v18/parquet/metadata"

	"github.com/zoobst/gobi"
	"github.com/zoobst/gobi/parquetio"
)

var dictStringType = &arrow.DictionaryType{IndexType: arrow.PrimitiveTypes.Int32, ValueType: arrow.BinaryTypes.String}

// dictValue is row i of dictFrame's columns: card distinct strings in
// rising order, so a page's min and max are its first and last rows'.
func dictValue(i, n, card int) string { return fmt.Sprintf("value-%06d", i*card/n) }

// dictFrame is n rows of Arrow dictionary columns, each with card
// distinct values: "d" (strings, with a null every 13th row), "l" (a
// list of one dictionary string) and "s" (a struct with a dictionary
// string field), plus a plain int64 "id".
func dictFrame(t *testing.T, n, card int) *gobi.Frame {
	t.Helper()
	pool := memory.DefaultAllocator
	dB := array.NewDictionaryBuilder(pool, dictStringType).(*array.BinaryDictionaryBuilder)
	defer dB.Release()
	lB := array.NewListBuilder(pool, dictStringType)
	defer lB.Release()
	structType := arrow.StructOf(arrow.Field{Name: "name", Type: dictStringType, Nullable: true})
	sB := array.NewStructBuilder(pool, structType)
	defer sB.Release()
	idB := array.NewInt64Builder(pool)
	defer idB.Release()
	for i := range n {
		v := dictValue(i, n, card)
		if i%13 == 5 {
			dB.AppendNull()
		} else if err := dB.AppendString(v); err != nil {
			t.Fatal(err)
		}
		lB.Append(true)
		if err := lB.ValueBuilder().(*array.BinaryDictionaryBuilder).AppendString(v); err != nil {
			t.Fatal(err)
		}
		sB.Append(true)
		if err := sB.FieldBuilder(0).(*array.BinaryDictionaryBuilder).AppendString(v); err != nil {
			t.Fatal(err)
		}
		idB.Append(int64(i))
	}
	fields := []arrow.Field{
		{Name: "d", Type: dictStringType, Nullable: true, Metadata: arrow.NewMetadata([]string{"note"}, []string{"kept"})},
		{Name: "l", Type: arrow.ListOf(dictStringType), Nullable: true},
		{Name: "s", Type: structType, Nullable: true},
		{Name: "id", Type: arrow.PrimitiveTypes.Int64},
	}
	return arraysFrame(t, fields, []arrow.Array{dB.NewArray(), lB.NewArray(), sB.NewArray(), idB.NewArray()})
}

// chunkEncodings returns, by leaf column path, whether the first row
// group's chunk has a dictionary page and its encodings.
func chunkEncodings(t *testing.T, data []byte) map[string]string {
	t.Helper()
	rdr, err := file.NewParquetReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	defer rdr.Close()
	rg := rdr.MetaData().RowGroup(0)
	out := map[string]string{}
	for c := range rg.NumColumns() {
		cc, err := rg.ColumnChunk(c)
		if err != nil {
			t.Fatal(err)
		}
		enc := "plain"
		if cc.HasDictionaryPage() && slices.Contains(cc.Encodings(), parquet.Encodings.RLEDict) {
			enc = "dictionary"
		}
		out[cc.PathInSchema().String()] = enc
	}
	return out
}

// TestWrite_DictionaryColumnsSplitIntoPages — Arrow dictionary columns
// follow DataPageSize like any other, top-level or nested: several
// pages with their own min and max, still dictionary-encoded in the
// file, and read back as the dictionary columns they were.
func TestWrite_DictionaryColumnsSplitIntoPages(t *testing.T) {
	const n, card = 100_000, 100
	f := dictFrame(t, n, card)
	opts := &parquetio.WriteOptions{PageIndex: true, DataPageSize: 16 << 10}

	writers := map[string]func() []byte{
		"Write": func() []byte { return writeBytes(t, f, opts) },
		"Writer": func() []byte {
			var buf bytes.Buffer
			w, err := parquetio.NewWriter(&buf, f.Schema(), opts)
			if err != nil {
				t.Fatal(err)
			}
			// Two Write calls into the one row group.
			for _, part := range [][2]int{{0, 40_000}, {40_000, 60_000}} {
				s, err := f.Slice(part[0], part[1])
				if err != nil {
					t.Fatal(err)
				}
				err = w.Write(s)
				s.Release()
				if err != nil {
					t.Fatal(err)
				}
			}
			if _, err := w.Close(); err != nil {
				t.Fatal(err)
			}
			return buf.Bytes()
		},
		"Sink": func() []byte {
			var buf bytes.Buffer
			o := *opts
			o.RequiredColumns = []string{"id"}
			if _, err := parquetio.Sink(f.Lazy(), &buf, &o); err != nil {
				t.Fatal(err)
			}
			return buf.Bytes()
		},
	}
	for name, write := range writers {
		t.Run(name, func(t *testing.T) {
			data := write()
			index := readPageIndex(t, data)
			if len(index) != 1 {
				t.Fatalf("%d row groups, want 1", len(index))
			}
			enc := chunkEncodings(t, data)
			for _, ci := range index[0] {
				bounds := checkOffsetIndex(t, 0, ci)
				pages := len(bounds) - 1
				if ci.column == "id" {
					continue
				}
				// 100k values of 12 bytes against a 16 KiB target.
				if pages < 40 {
					t.Errorf("%s: %d pages; DataPageSize had no effect on the dictionary column", ci.column, pages)
				}
				if enc[ci.column] != "dictionary" {
					t.Errorf("%s: written %s, want dictionary-encoded", ci.column, enc[ci.column])
				}
				idx, ok := ci.col.(*metadata.TypedColumnIndex[parquet.ByteArray])
				if !ok {
					t.Errorf("%s: column index is %T", ci.column, ci.col)
					continue
				}
				// Rows are in value order, so each page's min and max
				// are the values of its first and last non-null rows.
				mins, maxs := idx.MinValues(), idx.MaxValues()
				for p := range pages {
					lo, hi := int(bounds[p]), int(bounds[p+1])-1
					if ci.column == "d" {
						for lo%13 == 5 {
							lo++
						}
						for hi%13 == 5 {
							hi--
						}
					}
					if string(mins[p]) != dictValue(lo, n, card) || string(maxs[p]) != dictValue(hi, n, card) {
						t.Errorf("%s page %d: [%s, %s], rows hold [%s, %s]", ci.column, p, mins[p], maxs[p], dictValue(lo, n, card), dictValue(hi, n, card))
					}
				}
			}

			// Same columns, types, field metadata and values as a file
			// written without the options.
			back, plain := readBytes(t, data), readBytes(t, writeBytes(t, f, nil))
			if !back.Schema().Equal(plain.Schema()) {
				t.Errorf("schema read back:\n%s\nwithout the options:\n%s", back.Schema(), plain.Schema())
			}
			if dt := back.Schema().Field(0).Type; dt.ID() != arrow.DICTIONARY {
				t.Errorf("d read back as %s, want a dictionary", dt)
			}
			if md := back.Schema().Field(0).Metadata; md.FindKey("note") < 0 {
				t.Errorf("d lost its field metadata: %v", md)
			}
			sameValues(t, plain, back)
		})
	}
}

// TestWrite_DictionaryColumnsKeepTheirEncoding — decoding a dictionary
// column to split it into pages doesn't change how it is encoded in
// the file: a dictionary unless the options say otherwise, whatever
// its cardinality (as when it is written directly).
func TestWrite_DictionaryColumnsKeepTheirEncoding(t *testing.T) {
	// 90k distinct values in 100k rows: the automatic check would drop
	// this dictionary for a plain string column.
	f := dictFrame(t, 100_000, 90_000)
	for _, tc := range []struct {
		name string
		opts parquetio.WriteOptions
		want string
	}{
		{"no page options", parquetio.WriteOptions{}, "dictionary"},
		{"page size", parquetio.WriteOptions{DataPageSize: 64 << 10}, "dictionary"},
		{"page index", parquetio.WriteOptions{PageIndex: true}, "dictionary"},
		{"dictionary disabled", parquetio.WriteOptions{PageIndex: true, DisableDictionary: true}, "plain"},
		{"column set false", parquetio.WriteOptions{PageIndex: true, DictionaryColumns: map[string]bool{"d": false, "l": false, "s": false}}, "plain"},
	} {
		data := writeBytes(t, f, &tc.opts)
		enc := chunkEncodings(t, data)
		for _, col := range []string{"d", "l.list.element", "s.name"} {
			if enc[col] != tc.want {
				t.Errorf("%s: %s written %s, want %s (columns: %v)", tc.name, col, enc[col], tc.want, enc)
			}
		}
		sameValues(t, f, readBytes(t, data))
	}
}

// TestWrite_DictionaryColumnsRowGroupsAndEmpty — decoding happens one
// row group at a time and cuts the same row groups; a frame with no
// rows still writes a file that reads back with its dictionary types.
func TestWrite_DictionaryColumnsRowGroupsAndEmpty(t *testing.T) {
	f := dictFrame(t, 25_000, 50)
	mem := memory.NewCheckedAllocator(memory.DefaultAllocator)
	opts := &parquetio.WriteOptions{PageIndex: true, DataPageSize: 8 << 10, RowGroupRows: 10_000, Allocator: mem}
	data := writeBytes(t, f, opts)
	if got := rowGroupSizes(t, data); fmt.Sprint(got) != "[10000 10000 5000]" {
		t.Errorf("row groups = %v, want [10000 10000 5000]", got)
	}
	for g, chunks := range readPageIndex(t, data) {
		for _, ci := range chunks {
			if pages := len(checkOffsetIndex(t, g, ci)) - 1; ci.column != "id" && pages < 4 {
				t.Errorf("row group %d, %s: %d pages", g, ci.column, pages)
			}
		}
	}
	sameValues(t, readBytes(t, writeBytes(t, f, nil)), readBytes(t, data))

	// The Writer decodes each frame it is handed; a row group cut by
	// RowGroupRows in the middle of one still comes out whole.
	var buf bytes.Buffer
	w, err := parquetio.NewWriter(&buf, f.Schema(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Write(f); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if got := rowGroupSizes(t, buf.Bytes()); fmt.Sprint(got) != "[10000 10000 5000]" {
		t.Errorf("Writer row groups = %v, want [10000 10000 5000]", got)
	}
	sameValues(t, readBytes(t, data), readBytes(t, buf.Bytes()))

	empty, err := f.Slice(0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer empty.Release()
	back := readBytes(t, writeBytes(t, empty, opts))
	if back.NumRows() != 0 || back.Schema().Field(0).Type.ID() != arrow.DICTIONARY {
		t.Errorf("empty frame read back with %d rows, d as %s", back.NumRows(), back.Schema().Field(0).Type)
	}
	mem.AssertSize(t, 0)
}

// TestWrite_DictionaryNestingShapes — every nesting a dictionary is
// decoded under (list, large list, fixed-size list, map, struct, with
// nulls at each level and a non-string value type) writes the same
// values as arrow-go's direct path does without the page options.
func TestWrite_DictionaryNestingShapes(t *testing.T) {
	pool := memory.DefaultAllocator
	dictInt := &arrow.DictionaryType{IndexType: arrow.PrimitiveTypes.Int8, ValueType: arrow.PrimitiveTypes.Int64}
	inner := arrow.StructOf(
		arrow.Field{Name: "tags", Type: arrow.ListOf(dictStringType), Nullable: true},
		arrow.Field{Name: "code", Type: dictInt, Nullable: true},
	)
	fields := []arrow.Field{
		{Name: "large", Type: arrow.LargeListOf(dictStringType), Nullable: true},
		{Name: "fixed", Type: arrow.FixedSizeListOf(2, dictInt), Nullable: true},
		{Name: "map", Type: arrow.MapOf(arrow.BinaryTypes.String, dictStringType), Nullable: true},
		{Name: "nested", Type: inner, Nullable: true},
		{Name: "code", Type: dictInt, Nullable: true},
	}
	largeB := array.NewLargeListBuilder(pool, dictStringType)
	defer largeB.Release()
	fixedB := array.NewFixedSizeListBuilder(pool, 2, dictInt)
	defer fixedB.Release()
	mapB := array.NewMapBuilder(pool, arrow.BinaryTypes.String, dictStringType, false)
	defer mapB.Release()
	nestedB := array.NewStructBuilder(pool, inner)
	defer nestedB.Release()
	codeB := array.NewDictionaryBuilder(pool, dictInt).(*array.Int64DictionaryBuilder)
	defer codeB.Release()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	const n = 5000
	for i := range n {
		s := fmt.Sprintf("s%02d", i%37)
		if i%11 == 0 {
			largeB.AppendNull()
		} else {
			largeB.Append(true)
			for range i % 3 {
				must(largeB.ValueBuilder().(*array.BinaryDictionaryBuilder).AppendString(s))
			}
		}
		if i%17 == 0 {
			fixedB.AppendNull()
		} else {
			fixedB.Append(true)
			vb := fixedB.ValueBuilder().(*array.Int64DictionaryBuilder)
			must(vb.Append(int64(i % 5)))
			vb.AppendNull()
		}
		if i%13 == 0 {
			mapB.AppendNull()
		} else {
			mapB.Append(true)
			mapB.KeyBuilder().(*array.StringBuilder).Append("k")
			must(mapB.ItemBuilder().(*array.BinaryDictionaryBuilder).AppendString(s))
		}
		if i%19 == 0 {
			nestedB.AppendNull()
		} else {
			nestedB.Append(true)
			tags := nestedB.FieldBuilder(0).(*array.ListBuilder)
			tags.Append(true)
			must(tags.ValueBuilder().(*array.BinaryDictionaryBuilder).AppendString(s))
			if code := nestedB.FieldBuilder(1).(*array.Int64DictionaryBuilder); i%2 == 0 {
				code.AppendNull()
			} else {
				must(code.Append(int64(i % 9)))
			}
		}
		if i%7 == 0 {
			codeB.AppendNull()
		} else {
			must(codeB.Append(int64(i % 100)))
		}
	}
	whole := arraysFrame(t, fields, []arrow.Array{largeB.NewArray(), fixedB.NewArray(), mapB.NewArray(), nestedB.NewArray(), codeB.NewArray()})
	// A slice, so every array is read through a non-zero offset.
	f, err := whole.Slice(123, 4000)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Release()

	direct := readBytes(t, writeBytes(t, f, nil))
	decoded := writeBytes(t, f, &parquetio.WriteOptions{PageIndex: true, DataPageSize: 1 << 10})
	back := readBytes(t, decoded)
	if !back.Schema().Equal(direct.Schema()) {
		t.Errorf("schema read back:\n%s\nwithout the options:\n%s", back.Schema(), direct.Schema())
	}
	sameValues(t, direct, back)
	for _, ci := range readPageIndex(t, decoded)[0] {
		if pages := len(checkOffsetIndex(t, 0, ci)) - 1; pages < 2 && ci.column != "map.key_value.key" {
			t.Errorf("%s: %d page", ci.column, pages)
		}
	}
}

// TestWrite_OrderedDictionaryKeepsItsOrder — an ordered dictionary's
// category order is part of its meaning, and re-encoding would write
// the categories in order of first appearance. Such a column is
// written as it is, page options or not: same categories, same order,
// still marked ordered, top-level or nested.
func TestWrite_OrderedDictionaryKeepsItsOrder(t *testing.T) {
	pool := memory.DefaultAllocator
	ordered := &arrow.DictionaryType{IndexType: arrow.PrimitiveTypes.Int8, ValueType: arrow.BinaryTypes.String, Ordered: true}
	catB := array.NewStringBuilder(pool)
	defer catB.Release()
	catB.AppendValues([]string{"a", "b", "c"}, nil)
	cats := catB.NewArray()
	defer cats.Release()

	const n = 30_000
	idxB := array.NewInt8Builder(pool)
	defer idxB.Release()
	offB := array.NewInt32Builder(pool)
	defer offB.Release()
	for i := range n {
		idxB.Append(int8(2 - i*3/n)) // rows run c, then b, then a
		offB.Append(int32(i))
	}
	offB.Append(n)
	idx := idxB.NewArray()
	defer idx.Release()
	offsets := offB.NewArray()
	defer offsets.Release()
	dict := array.NewDictionaryArray(ordered, idx, cats)
	listData := array.NewData(arrow.ListOf(ordered), n, []*memory.Buffer{nil, offsets.Data().Buffers()[1]}, []arrow.ArrayData{dict.Data()}, 0, 0)
	list := array.MakeFromData(listData)
	listData.Release()
	f := arraysFrame(t, []arrow.Field{
		{Name: "level", Type: ordered},
		{Name: "levels", Type: arrow.ListOf(ordered), Nullable: true},
		{Name: "plain", Type: dictStringType},
	}, []arrow.Array{dict, list, dictStrings(t, n)})

	check := func(name string, data []byte) {
		t.Helper()
		back := readBytes(t, data)
		sameValues(t, f, back)
		tbl := back.Table()
		defer tbl.Release()
		for c, col := range []string{"level", "levels"} {
			for _, chunk := range tbl.Column(c).Data().Chunks() {
				if c == 1 {
					chunk = chunk.(*array.List).ListValues()
				}
				d, ok := chunk.(*array.Dictionary)
				if !ok {
					t.Fatalf("%s: %s read back as %s", name, col, chunk.DataType())
				}
				if !d.DataType().(*arrow.DictionaryType).Ordered {
					t.Errorf("%s: %s is no longer marked ordered", name, col)
				}
				if got := valueStrings(arrow.NewChunked(d.Dictionary().DataType(), []arrow.Array{d.Dictionary()})); fmt.Sprint(got) != "[a b c]" {
					t.Errorf("%s: %s categories read back as %v, want [a b c]", name, col, got)
				}
			}
		}
	}
	check("no page options", writeBytes(t, f, nil))
	opts := &parquetio.WriteOptions{PageIndex: true, DataPageSize: 4 << 10, RowGroupRows: 12_000}
	data := writeBytes(t, f, opts)
	check("Write", data)
	// The unordered dictionary beside them is still split into pages.
	for _, ci := range readPageIndex(t, data)[0] {
		if pages := len(checkOffsetIndex(t, 0, ci)) - 1; ci.column == "plain" && pages < 4 {
			t.Errorf("plain: %d pages", pages)
		}
	}
	var buf bytes.Buffer
	w, err := parquetio.NewWriter(&buf, f.Schema(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Write(f); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Close(); err != nil {
		t.Fatal(err)
	}
	check("Writer", buf.Bytes())

	// DisableDictionary would write them as plain values, with no
	// dictionary left in the file to carry the order; enabling them in
	// DictionaryColumns keeps it.
	check("dictionary kept by name", writeBytes(t, f, &parquetio.WriteOptions{
		PageIndex:         true,
		DisableDictionary: true,
		DictionaryColumns: map[string]bool{"level": true, "levels": true},
	}))
}

// dictStrings is n rows of an unordered dictionary string column with
// 50 values in rising order.
func dictStrings(t *testing.T, n int) arrow.Array {
	t.Helper()
	b := array.NewDictionaryBuilder(memory.DefaultAllocator, dictStringType).(*array.BinaryDictionaryBuilder)
	defer b.Release()
	for i := range n {
		if err := b.AppendString(dictValue(i, n, 50)); err != nil {
			t.Fatal(err)
		}
	}
	return b.NewArray()
}

// largestAlloc records the largest single allocation made through it.
type largestAlloc struct {
	memory.Allocator
	largest int
}

func (a *largestAlloc) Allocate(size int) []byte {
	a.largest = max(a.largest, size)
	return a.Allocator.Allocate(size)
}

func (a *largestAlloc) Reallocate(size int, b []byte) []byte {
	a.largest = max(a.largest, size)
	return a.Allocator.Reallocate(size, b)
}

// TestWrite_DictionaryDecodingIsPerRowGroup — a frame written in
// several row groups decodes its dictionary columns one row group at a
// time, nested ones included: a slice of a list or struct shares its
// whole child array, and only the part the slice uses is decoded.
func TestWrite_DictionaryDecodingIsPerRowGroup(t *testing.T) {
	pool := memory.DefaultAllocator
	const n, groups, valueBytes = 8000, 8, 1024
	structType := arrow.StructOf(arrow.Field{Name: "v", Type: dictStringType, Nullable: true})
	topB := array.NewDictionaryBuilder(pool, dictStringType).(*array.BinaryDictionaryBuilder)
	defer topB.Release()
	listB := array.NewListBuilder(pool, dictStringType)
	defer listB.Release()
	structB := array.NewStructBuilder(pool, structType)
	defer structB.Release()
	for i := range n {
		// 16 distinct values of 1 KiB: 8 MiB decoded per column.
		v := fmt.Sprintf("%02d", i%16) + string(bytes.Repeat([]byte{'x'}, valueBytes-2))
		listB.Append(true)
		structB.Append(true)
		for _, b := range []*array.BinaryDictionaryBuilder{
			topB,
			listB.ValueBuilder().(*array.BinaryDictionaryBuilder),
			structB.FieldBuilder(0).(*array.BinaryDictionaryBuilder),
		} {
			if err := b.AppendString(v); err != nil {
				t.Fatal(err)
			}
		}
	}
	f := arraysFrame(t, []arrow.Field{
		{Name: "top", Type: dictStringType},
		{Name: "list", Type: arrow.ListOf(dictStringType), Nullable: true},
		{Name: "struct", Type: structType, Nullable: true},
	}, []arrow.Array{topB.NewArray(), listB.NewArray(), structB.NewArray()})

	checked := memory.NewCheckedAllocator(memory.DefaultAllocator)
	mem := &largestAlloc{Allocator: checked}
	data := writeBytes(t, f, &parquetio.WriteOptions{PageIndex: true, RowGroupRows: n / groups, Allocator: mem})
	checked.AssertSize(t, 0)
	if got := len(rowGroupSizes(t, data)); got != groups {
		t.Fatalf("%d row groups, want %d", got, groups)
	}
	// One row group of one column decodes to 1 MiB; a buffer that
	// grows by doubling can reach twice that. The whole column is 8.
	const perGroup = n / groups * valueBytes
	if mem.largest > 2*perGroup+(64<<10) {
		t.Errorf("largest allocation %d bytes: more than one row group's decoded values (%d)", mem.largest, perGroup)
	}
	sameValues(t, f, readBytes(t, data))
}

// nullCategoryStruct is three rows of struct<v: dictionary<string>>
// whose middle row's v points at a null dictionary entry (the index
// itself is valid), with v nullable or not.
func nullCategoryStruct(t *testing.T, nullable bool, values arrow.DataType) *gobi.Frame {
	t.Helper()
	pool := memory.DefaultAllocator
	valB := array.NewStringBuilder(pool)
	defer valB.Release()
	valB.Append("x")
	valB.AppendNull()
	vals := valB.NewArray()
	defer vals.Release()
	var child arrow.Array
	if values.ID() == arrow.DICTIONARY {
		idxB := array.NewInt32Builder(pool)
		defer idxB.Release()
		idxB.AppendValues([]int32{0, 1, 0}, nil)
		idx := idxB.NewArray()
		defer idx.Release()
		child = array.NewDictionaryArray(values, idx, vals)
	} else {
		b := array.NewStringBuilder(pool)
		defer b.Release()
		b.Append("x")
		b.AppendNull()
		b.Append("x")
		child = b.NewArray()
	}
	defer child.Release()
	st := arrow.StructOf(arrow.Field{Name: "v", Type: values, Nullable: nullable})
	data := array.NewData(st, 3, []*memory.Buffer{nil}, []arrow.ArrayData{child.Data()}, 0, 0)
	defer data.Release()
	return arraysFrame(t, []arrow.Field{{Name: "s", Type: st, Nullable: true}}, []arrow.Array{array.MakeFromData(data)})
}

// TestWrite_NullUnderRequiredNestedField — a null under a non-nullable
// nested field is an error from every writer, page options or not:
// Parquet would store it as a zero value. Decoding a dictionary column
// for the page options must not turn the null category arrow-go
// refuses into an empty string.
func TestWrite_NullUnderRequiredNestedField(t *testing.T) {
	for _, values := range []arrow.DataType{dictStringType, arrow.BinaryTypes.String} {
		f := nullCategoryStruct(t, false, values)
		for _, opts := range []*parquetio.WriteOptions{nil, {PageIndex: true}, {DataPageSize: 4 << 10}} {
			name := fmt.Sprintf("%s, %+v", values, opts)
			var buf bytes.Buffer
			if err := parquetio.Write(f, &buf, opts); !errors.Is(err, gobi.ErrNullInRequired) {
				t.Errorf("Write (%s): err = %v, want ErrNullInRequired", name, err)
			}
			w, err := parquetio.NewWriter(&buf, f.Schema(), opts)
			if err != nil {
				t.Fatal(err)
			}
			if err := w.Write(f); !errors.Is(err, gobi.ErrNullInRequired) {
				t.Errorf("Writer.Write (%s): err = %v, want ErrNullInRequired", name, err)
			}
			if _, err := w.Close(); err != nil {
				t.Errorf("Close after a rejected frame (%s): %v", name, err)
			}
			if _, err := parquetio.Sink(f.Lazy(), &bytes.Buffer{}, opts); !errors.Is(err, gobi.ErrNullInRequired) {
				t.Errorf("Sink (%s): err = %v, want ErrNullInRequired", name, err)
			}
		}
	}

	// Where the field is nullable, the decoded column carries the null
	// category as a null.
	f := nullCategoryStruct(t, true, dictStringType)
	back := readBytes(t, writeBytes(t, f, &parquetio.WriteOptions{PageIndex: true}))
	tbl := back.Table()
	defer tbl.Release()
	if got := fmt.Sprint(valueStrings(tbl.Column(0).Data())); got != `[{"v":"x"} {"v":null} {"v":"x"}]` {
		t.Errorf("nullable field read back as %s", got)
	}
}

// maskedKeyMap is three rows of map<dictionary<string>, string>, the
// middle one null. Each row owns one entry; the middle row's key is a
// valid index pointing at a null dictionary entry when nullKey is set.
func maskedKeyMap(t *testing.T, nullKey bool) *gobi.Frame {
	t.Helper()
	pool := memory.DefaultAllocator
	catB := array.NewStringBuilder(pool)
	defer catB.Release()
	catB.Append("x")
	if nullKey {
		catB.AppendNull()
	} else {
		catB.Append("y")
	}
	cats := catB.NewArray()
	defer cats.Release()
	idxB := array.NewInt32Builder(pool)
	defer idxB.Release()
	idxB.AppendValues([]int32{0, 1, 0}, nil)
	idx := idxB.NewArray()
	defer idx.Release()
	keys := array.NewDictionaryArray(dictStringType, idx, cats)
	defer keys.Release()
	items := strsArr(t, "a", "b", "c")
	defer items.Release()
	mt := arrow.MapOf(dictStringType, arrow.BinaryTypes.String)
	entries := array.NewData(mt.Elem(), 3, []*memory.Buffer{nil}, []arrow.ArrayData{keys.Data(), items.Data()}, 0, 0)
	defer entries.Release()
	offsets := memory.NewBufferBytes(arrow.Int32Traits.CastToBytes([]int32{0, 1, 2, 3}))
	valid := memory.NewBufferBytes([]byte{0b101})
	data := array.NewData(mt, 3, []*memory.Buffer{valid, offsets}, []arrow.ArrayData{entries}, 1, 0)
	defer data.Release()
	return arraysFrame(t, []arrow.Field{{Name: "m", Type: mt, Nullable: true}}, []arrow.Array{array.MakeFromData(data)})
}

func strsArr(t *testing.T, vals ...string) arrow.Array {
	t.Helper()
	b := array.NewStringBuilder(memory.DefaultAllocator)
	defer b.Release()
	b.AppendValues(vals, nil)
	return b.NewArray()
}

// TestWrite_MapNullRowOwningEntries — entries owned by a null map row
// are never written, so a dictionary key among them that points at a
// null entry is no error: decoding for the page options drops them
// rather than rebuilding a map with a null key, which Arrow rejects.
func TestWrite_MapNullRowOwningEntries(t *testing.T) {
	for _, nullKey := range []bool{true, false} {
		f := maskedKeyMap(t, nullKey)
		if err := f.CheckRequired(); err != nil {
			t.Fatalf("nullKey=%v: CheckRequired: %v", nullKey, err)
		}
		for _, opts := range []*parquetio.WriteOptions{{PageIndex: true}, {DataPageSize: 1 << 10}} {
			name := fmt.Sprintf("nullKey=%v %+v", nullKey, *opts)
			var data []byte
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("%s: Write panicked: %v", name, r)
					}
				}()
				data = writeBytes(t, f, opts)
			}()
			back := readBytes(t, data)
			tbl := back.Table()
			got := fmt.Sprint(valueStrings(tbl.Column(0).Data()))
			tbl.Release()
			if got != `[[{"key":"x","value":"a"}] (null) [{"key":"x","value":"c"}]]` {
				t.Errorf("%s: read back %s", name, got)
			}

			var buf bytes.Buffer
			w, err := parquetio.NewWriter(&buf, f.Schema(), opts)
			if err != nil {
				t.Fatal(err)
			}
			// One row at a time, so the null row is a slice of its own.
			for i := range 3 {
				row, err := f.Slice(i, 1)
				if err != nil {
					t.Fatal(err)
				}
				func() {
					defer func() {
						if r := recover(); r != nil {
							t.Fatalf("%s: Writer.Write row %d panicked: %v", name, i, r)
						}
					}()
					err = w.Write(row)
				}()
				row.Release()
				if err != nil {
					t.Fatalf("%s: Writer.Write row %d: %v", name, i, err)
				}
			}
			if _, err := w.Close(); err != nil {
				t.Fatal(err)
			}
			sameValues(t, back, readBytes(t, buf.Bytes()))
		}
	}
}
