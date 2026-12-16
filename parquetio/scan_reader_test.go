package parquetio_test

import (
	"bytes"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/zoobst/gobi"
	"github.com/zoobst/gobi/parquetio"
)

// TestScanReader — a lazy scan over in-memory bytes gives the same
// rows as ScanFile, with projection and predicate pushed into the
// scan, serially and with parallel row-group workers.
func TestScanReader(t *testing.T) {
	path := sinkFixture(t, 10_000) // 10 row groups: lon, lat, geometry
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	plan := func(lf *gobi.LazyFrame) *gobi.LazyFrame {
		return lf.Filter(gobi.Col("lon").Ge(gobi.Lit(7000.0))).SelectCols("lon", "geometry")
	}
	want, err := plan(parquetio.ScanFile(path, nil)).Collect()
	if err != nil {
		t.Fatal(err)
	}
	defer want.Release()
	wantLon := floatsOf(t, want, "lon")
	slices.Sort(wantLon)

	for name, opts := range map[string]*parquetio.ReadOptions{
		"parallel": nil,
		"serial":   {ScanWorkers: 1},
		"chunked":  {ChunkRows: 300, ScanWorkers: 4},
	} {
		lf := plan(parquetio.ScanReader(bytes.NewReader(data), int64(len(data)), opts))
		got, err := lf.Collect()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		lon := floatsOf(t, got, "lon")
		slices.Sort(lon)
		if !slices.Equal(lon, wantLon) || !slices.Equal(got.ColumnNames(), []string{"lon", "geometry"}) {
			t.Errorf("%s: %d rows %v, want %d rows", name, len(lon), got.ColumnNames(), len(wantLon))
		}
		if g, _ := got.Column("geometry"); !g.IsGeometry() {
			t.Errorf("%s: geometry tag lost", name)
		}
		got.Release()
		// Pushdown reached the scan.
		if ex := lf.ExplainOptimized(); !strings.Contains(ex, "<reader, ") || !strings.Contains(ex, "cols=[lon geometry]") || !strings.Contains(ex, "pred=") {
			t.Errorf("%s: plan lacks pushdown:\n%s", name, ex)
		}
	}

	// The schema is available without collecting.
	sch := parquetio.ScanReader(bytes.NewReader(data), int64(len(data)), nil).Schema()
	if sch.NumFields() != 3 || sch.Field(0).Name != "lon" {
		t.Errorf("schema %v", sch)
	}

	// It streams into a sink like any other plan.
	var buf bytes.Buffer
	stats, err := parquetio.Sink(plan(parquetio.ScanReader(bytes.NewReader(data), int64(len(data)), nil)), &buf, nil)
	if err != nil || stats.NumRows != int64(len(wantLon)) {
		t.Errorf("sink from reader: %v, %v", stats, err)
	}

	// Bad bytes: the plan builds, the error surfaces at Collect.
	bad := parquetio.ScanReader(bytes.NewReader([]byte("not parquet")), 11, nil).Filter(gobi.Col("lon").Gt(gobi.Lit(1.0)))
	if _, err := bad.Collect(); err == nil {
		t.Error("bad payload: no error")
	}
}
