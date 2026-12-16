package gobi

import (
	"errors"
	"slices"
	"testing"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/memory"
)

func TestWithRequired(t *testing.T) {
	f := frameT(t,
		NewInt64Series("id", []int64{1, 2, 3}, nil),
		NewStringSeries("name", []string{"a", "", "c"}, []bool{true, false, true}),
		NewFloat64Series("x", []float64{1, 2, 3}, nil),
	)
	nullable := func(fr *Frame) []bool {
		out := make([]bool, fr.NumCols())
		for i, fld := range fr.Schema().Fields() {
			out[i] = fld.Nullable
		}
		return out
	}
	req, err := f.WithRequired("id", "x")
	if err != nil {
		t.Fatal(err)
	}
	defer req.Release()
	if !slices.Equal(nullable(req), []bool{false, true, false}) || !slices.Equal(nullable(f), []bool{true, true, true}) {
		t.Errorf("nullable: result %v, source %v", nullable(req), nullable(f))
	}
	if got := ints(t, req, "id"); !slices.Equal(got, []int64{1, 2, 3}) {
		t.Errorf("values %v", got)
	}
	s, _ := req.Column("id")
	if s.Column().Field().Nullable {
		t.Error("column field still nullable")
	}

	// Eager row operations keep the mark.
	head := req.Head(2)
	defer head.Release()
	filtered, err := req.FilterExpr(Col("id").Gt(Lit(int64(1))))
	if err != nil {
		t.Fatal(err)
	}
	defer filtered.Release()
	sorted, err := req.SortBy(SortKey{Column: "id", Descending: true})
	if err != nil {
		t.Fatal(err)
	}
	defer sorted.Release()
	for name, fr := range map[string]*Frame{"Head": head, "FilterExpr": filtered, "SortBy": sorted} {
		if !slices.Equal(nullable(fr), []bool{false, true, false}) {
			t.Errorf("%s: nullable %v", name, nullable(fr))
		}
	}

	// Idempotent; no columns is a plain copy.
	again, err := req.WithRequired("id")
	if err != nil || !slices.Equal(nullable(again), []bool{false, true, false}) {
		t.Errorf("again: %v", err)
	}
	again.Release()

	if _, err := f.WithRequired("name"); !errors.Is(err, ErrNullInRequired) {
		t.Errorf("null column: err = %v", err)
	}
	if _, err := f.WithRequired("nope"); !errors.Is(err, ErrColumnNotFound) {
		t.Errorf("missing column: err = %v", err)
	}
	// After the nulls are filtered out, it can be required.
	clean, err := f.FilterExpr(Col("name").IsNotNull())
	if err != nil {
		t.Fatal(err)
	}
	defer clean.Release()
	ok, err := clean.WithRequired("name")
	if err != nil {
		t.Errorf("filtered: %v", err)
	} else {
		ok.Release()
	}

	// A dictionary index pointing at a null entry is a null.
	db := array.NewStringBuilder(memory.DefaultAllocator)
	db.AppendNull()
	dict := db.NewArray()
	db.Release()
	ib := array.NewInt32Builder(memory.DefaultAllocator)
	ib.Append(0)
	idx := ib.NewArray()
	ib.Release()
	dt := &arrow.DictionaryType{IndexType: arrow.PrimitiveTypes.Int32, ValueType: arrow.BinaryTypes.String}
	darr := array.NewDictionaryArray(dt, idx, dict)
	idx.Release()
	dict.Release()
	df := frameT(t, SeriesFromArray(arrow.Field{Name: "d", Type: dt, Nullable: true}, darr))
	if _, err := df.WithRequired("d"); !errors.Is(err, ErrNullInRequired) {
		t.Errorf("dictionary null entry: err = %v", err)
	}
}
