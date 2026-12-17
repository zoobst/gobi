package parquetio_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/memory"

	"github.com/zoobst/gobi"
	"github.com/zoobst/gobi/parquetio"
)

// TestSinkFile_Permissions — replacing a file keeps its permission
// bits; a new file gets what os.Create gives.
func TestSinkFile_Permissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits")
	}
	path := sinkFixture(t, 500)
	dir := filepath.Dir(path)
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := parquetio.SinkFile(parquetio.ScanFile(path, nil), path, nil); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("in-place rewrite changed mode 0600 to %o", fi.Mode().Perm())
	}

	// New destination: same mode as a file os.Create makes here.
	ref, err := os.Create(filepath.Join(dir, "ref"))
	if err != nil {
		t.Fatal(err)
	}
	ref.Close()
	refInfo, _ := os.Stat(filepath.Join(dir, "ref"))
	fresh := filepath.Join(dir, "fresh.parquet")
	if _, err := parquetio.SinkFile(parquetio.ScanFile(path, nil), fresh, nil); err != nil {
		t.Fatal(err)
	}
	fi, err = os.Stat(fresh)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != refInfo.Mode().Perm() {
		t.Errorf("new file mode %o, os.Create gives %o", fi.Mode().Perm(), refInfo.Mode().Perm())
	}
}

// TestScan_ParallelHonorsRowGroups — an explicit ReadOptions.RowGroups
// selects the same rows whatever the worker count.
func TestScan_ParallelHonorsRowGroups(t *testing.T) {
	series := gobi.NewInt64Series("v", []int64{0, 1, 2, 3, 4, 5, 6, 7}, nil)
	f, err := gobi.NewFrameFromSeries(series)
	series.Column().Release()
	if err != nil {
		t.Fatal(err)
	}
	defer f.Release()
	path := filepath.Join(t.TempDir(), "g.parquet")
	if err := parquetio.WriteFile(f, path, &parquetio.WriteOptions{RowGroupRows: 2}); err != nil { // 4 groups of 2
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	collect := func(lf *gobi.LazyFrame) ([]int64, error) {
		out, err := lf.Collect()
		if err != nil {
			return nil, err
		}
		defer out.Release()
		s, _ := out.Column("v")
		v, _ := s.Int64s()
		slices.Sort(v)
		return v, nil
	}
	for _, tc := range []struct {
		groups []int
		want   []int64
	}{{[]int{1}, []int64{2, 3}}, {[]int{0, 2, 3}, []int64{0, 1, 4, 5, 6, 7}}, {[]int{3, 1}, []int64{2, 3, 6, 7}}} {
		for _, workers := range []int{1, 2, 4} {
			opts := &parquetio.ReadOptions{RowGroups: tc.groups, ScanWorkers: workers}
			for name, lf := range map[string]*gobi.LazyFrame{
				"ScanFile":   parquetio.ScanFile(path, opts),
				"ScanReader": parquetio.ScanReader(bytes.NewReader(data), int64(len(data)), opts),
			} {
				got, err := collect(lf)
				if err != nil || !slices.Equal(got, tc.want) {
					t.Errorf("%s RowGroups %v, %d workers: %v, %v; want %v", name, tc.groups, workers, got, err, tc.want)
				}
			}
		}
	}
	// A bad index is an error in parallel too.
	if _, err := collect(parquetio.ScanFile(path, &parquetio.ReadOptions{RowGroups: []int{0, 9}, ScanWorkers: 2})); err == nil {
		t.Error("out-of-range row group with 2 workers: no error")
	}
}

// TestRequired_NullsUnderNonNullableField — a frame whose field says
// non-nullable but whose data holds a null is rejected, listed in
// RequiredColumns or not, rather than written with a zero in its place.
func TestRequired_NullsUnderNonNullableField(t *testing.T) {
	b := array.NewInt64Builder(memory.DefaultAllocator)
	b.Append(42)
	b.AppendNull()
	b.Append(44)
	s := gobi.SeriesFromArray(arrow.Field{Name: "x", Type: arrow.PrimitiveTypes.Int64, Nullable: false}, b.NewArray())
	b.Release()
	f, err := gobi.NewFrameFromSeries(s)
	s.Column().Release()
	if err != nil {
		t.Fatal(err)
	}
	defer f.Release()

	if _, err := f.WithRequired("x"); !errors.Is(err, gobi.ErrNullInRequired) {
		t.Errorf("WithRequired: err = %v", err)
	}
	for name, opts := range map[string]*parquetio.WriteOptions{"listed": {RequiredColumns: []string{"x"}}, "not listed": nil} {
		var buf bytes.Buffer
		if err := parquetio.Write(f, &buf, opts); !errors.Is(err, gobi.ErrNullInRequired) || buf.Len() != 0 {
			t.Errorf("Write, %s: err = %v, %d bytes", name, err, buf.Len())
		}
		w, err := parquetio.NewWriter(&bytes.Buffer{}, f.Schema(), opts)
		if err != nil {
			t.Fatal(err)
		}
		if err := w.Write(f); !errors.Is(err, gobi.ErrNullInRequired) {
			t.Errorf("Writer, %s: err = %v", name, err)
		}
		w.Close()
	}
}

// TestRequiredColumns_DuplicateNames — a name marks every column that
// carries it, the same in Write and Sink.
func TestRequiredColumns_DuplicateNames(t *testing.T) {
	base := idFrame(t, 10)
	dup, err := base.SelectCols("id", "id")
	if err != nil {
		t.Fatal(err)
	}
	defer dup.Release()
	opts := &parquetio.WriteOptions{RequiredColumns: []string{"id"}}
	var w, s bytes.Buffer
	if err := parquetio.Write(dup, &w, opts); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if _, err := parquetio.Sink(dup.Lazy(), &s, opts); err != nil {
		t.Fatalf("Sink: %v", err)
	}
	for name, data := range map[string][]byte{"Write": w.Bytes(), "Sink": s.Bytes()} {
		back, err := parquetio.ReadReader(bytes.NewReader(data), int64(len(data)), nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if back.NumCols() != 2 || back.Schema().Field(0).Nullable || back.Schema().Field(1).Nullable {
			t.Errorf("%s: schema %v", name, back.Schema())
		}
		back.Release()
	}
}

// TestWrite_DuplicateNamesKeepOwnNullability — with a required x and a
// nullable x, a default write checks each by position and changes
// neither: the nullable one (holding a null) stays optional, and
// Writer accepts the same frame.
func TestWrite_DuplicateNamesKeepOwnNullability(t *testing.T) {
	b := array.NewInt64Builder(memory.DefaultAllocator)
	b.AppendValues([]int64{1, 2}, nil)
	req := gobi.SeriesFromArray(arrow.Field{Name: "x", Type: arrow.PrimitiveTypes.Int64, Nullable: false}, b.NewArray())
	b.AppendValues([]int64{3, 0}, []bool{true, false})
	opt := gobi.SeriesFromArray(arrow.Field{Name: "x", Type: arrow.PrimitiveTypes.Int64, Nullable: true}, b.NewArray())
	b.Release()
	schema := arrow.NewSchema([]arrow.Field{req.Column().Field(), opt.Column().Field()}, nil)
	f, err := gobi.NewFrame(schema, []arrow.Column{*req.Column(), *opt.Column()})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Release()

	var buf bytes.Buffer
	if err := parquetio.Write(f, &buf, nil); err != nil {
		t.Fatalf("Write: %v", err)
	}
	back, err := parquetio.ReadReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer back.Release()
	if back.Schema().Field(0).Nullable || !back.Schema().Field(1).Nullable {
		t.Errorf("Write changed nullability: %v", back.Schema())
	}
	second, _ := back.ColumnAt(1)
	if second.NullCount() != 1 {
		t.Errorf("second x: %d nulls, want 1", second.NullCount())
	}

	buf.Reset()
	w, err := parquetio.NewWriter(&buf, f.Schema(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Write(f); err != nil {
		t.Errorf("Writer.Write: %v", err)
	}
	if _, err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestSinkFile_LongFileName — SinkFile takes any name WriteFile does,
// up to the filesystem's limit: its temporary file's name isn't built
// from the destination's.
func TestSinkFile_LongFileName(t *testing.T) {
	in := sinkFixture(t, 500)
	dir := filepath.Dir(in)
	long := filepath.Join(dir, strings.Repeat("n", 255-len(".parquet"))+".parquet")
	src, err := parquetio.ReadFile(in, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Release()
	if err := parquetio.WriteFile(src, long, nil); err != nil {
		t.Skipf("this filesystem refuses a 255-byte name: %v", err)
	}
	if err := os.Remove(long); err != nil {
		t.Fatal(err)
	}

	// A new destination, then the same file rewritten in place.
	for i, from := range []string{in, long} {
		stats, err := parquetio.SinkFile(parquetio.ScanFile(from, nil), long, nil)
		if err != nil {
			t.Fatalf("SinkFile %d: %v", i, err)
		}
		if stats.NumRows != 500 {
			t.Errorf("wrote %d rows, want 500", stats.NumRows)
		}
		noTempFiles(t, dir)
	}
	got, err := parquetio.ReadFile(long, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer got.Release()
	if got.NumRows() != 500 {
		t.Errorf("read back %d rows, want 500", got.NumRows())
	}
}

// TestSinkFile_PathThroughSymlink — SinkFile opens its temporary file
// in the directory the OS resolves path to, not the one a lexical
// clean of path names: link/../out is the symlink target's sibling,
// not the link's.
func TestSinkFile_PathThroughSymlink(t *testing.T) {
	in := sinkFixture(t, 500)
	base := t.TempDir()
	for _, d := range []string{"real/sub", "real/out"} {
		if err := os.MkdirAll(filepath.Join(base, filepath.FromSlash(d)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(base, "real", "sub"), filepath.Join(base, "link")); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	// Built by hand: filepath.Join would clean "link/.." away.
	sep := string(filepath.Separator)
	path := base + sep + "link" + sep + ".." + sep + "out" + sep + "data.parquet"
	src, err := parquetio.ReadFile(in, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Release()
	if err := parquetio.WriteFile(src, path, nil); err != nil {
		t.Skipf("the OS doesn't resolve %s through the link: %v", path, err)
	}
	resolved := filepath.Join(base, "real", "out", "data.parquet")
	if err := os.Remove(resolved); err != nil {
		t.Fatalf("WriteFile didn't write through the link: %v", err)
	}

	// A new destination, then the same file rewritten in place.
	for i, from := range []string{in, path} {
		stats, err := parquetio.SinkFile(parquetio.ScanFile(from, nil), path, nil)
		if err != nil {
			t.Fatalf("SinkFile %d: %v", i, err)
		}
		if stats.NumRows != 500 {
			t.Errorf("wrote %d rows, want 500", stats.NumRows)
		}
		if _, err := os.Stat(resolved); err != nil {
			t.Errorf("SinkFile %d: nothing at the resolved path: %v", i, err)
		}
		noTempFiles(t, filepath.Dir(resolved))
	}
}

// TestSinkFile_BareFileName — a path with no directory part writes to
// the working directory.
func TestSinkFile_BareFileName(t *testing.T) {
	in := sinkFixture(t, 500)
	dir := t.TempDir()
	t.Chdir(dir)
	if _, err := parquetio.SinkFile(parquetio.ScanFile(in, nil), "bare.parquet", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "bare.parquet")); err != nil {
		t.Error(err)
	}
	noTempFiles(t, dir)
}
