package gobi

import (
	"errors"
	"fmt"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
)

// ErrNullInRequired: a column asked to be required (non-nullable)
// holds a null.
var ErrNullInRequired = errors.New("gobi: null in a required column")

// WithRequired returns f with the named columns marked required: their
// fields become non-nullable, which Parquet writes as REQUIRED. Use it
// when a column read from an all-optional source has had its nulls
// filtered or filled, and the file or table it goes to declares the
// column required.
//
// Each named column must hold no nulls (ErrNullInRequired otherwise —
// a dictionary index pointing at a null entry counts) and must exist
// (ErrColumnNotFound). A column already marked required is checked
// for nulls all the same. With duplicate column names, every column
// of that name is checked and marked.
// Buffers are shared with f, not copied; release the result
// independently of f.
//
// Eager operations keep the mark (Filter, Take, Slice, SortBy,
// SelectCols, WithColumn of other columns). Lazy plans compute every
// column as nullable, so apply WithRequired after Collect — or, when
// writing Parquet, name the columns in
// parquetio.WriteOptions.RequiredColumns instead, which also covers
// parquetio.Sink.
func (f *Frame) WithRequired(cols ...string) (*Frame, error) {
	want := make(map[string]bool, len(cols))
	for _, c := range cols {
		if _, err := f.Column(c); err != nil {
			return nil, err
		}
		want[c] = true
	}
	fields := make([]arrow.Field, len(f.series))
	series := make([]Series, len(f.series))
	for i, s := range f.series {
		field := s.field
		field.Name = s.name
		// Checked even when the field already says non-nullable: a
		// frame built from Arrow arrays can carry such a field over
		// nulls, and a writer would turn those into zero values.
		if want[s.name] {
			if row, ok := firstNull(s); ok {
				return nil, fmt.Errorf("%w: column %q, row %d", ErrNullInRequired, s.name, row)
			}
			field.Nullable = false
		}
		fields[i] = field
	}
	for i, s := range f.series {
		series[i] = NewSeries(arrow.NewColumn(fields[i], s.col.Data()))
	}
	return &Frame{
		schema:        arrow.NewSchemaWithEndian(fields, schemaMetadataPtr(f.schema), f.schema.Endianness()),
		series:        series,
		partitionMeta: f.partitionMeta,
	}, nil
}

// CheckRequired reports ErrNullInRequired if a null sits where the
// schema says there is none: in a column whose field is non-nullable,
// or under a non-nullable field nested inside a column (a struct
// field, a list's element, a map's key or item). A dictionary index
// pointing at a null entry counts. Nested nulls count only where
// everything above them is present: the fields of a null struct and
// the elements of a null list are not looked at.
//
// It goes by position, so columns that share a name are each judged
// by their own field, and it changes nothing. Writers call it: a null
// under a non-nullable field has no representation in a REQUIRED
// Parquet column and would be written as a zero value.
func (f *Frame) CheckRequired() error {
	for i, s := range f.series {
		if !s.field.Nullable {
			if row, ok := firstNull(s); ok {
				return fmt.Errorf("%w: column %d (%q), row %d", ErrNullInRequired, i, s.name, row)
			}
		}
		if !hasRequiredNested(s.field.Type) {
			continue
		}
		for _, chunk := range s.col.Data().Chunks() {
			if path, bad := nestedRequiredNull(chunk, s.name, nil); bad {
				return fmt.Errorf("%w: column %d (%q), nested field %q", ErrNullInRequired, i, s.name, path)
			}
		}
	}
	return nil
}

// firstNull returns the row of s's first null, resolving dictionaries
// so an index that points at a null entry counts.
func firstNull(s Series) (row int, ok bool) {
	for _, chunk := range s.col.Data().Chunks() {
		deep := false
		if d, isDict := chunk.(*array.Dictionary); isDict {
			deep = d.Dictionary().NullN() > 0 || d.Dictionary().DataType().ID() == arrow.DICTIONARY
		}
		if chunk.NullN() == 0 && !deep {
			row += chunk.Len()
			continue
		}
		for i := range chunk.Len() {
			if isNullArr(chunk, i) {
				return row + i, true
			}
		}
		row += chunk.Len()
	}
	return 0, false
}
