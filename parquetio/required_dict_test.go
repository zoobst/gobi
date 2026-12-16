package parquetio_test

import (
	"bytes"
	"errors"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/apache/arrow-go/v18/parquet"
	"github.com/apache/arrow-go/v18/parquet/file"

	"github.com/zoobst/gobi"
	"github.com/zoobst/gobi/parquetio"
)

// leafInfo reads, per leaf column path, whether it is REQUIRED and
// whether its first row group's chunk has a dictionary page.
func leafInfo(t *testing.T, data []byte) (required, dict map[string]bool) {
	t.Helper()
	pf, err := file.NewParquetReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	defer pf.Close()
	required, dict = map[string]bool{}, map[string]bool{}
	sc := pf.MetaData().Schema
	for i := range sc.NumColumns() {
		col := sc.Column(i)
		required[col.Path()] = col.SchemaNode().RepetitionType() == parquet.Repetitions.Required
		if pf.NumRowGroups() > 0 {
			cc, err := pf.MetaData().RowGroup(0).ColumnChunk(i)
			if err != nil {
				t.Fatal(err)
			}
			dict[col.Path()] = cc.HasDictionaryPage()
		}
	}
	return required, dict
}

// idFrame: id (no nulls), tag (low cardinality), note (one null).
func idFrame(t *testing.T, n int) *gobi.Frame {
	t.Helper()
	ids := make([]int64, n)
	tags := make([]string, n)
	notes := make([]string, n)
	valid := make([]bool, n)
	for i := range n {
		ids[i], tags[i], notes[i], valid[i] = int64(i)*7919, []string{"a", "b"}[i%2], "n", i != 1
	}
	series := []gobi.Series{gobi.NewInt64Series("id", ids, nil), gobi.NewStringSeries("tag", tags, nil), gobi.NewStringSeries("note", notes, valid)}
	f, err := gobi.NewFrameFromSeries(series...)
	for _, s := range series {
		s.Column().Release()
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Release)
	return f
}

func TestRequiredColumns(t *testing.T) {
	f := idFrame(t, 100)
	opts := &parquetio.WriteOptions{RequiredColumns: []string{"id", "tag"}}

	// Write.
	var buf bytes.Buffer
	if err := parquetio.Write(f, &buf, opts); err != nil {
		t.Fatal(err)
	}
	req, _ := leafInfo(t, buf.Bytes())
	if !req["id"] || !req["tag"] || req["note"] {
		t.Errorf("Write: required = %v", req)
	}
	back, err := parquetio.ReadReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()), nil)
	if err != nil {
		t.Fatal(err)
	}
	if back.Schema().Field(0).Nullable || !back.Schema().Field(2).Nullable || back.NumRows() != 100 {
		t.Errorf("read back: %v", back.Schema())
	}
	back.Release()
	// Without the option the same frame is all optional.
	buf.Reset()
	if err := parquetio.Write(f, &buf, nil); err != nil {
		t.Fatal(err)
	}
	if req, _ := leafInfo(t, buf.Bytes()); req["id"] {
		t.Error("default: id written REQUIRED")
	}

	// Errors, before anything is written.
	for name, tc := range map[string]struct {
		cols []string
		want error
	}{"null in column": {[]string{"note"}, gobi.ErrNullInRequired}, "unknown column": {[]string{"nope"}, gobi.ErrColumnNotFound}} {
		buf.Reset()
		err := parquetio.Write(f, &buf, &parquetio.WriteOptions{RequiredColumns: tc.cols})
		if !errors.Is(err, tc.want) || buf.Len() != 0 {
			t.Errorf("%s: err = %v, %d bytes written", name, err, buf.Len())
		}
		if _, err := parquetio.NewWriter(&bytes.Buffer{}, f.Schema(), &parquetio.WriteOptions{RequiredColumns: []string{"nope"}}); !errors.Is(err, gobi.ErrColumnNotFound) {
			t.Errorf("NewWriter unknown column: err = %v", err)
		}
	}

	// Writer: nullable frames are accepted; a frame with a null in a
	// required column is rejected without ending the file.
	buf.Reset()
	w, err := parquetio.NewWriter(&buf, f.Schema(), &parquetio.WriteOptions{RequiredColumns: []string{"id", "note"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Write(f); !errors.Is(err, gobi.ErrNullInRequired) {
		t.Errorf("Writer: null frame err = %v", err)
	}
	clean, err := f.FilterExpr(gobi.Col("note").IsNotNull())
	if err != nil {
		t.Fatal(err)
	}
	defer clean.Release()
	if err := w.Write(clean); err != nil {
		t.Fatalf("Writer: clean frame after a rejected one: %v", err)
	}
	already, err := clean.WithRequired("id", "note") // frames already marked work too
	if err != nil {
		t.Fatal(err)
	}
	defer already.Release()
	if err := w.Write(already); err != nil {
		t.Fatalf("Writer: pre-marked frame: %v", err)
	}
	stats, err := w.Close()
	if err != nil {
		t.Fatal(err)
	}
	req, _ = leafInfo(t, buf.Bytes())
	if stats.NumRows != 198 || !req["id"] || !req["note"] || req["tag"] {
		t.Errorf("Writer: %d rows, required = %v", stats.NumRows, req)
	}

	// Sink: batches are all optional unless named.
	buf.Reset()
	if _, err := parquetio.Sink(f.Lazy().Filter(gobi.Col("note").IsNotNull()), &buf, &parquetio.WriteOptions{RequiredColumns: []string{"id", "note"}}); err != nil {
		t.Fatal(err)
	}
	if req, _ := leafInfo(t, buf.Bytes()); !req["id"] || !req["note"] || req["tag"] {
		t.Errorf("Sink: required = %v", req)
	}
	buf.Reset()
	if _, err := parquetio.Sink(f.Lazy(), &buf, &parquetio.WriteOptions{RequiredColumns: []string{"note"}}); !errors.Is(err, gobi.ErrNullInRequired) {
		t.Errorf("Sink with a null: err = %v", err)
	}
}

// TestRequiredColumns_Geo — required marks survive the GeoParquet
// paths (covering columns, HilbertSort).
func TestRequiredColumns_Geo(t *testing.T) {
	f := pointFrame(t, []float64{3, 1, 2}, []float64{3, 1, 2}, 0)
	for name, opts := range map[string]*parquetio.WriteOptions{
		"covering": {RequiredColumns: []string{"lon", "geometry"}},
		"hilbert":  {RequiredColumns: []string{"lon", "geometry"}, HilbertSort: true},
	} {
		var buf bytes.Buffer
		if err := parquetio.Write(f, &buf, opts); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if req, _ := leafInfo(t, buf.Bytes()); !req["lon"] || !req["geometry"] {
			t.Errorf("%s: required = %v", name, req)
		}
	}
}

func TestDictionaryColumns(t *testing.T) {
	// tag and note repeat, so they are dictionary-encoded by default.
	// (Whether the all-distinct id keeps a dictionary by default
	// depends on the arrow-go version, so it isn't asserted.)
	f := idFrame(t, 2000)
	write := func(opts *parquetio.WriteOptions) map[string]bool {
		var buf bytes.Buffer
		if err := parquetio.Write(f, &buf, opts); err != nil {
			t.Fatal(err)
		}
		_, dict := leafInfo(t, buf.Bytes())
		back, err := parquetio.ReadReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer back.Release()
		for _, col := range []string{"tag", "note"} {
			g, _ := back.Column(col)
			w, _ := f.Column(col)
			gv, gn, _ := g.AsStrings()
			wv, wn, _ := w.AsStrings()
			if !slices.Equal(gv, wv) || !slices.Equal(gn, wn) {
				t.Errorf("%s: values changed", col)
			}
		}
		return dict
	}
	if d := write(nil); !d["tag"] || !d["note"] {
		t.Errorf("default: %v", d)
	}
	if d := write(&parquetio.WriteOptions{DictionaryColumns: map[string]bool{"tag": false}}); d["tag"] || !d["note"] {
		t.Errorf("tag off: %v", d)
	}
	if d := write(&parquetio.WriteOptions{DisableDictionary: true}); d["id"] || d["tag"] || d["note"] {
		t.Errorf("all off: %v", d)
	}
	if d := write(&parquetio.WriteOptions{DisableDictionary: true, DictionaryColumns: map[string]bool{"tag": true}}); !d["tag"] || d["note"] {
		t.Errorf("all off but tag: %v", d)
	}

	// Writer and Sink take the same options.
	opts := &parquetio.WriteOptions{DictionaryColumns: map[string]bool{"tag": false}}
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
	if _, d := leafInfo(t, buf.Bytes()); d["tag"] || !d["note"] {
		t.Errorf("Writer: %v", d)
	}
	buf.Reset()
	if _, err := parquetio.Sink(f.Lazy(), &buf, opts); err != nil {
		t.Fatal(err)
	}
	if _, d := leafInfo(t, buf.Bytes()); d["tag"] || !d["note"] {
		t.Errorf("Sink: %v", d)
	}

	// An unknown key is an error everywhere.
	bad := &parquetio.WriteOptions{DictionaryColumns: map[string]bool{"tagg": false}}
	if err := parquetio.Write(f, &bytes.Buffer{}, bad); !errors.Is(err, gobi.ErrColumnNotFound) {
		t.Errorf("Write unknown key: err = %v", err)
	}
	if _, err := parquetio.NewWriter(&bytes.Buffer{}, f.Schema(), bad); !errors.Is(err, gobi.ErrColumnNotFound) {
		t.Errorf("NewWriter unknown key: err = %v", err)
	}
}

// TestDictionaryColumns_NestedAndCovering — a top-level name covers a
// list column's leaf, a dotted leaf path works, and the generated
// bbox covering columns can be named.
func TestDictionaryColumns_NestedAndCovering(t *testing.T) {
	type row struct {
		Tags []string `parquet:"tags"`
		Kind string   `parquet:"kind"`
	}
	rows := make([]row, 500)
	for i := range rows {
		rows[i] = row{[]string{"alpha", "beta"}, "k"}
	}
	f, err := gobi.FromStructs(rows, gobi.StructTagFormat("parquet"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Release()
	var buf bytes.Buffer
	if err := parquetio.Write(f, &buf, nil); err != nil {
		t.Fatal(err)
	}
	if _, d := leafInfo(t, buf.Bytes()); !d["tags.list.element"] || !d["kind"] {
		t.Fatalf("default: %v", d)
	}
	for _, key := range []string{"tags", "tags.list.element"} {
		buf.Reset()
		if err := parquetio.Write(f, &buf, &parquetio.WriteOptions{DictionaryColumns: map[string]bool{key: false}}); err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		if _, d := leafInfo(t, buf.Bytes()); d["tags.list.element"] || !d["kind"] {
			t.Errorf("%s: %v", key, d)
		}
	}

	// 500 points on a 4 x 4 grid: the covering columns repeat.
	lons := make([]float64, 500)
	lats := make([]float64, 500)
	for i := range lons {
		lons[i], lats[i] = float64(i%4), float64(i%4)
	}
	pts := pointFrame(t, lons, lats, 0)
	buf.Reset()
	if err := parquetio.Write(pts, &buf, &parquetio.WriteOptions{DictionaryColumns: map[string]bool{"geometry_bbox_xmin": false}}); err != nil {
		t.Fatal(err)
	}
	if _, d := leafInfo(t, buf.Bytes()); d["geometry_bbox_xmin"] || !d["geometry_bbox_ymin"] {
		t.Errorf("covering: %v", d)
	}
}

// TestDictionaryColumns_AutomaticCheck — gobi's default for unlisted
// columns is the automatic check, with or without compression: an
// all-distinct column drops its dictionary. Listing a column true
// keeps the dictionary, which is what a mid-cardinality column in
// random order needs (the check sees only its first batch).
func TestDictionaryColumns_AutomaticCheck(t *testing.T) {
	const n = 200_000
	r := rand.New(rand.NewPCG(7, 9))
	distinct := make([]int64, n)
	pooled := make([]int64, n)
	for i := range n {
		distinct[i] = r.Int64()
		pooled[i] = r.Int64N(n/10) * 1_000_003
	}
	series := []gobi.Series{gobi.NewInt64Series("distinct", distinct, nil), gobi.NewInt64Series("pooled", pooled, nil)}
	f, err := gobi.NewFrameFromSeries(series...)
	for _, s := range series {
		s.Column().Release()
	}
	if err != nil {
		t.Fatal(err)
	}
	defer f.Release()

	for _, codec := range []parquetio.Codec{parquetio.CodecZstd, parquetio.CodecSnappy, parquetio.CodecUncompressed} {
		write := func(cols map[string]bool) (map[string]bool, int) {
			var buf bytes.Buffer
			if err := parquetio.Write(f, &buf, &parquetio.WriteOptions{Codec: codec, DictionaryColumns: cols}); err != nil {
				t.Fatal(err)
			}
			_, dict := leafInfo(t, buf.Bytes())
			return dict, buf.Len()
		}
		auto, autoSize := write(nil)
		if auto["distinct"] {
			t.Errorf("%s: all-distinct column kept its dictionary by default", codec)
		}
		kept, keptSize := write(map[string]bool{"distinct": true, "pooled": true})
		if !kept["distinct"] || !kept["pooled"] {
			t.Errorf("%s: listed true, dictionary pages = %v", codec, kept)
		}
		pinned, pinnedSize := write(map[string]bool{"pooled": true})
		if pinned["distinct"] || !pinned["pooled"] {
			t.Errorf("%s: pooled only: %v", codec, pinned)
		}
		if codec != parquetio.CodecUncompressed && pinnedSize >= autoSize {
			t.Errorf("%s: keeping the mid-cardinality dictionary didn't shrink the file: %d vs %d (both kept: %d)", codec, pinnedSize, autoSize, keptSize)
		}
	}
}
