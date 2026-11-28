package gpkgio

import (
	"database/sql"
	_ "embed"
	"encoding/binary"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"

	"github.com/zoobst/gobi"
	"github.com/zoobst/gobi/geometry"
)

// initMetadataSQL is the DDL for the three GeoPackage 1.3 mandatory
// metadata tables. Kept as a sibling .sql file (rather than a Go
// string literal) so the SQL stays readable in editors and diff
// tools that syntax-highlight it, and so future extension DDL can
// land alongside without cluttering write.go.
//
//go:embed schema/init_metadata.sql
var initMetadataSQL string

// splitSQLStatements chops a multi-statement SQL blob into
// individual statements ready for db.Exec. Handles:
//
//   - `;`-terminated statements (each becomes one Exec call)
//   - `--` line comments (stripped before the split so a semicolon
//     inside a comment doesn't accidentally end a statement)
//   - blank lines / whitespace-only fragments (dropped)
//
// Not a full SQL tokenizer — doesn't understand string literals or
// nested block comments. Fine for our DDL, where semicolons only
// appear as statement terminators. If we ever need to embed DDL
// with semicolons inside string literals, switch to a real parser.
func splitSQLStatements(blob string) []string {
	// Strip line comments first so `-- foo ; bar` doesn't split.
	// SplitSeq (Go 1.24+) iterates without allocating a slice.
	var b strings.Builder
	for line := range strings.SplitSeq(blob, "\n") {
		if idx := strings.Index(line, "--"); idx >= 0 {
			line = line[:idx]
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	var out []string
	for part := range strings.SplitSeq(b.String(), ";") {
		s := strings.TrimSpace(part)
		if s == "" {
			continue
		}
		out = append(out, s)
	}
	return out
}

// WriteOptions controls WriteFile / Writer behavior.
type WriteOptions struct {
	// Layer names the feature table to create/replace. Required.
	// Must be a valid SQLite identifier (letters, digits, underscore,
	// not starting with a digit) — WriteFile will reject anything
	// else so we can safely interpolate it into DDL without a full
	// quoting round-trip.
	Layer string

	// GeomCol names the geometry column in the output layer.
	// Defaults to the first Frame column tagged as WKB geometry
	// (via gobi.GeometryField). If the Frame has no geometry
	// column at all, the file is written as an attribute-only
	// table (still valid GeoPackage, just no gpkg_geometry_columns
	// entry for this layer).
	GeomCol string

	// SRID is the spatial reference identifier stamped into every
	// row's GPB header + registered in gpkg_contents. Defaults to
	// the value carried by the geometry column's schema metadata
	// (gobi.MetaGeometryCRS); if that's unset, defaults to 4326.
	//
	// The corresponding row in gpkg_spatial_ref_sys is inserted
	// on-demand — the default 4326 (WGS84) is always registered
	// even for attribute-only layers so the file passes strict
	// validators.
	SRID int32

	// BatchSize is the number of rows per transaction commit. Higher
	// values reduce commit overhead but grow the WAL / journal on
	// crash-safety trade-off. 1000 is a reasonable default matching
	// GDAL's ogr2ogr for GPKG output.
	BatchSize int

	// SkipRTree, when true, disables creation of the standard
	// GeoPackage rtree_<layer>_<geomcol> shadow table. Skipped
	// automatically when the Frame has no geometry column.
	//
	// The RTree is created by default because the per-insert
	// overhead is small and it unlocks fast bbox filtering on
	// downstream reads (both from gobi and from external tools
	// like QGIS / GDAL). Use this opt-out only when you're
	// writing intermediate scratch files where read-side
	// filtering doesn't matter.
	SkipRTree bool

	// Replace, when true, drops any pre-existing layer with the
	// same name (feature table + gpkg_contents row + gpkg_geometry_columns
	// row + RTree shadow tables + triggers) before creating the new
	// one. When false, WriteFile errors if the layer already exists —
	// the safer default that keeps us from silently clobbering data
	// in an existing multi-layer GeoPackage.
	Replace bool
}

// colWriter reads one row's value from a Series and returns it in a
// form the SQLite driver understands (Go primitives, []byte for
// binary, string for text, nil for null). Constructed once per
// column at DDL build time and reused across every row.
type colWriter struct {
	name string
	read func(row int) (any, error)
}

// defaultWriteOptions returns a copy of opts with zero-value fields
// filled in. Never mutates the caller's struct.
func defaultWriteOptions(opts *WriteOptions) WriteOptions {
	out := WriteOptions{
		SRID:      4326,
		BatchSize: 1000,
	}
	if opts != nil {
		if opts.Layer != "" {
			out.Layer = opts.Layer
		}
		if opts.GeomCol != "" {
			out.GeomCol = opts.GeomCol
		}
		if opts.SRID != 0 {
			out.SRID = opts.SRID
		}
		if opts.BatchSize > 0 {
			out.BatchSize = opts.BatchSize
		}
		out.SkipRTree = opts.SkipRTree
		out.Replace = opts.Replace
	}
	return out
}

// WriteFile writes df to a GeoPackage file at path, creating the file
// if it doesn't exist. When the file already exists, the layer is
// appended (or replaced when opts.Replace is true) — other layers
// stay untouched.
//
// The Frame's geometry column (if any) is detected via the arrow
// schema metadata that gobi.GeometryField() sets; alternatively
// opts.GeomCol can name it explicitly. Non-geometry columns are
// written as native SQLite affinity types based on the Frame's
// arrow schema:
//
//	Int8/16/32/64, Uint8/16/32/64 → INTEGER
//	Float32/64                    → REAL
//	Bool                          → INTEGER (0 or 1)
//	String, LargeString           → TEXT
//	Binary, LargeBinary           → BLOB
//	Timestamp                     → DATETIME, "YYYY-MM-DDTHH:MM:SS.SSSZ" (UTC, ms)
//	Date32, Date64                → DATE, "YYYY-MM-DD"
//
// Other types are rejected.
//
// Batch inserts run in a single transaction of opts.BatchSize rows
// each. Prepared statements are reused across the write.
func WriteFile(df *gobi.Frame, path string, opts *WriteOptions) error {
	db, err := openWriteDB(path)
	if err != nil {
		return err
	}
	defer db.Close()
	return writeLayerToDB(db, df, opts)
}

// Layer pairs a Frame with its per-layer WriteOptions for the batch
// WriteMany entry point. Opts must be non-nil and carry a valid
// Layer name; every field the WriteFile signature accepts is
// honored (GeomCol, Replace, SkipRTree, SRID, BatchSize, ...).
type Layer struct {
	Frame *gobi.Frame
	Opts  *WriteOptions
}

// WriteMany writes N layers to a GeoPackage file under a single
// SQLite connection, amortizing the PRAGMA setup + metadata-table
// initialization + Open/Close overhead across the whole batch.
// Semantically equivalent to calling WriteFile once per Layer with
// the shared setup collapsed to one pass.
//
// Per-layer semantics match WriteFile exactly:
//   - Opts.Layer required + validated as a SQLite identifier
//   - Opts.Replace drops any pre-existing same-named layer via the
//     internal dropLayer helper
//   - Each layer's row inserts run in their own transaction
//     (existing insertRows shape) — one bad layer doesn't roll back
//     the layers written before it
//
// Failure model: **first-error-wins**. On the first per-layer
// failure WriteMany returns immediately with the index and layer
// name wrapped into the error. Layers before it stay written; layers
// after it aren't attempted. Callers who want per-layer isolation
// call WriteMany in slices of one, or catch the error and inspect
// which layer failed.
//
// Empty layer slice is a no-op (returns nil without touching the
// file). Duplicate layer names within the slice behave as if the
// caller had run two WriteFile calls back-to-back: without Replace
// on the second, layerExists errors; with Replace, the second
// overwrites the first.
//
// Motivating shape: batch writers producing N per-partition layers
// (typically 1K-10K in per-id aggregation pipelines) — the old
// one-WriteFile-per-layer pattern paid ~1-3ms per layer of pure
// SQLite ceremony that this API amortizes to one pass.
func WriteMany(path string, layers ...Layer) error {
	if len(layers) == 0 {
		return nil
	}
	db, err := openWriteDB(path)
	if err != nil {
		return err
	}
	defer db.Close()
	for i, layer := range layers {
		if err := writeLayerToDB(db, layer.Frame, layer.Opts); err != nil {
			name := "<unnamed>"
			if layer.Opts != nil {
				name = layer.Opts.Layer
			}
			return fmt.Errorf("gpkg: WriteMany[%d] layer %q: %w", i, name, err)
		}
	}
	return nil
}

// openWriteDB opens the sqlite file at path and applies the shared
// setup steps every write path needs: WAL journal, GeoPackage
// application_id + user_version stamps, and the metadata table
// scaffolding. Callers close the returned handle.
//
// All PRAGMA + init operations are idempotent — safe to call on an
// existing gpkg file. WriteFile calls this once per invocation;
// WriteMany calls it once for the whole batch, which is the
// motivating amortization: the per-layer setup cost (~1-3ms of
// PRAGMA + CREATE TABLE IF NOT EXISTS + WAL flush on the first
// write) is paid once instead of N times.
func openWriteDB(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	// Serialize writes on a single connection. modernc.org/sqlite
	// is fine with concurrent readers but writers on the same file
	// must run one at a time; keeping the pool at 1 conn removes
	// any ambiguity about which conn holds the transaction.
	db.SetMaxOpenConns(1)

	if _, err := db.Exec(`PRAGMA journal_mode = WAL`); err != nil {
		db.Close()
		return nil, fmt.Errorf("gpkg: enable WAL: %w", err)
	}
	// application_id + user_version are what makes the file
	// recognizable as GeoPackage 1.3 by QGIS / GDAL / ogr2ogr.
	// application_id = ASCII "GPKG" (0x47504B47) per spec §1.1.1.1;
	// user_version = 10300 → GeoPackage 1.3.
	if _, err := db.Exec(`PRAGMA application_id = 1196444487`); err != nil {
		db.Close()
		return nil, fmt.Errorf("gpkg: set application_id: %w", err)
	}
	if _, err := db.Exec(`PRAGMA user_version = 10300`); err != nil {
		db.Close()
		return nil, fmt.Errorf("gpkg: set user_version: %w", err)
	}
	if err := initMetadataTables(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("gpkg: init metadata: %w", err)
	}
	return db, nil
}

// writeLayerToDB writes one layer into an already-opened + initialized
// gpkg database. Shared implementation between WriteFile (one call)
// and WriteMany (loop). Callers are responsible for opening the db
// via openWriteDB — the PRAGMAs + metadata scaffolding this function
// depends on live there.
func writeLayerToDB(db *sql.DB, df *gobi.Frame, opts *WriteOptions) error {
	o := defaultWriteOptions(opts)
	if o.Layer == "" {
		return fmt.Errorf("gpkg: Layer is required")
	}
	if !validSQLIdent(o.Layer) {
		return fmt.Errorf("gpkg: Layer %q is not a valid SQLite identifier", o.Layer)
	}

	// Normalize to single-chunk so columnWriter's per-type fast paths
	// can index directly into one arrow.Array per column. gobi.Concat
	// (including the FC-batch stitch inside geojsonio.ReadFile) leaves
	// frames multi-chunk; without this, every non-numeric column
	// would fall off the fast path and hit the "unsupported column
	// type" error. Idempotent — same-pointer + Retain when the frame
	// is already single-chunk, so callers who pass a hand-built or
	// Collect'd frame pay only the extra Retain/Release pair.
	df, err := df.CompactChunks()
	if err != nil {
		return fmt.Errorf("gpkg: compact frame: %w", err)
	}
	defer df.Release()

	// Detect the geometry column if the caller didn't name one.
	geomIdx := -1
	if o.GeomCol != "" {
		i, err := columnIndex(df, o.GeomCol)
		if err != nil {
			return err
		}
		geomIdx = i
	} else {
		for i := 0; i < df.NumCols(); i++ {
			s, err := df.ColumnAt(i)
			if err != nil {
				return err
			}
			if s.IsGeometry() {
				geomIdx = i
				o.GeomCol = s.Name()
				break
			}
		}
	}
	// If a geometry column was requested but the Frame's field lacks
	// the geometry marker, still write it as BLOB — but skip the
	// gpkg_geometry_columns registration so the resulting file isn't
	// ambiguously advertised as a feature table.
	geomOK := geomIdx >= 0
	if geomOK {
		s, _ := df.ColumnAt(geomIdx)
		if !s.IsGeometry() {
			geomOK = false
		}
		if o.SRID == 4326 {
			// Pick up the geometry field's declared CRS if the caller
			// left SRID at the default — matches user expectation
			// that "the geometry says it's in EPSG:X" flows through.
			if epsg := geometryEPSGFromField(s.Column().Field()); epsg > 0 {
				o.SRID = epsg
			}
		}
	}

	if err := registerSRS(db, o.SRID); err != nil {
		return fmt.Errorf("gpkg: register srs: %w", err)
	}
	if o.Replace {
		if err := dropLayer(db, o.Layer); err != nil {
			return fmt.Errorf("gpkg: drop existing layer: %w", err)
		}
	}
	if err := layerExists(db, o.Layer); err != nil {
		return err
	}

	// Build feature table DDL from the frame schema. The geometry
	// column, if any, gets a BLOB affinity so the raw GPB blob fits.
	tableDDL, colDDL, err := buildFeatureTableDDL(df, o.Layer, geomIdx)
	if err != nil {
		return err
	}
	if _, err := db.Exec(tableDDL); err != nil {
		return fmt.Errorf("gpkg: create layer table: %w\nSQL: %s", err, tableDDL)
	}

	// Register in gpkg_contents + gpkg_geometry_columns (feature
	// tables only). gpkg_contents.last_change is set to
	// datetime('now') so QGIS shows a fresh timestamp on the layer.
	if err := registerLayerContents(db, o.Layer, o.SRID); err != nil {
		return fmt.Errorf("gpkg: register layer: %w", err)
	}
	if geomOK {
		geomTypeName, z := geomTypeForColumn(df, geomIdx)
		// m = 0: gobi's WKB never carries M values.
		if _, err := db.Exec(`
			INSERT OR REPLACE INTO gpkg_geometry_columns
			  (table_name, column_name, geometry_type_name, srs_id, z, m)
			VALUES (?, ?, ?, ?, ?, 0)`,
			o.Layer, o.GeomCol, geomTypeName, o.SRID, z); err != nil {
			return fmt.Errorf("gpkg: register geometry column: %w", err)
		}
	}

	// Optional RTree — see rtree.go. Skipped when there's no geometry.
	if !o.SkipRTree && geomOK {
		if err := createRTree(db, o.Layer, o.GeomCol); err != nil {
			return fmt.Errorf("gpkg: create rtree: %w", err)
		}
	}

	// Insert rows in batches.
	return insertRows(db, df, o, geomIdx, colDDL)
}

// insertRows runs the actual batched INSERT loop. Wraps every
// opts.BatchSize rows in a single transaction for throughput; uses
// one prepared statement across the whole write. Also accumulates
// the layer's extent (min/max x/y) and, at the end, writes it into
// gpkg_contents.
func insertRows(db *sql.DB, df *gobi.Frame, opts WriteOptions, geomIdx int, cols []colWriter) error {
	if len(cols) == 0 || df.NumRows() == 0 {
		return nil
	}
	// Build the INSERT statement text once. Column names + `?`
	// placeholders in the same order as `cols`.
	names := make([]string, len(cols))
	qs := make([]string, len(cols))
	for i, c := range cols {
		names[i] = quoteIdent(c.name)
		qs[i] = "?"
	}
	insertSQL := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)",
		quoteIdent(opts.Layer),
		strings.Join(names, ", "),
		strings.Join(qs, ", "))

	// If RTree is enabled + there's a geometry column, the insert
	// loop also writes into the shadow table. Direct maintenance
	// because pure-Go SQLite lacks the SpatiaLite ST_* functions
	// the spec's example triggers rely on. See rtree.go for the
	// full rationale.
	rtreeSQL := ""
	if !opts.SkipRTree && geomIdx >= 0 {
		rtreeSQL = fmt.Sprintf("INSERT INTO %s (id, minx, maxx, miny, maxy) VALUES (?, ?, ?, ?, ?)",
			quoteIdent(rtreeTableName(opts.Layer, opts.GeomCol)))
	}

	extent := geometry.EmptyBounds()

	nRows := df.NumRows()
	batchSize := opts.BatchSize
	scratch := make([]byte, 0, 64) // reused for GPB encoding

	for start := 0; start < nRows; start += batchSize {
		end := min(start+batchSize, nRows)
		if err := insertBatch(db, insertSQL, rtreeSQL, cols, geomIdx, opts.SRID, start, end, &extent, &scratch); err != nil {
			return err
		}
	}

	// Final bounds → gpkg_contents.
	if !extent.Empty() {
		if _, err := db.Exec(`
			UPDATE gpkg_contents
			SET min_x = ?, min_y = ?, max_x = ?, max_y = ?, last_change = datetime('now')
			WHERE table_name = ?`,
			extent.MinX, extent.MinY, extent.MaxX, extent.MaxY, opts.Layer); err != nil {
			return fmt.Errorf("gpkg: update contents bounds: %w", err)
		}
	}
	return nil
}

// insertBatch runs one transaction with one prepared statement for
// rows [start, end). When rtreeSQL is non-empty, a second prepared
// statement writes each geometry-carrying row's envelope into the
// RTree shadow table before the row's fid is even known — we use
// tx.LastInsertId() after each feature INSERT to get the fid the
// AUTOINCREMENT column just assigned.
//
// Accumulates the layer's extent into *extent as a side effect.
// scratch is a reusable []byte for GPB blob building.
func insertBatch(db *sql.DB, insertSQL, rtreeSQL string, cols []colWriter, geomIdx int, srsID int32, start, end int, extent *geometry.Bounds, scratch *[]byte) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	stmt, err := tx.Prepare(insertSQL)
	if err != nil {
		return fmt.Errorf("gpkg: prepare insert: %w\nSQL: %s", err, insertSQL)
	}
	defer stmt.Close()

	var rtreeStmt *sql.Stmt
	if rtreeSQL != "" {
		rtreeStmt, err = tx.Prepare(rtreeSQL)
		if err != nil {
			return fmt.Errorf("gpkg: prepare rtree insert: %w\nSQL: %s", err, rtreeSQL)
		}
		defer rtreeStmt.Close()
	}

	vals := make([]any, len(cols))
	// Track the current row's bounds so we can push them into the
	// RTree after INSERTing the feature row. reset to Empty per row.
	rowBounds := geometry.EmptyBounds()
	rowHasGeom := false

	for row := start; row < end; row++ {
		rowBounds = geometry.EmptyBounds()
		rowHasGeom = false
		for i, c := range cols {
			v, err := c.read(row)
			if err != nil {
				return fmt.Errorf("gpkg: read %s row %d: %w", c.name, row, err)
			}
			if i == geomIdxLocal(cols, geomIdx) && v != nil {
				// Geometry: wrap the raw WKB in a GPB header + envelope.
				wkb, ok := v.([]byte)
				if !ok {
					return fmt.Errorf("gpkg: geom column %q row %d not []byte: %T",
						c.name, row, v)
				}
				blob, b, err := encodeGPKGGeometry(*scratch, wkb, srsID)
				if err != nil {
					return fmt.Errorf("gpkg: encode row %d: %w", row, err)
				}
				*scratch = blob
				// Extend the layer extent for gpkg_contents at commit.
				*extent = extent.Union(b)
				rowBounds = b
				rowHasGeom = true
				// Copy blob into a fresh slice so scratch reuse on
				// the next row doesn't overwrite the value the
				// driver is about to marshal.
				payload := make([]byte, len(blob))
				copy(payload, blob)
				vals[i] = payload
				continue
			}
			vals[i] = v
		}
		res, err := stmt.Exec(vals...)
		if err != nil {
			return fmt.Errorf("gpkg: insert row %d: %w", row, err)
		}
		if rtreeStmt != nil && rowHasGeom && !rowBounds.Empty() {
			fid, err := res.LastInsertId()
			if err != nil {
				return fmt.Errorf("gpkg: last insert id row %d: %w", row, err)
			}
			if _, err := rtreeStmt.Exec(fid, rowBounds.MinX, rowBounds.MaxX, rowBounds.MinY, rowBounds.MaxY); err != nil {
				return fmt.Errorf("gpkg: rtree insert row %d: %w", row, err)
			}
		}
	}
	return tx.Commit()
}

// geomIdxLocal returns the position of the geometry column within the
// cols slice, or -1 if there's no geometry. Since cols is built in
// the same order as the Frame's columns, the frame's geomIdx aligns
// with the same index in cols.
func geomIdxLocal(cols []colWriter, geomIdx int) int {
	if geomIdx < 0 || geomIdx >= len(cols) {
		return -1
	}
	return geomIdx
}

// buildFeatureTableDDL emits the CREATE TABLE statement for the
// feature layer + returns a list of colWriter closures that will
// pull typed values out of the frame at row R. The output columns
// order matches the frame's schema so index alignment is preserved.
//
// The primary key column is named "fid" per GeoPackage convention;
// callers can rely on it being present + auto-incrementing. If the
// frame already has a column named "fid" we use it verbatim
// (assumed integer); otherwise we insert an implicit fid.
func buildFeatureTableDDL(df *gobi.Frame, table string, geomIdx int) (string, []colWriter, error) {
	var (
		parts   []string
		writers []colWriter
		hasFID  bool
	)
	names := df.ColumnNames()
	for i, name := range names {
		s, err := df.ColumnAt(i)
		if err != nil {
			return "", nil, err
		}
		if name == "fid" {
			hasFID = true
		}
		affinity := sqliteAffinity(s.DataType(), i == geomIdx)
		parts = append(parts, fmt.Sprintf("%s %s", quoteIdent(name), affinity))
		w, err := columnWriter(s, name)
		if err != nil {
			return "", nil, err
		}
		writers = append(writers, w)
	}
	// Add fid column at the front if the frame doesn't already have one.
	// GeoPackage feature tables MUST have an INTEGER PRIMARY KEY column.
	if !hasFID {
		parts = append([]string{`"fid" INTEGER PRIMARY KEY AUTOINCREMENT`}, parts...)
	} else {
		// Rewrite the existing fid column to be a PK. This is
		// best-effort — if the caller's fid type isn't Int, the DDL
		// will fail at CREATE and they'll see a clear error.
		for i, p := range parts {
			if strings.HasPrefix(p, `"fid" `) {
				parts[i] = `"fid" INTEGER PRIMARY KEY AUTOINCREMENT`
				break
			}
		}
	}

	ddl := fmt.Sprintf("CREATE TABLE %s (%s)",
		quoteIdent(table),
		strings.Join(parts, ", "))
	return ddl, writers, nil
}

// columnWriter picks the read closure for one Series based on its
// arrow type. Falls back to a generic readScalarAt-shaped path for
// anything not in the fast-type list.
func columnWriter(s gobi.Series, name string) (colWriter, error) {
	dt := s.DataType()
	// One-chunk fast path: pull the concrete arrow.Array once and
	// index into it directly. Multi-chunk fallback goes through
	// gobi's row-walker.
	chunks := s.Column().Data().Chunks()
	if len(chunks) == 1 {
		if w, ok := singleChunkColumnWriter(name, chunks[0]); ok {
			return w, nil
		}
	}
	// Fall through: no fast path for this arrow type. gpkg's write
	// path can't marshal arbitrary types into SQLite without picking
	// an affinity, so this is an outright error rather than a slow
	// fallback. Add a case to singleChunkColumnWriter if you need
	// support for a new type.
	return colWriter{}, fmt.Errorf("gpkg: unsupported column type %s for column %q", dt, name)
}

// singleChunkColumnWriter returns a fast read closure keyed on the
// concrete arrow.Array type of the single-chunk column. ok=false
// when the type isn't in the supported list — caller falls back to
// the generic path.
func singleChunkColumnWriter(name string, chunk arrow.Array) (colWriter, bool) {
	switch a := chunk.(type) {
	case *array.Int64:
		return colWriter{name: name, read: func(row int) (any, error) {
			if a.IsNull(row) {
				return nil, nil
			}
			return a.Value(row), nil
		}}, true
	case *array.Int32:
		return colWriter{name: name, read: func(row int) (any, error) {
			if a.IsNull(row) {
				return nil, nil
			}
			return int64(a.Value(row)), nil
		}}, true
	case *array.Uint64:
		return colWriter{name: name, read: func(row int) (any, error) {
			if a.IsNull(row) {
				return nil, nil
			}
			return int64(a.Value(row)), nil
		}}, true
	case *array.Uint32:
		return colWriter{name: name, read: func(row int) (any, error) {
			if a.IsNull(row) {
				return nil, nil
			}
			return int64(a.Value(row)), nil
		}}, true
	case *array.Float64:
		return colWriter{name: name, read: func(row int) (any, error) {
			if a.IsNull(row) {
				return nil, nil
			}
			return a.Value(row), nil
		}}, true
	case *array.Float32:
		return colWriter{name: name, read: func(row int) (any, error) {
			if a.IsNull(row) {
				return nil, nil
			}
			return float64(a.Value(row)), nil
		}}, true
	case *array.Boolean:
		return colWriter{name: name, read: func(row int) (any, error) {
			if a.IsNull(row) {
				return nil, nil
			}
			if a.Value(row) {
				return int64(1), nil
			}
			return int64(0), nil
		}}, true
	case *array.String:
		return colWriter{name: name, read: func(row int) (any, error) {
			if a.IsNull(row) {
				return nil, nil
			}
			return a.Value(row), nil
		}}, true
	case *array.LargeString:
		return colWriter{name: name, read: func(row int) (any, error) {
			if a.IsNull(row) {
				return nil, nil
			}
			return a.Value(row), nil
		}}, true
	case *array.Binary:
		return colWriter{name: name, read: func(row int) (any, error) {
			if a.IsNull(row) {
				return nil, nil
			}
			return a.Value(row), nil
		}}, true
	case *array.Timestamp:
		unit := a.DataType().(*arrow.TimestampType).Unit
		return timeWriter(name, a, dateTimeLayout, func(row int) time.Time { return a.Value(row).ToTime(unit) }), true
	case *array.Date32:
		return timeWriter(name, a, dateLayout, func(row int) time.Time { return a.Value(row).ToTime() }), true
	case *array.Date64:
		return timeWriter(name, a, dateLayout, func(row int) time.Time { return a.Value(row).ToTime() }), true
	}
	return colWriter{}, false
}

// GeoPackage date encodings (spec §1.1.1.1.1, Requirement 5): a DATE
// is ISO-8601 "YYYY-MM-DD", a DATETIME "YYYY-MM-DDTHH:MM:SS.SSSZ" in
// UTC. QGIS and GDAL recognize columns as temporal only in this form.
const (
	dateLayout     = "2006-01-02"
	dateTimeLayout = "2006-01-02T15:04:05.000Z"
)

// timeWriter writes a date or timestamp column as GeoPackage text in
// layout (dateLayout or dateTimeLayout), in UTC. Precision below a
// millisecond is truncated, as the format has none. A year outside
// 0000-9999 has no ISO-8601 form the format allows, so it's an error
// rather than a string nothing reads back.
func timeWriter(name string, a arrow.Array, layout string, at func(row int) time.Time) colWriter {
	return colWriter{name: name, read: func(row int) (any, error) {
		if a.IsNull(row) {
			return nil, nil
		}
		t := at(row).UTC()
		if y := t.Year(); y < 0 || y > 9999 {
			return nil, fmt.Errorf("gpkg: column %q row %d: year %d is outside the 0000-9999 a GeoPackage date can hold", name, row, y)
		}
		return t.Format(layout), nil
	}}
}

// sqliteAffinity picks the declared SQLite type for the arrow type:
// one of SQLite's affinities (INTEGER, TEXT, BLOB, REAL), or the
// GeoPackage DATE / DATETIME types for dates and timestamps. Geometry
// columns are always BLOB.
func sqliteAffinity(dt arrow.DataType, isGeom bool) string {
	if isGeom {
		return "BLOB"
	}
	switch dt.ID() {
	case arrow.INT8, arrow.INT16, arrow.INT32, arrow.INT64,
		arrow.UINT8, arrow.UINT16, arrow.UINT32, arrow.UINT64,
		arrow.BOOL:
		return "INTEGER"
	case arrow.TIMESTAMP:
		return "DATETIME"
	case arrow.DATE32, arrow.DATE64:
		return "DATE"
	case arrow.FLOAT16, arrow.FLOAT32, arrow.FLOAT64:
		return "REAL"
	case arrow.STRING, arrow.LARGE_STRING:
		return "TEXT"
	case arrow.BINARY, arrow.LARGE_BINARY, arrow.FIXED_SIZE_BINARY:
		return "BLOB"
	}
	return "TEXT"
}

// -----------------------------------------------------------------------------
// GPB blob encoding
// -----------------------------------------------------------------------------

// encodeGPKGGeometry wraps wkb in an OGC GeoPackage Binary header
// with the standard XY envelope (flags = 0x01 << 1 = 0x02, plus
// bit 0 = 1 for little-endian). An empty geometry (no coordinates,
// e.g. a Polygon with no rings) gets the empty flag (bit 4) and no
// envelope instead, as spec §2.1.3.1.1 says: its bounds are the
// inverted EmptyBounds sentinel, not a box. Appends into dst so
// callers can reuse a scratch buffer across rows. Returns the
// appended slice plus the parsed bounds so the layer's extent can
// accumulate (Union and the R-tree skip empty bounds).
//
// Layout (spec §2.1.3.1):
//
//	byte  0..1  magic "GP"
//	byte  2     version (0)
//	byte  3     flags (bits: 0=byte-order, 3..1=envelope kind, 4=empty, 5=binary type, 6..7=reserved)
//	byte  4..7  SRS ID (little-endian int32)
//	byte  8..39 envelope minX, maxX, minY, maxY (float64 LE) — 32 bytes total for XY
//	byte 40..   WKB payload
func encodeGPKGGeometry(dst, wkb []byte, srsID int32) ([]byte, geometry.Bounds, error) {
	g, err := geometry.ParseWKB(wkb)
	if err != nil {
		return nil, geometry.EmptyBounds(), fmt.Errorf("parse wkb: %w", err)
	}
	b := g.Bounds()

	dst = dst[:0]
	dst = append(dst, 'G', 'P')
	dst = append(dst, 0) // version
	empty := b.Empty()
	// Bits: 7..6 = 00 reserved, 5 = 0 standard, 4 = empty,
	// 3..1 = envelope (001 XY, 000 none), 0 = 1 LE.
	if empty {
		dst = append(dst, 0b0001_0001)
	} else {
		dst = append(dst, 0b0000_0011)
	}
	var srs [4]byte
	binary.LittleEndian.PutUint32(srs[:], uint32(srsID))
	dst = append(dst, srs[:]...)
	if empty {
		return append(dst, wkb...), b, nil
	}

	var env [32]byte
	binary.LittleEndian.PutUint64(env[0:8], f64bits(b.MinX))
	binary.LittleEndian.PutUint64(env[8:16], f64bits(b.MaxX))
	binary.LittleEndian.PutUint64(env[16:24], f64bits(b.MinY))
	binary.LittleEndian.PutUint64(env[24:32], f64bits(b.MaxY))
	dst = append(dst, env[:]...)

	dst = append(dst, wkb...)
	return dst, b, nil
}

// f64bits reinterprets a float64 as its IEEE-754 bit pattern. Uses
// math.Float64bits — the standard library's canonical implementation
// handles NaN payloads correctly and inlines cleanly.
func f64bits(v float64) uint64 { return math.Float64bits(v) }

// -----------------------------------------------------------------------------
// Metadata + helpers
// -----------------------------------------------------------------------------

// initMetadataTables ensures every mandatory GeoPackage metadata
// table exists. Idempotent — safe to call on an existing file. The
// three tables required by spec §1.1.3 are:
//
//	gpkg_spatial_ref_sys      — coordinate reference system registry
//	gpkg_contents             — table of contents (one row per layer)
//	gpkg_geometry_columns     — geometry-column descriptor per feature layer
//
// The DDL lives in schema/init_metadata.sql (embedded above via
// //go:embed) so the SQL stays syntax-highlightable and any future
// change to spec-compliance shows up as a clean diff.
//
// Two additional tables (gpkg_extensions, gpkg_ogr_contents) are
// created elsewhere: gpkg_extensions comes from createRTree when a
// spatial index is emitted; gpkg_ogr_contents isn't required and
// isn't written.
func initMetadataTables(db *sql.DB) error {
	for _, s := range splitSQLStatements(initMetadataSQL) {
		if _, err := db.Exec(s); err != nil {
			return fmt.Errorf("exec: %w\nSQL: %s", err, s)
		}
	}
	// Insert the three mandatory SRS rows the spec requires:
	// -1 (undefined cartesian), 0 (undefined geographic), 4326 (WGS84).
	// INSERT OR IGNORE keeps us idempotent when opening an existing file.
	seeds := []struct {
		name string
		id   int32
		org  string
		code int32
		def  string
		desc string
	}{
		{"Undefined cartesian SRS", -1, "NONE", -1, "undefined", "undefined cartesian coordinate reference system"},
		{"Undefined geographic SRS", 0, "NONE", 0, "undefined", "undefined geographic coordinate reference system"},
		{"WGS 84 geodetic", 4326, "EPSG", 4326, wkt4326, "WGS 84 (long, lat) — EPSG:4326"},
	}
	for _, s := range seeds {
		if _, err := db.Exec(`
			INSERT OR IGNORE INTO gpkg_spatial_ref_sys
			  (srs_name, srs_id, organization, organization_coordsys_id, definition, description)
			VALUES (?, ?, ?, ?, ?, ?)`,
			s.name, s.id, s.org, s.code, s.def, s.desc); err != nil {
			return fmt.Errorf("seed srs %d: %w", s.id, err)
		}
	}
	return nil
}

// registerSRS inserts a placeholder row for a custom SRS ID that
// isn't one of the pre-seeded defaults. Uses INSERT OR IGNORE so
// this is a no-op when the SRS row already exists.
func registerSRS(db *sql.DB, srsID int32) error {
	// Already seeded by initMetadataTables — skip the extra insert.
	if srsID == -1 || srsID == 0 || srsID == 4326 {
		return nil
	}
	_, err := db.Exec(`
		INSERT OR IGNORE INTO gpkg_spatial_ref_sys
		  (srs_name, srs_id, organization, organization_coordsys_id, definition, description)
		VALUES (?, ?, ?, ?, ?, ?)`,
		fmt.Sprintf("EPSG:%d", srsID), srsID, "EPSG", srsID, "unknown", "registered by gobi")
	return err
}

// registerLayerContents inserts / replaces the layer's row in
// gpkg_contents. Bounds are set to NULL initially; updated at end
// of write with the accumulated extent.
func registerLayerContents(db *sql.DB, layer string, srsID int32) error {
	_, err := db.Exec(`
		INSERT OR REPLACE INTO gpkg_contents
		  (table_name, data_type, identifier, description, last_change, srs_id)
		VALUES (?, 'features', ?, '', datetime('now'), ?)`,
		layer, layer, srsID)
	return err
}

// ErrLayerNotFound is returned by RemoveLayer when the requested
// layer isn't registered in gpkg_contents. Distinguishes "already
// gone" from "file not a valid GeoPackage" — the latter surfaces
// as a SQLite error instead. Callers who want an idempotent drop
// check via errors.Is(err, gpkgio.ErrLayerNotFound).
var ErrLayerNotFound = fmt.Errorf("gpkg: layer not found")

// RemoveLayer drops the named layer from the GeoPackage file at
// path: the feature table, its RTree shadow (if any), and the
// gpkg_contents / gpkg_geometry_columns metadata rows. If external
// tooling (GDAL / QGIS) opened the file and installed additional
// triggers against the feature table, SQLite drops them
// automatically when the feature table is dropped.
//
// Errors with ErrLayerNotFound if the layer isn't present.
// Package-level one-shot for callers who don't need a persistent
// handle; the *GeoPackage.RemoveLayer method has identical
// semantics when a handle is already open.
//
// Use case: overwriting a specific layer in a multi-layer
// GeoPackage without touching the others (WriteFile with
// Replace:true drops-then-writes but only the layer being
// written; RemoveLayer is the standalone primitive for in-place
// filter-and-rewrite or out-of-band cleanup).
func RemoveLayer(path, layer string) error {
	if layer == "" {
		return fmt.Errorf("gpkg: RemoveLayer: layer name is required")
	}
	if !validSQLIdent(layer) {
		return fmt.Errorf("gpkg: RemoveLayer: layer %q is not a valid SQLite identifier", layer)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	return removeLayerOnDB(db, layer)
}

// RemoveLayer drops layer from an already-open GeoPackage handle.
// See the package-level RemoveLayer for details.
func (g *GeoPackage) RemoveLayer(layer string) error {
	if layer == "" {
		return fmt.Errorf("gpkg: RemoveLayer: layer name is required")
	}
	if !validSQLIdent(layer) {
		return fmt.Errorf("gpkg: RemoveLayer: layer %q is not a valid SQLite identifier", layer)
	}
	return removeLayerOnDB(g.db, layer)
}

// removeLayerOnDB is the shared implementation. Verifies the layer
// is registered in gpkg_contents (returning ErrLayerNotFound if
// not) before delegating to dropLayer for the actual demolition.
func removeLayerOnDB(db *sql.DB, layer string) error {
	var name string
	err := db.QueryRow(
		`SELECT table_name FROM gpkg_contents WHERE table_name = ?`,
		layer).Scan(&name)
	if err == sql.ErrNoRows {
		return fmt.Errorf("%w: %q", ErrLayerNotFound, layer)
	}
	if err != nil {
		return fmt.Errorf("gpkg: RemoveLayer: check gpkg_contents: %w", err)
	}
	if err := dropLayer(db, layer); err != nil {
		return fmt.Errorf("gpkg: RemoveLayer: %w", err)
	}
	return nil
}

// dropLayer removes every artifact of a previous layer with the
// same name: the feature table, its RTree shadow table, and the
// gpkg_contents / gpkg_geometry_columns rows. Gobi maintains the
// RTree directly rather than via SpatiaLite triggers (see rtree.go),
// so there are no triggers to drop.
//
// If external tooling (GDAL / QGIS) opened the file and installed
// its own trigger cluster, those triggers reference the feature
// table by name and will be dropped automatically by SQLite when
// the feature table is dropped. So this function stays trigger-
// agnostic without needing to enumerate every possible trigger
// naming scheme.
func dropLayer(db *sql.DB, layer string) error {
	var geomCol string
	if err := db.QueryRow(`SELECT column_name FROM gpkg_geometry_columns WHERE table_name = ?`, layer).Scan(&geomCol); err != nil && err != sql.ErrNoRows {
		return err
	}
	// Drop the RTree shadow table first; when it exists, it has an
	// FK-like relationship to the feature table via fid values, and
	// dropping the feature table doesn't cascade.
	if geomCol != "" {
		rtreeName := rtreeTableName(layer, geomCol)
		if _, err := db.Exec(fmt.Sprintf(`DROP TABLE IF EXISTS %s`, quoteIdent(rtreeName))); err != nil {
			return fmt.Errorf("drop rtree: %w", err)
		}
		// Any triggers the external tools may have installed
		// against the feature table will disappear when the table
		// itself is dropped — SQLite drops table-bound triggers
		// automatically.
	}
	if _, err := db.Exec(fmt.Sprintf(`DROP TABLE IF EXISTS %s`, quoteIdent(layer))); err != nil {
		return fmt.Errorf("drop feature table: %w", err)
	}
	if _, err := db.Exec(`DELETE FROM gpkg_contents WHERE table_name = ?`, layer); err != nil {
		return fmt.Errorf("delete gpkg_contents row: %w", err)
	}
	if _, err := db.Exec(`DELETE FROM gpkg_geometry_columns WHERE table_name = ?`, layer); err != nil {
		return fmt.Errorf("delete gpkg_geometry_columns row: %w", err)
	}
	return nil
}

// layerExists returns an error when the named layer already exists
// in gpkg_contents. Used to fail-loud when opts.Replace is false.
func layerExists(db *sql.DB, layer string) error {
	var name string
	err := db.QueryRow(`SELECT table_name FROM gpkg_contents WHERE table_name = ?`, layer).Scan(&name)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("gpkg: layer %q already exists (set WriteOptions.Replace=true to overwrite)", layer)
}

// geomTypeForColumn reads every non-null geometry's WKB header to
// declare the column in gpkg_geometry_columns (spec §1.1.4, table 15):
//
//   - geometry_type_name: the type all its geometries share, or the
//     generic "GEOMETRY" when they differ (a Polygon and a MultiPolygon
//     differ too: the declared type constrains every value, and a
//     Polygon isn't a MultiPolygon), when the column is entirely null,
//     or when a header can't be read;
//   - z: 0 (prohibited) when no geometry has Z, 1 (mandatory) when all
//     do, 2 (optional) when some do or the headers can't tell.
//
// Only the 5-byte headers are read, so this is cheap even for large
// frames, except for geometry collections: their members are parsed,
// because a collection's header needn't match them
// (GeometryCollection.AppendWKB writes the collection's own HasZ and
// each member's own dimension).
func geomTypeForColumn(df *gobi.Frame, geomIdx int) (typeName string, z int) {
	if geomIdx < 0 {
		return "GEOMETRY", 0
	}
	s, err := df.ColumnAt(geomIdx)
	if err != nil {
		return "GEOMETRY", 0
	}
	var (
		code            uint32
		seen, mixed     bool
		withZ, withoutZ int
	)
	for _, chunk := range s.Column().Data().Chunks() {
		ba, ok := chunk.(*array.Binary)
		if !ok {
			return "GEOMETRY", 2
		}
		for i := 0; i < ba.Len(); i++ {
			if ba.IsNull(i) {
				continue
			}
			wkb := ba.Value(i)
			typ, hasZ, err := geometry.WKBTypeCode(wkb)
			if err != nil {
				return "GEOMETRY", 2
			}
			if !seen {
				code, seen = typ, true
			} else if typ != code {
				mixed = true
			}
			z3, z2 := hasZ, !hasZ
			if typ == 7 {
				if z3, z2, err = collectionDims(wkb); err != nil {
					return "GEOMETRY", 2
				}
			}
			if z3 {
				withZ++
			}
			if z2 {
				withoutZ++
			}
		}
	}
	switch {
	case !seen:
		return "GEOMETRY", 0
	case withZ == 0:
		z = 0
	case withoutZ == 0:
		z = 1
	default:
		z = 2
	}
	if mixed {
		return "GEOMETRY", z
	}
	return wkbTypeName(code), z
}

// geometryEPSGFromField reads the "gobi:crs_epsg" metadata entry a
// gobi.GeometryField() writes and parses it back to an int32.
// Returns 0 when the field has no such metadata — same convention
// gobi's internal geometryCRSFromField uses.
func geometryEPSGFromField(f arrow.Field) int32 {
	v, ok := f.Metadata.GetValue(gobi.MetaGeometryCRS)
	if !ok || v == "" {
		return 0
	}
	n, err := strconv.ParseInt(v, 10, 32)
	if err != nil {
		return 0
	}
	return int32(n)
}

// collectionDims reports whether a geometry collection's members
// include 3D and 2D geometries. A collection with no members goes by
// its own header. (gobi's WKB reader doesn't support nested
// collections, so members are never collections themselves.)
func collectionDims(wkb []byte) (has3D, has2D bool, err error) {
	g, err := geometry.ParseWKB(wkb)
	if err != nil {
		return false, false, err
	}
	c, ok := g.(geometry.GeometryCollection)
	if !ok || len(c.Geometries) == 0 {
		return g.Is3D(), !g.Is3D(), nil
	}
	for _, m := range c.Geometries {
		if m.Is3D() {
			has3D = true
		} else {
			has2D = true
		}
	}
	return has3D, has2D, nil
}

// wkbTypeName maps a WKB type code (1–7) to the GeoPackage
// geometry_type_name enumeration (spec §2.1.4). All values are
// uppercase per spec table 3.
func wkbTypeName(code uint32) string {
	switch code {
	case 1:
		return "POINT"
	case 2:
		return "LINESTRING"
	case 3:
		return "POLYGON"
	case 4:
		return "MULTIPOINT"
	case 5:
		return "MULTILINESTRING"
	case 6:
		return "MULTIPOLYGON"
	case 7:
		return "GEOMETRYCOLLECTION"
	}
	return "GEOMETRY"
}

func quoteIdent(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

// validSQLIdent restricts identifiers to a conservative subset so
// downstream string interpolation into DDL can't inject SQL. Users
// who want unusual names (spaces, dashes, unicode) can pre-quote
// them themselves before calling WriteFile — the identifier still
// has to survive the metadata table row.
func validSQLIdent(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if r == '_' {
			continue
		}
		if r >= 'a' && r <= 'z' {
			continue
		}
		if r >= 'A' && r <= 'Z' {
			continue
		}
		if r >= '0' && r <= '9' && i > 0 {
			continue
		}
		return false
	}
	return true
}

// columnIndex finds a column by name; errors with a helpful message
// listing the available names when not found.
func columnIndex(df *gobi.Frame, name string) (int, error) {
	names := df.ColumnNames()
	for i, n := range names {
		if n == name {
			return i, nil
		}
	}
	return -1, fmt.Errorf("gpkg: column %q not found; available: %v", name, names)
}

// wkt4326 is the OGC-standard WKT string for EPSG:4326 (WGS 84).
// Written into gpkg_spatial_ref_sys.definition — GDAL/QGIS parse
// this on layer open, so having a proper definition (not just
// "undefined") avoids the "SRS not recognized" warning on read.
const wkt4326 = `GEOGCS["WGS 84",DATUM["WGS_1984",SPHEROID["WGS 84",6378137,298.257223563,AUTHORITY["EPSG","7030"]],AUTHORITY["EPSG","6326"]],PRIMEM["Greenwich",0,AUTHORITY["EPSG","8901"]],UNIT["degree",0.0174532925199433,AUTHORITY["EPSG","9122"]],AUTHORITY["EPSG","4326"]]`
