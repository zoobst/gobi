package parquetio

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"

	"github.com/apache/arrow-go/v18/arrow"

	"github.com/zoobst/gobi"
)

// SinkFile streams lf's result into a Parquet file at path, batch by
// batch, without collecting it into one Frame (Polars' sink_parquet).
// See Sink.
//
// The rows go to a temporary file beside path, which replaces path
// only once the sink has finished and closed: a failed plan leaves
// path as it was (and no partial file), and a plan may read the file
// it is replacing — ScanFile(p)…SinkFile(p) rewrites p in place.
// A replaced file keeps its permission bits (its owner becomes the
// writing process's, as for any newly created file); the temporary
// file is readable only by its owner while it is written. Its name is
// short and not built from path's, so any name WriteFile accepts
// works here too.
func SinkFile(lf *gobi.LazyFrame, path string, opts *WriteOptions) (*FileStats, error) {
	tmp, err := createBeside(path, 0o600)
	if err != nil {
		return nil, err
	}
	stats, err := Sink(lf, tmp, opts)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		// An existing destination keeps its permission bits; a new
		// one gets what os.Create would have given it.
		var mode fs.FileMode
		if fi, serr := os.Stat(path); serr == nil {
			mode = fi.Mode().Perm()
		} else {
			mode, err = defaultFileMode(path)
		}
		if err == nil {
			err = os.Chmod(tmp.Name(), mode)
		}
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return nil, err
	}
	return stats, nil
}

// createBeside creates a new, uniquely named file next to path (same
// directory, so a rename onto path stays on one filesystem) with the
// given permissions, less the umask. The name is fixed-length and
// independent of path's: appending a suffix to path's own name would
// push one near the filesystem's limit (255 bytes on most) past it.
//
// The directory part of path is used exactly as given. filepath.Dir
// and filepath.Join clean it, and cleaning "link/../out" to "out" is
// wrong when link is a symlink: the OS resolves the link first, so
// ".." is the target's parent, not the link's.
func createBeside(path string, perm fs.FileMode) (*os.File, error) {
	dir, _ := filepath.Split(path) // "" or ends in a separator; not cleaned
	for range 100 {
		name := dir + fmt.Sprintf(".gobi-sink-%016x.tmp", rand.Uint64())
		f, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, perm)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		return f, err
	}
	return nil, fmt.Errorf("parquetio: SinkFile: no free temporary name beside %s", path)
}

// defaultFileMode is the permission bits os.Create would give a new
// file beside path: 0666 less the process umask. Go has no portable
// way to read the umask, so it creates an empty probe file, reads its
// mode and removes it. The probe never holds data; the file being
// written is created 0600 and only widened once it is complete.
func defaultFileMode(path string) (fs.FileMode, error) {
	probe, err := createBeside(path, 0o666)
	if err != nil {
		return 0, err
	}
	fi, err := probe.Stat()
	_ = probe.Close()
	_ = os.Remove(probe.Name())
	if err != nil {
		return 0, err
	}
	return fi.Mode().Perm(), nil
}

// Sink streams lf's result into w as one Parquet file: it runs the
// plan with LazyFrame.CollectChunksFunc and writes each batch through
// a Writer, so a streaming pipeline (scan → Filter → Select →
// WithColumn …) needs about one batch of memory plus the open row
// group. Blocking operators in the plan (SortBy, GroupBy, Join) still
// gather their input first. It doesn't close w.
//
// opts is as for Write, except HilbertSort, which needs every row at
// once (sort in the plan instead). Row groups are cut every
// RowGroupRows rows; batches don't start new ones. For one row group
// per key, build the file with NewWriter and EndRowGroup instead.
//
// The file's schema is the first batch's, with every field nullable
// (a lazy plan computes its columns as nullable) except those named in
// WriteOptions.RequiredColumns, which are written REQUIRED and may
// hold no nulls. Later batches must carry the same column names, types and field
// metadata — a geometry column whose CRS changes mid-stream is an
// error, not a file labeled with the first batch's CRS. A plan that
// yields no rows writes an empty file with lf.Schema().
func Sink(lf *gobi.LazyFrame, w io.Writer, opts *WriteOptions) (*FileStats, error) {
	if opts != nil && opts.HilbertSort {
		return nil, fmt.Errorf("parquetio: Sink: HilbertSort needs every row at once; sort in the plan, or Collect and Write")
	}
	var (
		pw     *Writer
		schema *arrow.Schema
		batch  int
	)
	err := lf.CollectChunksFunc(func(f *gobi.Frame) error {
		batch++
		if pw == nil {
			schema = nullableSchema(f.Schema())
			var err error
			if pw, err = NewWriter(w, schema, opts); err != nil {
				return err
			}
		}
		conformed, err := conformFrame(f, schema, batch)
		if err != nil {
			return err
		}
		defer conformed.Release()
		return pw.Write(conformed)
	})
	if err != nil {
		if pw != nil {
			_, cerr := pw.Close()
			return nil, errors.Join(unwrapAbort(err), cerr)
		}
		return nil, unwrapAbort(err)
	}
	if pw == nil { // no rows: an empty file with the plan's schema
		if pw, err = NewWriter(w, nullableSchema(lf.Schema()), opts); err != nil {
			return nil, err
		}
	}
	return pw.Close()
}

// unwrapAbort returns the sink's own error rather than gobi's
// ErrChunksAborted wrapper around it: the callback is Sink's, not the
// caller's.
func unwrapAbort(err error) error {
	var wrapped interface{ Unwrap() []error }
	if errors.Is(err, gobi.ErrChunksAborted) && errors.As(err, &wrapped) {
		for _, e := range wrapped.Unwrap() {
			if e != gobi.ErrChunksAborted {
				return e
			}
		}
	}
	return err
}

// nullableSchema is s with every field nullable: a batch with no nulls
// may come back non-nullable while a later one has nulls. Schema-level
// metadata is kept — as with Write, it reaches the footer, minus the
// keys the writer owns or drops (writerSchema).
func nullableSchema(s *arrow.Schema) *arrow.Schema {
	fields := make([]arrow.Field, s.NumFields())
	for i, f := range s.Fields() {
		f.Nullable = true
		fields[i] = f
	}
	var md *arrow.Metadata
	if s.HasMetadata() {
		m := s.Metadata()
		md = &m
	}
	return arrow.NewSchemaWithEndian(fields, md, s.Endianness())
}

// conformFrame relabels f with schema's fields when names, types and
// field metadata agree (only nullability may differ), sharing f's
// buffers; otherwise it names the first field that differs.
func conformFrame(f *gobi.Frame, schema *arrow.Schema, batch int) (*gobi.Frame, error) {
	fs := f.Schema()
	if fs.NumFields() != schema.NumFields() {
		return nil, fmt.Errorf("parquetio: Sink: batch %d has %d columns, the file has %d", batch, fs.NumFields(), schema.NumFields())
	}
	cols := make([]arrow.Column, schema.NumFields())
	for i, want := range schema.Fields() {
		got := fs.Field(i)
		switch {
		case got.Name != want.Name || !arrow.TypeEqual(got.Type, want.Type):
			return nil, fmt.Errorf("parquetio: Sink: batch %d column %d is %s %s, the file has %s %s",
				batch, i, got.Name, got.Type, want.Name, want.Type)
		case !got.Metadata.Equal(want.Metadata):
			return nil, fmt.Errorf("parquetio: Sink: batch %d column %q field metadata %v differs from the file's %v (e.g. a CRS that changed mid-stream)",
				batch, got.Name, got.Metadata, want.Metadata)
		}
	}
	for i := range cols {
		s, err := f.ColumnAt(i)
		if err != nil {
			for j := range i {
				cols[j].Release()
			}
			return nil, err
		}
		cols[i] = *arrow.NewColumn(schema.Field(i), s.Column().Data())
	}
	out, err := gobi.NewFrame(schema, cols)
	if err != nil {
		for i := range cols {
			cols[i].Release()
		}
		return nil, err
	}
	return out, nil
}
