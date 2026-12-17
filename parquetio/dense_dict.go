package parquetio

import (
	"bytes"
	"context"
	"fmt"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/bitutil"
	"github.com/apache/arrow-go/v18/arrow/compute"
	"github.com/apache/arrow-go/v18/arrow/memory"
	"github.com/apache/arrow-go/v18/parquet"
	"github.com/apache/arrow-go/v18/parquet/pqarrow"

	"github.com/zoobst/gobi"
)

// Arrow dictionary columns and data pages.
//
// pqarrow writes an Arrow dictionary array directly: the dictionary
// goes to the encoder once and the indices follow. That path doesn't
// count the bytes it writes, so it never reaches the data page size,
// and it folds a whole array's statistics into whichever page is open.
// A dictionary column therefore comes out as one data page per row
// group, whatever WriteOptions.DataPageSize says, and its page index
// says no more than the row group's statistics.
//
// When the caller has asked for pages (DataPageSize or PageIndex),
// gobi instead decodes those columns to their value type and lets
// parquet's own dictionary encoder re-encode them: that path splits
// pages and keeps statistics per page. The file still holds a
// dictionary-encoded column, and the Arrow schema stored in the footer
// is still the caller's, so the column reads back as a dictionary.
// Without those options nothing changes: the direct path stays, and
// so do the bytes it writes.
//
// Ordered dictionaries are never decoded. Parquet's encoder writes a
// dictionary in order of first appearance, so the column would read
// back with its categories re-ordered while still marked ordered:
// every comparison on it would change meaning. They stay on the direct
// path, which writes the Arrow dictionary as it is, and so stay one
// page per row group.

// decodesDictionaries reports whether the options call for Arrow
// dictionary columns to be decoded before they reach pqarrow.
func decodesDictionaries(opts *WriteOptions) bool {
	return opts.PageIndex || opts.DataPageSize > 0
}

// denseType is dt with every unordered dictionary type replaced by its
// value type, and whether that changed anything. It looks inside
// lists, structs and maps; an ordered dictionary, or a dictionary
// under any other nesting (a union, a list view), is left alone and
// stays on pqarrow's direct path.
func denseType(dt arrow.DataType) (arrow.DataType, bool) {
	switch t := dt.(type) {
	case *arrow.DictionaryType:
		if t.Ordered {
			return dt, false
		}
		vt, _ := denseType(t.ValueType)
		return vt, true
	case *arrow.ListType:
		if f, changed := denseField(t.ElemField()); changed {
			return arrow.ListOfField(f), true
		}
	case *arrow.LargeListType:
		if f, changed := denseField(t.ElemField()); changed {
			return arrow.LargeListOfField(f), true
		}
	case *arrow.FixedSizeListType:
		if f, changed := denseField(t.ElemField()); changed {
			return arrow.FixedSizeListOfField(t.Len(), f), true
		}
	case *arrow.MapType:
		key, keyChanged := denseField(t.KeyField())
		item, itemChanged := denseField(t.ItemField())
		if keyChanged || itemChanged {
			mt := arrow.MapOfFields(key, item)
			mt.KeysSorted = t.KeysSorted
			return mt, true
		}
	case *arrow.StructType:
		fields := make([]arrow.Field, t.NumFields())
		any := false
		for i := range fields {
			var changed bool
			fields[i], changed = denseField(t.Field(i))
			any = any || changed
		}
		if any {
			return arrow.StructOf(fields...), true
		}
	}
	return dt, false
}

func denseField(f arrow.Field) (arrow.Field, bool) {
	dt, changed := denseType(f.Type)
	f.Type = dt
	return f, changed
}

// hasDictionary reports whether denseSchema would change s.
func hasDictionary(s *arrow.Schema) bool {
	for _, f := range s.Fields() {
		if _, changed := denseType(f.Type); changed {
			return true
		}
	}
	return false
}

// denseSchema is s with every field's type made dense (see
// denseType). Names, nullability and metadata are kept.
func denseSchema(s *arrow.Schema) *arrow.Schema {
	fields := make([]arrow.Field, s.NumFields())
	for i, f := range s.Fields() {
		fields[i], _ = denseField(f)
	}
	return arrow.NewSchemaWithEndian(fields, schemaMetadataPtr(s), s.Endianness())
}

// denseArray decodes arr to the dense type to, which must be
// denseType of arr's own type. The caller releases the result.
func denseArray(mem memory.Allocator, arr arrow.Array, to arrow.DataType) (arrow.Array, error) {
	if arrow.TypeEqual(arr.DataType(), to) {
		arr.Retain()
		return arr, nil
	}
	if dt, ok := arr.DataType().(*arrow.DictionaryType); ok {
		ctx := compute.WithAllocator(context.Background(), mem)
		values, err := compute.CastArray(ctx, arr, compute.SafeCastOptions(dt.ValueType))
		if err != nil {
			return nil, fmt.Errorf("parquetio: decoding dictionary column: %w", err)
		}
		defer values.Release()
		// A dictionary whose values hold dictionaries themselves.
		return denseArray(mem, values, to)
	}
	// A nested type: the same buffers around decoded children. A slice
	// of a nested array still holds its children whole (a row group cut
	// from a table is such a slice), so trim it to what it uses first,
	// or every row group would decode the entire child.
	if !coversChildren(arr) {
		if trimmed, err := array.Concatenate([]arrow.Array{arr}, mem); err == nil {
			defer trimmed.Release()
			arr = trimmed
		}
		// On an error (a type Concatenate can't rebuild) the whole
		// child is decoded: more work, same result.
	}
	// A null map row may still own entries. They are never written,
	// and the null checks skip them, so a dictionary key among them
	// may point at a null entry; decoded, that is a null key, and
	// Arrow refuses to build a map with one. Drop them first.
	if m, ok := arr.(*array.Map); ok && ownsMaskedEntries(m) {
		compacted, err := dropMaskedEntries(mem, m)
		if err != nil {
			return nil, err
		}
		defer compacted.Release()
		arr = compacted
	}
	data := arr.Data()
	var childTypes []arrow.DataType
	switch t := to.(type) {
	case *arrow.MapType: // before ListLikeType: a map's child is its entries struct
		childTypes = []arrow.DataType{t.Elem()}
	case arrow.ListLikeType:
		childTypes = []arrow.DataType{t.Elem()}
	case *arrow.StructType:
		childTypes = make([]arrow.DataType, t.NumFields())
		for i := range childTypes {
			childTypes[i] = t.Field(i).Type
		}
	}
	if len(childTypes) != len(data.Children()) {
		return nil, fmt.Errorf("parquetio: decoding dictionary column: %s has %d children, %s wants %d",
			arr.DataType(), len(data.Children()), to, len(childTypes))
	}
	children := make([]arrow.ArrayData, len(childTypes))
	defer func() {
		for _, c := range children {
			if c != nil {
				c.Release()
			}
		}
	}()
	for i, ct := range childTypes {
		child := array.MakeFromData(data.Children()[i])
		dense, err := denseArray(mem, child, ct)
		child.Release()
		if err != nil {
			return nil, err
		}
		children[i] = dense.Data()
		children[i].Retain()
		dense.Release()
	}
	if _, isMap := to.(*arrow.MapType); isMap {
		// A key that decodes to null in a live row. CheckRequired
		// rejects these before a frame gets here; this keeps a frame
		// that bypassed it from panicking in Arrow's map validation.
		if keys := children[0].Children()[0]; keys.NullN() > 0 {
			return nil, fmt.Errorf("parquetio: decoding dictionary column: a map key resolves to null (%w)", gobi.ErrNullInRequired)
		}
	}
	out := array.NewData(to, data.Len(), data.Buffers(), children, data.NullN(), data.Offset())
	defer out.Release()
	return array.MakeFromData(out), nil
}

// ownsMaskedEntries reports whether a null row of m has entries.
func ownsMaskedEntries(m *array.Map) bool {
	if m.NullN() == 0 {
		return false
	}
	for i := range m.Len() {
		if start, end := m.ValueOffsets(i); m.IsNull(i) && end > start {
			return true
		}
	}
	return false
}

// dropMaskedEntries is m with the entries of its null rows removed:
// the same rows and validity, null rows empty, and the entries of the
// valid rows (runs of consecutive valid rows are copied in one piece).
func dropMaskedEntries(mem memory.Allocator, m *array.Map) (arrow.Array, error) {
	n := m.Len()
	offsets := make([]int32, n+1)
	valid := make([]byte, bitutil.BytesForBits(int64(n)))
	var runs []arrow.Array
	defer func() {
		for _, r := range runs {
			r.Release()
		}
	}()
	runStart, runEnd := int64(-1), int64(-1)
	flush := func() {
		if runEnd > runStart {
			runs = append(runs, array.NewSlice(m.ListValues(), runStart, runEnd))
		}
		runStart, runEnd = -1, -1
	}
	for i := range n {
		offsets[i+1] = offsets[i]
		if m.IsNull(i) {
			continue
		}
		bitutil.SetBit(valid, i)
		start, end := m.ValueOffsets(i)
		if runEnd != start {
			flush()
			runStart = start
		}
		runEnd = end
		offsets[i+1] += int32(end - start)
	}
	flush()
	var entries arrow.Array
	if len(runs) == 0 {
		entries = array.NewSlice(m.ListValues(), 0, 0)
	} else {
		var err error
		if entries, err = array.Concatenate(runs, mem); err != nil {
			return nil, fmt.Errorf("parquetio: decoding dictionary column: %w", err)
		}
	}
	defer entries.Release()
	data := array.NewData(m.DataType(), n,
		[]*memory.Buffer{memory.NewBufferBytes(valid), memory.NewBufferBytes(arrow.Int32Traits.CastToBytes(offsets))},
		[]arrow.ArrayData{entries.Data()}, m.NullN(), 0)
	defer data.Release()
	return array.MakeFromData(data), nil
}

// coversChildren reports whether a nested array uses all of its child
// arrays: it starts at their first element and ends at their last.
func coversChildren(arr arrow.Array) bool {
	data := arr.Data()
	if data.Offset() != 0 {
		return false
	}
	switch a := arr.(type) {
	case *array.Struct:
		for _, c := range data.Children() {
			if c.Len() != data.Len() {
				return false
			}
		}
	case array.ListLike:
		var first, end int64
		if n := a.Len(); n > 0 {
			first, _ = a.ValueOffsets(0)
			_, end = a.ValueOffsets(n - 1)
		}
		return first == 0 && end == int64(a.ListValues().Len())
	}
	return true
}

// denseTable is tbl with its dictionary columns decoded, under the
// given schema (denseSchema of tbl's). The caller releases it.
func denseTable(mem memory.Allocator, tbl arrow.Table, schema *arrow.Schema) (arrow.Table, error) {
	if mem == nil {
		mem = memory.DefaultAllocator
	}
	cols := make([]arrow.Column, 0, tbl.NumCols())
	defer func() {
		for i := range cols {
			cols[i].Release()
		}
	}()
	for i := range int(tbl.NumCols()) {
		src, field := tbl.Column(i).Data(), schema.Field(i)
		if arrow.TypeEqual(src.DataType(), field.Type) {
			cols = append(cols, *arrow.NewColumn(field, src))
			continue
		}
		chunks := make([]arrow.Array, 0, len(src.Chunks()))
		var err error
		for _, c := range src.Chunks() {
			var dense arrow.Array
			if dense, err = denseArray(mem, c, field.Type); err != nil {
				break
			}
			chunks = append(chunks, dense)
		}
		if err == nil {
			chunked := arrow.NewChunked(field.Type, chunks)
			cols = append(cols, *arrow.NewColumn(field, chunked))
			chunked.Release()
		}
		for _, c := range chunks {
			c.Release()
		}
		if err != nil {
			return nil, err
		}
	}
	return array.NewTable(schema, cols, tbl.NumRows()), nil
}

// writeDenseTable writes tbl through fw one row group at a time,
// decoding its dictionary columns to fw's dense schema as it goes, so
// the decoded copy held at any moment is one row group's, not the
// table's. The row groups are the ones fw.WriteTable(tbl, rows) cuts.
func writeDenseTable(fw *pqarrow.FileWriter, mem memory.Allocator, tbl arrow.Table, schema *arrow.Schema, maxRows int64) error {
	rows := tbl.NumRows()
	if rows < maxRows {
		maxRows = rows
	}
	for offset := int64(0); ; offset += maxRows {
		n := rows - offset
		if n > maxRows {
			n = maxRows
		}
		cols := make([]arrow.Column, tbl.NumCols())
		for i := range cols {
			sl := array.NewChunkedSlice(tbl.Column(i).Data(), offset, offset+n)
			cols[i] = *arrow.NewColumn(tbl.Schema().Field(i), sl)
			sl.Release()
		}
		part := array.NewTable(tbl.Schema(), cols, n)
		for i := range cols {
			cols[i].Release()
		}
		dense, err := denseTable(mem, part, schema)
		part.Release()
		if err != nil {
			return err
		}
		err = fw.WriteTable(dense, n)
		dense.Release()
		if err != nil {
			return err
		}
		if offset+n >= rows {
			return nil
		}
	}
}

// storedArrowSchema is the footer's "ARROW:schema" value for schema,
// exactly as pqarrow.WithStoreSchema writes it.
//
// When gobi hands pqarrow a dense schema, the footer must still carry
// the caller's (it is what turns the column back into a dictionary on
// read), so gobi writes that entry itself. pqarrow normalizes the
// schema before serializing it and doesn't export how; rather than
// copy that, this has pqarrow write an empty file with the schema and
// takes the entry from its footer.
func storedArrowSchema(schema *arrow.Schema) (string, error) {
	var sink bytes.Buffer
	fw, err := pqarrow.NewFileWriter(schema, &sink, parquet.NewWriterProperties(),
		pqarrow.NewArrowWriterProperties(pqarrow.WithStoreSchema()))
	if err != nil {
		return "", err
	}
	if err := fw.Close(); err != nil {
		return "", err
	}
	md, err := fw.FileMetadata()
	if err != nil {
		return "", err
	}
	v := md.KeyValueMetadata().FindValue(arrowSchemaKey)
	if v == nil {
		return "", fmt.Errorf("parquetio: pqarrow stored no %s entry", arrowSchemaKey)
	}
	return *v, nil
}

// dictionaryLeaves reports, for each Parquet leaf column of schema in
// order, whether it sits at or under an Arrow dictionary type that
// denseType decodes. nil when the leaves can't be counted off.
func dictionaryLeaves(schema *arrow.Schema, leaves int) []bool {
	out := make([]bool, 0, leaves)
	var walk func(dt arrow.DataType, under bool)
	walk = func(dt arrow.DataType, under bool) {
		switch t := dt.(type) {
		case *arrow.DictionaryType:
			walk(t.ValueType, under || !t.Ordered)
		case *arrow.MapType:
			walk(t.KeyType(), under)
			walk(t.ItemType(), under)
		case arrow.ListLikeType:
			walk(t.Elem(), under)
		case *arrow.StructType:
			for _, f := range t.Fields() {
				walk(f.Type, under)
			}
		default:
			out = append(out, under)
		}
	}
	for _, f := range schema.Fields() {
		_, decoded := denseType(f.Type)
		before := len(out)
		walk(f.Type, false)
		if !decoded {
			// A dictionary denseType leaves alone is written directly.
			for i := before; i < len(out); i++ {
				out[i] = false
			}
		}
	}
	if len(out) != leaves {
		return nil
	}
	return out
}
