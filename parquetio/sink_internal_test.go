package parquetio

import (
	"strings"
	"testing"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/memory"

	"github.com/zoobst/gobi"
)

// TestConformFrame — a batch may differ from the file only in
// nullability; a field-metadata change (here a CRS) is an error.
func TestConformFrame(t *testing.T) {
	batch := func(epsg int32, nullable bool) *gobi.Frame {
		b := array.NewBinaryBuilder(memory.DefaultAllocator, arrow.BinaryTypes.Binary)
		defer b.Release()
		b.Append([]byte{1})
		fld := gobi.GeometryField("g", epsg)
		fld.Nullable = nullable
		s := gobi.SeriesFromArray(fld, b.NewArray())
		f, err := gobi.NewFrameFromSeries(s)
		s.Column().Release()
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	first := batch(4326, false)
	defer first.Release()
	schema := nullableSchema(first.Schema())

	same := batch(4326, false)
	defer same.Release()
	c, err := conformFrame(same, schema, 2)
	if err != nil {
		t.Fatal(err)
	}
	if !c.Schema().Equal(schema) {
		t.Errorf("conformed schema %v", c.Schema())
	}
	c.Release()

	other := batch(3857, true)
	defer other.Release()
	if _, err := conformFrame(other, schema, 3); err == nil || !strings.Contains(err.Error(), "batch 3") {
		t.Errorf("CRS change: err = %v", err)
	}
}
