package parquetio_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/apache/arrow-go/v18/parquet/file"

	"github.com/zoobst/gobi"
	"github.com/zoobst/gobi/parquetio"
)

// sinkFixture writes n points as a multi-row-group file and returns
// its path.
func sinkFixture(t *testing.T, n int) string {
	t.Helper()
	lons := make([]float64, n)
	lats := make([]float64, n)
	for i := range n {
		lons[i], lats[i] = float64(i), float64(i%100)
	}
	path := filepath.Join(t.TempDir(), "in.parquet")
	if err := parquetio.WriteFile(pointFrame(t, lons, lats, 0), path, &parquetio.WriteOptions{RowGroupRows: 1000}); err != nil {
		t.Fatal(err)
	}
	return path
}

func floatsOf(t *testing.T, f *gobi.Frame, col string) []float64 {
	t.Helper()
	s, err := f.Column(col)
	if err != nil {
		t.Fatal(err)
	}
	v, err := s.Float64s()
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestSinkFile_MatchesCollect(t *testing.T) {
	in := sinkFixture(t, 10_000)
	plan := func() *gobi.LazyFrame {
		return parquetio.ScanFile(in, &parquetio.ReadOptions{ChunkRows: 700}).
			Filter(gobi.Col("lat").Lt(gobi.Lit(50.0))).
			WithColumn("lon2", gobi.Col("lon").Mul(gobi.Lit(2.0)))
	}
	out := filepath.Join(t.TempDir(), "out.parquet")
	stats, err := parquetio.SinkFile(plan(), out, &parquetio.WriteOptions{RowGroupRows: 2000})
	if err != nil {
		t.Fatal(err)
	}
	want, err := plan().Collect()
	if err != nil {
		t.Fatal(err)
	}
	defer want.Release()
	got, err := parquetio.ReadFile(out, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer got.Release()
	if stats.NumRows != int64(want.NumRows()) || got.NumRows() != want.NumRows() {
		t.Fatalf("rows: stats %d, file %d, Collect %d", stats.NumRows, got.NumRows(), want.NumRows())
	}
	for _, col := range []string{"lon", "lon2"} {
		g, w := floatsOf(t, got, col), floatsOf(t, want, col)
		slices.Sort(g) // batches arrive in no fixed order
		slices.Sort(w)
		if !slices.Equal(g, w) {
			t.Errorf("%s differs", col)
		}
	}
	// Geometry stays geometry, with its CRS and GeoParquet metadata.
	geom, _ := got.Column("geometry")
	if !geom.IsGeometry() {
		t.Error("geometry column lost its tag")
	}
	if crs, _ := gobi.GeometryFieldCRS(got.Schema().Field(2)); crs != 3857 {
		t.Errorf("CRS = %d, want 3857", crs)
	}
	if g := footerValues(t, out, gobi.GeoParquetMetadataKey); len(g) != 1 {
		t.Errorf("geo footer entries = %d", len(g))
	}
}

func TestSinkFile_EmptyAndErrors(t *testing.T) {
	in := sinkFixture(t, 100)
	dir := t.TempDir()

	empty := filepath.Join(dir, "empty.parquet")
	stats, err := parquetio.SinkFile(parquetio.ScanFile(in, nil).Filter(gobi.Col("lat").Gt(gobi.Lit(1e9))), empty, nil)
	if err != nil {
		t.Fatal(err)
	}
	f, err := parquetio.ReadFile(empty, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Release()
	if stats.NumRows != 0 || f.NumRows() != 0 || !slices.Equal(f.ColumnNames(), []string{"lon", "lat", "geometry"}) {
		t.Errorf("empty: %d rows, columns %v", f.NumRows(), f.ColumnNames())
	}

	for name, tc := range map[string]struct {
		lf   *gobi.LazyFrame
		opts *parquetio.WriteOptions
		want error
	}{
		"HilbertSort":    {parquetio.ScanFile(in, nil), &parquetio.WriteOptions{HilbertSort: true}, nil},
		"missing column": {parquetio.ScanFile(in, nil).SelectCols("nope"), nil, gobi.ErrColumnNotFound},
	} {
		path := filepath.Join(dir, name+".parquet")
		_, err := parquetio.SinkFile(tc.lf, path, tc.opts)
		if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
			t.Errorf("%s: err = %v", name, err)
		}
		if errors.Is(err, gobi.ErrChunksAborted) {
			t.Errorf("%s: Sink's own callback error leaked as ErrChunksAborted: %v", name, err)
		}
		if _, statErr := os.Stat(path); statErr == nil {
			t.Errorf("%s: partial file left behind", name)
		}
	}
}

// TestPartitionBy_RowGroupPerKey — PartitionBy plus Writer gives one
// row group per key value, each holding a single key.
func TestPartitionBy_RowGroupPerKey(t *testing.T) {
	keys := []int64{3, 1, 2, 3, 1, 3, 2, 2, 1, 3}
	vals := make([]int64, len(keys))
	for i := range vals {
		vals[i] = int64(i)
	}
	cell := gobi.NewInt64Series("h3_0", keys, nil)
	v := gobi.NewInt64Series("v", vals, nil)
	f, err := gobi.NewFrameFromSeries(cell, v)
	cell.Column().Release()
	v.Column().Release()
	if err != nil {
		t.Fatal(err)
	}
	defer f.Release()

	parts, err := f.PartitionBy("h3_0")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "cells.parquet")
	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w, err := parquetio.NewWriter(out, f.Schema(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range parts {
		if err := w.Write(p.Frame); err != nil {
			t.Fatal(err)
		}
		if err := w.EndRowGroup(); err != nil {
			t.Fatal(err)
		}
		p.Frame.Release()
	}
	if _, err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}

	pf, err := file.OpenParquetFile(path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer pf.Close()
	if pf.NumRowGroups() != 3 {
		t.Fatalf("row groups = %d, want 3", pf.NumRowGroups())
	}
	for rg := range pf.NumRowGroups() {
		cc, err := pf.MetaData().RowGroup(rg).ColumnChunk(0)
		if err != nil {
			t.Fatal(err)
		}
		st, err := cc.Statistics()
		if err != nil {
			t.Fatal(err)
		}
		mn, mx := st.EncodeMin(), st.EncodeMax()
		if string(mn) != string(mx) {
			t.Errorf("row group %d spans several keys", rg)
		}
	}
}

// TestScanFile_KeepsColumnOrder — projection pushdown asks the scan
// for columns in the file's order, so a plain scan (and anything that
// passes columns through) keeps it.
func TestScanFile_KeepsColumnOrder(t *testing.T) {
	in := sinkFixture(t, 100) // lon, lat, geometry
	for name, lf := range map[string]*gobi.LazyFrame{
		"plain":      parquetio.ScanFile(in, nil),
		"Filter":     parquetio.ScanFile(in, nil).Filter(gobi.Col("lat").Lt(gobi.Lit(50.0))),
		"WithColumn": parquetio.ScanFile(in, nil).WithColumn("z", gobi.Col("lon")),
	} {
		f, err := lf.Collect()
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"lon", "lat", "geometry"}
		if name == "WithColumn" {
			want = append(want, "z")
		}
		if !slices.Equal(f.ColumnNames(), want) {
			t.Errorf("%s: columns %v, want %v", name, f.ColumnNames(), want)
		}
		f.Release()
	}
}

// noTempFiles fails if SinkFile left a temporary file in dir.
func noTempFiles(t *testing.T, dir string) {
	t.Helper()
	left, err := filepath.Glob(filepath.Join(dir, "*.tmp"))
	if err != nil {
		t.Fatal(err)
	}
	if len(left) > 0 {
		t.Errorf("temporary files left behind: %v", left)
	}
}

// TestSinkFile_InPlaceAndFailedPlan — SinkFile writes beside the
// destination and renames at the end, so a plan can rewrite the file
// it reads, and a failed plan leaves an existing destination as it was.
func TestSinkFile_InPlaceAndFailedPlan(t *testing.T) {
	path := sinkFixture(t, 3000)
	dir := filepath.Dir(path)

	// Rewrite in place: keep lat < 50.
	stats, err := parquetio.SinkFile(parquetio.ScanFile(path, nil).Filter(gobi.Col("lat").Lt(gobi.Lit(50.0))), path, nil)
	if err != nil {
		t.Fatalf("in-place sink: %v", err)
	}
	got, err := parquetio.ReadFile(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if stats.NumRows != 1500 || got.NumRows() != 1500 {
		t.Errorf("in place: stats %d rows, file %d; want 1500", stats.NumRows, got.NumRows())
	}
	got.Release()
	noTempFiles(t, dir)

	// A failing plan (missing column) with the same source and
	// destination: the file must survive untouched.
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parquetio.SinkFile(parquetio.ScanFile(path, nil).SelectCols("nope"), path, nil); !errors.Is(err, gobi.ErrColumnNotFound) {
		t.Errorf("failing plan: err = %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("destination lost after a failed sink: %v", err)
	}
	if !slices.Equal(before, after) {
		t.Error("destination changed by a failed sink")
	}
	noTempFiles(t, dir)
}

// TestSinkFile_KeepsSchemaMetadata — a custom footer entry on the
// source survives a scan → sink, as it does a read → WriteFile, and
// the writer's own "geo" entry isn't duplicated.
func TestSinkFile_KeepsSchemaMetadata(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in.parquet")
	src := pointFrame(t, []float64{1, 2, 3}, []float64{1, 2, 3}, 0)
	if err := parquetio.WriteFile(src, in, &parquetio.WriteOptions{KeyValueMetadata: map[string]string{"dataset_version": "7"}}); err != nil {
		t.Fatal(err)
	}
	for name, lf := range map[string]*gobi.LazyFrame{
		"rows":    parquetio.ScanFile(in, nil).Filter(gobi.Col("lat").Lt(gobi.Lit(3.0))),
		"no rows": parquetio.ScanFile(in, nil).Filter(gobi.Col("lat").Gt(gobi.Lit(99.0))),
	} {
		out := filepath.Join(dir, "out.parquet")
		if _, err := parquetio.SinkFile(lf, out, nil); err != nil {
			t.Fatal(err)
		}
		if v := footerValues(t, out, "dataset_version"); len(v) != 1 || v[0] != "7" {
			t.Errorf("%s: dataset_version = %v, want [7]", name, v)
		}
		if g := footerValues(t, out, gobi.GeoParquetMetadataKey); len(g) != 1 {
			t.Errorf("%s: geo footer entries = %d, want 1", name, len(g))
		}
	}
}
