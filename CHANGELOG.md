# Changelog

All notable changes to gobi are documented here. Format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/); versions
follow [SemVer](https://semver.org). Pre-1.0 minor versions may
introduce breaking changes; check this file when upgrading.

## [v0.5.13]

### Fixed

- **`gpkgio` declared a layer's geometry type from its first geometry
  only.** A layer mixing points, lines and polygons was registered as
  `POINT` (whatever its first row was), so GDAL and QGIS showed it as a
  point layer. The writer now reads every geometry's WKB header (just 5
  bytes each). It declares their shared type, or `GEOMETRY` when the
  types differ. A mix of Polygon and MultiPolygon counts as different,
  since the declared type limits what the column may hold. A column with
  only nulls is declared `GEOMETRY`, as before.
- **`gpkgio` always declared `z = 0`**, so a layer of 3D geometries was
  registered as 2D. It now declares `z` as 1 (mandatory) when every
  geometry has Z, 2 (optional) when some do, and 0 when none do. `m`
  stays 0, since gobi doesn't write M values.
- **`gpkgio` wrote empty geometries as non-empty**, with a nonsense
  envelope (min 1, max −1 on both axes), e.g. a Polygon with no rings.
  Readers that trust the blob's envelope saw an inverted box. Empty
  geometries now carry the empty flag and no envelope (GeoPackage spec
  §2.1.3.1.1). The layer extent and R-tree already left them out.
- **`gpkgio` could declare a geometry collection 2D (`z = 0`) while its
  members held Z values**, which GDAL or QGIS may then drop:
  `geometry.NewGeometryCollection` writes a 2D collection header around
  whatever its members are. The writer now reads a collection's members
  to declare `z`.

## [v0.5.12]

### Added

- **`parquetio.WriteOptions.PageIndex`** writes the Parquet page index
  (column index and offset index) for every column, so a reader that
  uses it can skip pages inside a row group.
  - **Default:** off. Files written without it are byte for byte what
    they were.
  - **Cost:** next to nothing on its own. The per-page statistics move
    from the page headers into the index.
  - **What changes in the file:** the rows never do. The pages stay
    the same too, except for list columns, whose pages are cut between
    rows when the index is on (between values otherwise, mid-list
    included), and Arrow dictionary columns, described below.
  - **Columns without a column index:** a column keeps only its offset
    index when one of its pages has no usable min and max, such as
    string or binary values longer than 4096 bytes, or a float page
    holding only NaN.
  - **Reading:** gobi's own reader doesn't use the page index; it still
    prunes by row group.
- **`parquetio.WriteOptions.DataPageSize`** sets the target data page
  size in bytes before compression. 0 keeps arrow-go's default of
  1 MiB; negative is an error.
  - **Use with `PageIndex`:** the index has one entry per page, so
    smaller pages make page skipping more precise.
  - **Cost:** smaller pages compress worse, by an amount that depends
    on the data. Numeric columns barely change; repetitive string or
    binary columns written without a dictionary lose the most.
  - **A target, not a cap or a floor:** the writer takes values in
    batches, normally of 1024, and ends the page after the batch that
    reaches the target.
    - A page overshoots the target by up to one batch.
    - A batch ends where an Arrow array ends: with each frame handed
      to `Writer` or `Sink`, and at each chunk boundary of a chunked
      column. A column written as one array gets pages of at least one
      full batch; frames of a few rows can give pages of a few rows.
    - For a list column under `PageIndex` a batch ends between rows. It
      is cut back to the last row that ends within 1024 values, and
      when a single row holds more than that, it runs to the end of
      that row: a column of 2048-value lists gets pages of at least
      2048 values.
- Both options apply to `Write`, `WriteFile`, `NewWriter`, `Sink` and
  `SinkFile`.
- **Arrow dictionary columns follow both options.** arrow-go writes a
  dictionary-typed column as one data page per row group, whatever the
  page size, with one min and max for all of it. When `DataPageSize`
  or `PageIndex` is set, gobi decodes such columns before writing,
  including those inside lists, structs and maps, so they are split
  into pages like any other column.
  - **In the file:** still dictionary-encoded, whatever the
    cardinality, unless `DictionaryColumns` or `DisableDictionary` says
    otherwise.
  - **Reading:** they still read back as dictionary columns.
  - **Cost:** the decoded values of one row group (one frame, for
    `Writer` and `Sink`) are held in memory while it is written, and
    encoding is slower. A row group cut from a nested column decodes
    only the part of the child array it uses.
  - **Dictionary page:** it holds the values in use, in order of first
    appearance, not the Arrow dictionary as it was. Past arrow-go's
    1 MiB dictionary page limit, the rest of the row group is written
    as plain values, as for any column.
  - **Maps with null rows:** entries owned by a null map row are dropped
    before decoding. They are never written, and a dictionary key among
    them may point at a null entry, which would otherwise make the
    rebuilt map invalid.
  - **Ordered dictionaries are not decoded.** Re-encoding would
    re-order their categories while leaving them marked ordered. They
    are written as they are, order included, and stay one data page per
    row group under either option.
    - This holds while the file stores their dictionary. Under
      `DisableDictionary`, or `DictionaryColumns` false for the column,
      an ordered dictionary column is written as plain values and reads
      back with its categories in order of first appearance, still
      marked ordered. That was already so before these options and is
      unchanged.
  - **Without either option:** written as before.

### Fixed

- **A null under a non-nullable nested field is now an error.**
  `Frame.CheckRequired`, and with it `parquetio`'s `Write`, `Writer`
  and `Sink`, report `ErrNullInRequired` for a null struct field, list
  element or map item whose field is declared non-nullable. Before,
  only top-level columns were checked, and such a null was written as
  a zero value (`""`, `0`).
  - **What counts:** a null where everything above it is present. The
    fields of a null struct and the elements of a null list are not
    looked at. A dictionary index pointing at a null entry counts.
  - **With the page options:** a required nested dictionary field that
    points at a null entry is rejected like any other. arrow-go refuses
    such a dictionary when it writes it directly; decoded for the page
    options, it would otherwise have been written as an empty string.

## [v0.5.11]

### Added

- **`Expr.Cast` to Timestamp.** It accepts any unit and time zone, from
  three kinds of source:
  - **Timestamp:** the same instants in the new unit and zone. A
    coarser unit truncates toward zero. A value the finer unit can't
    hold is an error, not a wrapped value.
  - **Date32 / Date64:** midnight UTC.
  - **Int64:** a count of the target unit since the epoch.

  Strings still go through `StrToTime` / `StrToDate`, and the error
  says so.

- **Required (non-nullable) columns.** A column read from an
  all-optional source stays nullable after its nulls are filtered or
  filled. There are now two ways to mark it required:
  - **`Frame.WithRequired(cols...)`** returns the frame with those
    fields non-nullable, sharing its buffers.
    - **Errors:** a null in one of them returns the new
      `ErrNullInRequired`; a dictionary index pointing at a null entry
      counts as a null. Every named column is checked, even one whose
      field already says non-nullable.
    - **Duplicate names:** a name marks every column that carries it.
    - **Persistence:** eager operations keep the mark. Lazy plans
      compute every column as nullable.
  - **`parquetio.WriteOptions.RequiredColumns`** writes the named
    columns as REQUIRED from `Write`, `Writer` and `Sink`, whatever the
    frame's nullability.
    - **`Sink`:** its batches are otherwise all optional, so this is
      how a sink writes required columns.
    - **`Writer`:** it accepts frames that carry those columns
      nullable. A frame with a null in one is rejected without ending
      the file.
    - **Unlisted non-nullable fields:** the writers also check every
      column whose field already says non-nullable. A null under such a
      field used to be written as a zero value; it is now
      `ErrNullInRequired`. The check goes by position and changes no
      field, so columns that share a name keep their own nullability.
      It is also available as `Frame.CheckRequired()`.
- **Per-column dictionary control:
  `WriteOptions.DictionaryColumns` and `DisableDictionary`.**
  `DictionaryColumns` maps a column to a setting:
  - **`false`:** no dictionary; the column is PLAIN-encoded.
  - **`true`:** dictionary-encoded, and the dictionary is kept.
  - **Not listed:** dictionary-encoded with the automatic check gobi
    has always had. The dictionary is dropped when the column's first
    batch shows it isn't smaller than the plain values.

  The automatic check handles repeated-value columns and all-distinct
  columns well. Use the option for the two shapes it misjudges
  (figures from 1M-row columns, zstd):
  - **Mid-cardinality values in random order:** the first batch looks
    all-distinct, so the dictionary is dropped. Setting `true` gave
    4.2 instead of 5.2 bytes per row.
  - **Sorted values in short runs:** the dictionary passes the check
    but compresses worse. Setting `false` gave 1.6 instead of 3.6 bytes
    per row.

  A key is a top-level name (covering every leaf of a nested column), a
  dotted leaf path, or a generated bbox covering column. An unknown key
  is an error. `DisableDictionary` turns the file default off.

- **`parquetio.ScanReader(r io.ReaderAt, size, opts)`** is `ScanFile`
  over bytes in memory or any `io.ReaderAt`. It has the same projection
  and predicate pushdown and the same parallel row-group streaming.
  The reader must stay valid until the plan is collected. Set
  `ScanWorkers: 1` for a reader that can't take concurrent `ReadAt`
  calls.
- **`Frame.Slice(offset, length)`** returns a zero-copy range of rows.
  The length is clamped at the end; an out-of-range offset returns
  `ErrRowOutOfRange`.
- **`Frame.PartitionBy(keys...)`** splits a frame into one `Partition`
  per distinct key combination, like Polars' `partition_by`. Each
  `Partition` has `Keys` and a `Frame`.
  - **Order:** partitions come in ascending key order, with nulls last
    and NaN keys grouped together. Rows keep their order within a
    partition.
  - **Key types:** any type `SortBy` accepts, including dates, times,
    durations, decimals, Float16 and dictionaries. Rows share a
    partition exactly when `SortBy`'s comparison ties them.
  - **Key values:** `Keys` holds Go values that own their memory, with
    nil for a null. Temporal and decimal keys use Arrow's value types,
    such as `arrow.Date32`.
  - **Cost:** one sort of the frame, then zero-copy slices, so
    splitting costs one copy of the frame, not one per partition.
  - **Use with parquetio:** hand the partitions to `WriteFile` for one
    file per key, or to `NewWriter` + `EndRowGroup` for one row group
    per key.
- **`LazyFrame.CollectChunksFunc(fn)`** (and `CollectChunksFuncContext`)
  runs a plan like `Collect` but hands each batch to `fn` instead of
  concatenating them.
  - **Memory:** a streaming pipeline runs in about one batch of memory.
    Blocking operators (`SortBy`, `GroupBy`, `Join`) still gather their
    input first.
  - **Errors:** an error from `fn` comes back wrapped in the new
    `ErrChunksAborted`.
  - **Cancellation:** a canceled context returns its error even when
    the plan had just finished, such as a satisfied `Limit`, or when
    the canceled run produced no rows at all.
- **`parquetio.Sink(lf, w, opts)` / `SinkFile(lf, path, opts)`** stream
  a plan into a Parquet file through a `Writer`, without collecting it,
  like Polars' `sink_parquet`.
  - **Schema:** the file's schema is the first batch's, with every
    field nullable except those in `RequiredColumns`. Later batches must match its names, types and field
    metadata, so a CRS that changes mid-stream is an error.
  - **Footer metadata:** schema-level metadata, such as a custom footer
    entry read from the source, reaches the new footer as it does with
    `WriteFile`.
  - **Empty results:** a plan with no rows writes an empty file with
    the plan's schema.
  - **Not supported:** `HilbertSort`, which needs every row at once.
  - **Atomic replace:** `SinkFile` writes to a temporary file beside
    the destination and renames it into place once the sink has closed.
    - A failed plan leaves an existing destination untouched, with no
      partial or temporary file.
    - A plan may read the file it replaces:
      `ScanFile(p)…SinkFile(p)` rewrites `p` in place.
    - A replaced file keeps its permission bits. The temporary file is
      created owner-only (0600) and widened only once it is complete.
    - The temporary file's name is short and independent of the
      destination's, so a destination name at the filesystem's limit
      (255 bytes) works as it does with `WriteFile`.
    - The temporary file is opened in the destination's directory as
      the path spells it, so a path through a symlinked directory,
      such as `link/../out/data.parquet`, resolves as it does with
      `WriteFile`.

### Changed

- **arrow-go v18.9.0** (from v18.7.0), in gobi and `contrib/athenaio`.
  - **No change to files:** gobi's Parquet output for default options
    is unchanged. From v18.8, arrow-go keeps the dictionary of every
    compressed column. For mostly-distinct columns that meant files
    about 14% larger and encodes several times slower. gobi therefore
    keeps applying the automatic dictionary check to every column not
    listed in `DictionaryColumns`.
  - **Faster writes:** on a 1M-row, five-column zstd file, the write
    took 110 ms, down from 145 ms, at the same 23.2 bytes per row.

### Fixed

- **`SortBy` treats every dictionary null as the same null.** A null
  index and a valid index pointing at a null dictionary entry used to
  sort as different values. With a second sort key, rows with the same
  (null) first key were not ordered together. They now tie, sort last,
  and fall through to the next key.
- **A parallel scan honours `ReadOptions.RowGroups`.** With more than
  one scan worker, `ScanFile` ignored an explicit row-group list and
  read every group; with one worker it was correct. The listed groups
  are now split across the workers. `ScanReader` shares the fix.
- **`ScanFile` keeps the file's column order.** Projection pushdown
  asked the scan for its columns in alphabetical order. A plain
  `ScanFile(path).Collect()`, or one with only `Filter` / `WithColumn`
  on top, returned `[geometry lat lon]` for a file written as
  `[lon lat geometry]`. An explicit `Select` was unaffected.

## [v0.5.10]

### Fixed

Splitting at the antimeridian (`geometry.SplitAtAntimeridian`,
`Series.GeomSplitAtAntimeridian`) was rewritten. It used to put each
vertex on a side by the sign of its longitude and join a side's pieces
in the order it met them, which went wrong in all of these cases:

- **A crossing on a ring's closing edge** (last vertex back to the
  first) lost its point on the meridian, cutting a notch out of one
  part: H3 cell 825ba7fffffffff, from `h3.CellToBoundary`, came out 28%
  too small. Whether it happened depended only on which vertex the ring
  starts at.
- **Polygons that also span the prime meridian** (wider than 180°) were
  broken at 0° too, and came out with area cut off or added.
- **A vertex exactly on ±180°** whose neighbours are on the other side
  counted as two crossings and added a zero-area sliver part.
- **Holes that cross the antimeridian were dropped**, overstating the
  area (the docs said they were kept). They now become notches in the
  parts they cut.
- **Polygons around a pole** (they cross once, like H3's polar cells)
  came out as garbage. They're now closed through that pole, the one on
  the side of their average latitude.
- **Z was lost at the cut**: the new vertices had Z 0 and no Z flag, in
  3D lines and polygons. Z is now interpolated there.
- **Rings closed in X/Y but not in Z or CRS** got a repeated vertex.

How it works now: each ring or line is unwrapped (longitudes made
continuous, each moved by a multiple of 360°) and cut where it crosses
180° + 360°k; each side's pieces are joined into rings by walking along
the meridian with the inside on the left (rings are oriented first:
exterior counter-clockwise, holes clockwise). A ring that winds around
the globe more than once, or a hole around a pole, is an error wrapping
`ErrAntimeridianCrossing`, where before the result was wrong.

## [v0.5.9]

### Added

- **New `h3` package: Uber's H3 hexagonal grid as expressions.** It is
  built on `github.com/uber/h3-go/v4`, which is pure Go from v4.6.0,
  so gobi stays cgo-free and the package builds for wasm. Each
  function returns a `gobi.Expr`, usable eagerly or in lazy plans:

  | Function                                                 | Result                                                                                                                                                       |
  | -------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------ |
  | `LatLngToCell(gobi.PointExpr{Lat, Lon}, res)`            | Int64 cell                                                                                                                                                   |
  | `GeomToCell(geom, res)`                                  | Int64 cell, from a point geometry column                                                                                                                     |
  | `Parent(cell, res)`, `Resolution(cell)`, `IsValid(cell)` | Int64 / Int32 / Boolean                                                                                                                                      |
  | `CellToPoint(cell)`, `CellToBoundary(cell)`              | point / polygon geometry, EPSG:4326                                                                                                                          |
  | `GridDisk(cell, k)`                                      | `List<Int64>` (pair with `Explode`); `k` up to `MaxGridDiskK` (2000). A batch whose disks total more than 2^31-1 cells (List offsets are int32) is an error. |
  | `CellToString(cell)`                                     | hexadecimal String                                                                                                                                           |
  - **Cell type:** cells are Int64. Every valid H3 index fits, and
    Athena, Hive, Iceberg and Spark have no unsigned 64-bit type.
    Functions that take a cell also accept Uint64 columns.
  - **Nulls and invalid values:** a null input, an invalid cell, a
    non-finite coordinate (NaN or ±Inf, in `LatLngToCell` and
    `GeomToCell`), or a parent resolution finer than the cell gives
    null rather than failing the batch.
  - **Errors:** these are errors, since they can't be per-row data:
    - a resolution outside 0–15;
    - a `k` outside 0..`MaxGridDiskK`. h3-go reserves 3k(k+1)+1 cells
      per row before checking the resolution, so a larger radius would
      exhaust memory or overflow;
    - an empty operand, such as a `PointExpr` with `Lon` unset;
    - an operand whose length is neither the frame's row count nor 1.
      A custom operand that returns one value, as `ExprNode` allows, is
      broadcast to every row of the frame. That applies to every h3
      function and to both `LatLngToCell` coordinates;
    - a wrong column type;
    - `GeomToCell` on a geometry column in any CRS other than EPSG:4326
      or unset (`ErrNotWGS84`). It doesn't reproject. That covers:
      - projected CRSs;
      - EPSG codes gobi doesn't know, such as EPSG:3395; the error also
        wraps `geometry.ErrUnknownCRS`;
      - geographic CRSs with other units, datum or prime meridian, such
        as EPSG:4807, which is in grads from Paris;
      - an unreadable `gobi:crs_epsg` tag. The whole value must be a
        decimal code, so `"EPSG:3857"` or `"3857abc"` is refused rather
        than read as unset.

      H3 indexes WGS 84 degrees, so transform the column to EPSG:4326
      first;

    - `GeomToCell` on coordinates outside longitude/latitude range
      (`ErrNotLonLat`), which usually means unlabeled projected data.

  - **Column names:** `h3_<res>` for `LatLngToCell`, `GeomToCell` and
    `Parent`; `<input>_res`, `_is_valid`, `_point`, `_boundary`,
    `_disk<k>` and `_str` for the others.
  - **Antimeridian:** `CellToBoundary` keeps H3's -180..180 longitudes,
    so split cells that straddle the antimeridian with
    `geometry.SplitAtAntimeridian` when that matters.
  - **Validation:** golden tests compare every function against h3-py
    (the H3 C library), over 514 points at all 16 resolutions plus 200
    cells. Cells match exactly. Within 0.1° of a pole, coordinates can
    differ by up to 1.8e-7°, because h3-go has a precision fix that the
    C library only adds in 4.6 (uber/h3-go#167).

- **CI builds gobi with cgo off** for linux/arm, and builds the core,
  `geometry` and `h3` packages for `js/wasm` and `wasip1/wasm`.

### Fixed

- **An unreadable geometry CRS tag is an error, not "no CRS".** A
  `gobi:crs_epsg` value that isn't a plain decimal EPSG code, such as
  `"EPSG:3857"` or `"3857abc"`, used to be read as 0 (unset). Geometry
  operations then labeled their output with no CRS, and planar/geodesic
  choices could go wrong.
  - **The new parser:** `GeometryFieldCRS(field)` (new, exported) reads
    the tag strictly. A missing or empty tag, or `"0"`, still means no
    CRS. Anything else unreadable returns the new
    `ErrInvalidGeometryCRS`.
  - **Where the error surfaces:**
    - the `Series` geometry operations (`GeomArea`, `GeomCentroid`,
      `GeomToCRS`, …);
    - column-vs-column predicates;
    - `GeoParquet` metadata;
    - `shpio.WriteFile`, which now fails before writing any file
      instead of silently omitting the `.prj`.
  - **Display:** `Frame.String` shows the bad value.
  - **No more duplicate parsers:** h3 and shpio now use the shared
    parser instead of their own copies.

- **Computed geometry columns keep their geometry tag through
  `LazyFrame.Collect`.** A geometry column produced by an expression in
  a lazy `Select` or `WithColumn`, such as `GeomForceZ`, came back as
  plain Binary.
  - **Cause:** the result was assembled with the plan's declared schema,
    built from `ExprNode.Type`, which carries only a data type.
  - **Fix:** expressions can now declare their output field's metadata
    through the new optional `FieldMetadataProvider` interface. `Select`
    and `WithColumn` build their schemas with it, so
    `LazyFrame.Schema()` and zero-row results show the tag too.
    - **Implemented by:** `Col` (forwards the column's metadata), `Alias`,
      `Shift`, `Over`, `If`, `Coalesce`, `GeomForceZ`, `GeomForce2D`,
      and h3's `CellToPoint` / `CellToBoundary`.
    - **When unsure, declare nothing:** a node declares metadata only
      when it knows it. `GeomForceZ` and `GeomForce2D` declare their
      input's CRS only when the input is known to be geometry; given a
      custom input, they leave the CRS to the batches rather than
      overriding it with an unset one.
    - **Custom nodes:** they can implement it, and
      `PlannedFieldMetadata(e, schema)` forwards an input's metadata.
    - **Fallback:** for nodes that don't implement it, `Collect` takes
      a field's metadata from the batches when the declared field has
      none, the types match, and every batch carries the same metadata.
      Batches that disagree, such as on CRS, leave the column untagged
      rather than all relabeled with the first batch's.
- **`Over`, `If` and `Coalesce` keep a geometry column's tag.** They
  rebuilt their output with a bare field, so a geometry column passed
  through them came back as plain Binary. A geometry operation later in
  the same plan then failed with `ErrNotGeometry`, for example
  `Col("g").Shift(1).Over("k")` followed by `GeomForceZ`.
  - **Over:** a shape-preserving `Over` keeps its inner expression's
    field.
  - **If and Coalesce:** they keep the field metadata their evaluated
    value operands share, read from the operands themselves. Literal
    operands are skipped even when aliased, as in
    `LitNull(...).Alias("none")`. A custom
    expression that emits a tagged geometry counts even without
    `FieldMetadataProvider`; `Over` likewise reads its partitions'
    results. Literal operands such as `LitNull` are skipped, so
    `If(c, Col("geom"), LitNull(...))` stays geometry. Operands with
    different metadata, such as two CRSs, still give an untagged
    result.

## [v0.5.8]

### Added

- **Read with a footer parsed earlier: `parquetio.ReadMetadata` and
  `ReadOptions.Metadata`.** Every read used to read and parse the
  file's footer again. A caller that reads one file many times, a few
  row groups at a time (a map loading the row groups in view), can now
  parse it once with `ReadMetadata(r, size)` and pass it to each read:
  `ReadReader`, `ReadFile`, the chunked readers, `ReadSchemaReader` and
  `ScanFile` (whose parallel workers also count row groups from it
  instead of opening the file). On a file with 200 row groups and 40
  columns, reading one column of one row group takes 33 µs instead of
  4.4 ms (86 KB allocated instead of 5.3 MB). In WASM, reading 12 row
  groups of Overture's buildings (1.3 MB footer) one at a time drops
  from 0.86 s to 0.54 s for the geometry, from 2.7 s to 2.2 s for every
  column.
  - Concurrent reads may share one `Metadata`: each read works on its
    own copy, since arrow-go can fill fields in on first use.
  - The metadata must come from the same file. A read checks that the
    column chunks it reads lie within the file, so metadata from a
    smaller or truncated file is an error, not garbage; metadata from
    another file of at least the same size isn't caught.
  - Encrypted files are refused with an error: their decryption is set
    up while the footer is parsed.

## [v0.5.7]

### Fixed

- **List columns work whatever their element type.** Lists of structs
  (Overture's `sources`), of lists, of dates and of decimals failed
  with "unsupported list element array type", because list elements
  were copied one at a time through a switch that knew only strings,
  booleans, numbers, binary and timestamps. They are now gathered with
  arrow-go's `compute.Take`, which handles every Arrow type. Fixed, on
  one chunk or several:
  - Gathering rows of a frame that has such a column: `Frame.Take`,
    `SortBy`, `Unique`, and `Join` (unmatched rows get a null list).
  - Taking elements out of the list: `Explode`, `ListGet` (and
    `ListFirst` / `ListLast`) and `ListSlice`.
  - `Coalesce` over list columns.
- **Lists with non-nullable elements no longer panic** in `Take`,
  `SortBy` and `Join` ("inconsistent data type list<item: utf8,
  nullable> vs list<item: utf8>"). Such lists come from
  `arrow.ListOfNonNullable` and from Parquet lists with required
  elements. Rows of a list column now keep its exact type.

### Changed

- **Gathering rows of a list column is about twice as fast** when it
  moves many rows, and needs about half the memory: reordering 1M
  `List<Float64>` rows takes 53 ms instead of 112 ms (39 MB instead of
  77 MB). A small take, such as a 200-row page, costs about 5 µs more,
  `compute.Take`'s fixed overhead. Multi-chunk list columns no longer
  scan their chunks for every row.

### Known limitations

- `ListUnion` still handles only lists of simple element types: it
  removes duplicates by hashing elements, which structs and lists
  don't support.

## [v0.5.6]

### Fixed

- **Polygon boolean ops no longer depend on ring winding.** `Clip`,
  `Union`, `Difference`, `SymDifference` and `Dissolve` (and the
  `Series.Geom*` forms) gave wrong results when the two inputs shared
  part of an edge and were wound in opposite directions.
  - **What went wrong:** clipping a counter-clockwise polygon by a
    clockwise copy of itself returned an empty polygon, and dissolving
    the pair dropped both.
  - **Why it matters:** GeoJSON and OGC shells are counter-clockwise
    and shapefile shells are clockwise, so clipping one by the other
    silently lost features. Holes wound the "wrong" way hit it too.
  - **Not affected:** two single-ring convex polygons, which take a
    fast path, and inputs that share no edge.
- **Geometry on arm64 now agrees with amd64 and wasm about edges
  that are not horizontal or vertical.**
  - **Polygon boolean ops:** a union could drop one of two polygons
    that shared a slanted edge, and `Dissolve` of adjoining polygons
    could return the wrong shape.
  - **Points and lines on a slanted polygon edge:** `Intersects` and
    the other predicates that test whether a point is on an edge, and
    line clipping, could treat a point on the edge as off it.
  - **Cause:** collinearity tests of the form `a*b - c*d` were
    compiled to a fused multiply-subtract on arm64 (also ppc64, s390x,
    riscv64), which is off by a rounding error exactly where the
    answer should be zero, unless the edge is axis-aligned. They now
    round each product first, as amd64 and wasm always did.
- **Ring winding is read correctly for small rings far from the
  origin.** The boolean ops and buffers tell which way a ring is wound
  from the sign of its area, which was summed over raw coordinates. At
  UTM-sized coordinates that lost the sign of a sliver a few cm²
  across about one time in three, so a shared edge could be classified
  the wrong way round, or a buffer could go inward instead of outward.
  The sum is now taken relative to the ring's first vertex.
- **Area and centroid are right for small polygons far from the
  origin.** They were summed over raw coordinates, like the winding
  above: a 1.5 cm square at UTM coordinates had planar area 0, and its
  centroid fell back to the mean of its vertices. Both are now summed
  relative to the ring's first vertex. This covers `PlanarRingArea`,
  `Polygon.Area` and `GeomArea` in a projected CRS,
  `PlanarAreaFromWKB`, `Polygon.Centroid`, `CentroidFromWKB` and
  `compute.PolygonCentroidShoelace`, which still agree with each other
  to the bit.
- **`shpio` reads the winding of small rings correctly.** A shapefile
  tells shells from holes by winding, and the same raw sum could read
  a small shell at UTM coordinates as a hole.
- **`Dissolve` returns its parts in the same order every time,** the
  order their first members come in. Separate clusters used to come
  out in map-iteration order, so the same call could return its
  polygons in a different order from one run to the next.
- **`SymDifference` no longer keeps an edge the two inputs share from
  opposite sides.** Two squares side by side gave a malformed result
  with the wrong area; they now give the 2×1 rectangle.
- **Every comparison that passes the type check can be evaluated.**
  Two kinds passed it and then failed at evaluation with "series is
  not numeric":
  - **Boolean values,** all six comparisons:
    `Col("active").Eq(Lit(true))`. They now work between Boolean
    columns and literals, with `false < true`.
  - **String ordering,** `<`, `<=`, `>`, `>=`:
    `Col("name").Lt(Lit("m"))`. Strings order by byte value, as in
    `SortBy`. (`Eq` and `Ne` already worked.)

  A null on either side gives null.

- **`And`, `Or`, `Not` and string `Eq` / `Ne` read every chunk of
  their columns.** They read the first chunk only, so on a frame built
  from several batches the result was as long as that chunk, and a
  column with no chunks panicked. The new Boolean comparisons read
  every chunk too.
- **`geojsonio` writes an empty geometry with its `"coordinates"`.**
  An empty LineString came out as `{"type":"LineString"}`, which RFC
  7946 doesn't allow; it is now
  `{"type":"LineString","coordinates":[]}`. The same goes for the
  other types, and for `"geometries"` in an empty GeometryCollection.
  This applies to `Marshal`, `MarshalFeature` and `Write`.
- **`geojsonio` always writes a Feature's `"properties"`,** which RFC
  7946 requires. A Feature with none came out with no such member; it
  now has `"properties":{}`. This applies to `MarshalFeature`, to
  `Write` on a frame with only a geometry column, and to marshalling a
  `Feature` value yourself (its struct tag lost `omitempty`).

### Added

- **`geometry.Buffer` and `Series.GeomBuffer` accept a negative
  distance, which shrinks polygons.** The result is every point of the
  polygon that is more than the distance from its boundary. Before, a
  negative distance was an error.
  - **Result type:** a Polygon, or a MultiPolygon when the input was
    one or when shrinking splits a polygon into separate parts.
  - **Nothing left:** a Polygon with no rings. Points and lines have
    no interior, so they always give this.
  - **Corners:** a corner that points into the polygon comes out
    rounded, using `BufferOptions.Segments`, in both styles. Other
    corners stay sharp.
  - **Any CRS works,** with the distance in the CRS's unit, as for
    outward buffers.
  - **The result is 2D,** as an outward buffer's already was: a 3D
    polygon's Z values are dropped.
  - **A MultiPolygon shrinks as one region.** Members that share an
    edge are merged first, so no gap opens along it.
  - **A distance of zero or NaN is still an error.**
- **`geometry.Clip` and `Series.GeomClip` accept points and lines as
  the thing being clipped.** The mask must still be a Polygon or
  MultiPolygon, in a projected CRS. Before, any non-polygon row was an
  error, so a mixed layer couldn't be clipped.
  - **Point:** kept if it is inside the mask or on its boundary;
    otherwise a MultiPoint with no points (gobi has no empty Point).
  - **MultiPoint:** the points that are inside.
  - **LineString:** the pieces inside the mask, in order along the
    line, as a LineString for one piece or none, and a MultiLineString
    for several.
  - **MultiLineString:** a MultiLineString of the pieces.
  - **A MultiPolygon mask is one region.** A line passing from one
    member into an adjoining one stays in one piece, and a stretch
    along an edge two members share is returned once.
  - **A `GeomClip` row with nothing inside the mask** is an empty
    geometry of its own kind, not a null.
  - **Only `Clip` does this.** `Boolean`, `Union`, `Difference` and
    `SymDifference` still need polygons on both sides, so
    `Boolean(line, polygon, OpIntersection, …)` is an error; call
    `Clip`.
- **`geometry.ClipMask` prepares a mask for clipping many
  geometries.** `NewClipMask(mask)` then `m.Clip(subject)` is
  `Clip(subject, mask)` with the mask's part of the work done once.
  `GeomClip` uses it.
  - **Points** are tested only against the mask members whose bounds
    they are in.
  - **Lines** are compared with the mask edges near each segment, not
    with every edge. The edge index is built once enough has been
    clipped to pay for it, so one short line never builds it. A
    10k-vertex line against a 100k-vertex polygon takes 51 ms;
    scanning every edge takes about 1.3 s (measured on a tenth of the
    line and scaled).
- **`geometry.WKBTypePoint` … `geometry.WKBTypeGeometryCollection`**
  name the type codes `WKBTypeCode` returns.

### Changed

- **`geojsonio.Write` writes properties in column order.** They used
  to come from a map, so their order varied from feature to feature.
- **`GeomClip`, `GeomUnion`, `GeomDifference` and `GeomSymDifference`
  check the mask and the CRS before any row.** A series in a
  geographic CRS, or a mask that isn't a Polygon or MultiPolygon, is
  now always an error. Before, the check ran per row and only for rows
  whose bounds reached the mask, so the same call succeeded or failed
  depending on where the rows were, and succeeded on a series with
  none near it.
- **`GeomDifference` rejects a point or line row wherever it is.** It
  returned such a row unchanged when the row's bounds missed the mask
  and failed when they didn't. `GeomUnion` and `GeomSymDifference`
  already rejected it either way; `GeomClip` is the one that takes
  points and lines.

- **Geometry gives the same bits on arm64, amd64 and wasm.** A
  buffer, clip, reprojection, area or distance computed in a browser
  is now byte-for-byte what a server computes. Before, most results
  differed in their last bit between platforms.
  - **Why they differed:** Go may fuse `x*y + z` into one instruction
    that rounds once instead of twice. It does on arm64 (also ppc64,
    s390x, riscv64 and amd64 at `GOAMD64=v3`) and not on wasm or
    default amd64. The standard `math` functions are written with
    such expressions, so `math.Sin`, `Cos`, `Atan2`, `Hypot`, `Log`
    and most others differ between platforms too, and `Exp` has
    separate assembly on amd64 and arm64.
  - **What changed in gobi's code:** every product that feeds an add
    or subtract is rounded first (`float64(x*y) + z`), in `geometry`,
    `compute`, `shpio` and the root package. That also covers the
    variance aggregates, the haversine expression and the
    within-distance comparison.
  - **What changed for trigonometry:** `geometry` and the haversine
    expression take `Sin`, `Cos`, `Tan`, `Atan`, `Atan2`, `Asin`,
    `Acos`, `Hypot`, `Exp`, `Log` and `Pow` from a new
    `internal/detmath`. It is the standard library's own code (BSD
    licence, kept in `internal/detmath/LICENSE-go`) with the fusing
    removed and no assembly. On wasm it returns exactly what `math`
    does; elsewhere it differs from `math` in the last bit or two.
  - **Results change slightly.** Outputs on arm64 move by a unit or
    two in the last place from v0.5.5, and those that go through
    `Exp` or `Pow` do on amd64 as well. Accuracy is the standard
    library's.
  - **Cost,** on an Apple M1: round buffers are 7–17% slower and
    reprojection 9–16% (WGS 84 → UTM, 1,000 points: 40.5 → 47.0 µs).
    Other operations were not benchmarked for this change.
  - **Kept that way by tests:** `TestNoFusedMultiplyAdd` compiles each
    package for arm64 and fails on any fused instruction, and
    `TestSameResultsOnEveryPlatform` compares digests of real
    operations against values all three platforms reproduce.

### Performance

Measured on an Apple M1, before → after.

- **`SortBy` no longer sorts through reflection.** 1M rows, whole
  frame reordered:

  | Key                       | Before | After  |
  | ------------------------- | ------ | ------ |
  | Int64                     | 529 ms | 174 ms |
  | Float64                   | 727 ms | 186 ms |
  | String                    | 816 ms | 259 ms |
  | Int64, 16 distinct values | 209 ms | 134 ms |
  | Two keys                  | 762 ms | 478 ms |

  A single numeric, temporal or string key sorts (value, row) pairs
  directly. Other keys, and several keys, still go through
  comparators, without `sort.SliceStable`'s reflection-based swaps.
  Results are unchanged: stable, nulls last, NaN before nulls.
  `Over(…).OrderBy(…)` sorts each partition the same way.

- **`geojsonio.Write` appends each feature to one reused buffer,**
  reading property values from the Arrow arrays and coordinates from
  the WKB bytes, with no map or decoded geometry per row.
  - 100k points: 181 ms → 25 ms, 2.2M allocations → 14.
  - 100k five-vertex polygons: 273 ms → 59 ms.
  - Both byte orders are read directly. WKB the fast path declines
    (truncated, trailing bytes, an unknown type code, a NaN
    coordinate) goes through `geometry.ParseWKB` as before.

## [v0.5.5]

### Added

- **`shpio.Read(shp, dbf, prj io.Reader, opts)` reads a shapefile
  from streams instead of files on disk.** It is for callers with no
  filesystem: WASM in a browser, files taken out of a `.zip`, or
  objects in an object store.
  - **`shp` is required.** A nil `shp` returns `ErrInvalidShapefile`.
  - **`dbf` and `prj` are optional.** Pass nil to leave one out. The
    effect is the same as a missing sidecar in `ReadFile`: no
    attribute columns, and geometry tagged EPSG:4326.
  - **The `.shx` index isn't needed,** because records are read in
    order from the `.shp`.
  - **Readers are read to EOF and not closed.**
  - **A `dbf` reader that yields no bytes is an error,** as an empty
    `.dbf` file already is in `ReadFile`. It is not treated as a
    missing `.dbf`.
- **`ReadFile` now uses the same code as `Read`.** Its behaviour is
  unchanged.

## [v0.5.4]

### Added

- **`StructRejectNulls()` makes `ToStructs` reject a null it would
  otherwise hide.** By default a null decodes to the zero value, so it
  reads exactly like a real `false`, `0` or `""`. With this option, a
  null returns the new `ErrStructFieldNull` wherever it can't be
  gobi's own encoding of a zero value.
  - **Rejected:**
    - a null cell in a `bool`, number, `string` or `[]byte` field.
      `FromStructs` always writes these as values, even when zero.
    - a null element in a list of non-pointer elements, such as
      `[1, NULL, 3]` into `[]int64`.
  - **The error** names the row and column (and element), and suggests
    `*T`, `Null[T]`, `[]*T` or the `optional` tag.
  - **Accepted, so a write-then-read round trip keeps working:** shapes
    whose zero value `FromStructs` writes as NULL:
    - pointer and `Null[T]` fields;
    - `time.Time` fields, unless `StructZeroTimeAsValue` is also
      passed;
    - geometry fields (WKT `""` or nil WKB);
    - time-layout string fields (`""`);
    - list fields (a nil slice) and pointer list elements.
  - **`required` fields:** a field tagged `required`, or covered by
    `StructRequiredFields`, is never written as NULL, so a null there
    is always rejected.
  - **Per-field opt-out:** tag a field `optional` (e.g.
    `parquet:"score,optional"`) to keep zero-fill for that field only.
  - **CSV:** csvio reads an empty cell as null and writes `""` as an
    empty cell, so a string field that may be empty needs `optional`,
    `*string` or `Null[string]` under this option.
  - **Where it works:** `ToStructs`, the `ReadStructs` functions of
    parquetio, csvio, gpkgio, kmlio, geojsonio and shpio,
    `pgio.ReadStructsTable`, and the new `pgio.ReadStructsQueryOpts`.
    `FromStructs` and `WriteStructs` ignore it, as they do
    `StructRequireColumns`.
  - **`StructRequireColumns`:** unchanged. It still checks only that
    each column exists, and its doc now says so. Pass both options to
    reject a missing column and a missing value.
- **`pgio.ReadStructsQueryOpts(ctx, conn, sql, args []any,
structOpts...)`** is `ReadStructsQuery` with struct options. The
  query arguments move to a slice so the options can be variadic.
  `ReadStructsQuery` now calls it.

## [v0.5.3]

### Changed (breaking)

- **pgio reads `timestamp`, `timestamptz` and `date` columns as
  `Timestamp[µs, UTC]`**, not `Timestamp[ns, UTC]`. Microseconds are
  PostgreSQL's own precision, so no value loses digits. The range now
  covers what tables really hold: a `9999-12-31` "valid to" sentinel
  or year 1 used to come back as a silently wrapped nanosecond count.
  Comparisons, filters, pushdown and writes all handle the unit.
  Code that reads raw values must use the column's unit (as
  `Series.TimeAt` does) rather than assume nanoseconds.
- **`ResampleEvery` bucket starts keep the time column's unit** (and
  zone), as `AddDuration` and the truncations do. Before, they were
  always `Timestamp[ns]`. So a µs column (from pgio, or holding a
  `9999-12-31` sentinel) now resamples. When the interval isn't a
  whole number of the column's unit (500ms on a seconds column), the
  starts are in the coarsest finer unit that holds it. Date32 and
  Date64 columns still give nanoseconds.
- **`NewTimestampSeries` panics on a time outside 1677–2262**, as it
  does on a wrong-length validity, instead of storing a wrapped date.
  It can't return an error without changing its signature. Use
  `NewTimestampSeriesUnit`, which returns an error and takes a
  coarser unit.
- **`Lit(time.Time)` outside 1677–2262 is `ErrTimeOutOfRange`.**
  Before, it was a wrapped nanosecond count, so a filter such as
  `Col("dt").Lt(Lit(time.Date(1600, …)))` silently kept the wrong
  rows. `Lit(time.Time)` is always `Timestamp[ns]`, so the type
  `If`, `Coalesce` and plan schemas see never depends on the date.
  Use the new `LitTime` for other units.

### Added

- **`Expr.StrToTime(layout)` / `Expr.StrToDate(layout)`** (and the
  matching `Series` methods) parse a String, LargeString or StringView
  column with a Go time layout into `Timestamp[µs, UTC]` or `Date32`.
  A date-time held as text (an Athena partition column, say) can now
  be written to a GeoPackage as `DATETIME`:
  `lf.WithColumn("dt", gobi.Col("dt").StrToTime("2006-01-02 15:04:05"))`.
  - Values with a UTC offset become that instant in UTC, and those
    without a zone read as UTC on every host. A zone abbreviation
    other than UTC or GMT, in a layout with no numeric offset, is
    an error rather than a guess. `StrToDate` keeps the date as
    written.
  - A non-null value that doesn't parse fails with the new
    `gobi.ErrTimeParse`, quoting the value. The doc comment shows
    how to null a placeholder such as `__HIVE_DEFAULT_PARTITION__`
    first.
  - Digits past the microsecond round to the nearest microsecond,
    as the other timestamp operators round.
  - A run of equal values (a partition key) is parsed once.
  - `Cast` stays numeric-only. Casting a string column to a time type
    now says to use these instead.
- **`gobi.ErrTimeOutOfRange`**, for a time that doesn't fit the
  column it would go into.
- **`gobi.LitTime(t, unit)`**, a `Timestamp[unit]` literal. Use it
  for dates outside the nanosecond range, such as
  `Col("valid_to").Eq(LitTime(sentinel, arrow.Microsecond))`, or to
  match a column's unit in `If` / `Coalesce`.
- **`gobi.TimestampOf(t, unit)`** converts a `time.Time` to an
  `arrow.Timestamp` in any unit, with the same overflow check gobi
  uses internally. It's for readers outside the package that fill a
  `TimestampBuilder`. Finer precision is floored.

### Fixed

- Timestamp ops on µs, ms and s columns no longer wrap silently
  outside 1677–2262, the range nanoseconds can hold. Before, such a
  value went through int64 nanoseconds. This affected `AddDuration`,
  `SubDuration`, `TruncateTo`, `TruncateToCalendar`, `DateTruncate`
  and the `EqTime` family. Each value now goes straight to the
  column's own unit, so `9999-12-31` in a µs column works. A result
  that can't be stored returns `ErrTimeOutOfRange`.
- These now return `ErrTimeOutOfRange` instead of a wrong number:
  - `UnixNano` on a value that has no nanosecond count.
  - `DiffDuration` on instants more than about 292 years apart.
    Before, it returned a difference clamped to about ±292 years.
- A timestamp literal prints in `Explain` and `String()` as its
  instant and unit, `lit(timestamp[ns] 2024-01-02T03:04:05Z)`, not
  the raw count. Before, equal counts in different units printed
  alike. That could also make parquetio's scan treat a second filter
  as one it had already applied, and drop it.
- `FromStructs` checks µs, ms and s `time.Time` fields for overflow,
  as it already did for ns ones (`ErrStructFieldOverflow`, which now
  also wraps `ErrTimeOutOfRange`).
- `NewTimestampSeriesUnit` and `IsIn` no longer reject the last
  fraction of a second before the int64 minimum of their unit.
- `RollingBy` compares instants, not nanosecond counts. Before, a µs
  column reaching past 1677–2262 got wrong windows or a false
  `ErrNotMonotonic`. So did a column whose first row is null and
  later rows are pre-1970: the null was compared as 1970.
- `ResampleEvery`: a bucket start that its unit can't hold is now
  `ErrTimeOutOfRange`. Before, it wrapped and sorted to the wrong
  end. A Date32 or Date64 time column no longer panics.
- csvio's `time.Time` struct fields are `Timestamp[ns]`. A date
  outside 1677–2262 is now `ErrTimeOutOfRange` instead of a wrapped
  value. The error suggests reading the column into a string field
  and converting it with `StrToTime`.

### Performance

- `AddDuration` / `SubDuration` by a whole number of the column's
  units, and `TruncateTo`, run as integer arithmetic in that unit:
  -69% and -58% time on 1M µs rows. `DateTruncate` is -38%. All three
  use a third to a half of the memory.
- The `EqTime` family on a single-chunk Timestamp column converts the
  target into the column's unit once and compares raw values: -66%
  time on 1M rows. `RollingBy` finds windows on raw values too: -19%
  for a rolling sum on 1M rows.
- The string `Series` methods reserve their output up front: half
  the memory and a third of the allocations, at about 3% more time
  on predicates.

## [v0.5.2]

### Changed (breaking)

- **csvio's typed readers match columns by header name.** `Read`,
  `ReadFile`, `ReadChunksFunc`, `ReadFileChunksFunc`, `ReadStructs` and
  `ScanFile` used to take columns in struct field order and ignore the
  header text. Swapping two columns of the same type then read the
  values into the wrong fields with no error, and an extra column
  failed the whole read.
  - **Now:** each field's name (its `csv:"…"` tag, or the field name
    when untagged) is looked up in the header. An exact match wins;
    otherwise the one column equal to it ignoring case and surrounding
    spaces is used, so an untagged `ID` finds `id`, and `name` finds
    ` name`. File column order doesn't matter, and columns the struct
    doesn't name are skipped: Arrow still parses them, but they're
    dropped batch by batch. The Frame's columns stay in struct order.
  - **Errors:** a field with no matching column fails with the new
    `ErrColumnMissing`, listing every missing name. A field whose name
    matches two header columns fails with `ErrDuplicateHeader`, and
    two fields that match the same column fail with the new
    `ErrDuplicateField`.
  - **Unchanged:** files without a header (`HasHeader: false`) are read
    by position, as before. Names match exactly, case and spaces
    included.
  - **Migrating:** if your header names don't match your tags, fix the
    tags or set the new `ReadOptions.MatchByPosition` to keep reading by
    position.
- **gpkgio writes timestamps and dates the way the GeoPackage spec
  says.** Timestamp columns were declared `INTEGER` and stored the raw
  count in the column's unit, so QGIS and GDAL saw a plain number and
  QGIS's time controller couldn't use the column. `WriteFile`'s docs
  claimed ISO-8601 text.
  - **Now:** a Timestamp column is declared `DATETIME` and stored as
    UTC ISO-8601 text, `2024-01-02T03:04:05.123Z`, whatever its unit or
    time zone. Precision below a millisecond is truncated, since the
    format has none. Date32 and Date64 columns, which used to fail with
    `unsupported column type`, are declared `DATE` and stored as
    `2024-01-02`. A year outside 0000-9999 fails the write, since the
    format can't hold it.
  - **Reading back:** `DATETIME` (or `TIMESTAMP`) columns read as
    Timestamp[ms, UTC] and `DATE` columns as Date32. Files written by
    earlier gobi versions still have `INTEGER` columns and still read
    as Int64.
  - **Filters:** `ScanFile` keeps filters that compare against a time
    literal or read a `DATE` / `DATETIME` column out of the SQL
    `WHERE`; they run in gobi instead. SQLite would compare the stored
    text, which only orders correctly between values written the same
    way, and a time literal was bound as an integer, which SQLite
    orders before all text.
  - **Migrating:** code that read gobi-written timestamps back as Int64
    gets Timestamp[ms, UTC] for newly written files.

- **`ExprToSQL` binds a time literal as a UTC `time.Time`.** It used
  to bind gobi's internal nanosecond count as an integer, which SQL
  drivers can't compare with a timestamp column. Code that reads the
  bind arguments and expected an `arrow.Timestamp` now gets a
  `time.Time`.

### Added

- **`gobi.ExprColumns(e)`** lists the columns an expression reads,
  sorted. Scan sources use it to decide which predicates are safe to
  push down.

### Dependencies

Minimum versions rise, so modules depending on gobi pick these up too.

- **Security fixes:** pgx v5.12.0 fixes two high-severity issues: SQL
  injection in simple-protocol batches (GHSA-j38q-h3ph-jjpq) and a
  `require_auth` / `channel_binding` bypass (GHSA-95fj-3fxw-g62g).
  klauspost/compress v1.20.3 fixes a zstd crash on crafted input
  (GHSA-fpmh-frq8-7rj8). golang.org/x/net v0.62.0 and grpc v1.85.0 fix
  vulnerabilities govulncheck found reachable from gobi.
- **Also upgraded:** modernc.org/sqlite v1.61.1 (SQLite 3.54.1).
- **arrow-go stays at v18.7.0.** v18.8.0 makes parquet reads of
  dictionary-encoded columns allocate 12-59% more and run up to 20%
  slower; the cause is reported upstream.
- **Go:** build with Go 1.27.2 or later. Go 1.27.0 and 1.27.1 have
  standard-library vulnerabilities in `net/http`, `crypto/tls` and
  `crypto/x509`, which 1.27.2 and 1.27.3 fix.

### Fixed

- **pgio reads PostGIS geometry.** `ReadTable`, `ReadTableChunksFunc`
  and `ScanTable` returned geometry columns as untagged binary still
  holding PostGIS's SRID header, which gobi's WKB parser rejects
  (`unsupported WKB geometry type: 536870913`). They now come back as
  geometry columns of plain WKB, with the SRID in the column's CRS.
- **pgio time filters work.** `ScanTable(...).Filter(...)` with a
  comparison against `Lit(time.Time)` failed with `unable to encode
… into binary format for timestamptz`, because the literal was
  bound as an integer. On `timestamptz` and `timestamp` columns it now
  runs in PostgreSQL. Two cases stay in gobi, because PostgreSQL would
  round the literal and drop matching rows: comparisons on `date`
  columns, and literals finer than a microsecond.
- **Comparing timestamps of different units gives the right answer.**
  A Timestamp column in seconds, milliseconds or microseconds compared
  with `Lit(time.Time)` (always nanoseconds) compared the raw integers,
  so `Lt` matched every row and `Eq` none. This affected `Filter`,
  `FilterExpr` and `WithColumnExpr`, on Parquet files with
  millisecond timestamps, for example. Two columns of different units
  had the same problem. Both now compare as instants, and an exact
  comparison never rounds a literal that falls between two ticks of
  the column's unit. Columns of different units compare without
  scaling either one, so values far outside the nanosecond range
  (such as a 9999-12-31 end-of-time marker) still compare. `Expr.Type`
  accepts mixed units instead of reporting a mismatch.
- **gpkgio reads `DATETIME` and `DATE` columns.** Files written by
  QGIS, GDAL or ogr2ogr with a date or date-time column failed to read
  with `float column got time.Time`. Values in other ISO-8601 forms,
  such as a `+02:00` offset, a space instead of `T`, or minutes
  without seconds, are read too, including in columns declared
  `TIMESTAMPTZ` or `DATETIME(3)`. A value that isn't an ISO-8601 date (`''`, `unknown`, `2024/01/02`, or a number, whose unit
  can't be known) reads as null, as GDAL does.
- **`csvio.ReadOptions.UseCRLF` no longer panics.** Setting it passed
  arrow's writer-only `WithCRLF` option to the CSV reader, which
  panics. It now does nothing: `"\r\n"` and `"\n"` line endings are
  both read either way.
- **csvio parse errors report the right line.** With `SkipRows`, line
  numbers in parse and field-count errors were counted from after the
  skipped lines. They now count from the start of the input. The
  `SkipRows` docs also said it skipped data rows after the header; it
  skips raw lines before it, as it always has.
- **`csvio.ReadChunksFunc` no longer leaks memory per chunk.** Each
  chunk left one Arrow reference per column unreleased. A transform
  error (bad WKT or time value) also leaked the columns already
  converted.
- **`csvio.Read` on a header-only file returns an empty Frame** with
  the struct's columns. It used to fail with `array/concat: must pass
at least one array`.

## [v0.5.1]

### Fixed

- **`csvio.ReadChunksFunc` keeps the callback's error in the chain.**
  When the callback returned an error, it came back wrapped in
  `ErrChunksAborted` as text only, so `errors.Is` / `errors.As`
  couldn't find the original, though the docs said they could. Both
  now match. `ReadStringChunksFunc` and `parquetio` already did this.

## [v0.5.0]

### Changed (breaking)

- **Grouped sums of integer columns are Int64, or Uint64 for unsigned
  columns.** This follows Polars and SQL. Before, `AggSum` always
  produced Float64, which is exact only below 2^53. Narrow widths
  widen: an Int8 column holding 100, 100, 100, 100 sums to 400.
  - **Where:** `GroupBy.Agg`, `LazyFrame.GroupBy(...).Agg` (plan
    schema and result), `ResampleEvery(...).Agg`, and `Pivot` cells
    with `AggSum`.
  - **Unchanged:** `Series.Sum` (float64), `Mean`, sums of float
    columns, `Expr.Sum()` / `.Over(...)`, and rolling sums, all
    Float64.
  - **Overflow:** a group whose total is past the output type's range
    fails with the new `ErrSumOverflow` instead of wrapping. Only the
    total counts: the running sum is kept in 128 bits, so values like
    `MaxInt64, 1, -1` sum to `MaxInt64` in any row order.
  - **Migrating:** code that reads an integer sum column as
    `*array.Float64`, or decodes it into a `float64` struct field, has
    to switch to `*array.Int64` / `int64` (`*array.Uint64` / `uint64`
    for unsigned sources). A missed spot shows up as:
    - `ToStructs` into a `float64` field: `gobi: ToStructs: row 0 "v":
float field got int64`. Passing `StructCoerceNumbers()` also
      accepts it.
    - a direct cast: `panic: interface conversion: arrow.Array is
*array.Int64, not *array.Float64`.
- **`ResampleEvery(...).Agg` rejects aggregations it can't compute.**
  It supports Count, Sum, Mean, Min, Max, Std and Var. Other kinds
  used to come back as a column of nulls, and a custom `Fn` as a row
  count. Both now return an error.

- **`GroupBy` keeps a null key as its own group, first in key order**,
  in both engines.
  - **Lazy:** with a single String key, null rows used to be counted
    under `""`, and the key came back as `""` rather than null. With a
    single integer, timestamp or boolean key, null rows were dropped.
    Multi-column keys already kept null first.
  - **Eager:** a single Int64 or Float64 key put the null group last,
    and a single String key put it after `""`. Other keys already put
    it first.

### Added

- **`LazyGroupBy.Unordered()`** lets a lazy `GroupBy` return its rows
  in any order instead of sorted by key. That skips sorting the
  groups, which dominates when there are many of them. Use it when
  the caller sorts or indexes the result itself. Values and schema are
  the same as the sorted form. The order is unspecified, and
  `Explain` shows `unordered` on the node.
- **Lazy `GroupBy` accepts batches whose column types drift** from the
  planned schema (an Int32 batch under an Int64 plan, say). Values
  are cast to the planned type when every value converts without
  loss. Otherwise the query fails with `ErrColumnTypeMismatch`.

### Performance

- **Lazy `GroupBy` costs far less per group.** The streaming aggregate
  used to create about 8 heap objects per group for one sum and about
  2 more per extra aggregation. Once most rows were their own group,
  that made it slower than a plain Go map fold by 14× for a single
  sum, and by 27× with four `First` columns added.
  - **Dense group ids:** groups are numbered as they're first seen.
    Each aggregation keeps its state in slices indexed by that
    number.
  - **Key storage:** keys are copied into a shared byte arena. Key
    columns are captured with one gather per batch.
  - **First / Last:** values are stored per group in an arena (strings,
    binary) or a typed slice (fixed-width types). Other types use one
    gather per batch.
  - **Other kinds:** n_unique, std, var, median, mode, bitwise and
    custom incremental aggregators keep their per-group accumulators.
    Their rows are bucketed once per batch.
  - **Parallel builds:** each worker sorts its own groups, and the
    sorted runs merge in parallel.
  - **Results:** values, schema and row order are unchanged, apart
    from integer sums (above).
  - **Small group counts:** no change in time (about 2.3 ms at 100
    keys either way). Memory there rises slightly, from 7.1 MB to
    8.7 MB.

  `BenchmarkGroupBy_GroupCountSweep`: 200,000 rows, a string key, an
  Int64 sum, and four String `First` columns. Apple M3 Pro, 11
  workers. The map fold is a floor, not a like-for-like comparison:
  it builds no Arrow output, sorts nothing, and reads only the key and
  the summed column.

  | distinct keys | aggregation   | before |   after | unordered | allocations (before → after) |
  | ------------: | ------------- | -----: | ------: | --------: | ---------------------------: |
  |       200,000 | sum           |  95 ms | 17.6 ms |    7.6 ms |            1,602,000 → 4,200 |
  |       200,000 | sum + 4 first | 182 ms | 33.4 ms |   16.5 ms |            3,203,000 → 5,100 |
  |        20,000 | sum           | 6.7 ms |  3.7 ms |    2.8 ms |              202,500 → 2,800 |
  |        20,000 | sum + 4 first | 9.6 ms |  4.8 ms |    3.5 ms |              362,800 → 3,300 |
  |           100 | sum           | 2.4 ms |  2.4 ms |    2.3 ms |                3,700 → 2,300 |
  |           100 | sum + 4 first | 2.2 ms |  2.4 ms |    2.4 ms |                4,700 → 2,700 |

  Go map fold: 6.8 ms at 200,000 keys, 2.7 ms at 20,000, 1.8 ms at 100.

- **Taking String and Binary values sizes the value buffer up front.**
  `Take`, `SortBy` and outer joins no longer regrow and recopy it as
  they append.

## [v0.4.19]

### Added

- **`Null[T]`, a value-typed nullable struct field for `ToStructs`
  and `FromStructs`.** It has the same `{V T; Valid bool}` layout as
  `database/sql.Null[T]`. `ToStructs` sets `Valid=false` for a null
  cell and `V` plus `Valid=true` otherwise. `FromStructs` writes null
  exactly when `Valid` is false.
  - **Why:** before this, the only way to tell a null from a zero
    value was a `*T` field, which allocates a `T` for every non-null
    cell. `Null[T]` holds the value inline and decodes at the same cost
    as a plain field. On a 10k-row `int64` column that is about 9.7k
    allocations instead of about 19.7k for `*int64`. The remaining
    allocation is in `ToStructs`' shared scalar path and is paid by
    plain fields too.
  - **Zero values stay values:** `Null[time.Time]{Valid: true}` writes
    the zero instant, where a bare zero `time.Time` field writes null.
    The zero instant needs a coarser unit than the default
    nanoseconds, such as `timestamp(microsecond)`; on `Timestamp[ns]`
    it is an `ErrStructFieldOverflow` error.
  - **Shapes:** `T` can be any type a plain field may have. `*Null[T]`,
    `Null[*T]`, `Null[[]T]` (other than `[]byte`) and a `required` tag
    on a `Null[T]` field are `ErrUnsupportedStructField`.
    `StructRequiredFields()` leaves `Null[T]` fields nullable.
  - **Coverage:** every io package's `ReadStructs` / `WriteStructs`,
    including the new `csvio.WriteStructs`. csvio's readers are the
    exception: `csvio.ReadFile[T]` plans its schema separately and
    rejects `Null[T]`, as it already rejects `*T`.

- **CSV writing in csvio.** `Write(f, w, opts)`, `WriteFile(f, path,
opts)`, `WriteStructs` / `WriteStructsWriter`, and a streaming
  `NewWriter(w, schema, opts)` → `Write(frame)` → `Close()` for
  writing a table in pieces (from `ReadFileChunksFunc` or a lazy
  plan's batches) without holding it all in memory.
  - **Output reads back:** every cell is written in a form `Read` and
    `ReadStrings` parse back. Nulls are empty fields, floats use the
    shortest exact form (with `NaN` / `+Inf` / `-Inf`), timestamps are
    RFC 3339 with nanoseconds in the column's zone, dates are
    `2006-01-02`, and geometry columns are WKT. Pass the CRS back as
    `ReadOptions.CRSHint`, since WKT doesn't carry it. Other binary
    columns are base64; lists, structs and maps are JSON; dictionary
    columns write their values.
  - **Quoting** follows `encoding/csv`. Round-trip limits: an empty
    string reads back as null, and a CR LF inside a value reads back
    as LF.
  - **Options:** `HasHeader`, `Delimiter`, `UseCRLF`, `NullValue`,
    `TimeFormat`, `DateFormat`, `Compression`. `WriteFile` gzip- or
    zstd-compresses by filename, as `ReadFile` decompresses. A `.bz2`
    name is an `ErrUnknownCodec` error, because Go's standard library
    has no bzip2 encoder. A delimiter that can't separate fields is
    `ErrInvalidDelimiter`.
  - **Throughput:** 1M rows × 4 columns write in about 120 ms with 16
    allocations in total, against about 155 ms and 1M allocations to
    read them.

### Fixed

- **`SortBy` accepts every scalar key type.** Through `Frame.SortBy`,
  `LazyFrame.SortBy` and `OverOrdered`, a sort key could only be
  String, Bool, a 32/64-bit int, Float32/64 or Timestamp. Anything
  else failed with `unsupported sort key type`. Newly supported keys:
  - **Numbers:** Int8, Int16, Uint8, Uint16, Float16, Decimal128 and
    Decimal256.
  - **Text and bytes:** LargeString, StringView, and Binary /
    LargeBinary / BinaryView / FixedSizeBinary, which compare in byte
    order.
  - **Times:** Date32, Date64, Time32, Time64 and Duration.
  - **Other:** Null columns, and dictionaries of any of these, which
    sort by the dictionary values rather than the indices. A valid
    index pointing at a null entry sorts as null.
- **Multi-chunk sort keys work in `Frame.SortBy`.** A key column with
  more than one chunk, such as `Concat` output or a multi-row-group
  parquet read, failed with `call Frame.CompactChunks() first`. The
  key column alone is now concatenated for the sort; other columns
  are reordered chunk by chunk as before.
- **NaN sorts last in descending sorts too.** The docs said NaN sorts
  last in either direction, but a descending sort put it first.
- **StringView and BinaryView columns can be reordered.** `Take`,
  `SortBy` and outer joins failed on them, because arrow-go's
  `compute.Take` has no kernel for view types.

## [v0.4.18]

### Fixed

- **A lazy plan naming a missing column no longer panics while it's
  built.** `LazyFrame.SelectCols`, `Select` and `WithColumn` panicked
  with `arrow: field with nil DataType` as soon as an expression
  referenced a column that isn't in the input. Now `Collect()` /
  `CollectRaw()` return `ErrColumnNotFound`, as documented. The
  plan's eager schema gives such a column the `null` type as a
  placeholder. Before, it used a nil type, which arrow-go's
  `NewSchema` rejects. This affects in-memory frames and `ScanFile`
  alike.

## [v0.4.17]

### Added

- **`Expr.IsIn(values...)`** is true where the value is one of
  `values`, false where it isn't, and null where the input is null, as
  in SQL `IN` and Polars `is_in`. A filter drops null rows either way.
  - **Values:** Go scalars of any int or uint width, float32 / float64,
    string, bool or `time.Time`. You can also pass a single slice of
    any of those, as in `Col("id").IsIn(ids)`. The values are copied
    when the expression is built, so reusing your slice afterwards
    doesn't change a built plan. A single `[]byte` / `[]uint8` is an
    error, because Go can't tell a binary value from a list of uint8s;
    pass uint8 values as a `[]int`.
  - **Conversion:** each value is converted to the column's type, as a
    cast would:
    - **Integer columns:** a value the type can't hold never matches,
      such as `1.5`, `300` against int8, or `-1` against a uint
      column.
    - **Float columns:** values round to the column's precision, so
      `0.1` matches a float32 `0.1`.
    - **Timestamp columns:** a time with precision finer than the unit
      never matches.
    - **Date columns:** a `time.Time` matches its calendar date in its
      own location, whatever the time of day.
  - **Errors:** a value of the wrong kind, such as a string against a
    numeric column, or a `nil` value is a type error.
  - **Empty list:** `IsIn()` with no values is not an error. It
    evaluates to false for every row, or null for null rows.
  - **Column types:** dictionary-encoded and multi-chunk columns work.
    Evaluation uses arrow-go's `is_in` kernel.
  - **Row-group pruning:** `IsIn` skips Parquet row groups whose
    min/max holds none of the values (`CanPossiblyMatch`). The
    comparison matches what evaluation does: float32 columns compare
    the float32-rounded values, and a NaN value keeps float row groups,
    because Parquet min/max ignore NaN rows. That applies
    in a lazy plan's `Filter` and also as a read predicate:
    - `parquetio.ReadOptions.Predicate` on `ReadFile` / `ReadReader`;
    - athenaio's `Predicate` fields and the `ReadOptions` passed to
      `BucketResultsFromS3URIs`.

    A read predicate only skips row groups. Rows inside a kept group
    all come back, so also apply `.Filter(pred)` if you need exact
    rows.

  - **SQL pushdown:** `ExprToSQL` renders it as `"col" IN (?, …)`, but
    only when every value compares in SQL exactly as gobi matches it:
    integers that fit int64, strings and booleans.
    - Lists with floats or times stay in the executor, as do uint64
      values with the high bit set. For example, a SQL `REAL` column
      widens `0.1f`, and gobi matches a date column by calendar day.
    - An empty list renders as `CASE WHEN col IS NULL THEN NULL ELSE
(1 = 0) END`, so nulls stay null under `NOT`, the same as in
      memory.
  - **Result name:** the result column is named `<column>_is_in`, like
    `IsNull`'s `<column>_is_null`.
  - **Cost:** values are normalized once when the expression is built,
    and pruning binary-searches them against each row group's min/max.
    - **Int64 and string columns** probe a Go hash set built once per
      expression. Elsewhere, arrow-go's `is_in` rebuilds its hash table
      from the whole list on every batch. With 100k ids, a 64k-row
      batch takes 1.2 ms instead of 4.1 ms and allocates 40 KB instead
      of 11 MB.
    - **Other columns** use arrow-go's `is_in`; bool columns are
      evaluated directly.

### Fixed

- **Take now works on every Arrow type and chunk layout.** Before, any
  of these failed with `take not implemented`:
  - **Multi-chunk timestamps:** for example the output of `Concat`, or
    athenaio stitching bucket files together. This hit every unit and
    zone, including `timestamp[ns, tz=UTC]` (such as Hive INT96 read
    back), naive `timestamp[ns]` (such as `time.Time` through
    `FromStructs`) and `timestamp[us, tz=UTC]`. It broke `HilbertSort`
    / `SortByHilbert`, `SortBy`, `Take`, `Unique` and `Explode` on such
    frames.
  - **Joins:** the right side of left and full joins
    (`takeArrayWithNulls`) failed the same way.
  - **Other types:** date32/64, durations, int8/16, uint8/16, large
    strings, decimals, dictionaries and structs failed on every take
    path.

  gobi's hand-written fast paths stay for the types they cover.
  Everything else now falls back to arrow-go's `compute.Take`, and a
  null index produces the null rows that outer joins need. The
  full-join key coalesce falls back the same way.
  - **Common types** (ints, floats, bool, strings, binary, timestamps)
    keep gobi's direct builders, which allocate only the output. For
    multi-chunk columns each row's chunk is now found by binary search
    instead of walking the chunk list per row. A full join against
    2,000 chunks went from 680 ms to 299 ms, with no change in memory.
  - **Other types** are gathered one chunk at a time by arrow-go's
    take, never copied into a column-sized array first.
  - **Errors:** a bad index reports `ErrRowOutOfRange`.

- **`Join` and the merge join require exactly equal key types.** Before,
  they compared only the type ID, so `timestamp[us]` and
  `timestamp[ns]` keys hashed raw values of different scales, and a
  full or right join's coalesced key mixed them silently. Keys that
  differ in unit or zone now return `ErrColumnTypeMismatch`.
- **Parquet row-group pruning on unsigned columns.** uint32 and uint64
  min/max stats came back as signed bit patterns, so a value at or
  above 2^31 (uint32) or 2^63 (uint64) read as negative. `Eq`, range
  comparisons and `IsIn` could then skip row groups that matched. They
  now decode as unsigned.

## [v0.4.16]

### Added

- **Typed Series and Frame constructors from Go slices:**
  - `NewStringSeries`, `NewFloat64Series`, `NewInt64Series` and
    `NewBoolSeries`. Each takes a value slice plus an optional
    validity mask: nil means every row is valid, and `validity[i] ==
false` marks row i null. A mask whose length doesn't match the
    values panics.
  - `NewTimestampSeriesUnit(name, ts, validity, unit)` stores
    timestamps in seconds, milliseconds, microseconds or nanoseconds.
    - **Wider range:** `NewTimestampSeries` is nanosecond-only, which
      limits it to 1677–2262; microseconds cover ±292,000 years.
    - **Zone-aware:** the column's zone is `"UTC"`, since a
      `time.Time` is an absolute instant. Parquet writes it with
      `isAdjustedToUTC=true`, and pyarrow reads it as
      `datetime64[unit, UTC]`.
    - **Precision and range:** precision finer than the unit is
      floored. A valid time that doesn't fit the unit returns an error
      instead of a wrapped value.
  - `NewFrameFromSeries(series...)` builds a Frame from Series in
    order, keeping each Series' field (type, nullability, geometry
    tags). The Frame takes its own reference on each column, so your
    Series stay usable. Series lengths must match
    (`ErrColumnLenMismatch`), and names must be unique (the new
    `ErrDuplicateColumn`).
- **Lenient Series extractors: `AsStrings`, `AsFloat64s` and
  `AsTimes(layouts...)`.** Unlike `Strings`, `Float64s` and
  `Timestamps`, they convert across types instead of erroring when the
  type doesn't match.
  - **Return values:** each returns `(values, nulls, err)`, where
    `nulls[i]` means the same as in `Nulls()`. A value that can't be
    converted is null, such as `"n/a"` in `AsFloat64s` or a string no
    layout matches in `AsTimes`. To find those values, compare with
    `Nulls()`. An error means the column's type has no conversion at
    all. Dictionary-encoded columns are read through their dictionary,
    and that includes a dictionary timestamp column's time zone.
  - **`AsStrings`** converts every type:
    - **floats:** in the shortest form that round-trips, using
      JavaScript's `Number.prototype.toString` rule:
      - fixed notation for 1e-7 ≤ |x| < 1e21, exponent form outside
        that range;
      - an integral float prints as an integer, so `366999001.0` is
        `"366999001"`;
      - IDs stored as float64 therefore match the same IDs read from an
        int64 column. pandas stores an int column as float64 when it
        has nulls.
    - **integers:** in base 10;
    - **timestamps:** RFC 3339 in the column's zone;
    - **dates:** `2006-01-02`;
    - **geometry:** WKT;
    - **anything else:** Arrow's own text form, such as `[1,2]` for a
      list.
  - **`AsFloat64s`** reads every integer, float and decimal type, plus
    booleans (1 and 0). It also reads strings after trimming spaces.
  - **`AsTimes`** reads timestamps of any unit in their zone, dates as
    midnight UTC, and strings by layout.
    - **Default layouts:** RFC 3339, the same with a space instead of
      `T`, both without an offset (read as UTC), and `2006-01-02`.
    - **Passing layouts replaces the defaults** instead of adding to
      them. For example, `AsTimes("01/02/2006")` turns RFC 3339 strings
      into nulls.
    - **Numbers are an error,** because the epoch unit would be a
      guess.
  - **Fast path:** arrow-go's `compute.CastArray` does the work when it
    gives the same result. On 1M rows, int64 → float64 takes 1.1 ms.
    If its strict cast fails, for example on one bad string, the column
    is converted row by row.
- **New `jsonio` package reads JSON records.** `jsonio.Read` and
  `jsonio.ReadFile` accept a JSON array of objects or newline-delimited
  JSON (NDJSON). The format is detected from the first byte, or you can
  set it with `ReadOptions.Format`.
  - **Rows and columns:** each object is a row, and columns appear in
    the order their keys are first seen. A missing key or `null` gives
    a null cell. A Frame's row count comes from its columns, so input
    made only of empty objects reads as an empty Frame.
  - **Strict parsing:** it uses `encoding/json/jsontext` (json v2) with
    its default strictness, so a key repeated within one object, or
    invalid UTF-8, is an error.
  - **No float64 rounding on the way in:** numbers are kept as their
    literal text until the column's type is decided.
  - **Column types:**
    - all `true`/`false` → Boolean;
    - all integers that fit int64 → Int64, so an ID above 2^53 keeps
      its exact value;
    - other numbers → Float64, but only if every integer in the column
      converts to float64 exactly;
    - all strings → String.
  - **String fallback:** these columns become String:
    - mixed kinds;
    - an integer float64 can't hold exactly in a column that would
      otherwise be Float64;
    - integers too large for int64;
    - numbers outside float64's range;
    - nested objects or arrays.

    In a String column, strings keep their value with no quotes.
    Numbers, booleans and nested values become their JSON text: numbers
    as written, nested values compacted. So `[7, "a"]` reads as `"7"`
    and `"a"`.

  - **`ReadOptions.AllStrings`** reads every column as String.
  - **Errors:** a record that isn't an object returns `ErrNotObject`.
  - **Throughput:** values are stored in one text buffer per column,
    and each number is parsed once. 100k NDJSON rows read at about
    200 MB/s.

- **`csvio.ReadStrings` reads a CSV without a struct.** Its variants
  are `ReadFileStrings`, `ReadStringsChunksFunc` and
  `ReadFileStringsChunksFunc`.
  - **Columns and values:** columns come from the header, and every
    column is String. No type inference runs, so `00123` stays
    `00123`.
  - **Header handling:**
    - A blank header cell is named `f<i>`, and without a header the
      columns are `f0`, `f1`, ….
    - Duplicate names return the new `ErrDuplicateHeader`.
  - **Rows:** a row with a different field count from the first returns
    `ErrRowFieldCountMismatch`.
  - **Same as `Read`:** empty cells and `NullTokens` read as null, and
    compression, `SkipRows`, `Delimiter`, `Comment` and `LazyQuotes`
    behave the same way.
- **`parquetio.ReadSchemaReader(r io.ReaderAt, size, opts)`**, the
  `io.ReaderAt` counterpart to `ReadSchema`. It reads only the footer,
  so you can get a schema from an object already in memory, such as an
  S3 object.

### Changed

- **Parquet writes no longer copy footer keys that describe the source
  file's columns** from a Frame's schema metadata. These are `pandas`,
  `org.apache.spark.sql.parquet.row.metadata`, `iceberg.schema`,
  `parquet.avro.schema` and `avro.schema`.
  - **Why:** reads now carry these keys onto the Frame. After a
    Select, Drop, Rename or WithColumn they would describe columns that
    no longer match, and pandas and Spark trust them.
  - **Still possible:** to write one on purpose, pass it in
    `WriteOptions.KeyValueMetadata`.
- **`NewTimestampSeries` panics with a clear message** when its
  validity mask has the wrong length; before, it was an index panic.
  - Its doc now notes that its column has no zone, so Parquet writes it
    with `isAdjustedToUTC=false`. Call `.WithTimezone("UTC")` on the
    result, or use `NewTimestampSeriesUnit`, for a zone-aware column.
  - Existing output is unchanged.

### Fixed

- **Parquet reads keep the footer's key/value metadata.** `ReadFile`,
  `ReadReader`, `ReadFileChunksFunc`, `ReadReaderChunksFunc`,
  `ScanFile` and `ReadSchema` now put every footer entry into the
  returned schema's metadata, except `ARROW:schema`.
  - **What's included:** entries written with
    `WriteOptions.KeyValueMetadata` and by other writers. Before, only
    `geo` came through, because pqarrow doesn't copy footer metadata
    onto the Arrow schema.
  - **Which value wins:**
    - The footer is authoritative, so its entry replaces the same key
      from the embedded Arrow schema.
    - A key that appears more than once keeps its first value, the same
      value `KeyValueMetadata.FindValue` returns.
  - **Streaming cost:** streaming reads build this schema once per
    file, not once per batch.
  - **Writing it back:** writing a frame you read keeps one footer
    entry per key, and `WriteOptions.KeyValueMetadata` still replaces a
    key carried over from the read.
- **CSV reads handle a UTF-8 byte-order mark before a quoted header,**
  which is how Excel's "CSV UTF-8" format starts. The mark is now
  removed from the byte stream before parsing. Before, both `Read[T]`
  and `ReadStrings` failed with `bare " in non-quoted-field`.

## [v0.4.15]

### Changed

- **SIMD build (`GOEXPERIMENT=simd`) retuned against amd64
  measurements** (Ryzen 7 5800X, AVX2, 4 lanes). The first run showed
  the SIMD build about 1.6× _slower_ than scalar overall; after these
  changes it measured about 6% faster. Profiling traced the losses to
  moving vector results through memory: reading lanes back right after
  storing the vector hits a store-to-load forwarding stall. Default
  builds are unaffected; only `GOEXPERIMENT=simd` builds change.
  - **Now scalar in every build:**
    - the single compares (`CmpF64*`, `CmpI64*`): their vector bodies
      were 1.77× slower at 1M rows;
    - `AndChainF64Range` and `WithinSqDistF64`: 29% and 14% slower
      than the new branchless scalar loops;
    - `PIPCrossingCount`: it lost at every size on both architectures
      measured (2.4× on 2-lane NEON, 22–70% on 4-lane AVX2).
  - **`BoundsF64`** uses its vector body only from 256 points, and its
    horizontal reduce now stores all accumulators before reading any
    back. It's 3.9× faster than scalar at 1K points and 4.3× from 64K
    up; at 1K the SIMD time dropped from 689 ns to 499 ns.
  - **`PolygonCentroidShoelace`** gets the same reduce fix, and its
    vector body now starts at 8,192 points instead of 64. It was 5.6×
    slower at 64 points and 27% slower at 1K, and is ~5.6% faster from
    64K up.
  - **`AndChainF64BBox`** keeps its vector body, which is 13% faster
    than the branchless scalar loop. New benchmarks cover all the fused
    kernels.
  - **Small inputs** skip the lane-width query entirely, removing about
    1.3 ns per call from the SIMD build's small-input paths.

- **Range and bounding-box filters on Float64 columns are 4–5×
  faster.** These are expressions like
  `Col("x").Ge(Lit(lo)).And(Col("x").Le(Lit(hi)))`,
  or the two-column bbox shape, which gobi fuses into a single kernel.
  - **The fix:** the kernels combined their comparisons with Go's
    short-circuiting `&&`, which compiled to a branch on every row.
    With unsorted data the CPU mispredicts it about half the time.
    They now turn each comparison into a 0/1 byte and combine them
    with a bitwise AND, with no branches.
  - **Measured at 1M random rows on arm64:** the range filter went
    from 2.38 ms to 0.49 ms, and the bbox filter from 4.29 ms to
    0.77 ms. It's about 3× on amd64, and no slower on sorted input,
    the best case for branches.
  - **Scope:** every build. Results are unchanged, including NaN
    (never matches), ±Inf, values exactly on a bound, and empty
    ranges; a new test pins them against the old definition.

### Fixed

- **`compute.BoundsF64` handles NaN the same way on every
  architecture.** A NaN coordinate now always makes that axis's min and
  max NaN, in both the scalar and the SIMD build. Before, a NaN
  survived only if it happened to land in the first slot of the final
  reduce. On amd64 the SIMD path lost it entirely, because x86's vector
  min/max instructions return the other operand when one is NaN. ARM's
  propagate it, which is why tests passed on Apple hardware. The vector
  body now tracks NaN in a separate per-lane mask (one compare and one
  OR per vector per axis), and the scalar paths record it with a
  branch that only runs when a value is neither a new min nor a new
  max. `BoundsF64` isn't called from gobi's own code paths, so query
  results were unaffected.

## [v0.4.14]

### Changed (breaking)

- **`geometry.CRS` is now a 4-byte handle, and `geometry.Point`
  shrinks from 64 to 32 bytes.** Every vertex in every `LineString` and
  `Polygon` is a `Point`, and each carried a full copy of its CRS: the
  EPSG code, a name string and a projected flag, 32 bytes on its own.
  `CRS` now holds only `EPSG`. The name and the projected/geographic
  flag live in a process-wide registry.
  - **Measured:** parsing 100k 101-vertex polygons went from 129 ms to
    72 ms, from 663 MB to 353 MB allocated, and from 459 MB to 151 MB
    live. Every path that builds geometry objects gets the same halving
    per vertex.
  - **Migrating:**
    - `crs.Name` → `crs.Name()` and `crs.Projected` →
      `crs.Projected()`.
    - `CRS{EPSG: n}` literals and `.EPSG` reads are unchanged.
    - `CRS{EPSG: n, Name: …, Projected: …}` becomes
      `geometry.RegisterCRS(n, name, projected)`, which returns the
      handle.
    - `RegisterCRS(c CRS)` is now `RegisterCRS(epsg, name, projected)`.
  - **Register custom systems.** A CRS value no longer carries its own
    projected flag, so an unregistered code has no name and reports
    `Projected() == false`. WGS 84, Web Mercator and every UTM zone
    are built in.
  - **The registry is now safe for concurrent use.** Lookups are a
    single atomic load, and `RegisterCRS` swaps in a copy.

## [v0.4.13]

### Changed

- **`Series.GeomBuffer` on points is much cheaper.** Round buffers of
  point rows are now written straight to WKB from a precomputed
  cos/sin table, skipping the `Point` → `Polygon` → WKB round trip. The
  output bytes are identical to before; a test checks this row by row
  on 2D, 3D, big-endian and empty points, nulls, mixed geometry types,
  several segment counts, and the square style.
  - **Measured on 1M points:** allocations fell from 6.5 GB to
    0.58 GB, the peak from 1.87 GB to 0.63 GB, and the time from
    1.2 s to 0.23 s.
  - **In wasm,** a 1M-point read → buffer run's memory high-water mark
    dropped from 2.8 GB to 1.2 GB. Wasm memory never shrinks, so this
    peak is what a browser worker keeps.
- **Per-row geometry transforms allocate far less.** This covers
  `GeomBuffer`, `GeomSimplify` and the other `geomTransformOp`-based
  ops.
  - **Reused scratch buffer:** each row is encoded into one reused
    buffer instead of a fresh WKB slice.
  - **Pre-sized output:** the output buffer is reserved once, sized
    from the first 256 rows plus 1/16 headroom. Before, it grew by
    doubling, which re-copied the whole buffer at each step and could
    leave up to 2× slack in the final array. A 541 MB result had been
    held in a 1.07 GB buffer.

## [v0.4.12]

### Added

- **`Expr.Round()`, `Floor()`, `Ceil()`, `Trunc()`.** `Round` rounds
  halves away from zero (`math.Round`: 2.5 → 3, −2.5 → −3). Float32 /
  Float64 keep their type, integer columns pass through unchanged,
  nulls stay null, and NaN / ±Inf are preserved.
  - **Lossy float → int reads:** combine `Round` with
    `StructCoerceNumbers()`. The rounded values are whole, so they
    convert exactly, and out-of-range values still fail with
    `ErrStructFieldOverflow`.
  - **Don't use `Cast` for this:** float → int `Cast` truncates toward
    zero and doesn't range-check.

## [v0.4.11]

### Added

- **`WriteOptions.Coverings`: GeoParquet coverings on existing
  columns.** A geometry column can declare existing numeric columns as
  its per-row bbox covering; `PointCovering("lon", "lat")` does this
  for point data.
  - **What it writes:** no `<geom>_bbox_*` columns for that geometry
    column; the `geo` entry's `covering.bbox` names the declared
    columns. Readers prune row groups from those columns' min/max.
  - **Size:** on 200k random points (zstd) the file went from 64 to
    32 B/row. The saving is the four generated float64 columns, so
    sorted, compressible data saves less.
  - **Safety:** every row is checked, and a geometry outside its
    declared covering fails the write. `Writer.Write` rejects that
    batch without poisoning the writer. A bad covering would let
    readers skip row groups that hold matching rows.
  - **Other geometry columns:** those not listed still follow
    `SkipBboxCovering`, so one file can mix declared and generated
    coverings.
  - **HilbertSort:** works together with declared coverings (sort
    first, then augment).

- **`WriteOptions.KeyValueMetadata`** adds custom footer entries, in
  key order, from both `Write` and `Writer`.
  - **Collisions:** a key that is also in the frame's schema metadata
    replaces it rather than being duplicated.
  - **Reserved keys:** `ARROW:schema` is always an error. So is `geo`
    for frames with a geometry column; use `Coverings` to shape gobi's
    entry. Frames without geometry may set their own `geo`.

- **`gobi.CoveringStats`**, an optional `Stats` extension that lets a
  source name each geometry column's covering columns.
  `gobi.WithBboxCoveringColumnsFor(f, pool, cols...)` generates
  covering columns for only the named geometry columns, from the given
  allocator.

- **`parquetio.NewWriter`: incremental parquet writing with
  caller-chosen row groups.** `Write(frame)` appends rows to the
  current row group, `EndRowGroup()` closes it, and `Close()` writes
  the footer. Row groups can now follow the data, for example one
  group per spatial cell or per day, so readers skip whole groups on
  a predicate. Before this, `Write` took one whole Frame and could
  only cut every `RowGroupRows` rows.
  - **`EndRowGroup` is lazy:** calling it with nothing buffered (at
    the start, twice in a row, or right before `Close`) writes no
    empty row group.
  - **`RowGroupRows`** still caps each group, and a Write that goes
    over is split automatically.
  - **Same output as `Write`:** codec, adaptive bloom filters,
    timestamp coercion, stored Arrow schema, and the bbox covering
    columns unless `SkipBboxCovering`. The GeoParquet `geo` footer
    merges bbox and geometry types across every Write. Tests check
    that several batches produce the same `geo` entry and on-disk
    schema as `Write` on the concatenated frame.
  - **Validation up front:** options are checked at `NewWriter`, and
    `HilbertSort` is rejected there, since it needs the whole file;
    sort before writing.
  - **Errors:** a frame whose schema doesn't match is rejected
    without harming the writer. A failed flush is sticky: later calls
    return the same error.
  - **Memory:** a row group is held in memory, encoded and
    compressed, until it closes.

- **`parquetio.FileStats` from `Writer.Close()`**, and
  **`StatsFromMetadata(footer, size)`** for any existing file. These
  give row count, file size, row-group count, and per-column value
  counts, null counts and min/max merged across row groups.
  - **Bounds** merge with the column's own parquet sort order, so a
    `uint32` column's max is right even above MaxInt32. They're
    reported only when they cover every non-null value; an all-null
    column has none.
  - **Encodings:** bounds come both as Go values and as PLAIN-encoded
    bytes. For int, long, float, double, date, timestamp, string,
    binary and boolean columns, those bytes are Iceberg's
    single-value binary serialization.
  - **Raw footer:** the `*metadata.FileMetaData` is included for
    anything else.

- **`StructCopyValues()`: `ToStructs` can copy strings and `[]byte`
  out of Arrow buffers.** By default `ToStructs` is zero-copy: string
  and `[]byte` fields point into the Frame's column buffers. That's
  the fastest option for short-lived rows. But any surviving row keeps
  its whole source buffer reachable, so a few long-lived rows can pin
  every batch they came from, and nothing in a heap profile says why.
  With `StructCopyValues()`, each value owns its memory and the Frame
  can be released as soon as `ToStructs` returns. The option covers
  scalar, pointer and list fields, and `[]byte` geometry.

- **String interning for low-cardinality fields.** Tag a `string`,
  `*string`, `[]string` or `[]*string` field with the `intern`
  option, e.g. `gobi:"os,intern"` or `parquet:"model,intern"`.
  Every row with the same value then shares one owned copy.
  - **Sharing across calls:** pass `StructInterner(in)` with a
    `NewStringInterner(maxEntries)` to share across batches.
    Without it, each call uses its own interner.
  - **`StringInterner`:** safe for concurrent use. Its cap bounds
    memory on a column that turns out to be high-cardinality: past
    the cap, values are still copied but not remembered.
  - **Invalid fields:** `intern` on a non-string, geometry or
    time-layout field is an `ErrUnsupportedStructField` error.

  Measured on 200k rows with three string fields, two of them low
  cardinality:

  | Mode                                         | Time           | Allocations |
  | -------------------------------------------- | -------------- | ----------- |
  | Zero-copy (default)                          | 27.6 ms        | 0.80 M      |
  | `StructCopyValues()`                         | 30.8 ms (+12%) | 1.40 M      |
  | Copy + intern the two low-cardinality fields | 34.0 ms (+23%) | 1.00 M      |

  Interning trades a map lookup per cell for allocations, and for the
  memory long-lived rows hold.

- **io `ReadStructs` wrappers accept `...gobi.StructOption`**, e.g.
  to pass a shared `StructInterner`. This covers `parquetio`, `csvio`
  (both variants), `geojsonio`, `gpkgio`, `kmlio`, `shpio` and
  `pgio.ReadStructsTable`. It's a trailing variadic, so existing calls
  compile unchanged. `pgio.ReadStructsQuery` already ends in query
  args, so it has no slot for struct options.

- **Bitwise group aggregations: `AggBitOr`, `AggBitAnd`, `AggBitXor`.**
  Each reduces a group's non-null values bitwise.
  - **Input:** integer columns only (Int8 … Uint64). Float, string and
    other columns fail up front with `ErrNotNumeric`.
  - **Output:** the source column's type, so an Int32 bitmask stays
    Int32. An empty or all-null group gives null, the same as
    Min / Max.
  - **Paths:** eager `GroupBy.Agg`, the pre-partitioned group-by
    path, the streaming lazy executor, filtered aggregations, and
    `Pivot`.
  - **Window form:** `Expr.BitOrAgg()` / `BitAndAgg()` /
    `BitXorAgg()` with `.Over(cols...)`. They carry the `Agg` suffix
    because `Expr.BitOr` is the element-wise two-operand form.
  - **Idempotence:** OR and AND give the same result when folded
    again, so a bitmask rollup can be re-merged with its own output
    safely. XOR is not idempotent.

  ```go
  gb, _ := f.GroupBy("user_id")
  out, _ := gb.Agg(
      gobi.Aggregation{Column: "flags", Kind: gobi.AggBitOr},
      gobi.Aggregation{Column: "events", Kind: gobi.AggSum},
  )
  ```

  Rolling windows (`TimeRolling.Agg`) don't support them.

- **`ReadOptions.SerialColumnDecode`** decodes each row group's
  columns on the calling goroutine instead of one goroutine per
  column. Use it when the caller already reads many files at once.
  In one test, 32 concurrent reads of a 48-column file peaked at 60
  goroutines instead of 661, in the same wall time (best of 5,
  warm cache). The default is unchanged.
- **`ReadOptions.BufferedStreamBytes`** streams each column chunk
  through a buffer of that size. The default reads the chunk's whole
  compressed bytes into memory first. The buffer lowers peak memory
  for wide or large row groups, and it's worth it on local disk.
  Usually it isn't on high-latency object storage, which it hits with
  many more reads. Negative values are an error.
- **`StructCoerceNumbers()`: lossless numeric coercion in
  `ToStructs`.** It converts across numeric kinds (signed, unsigned,
  float) when each value survives exactly. This is for sources whose
  column types drift between files.
  - **float → int:** integral values only; `3.5` is the new
    `ErrStructFieldInexact`.
  - **int ↔ uint:** in-range values only; `-1` into a uint is
    `ErrStructFieldOverflow`.
  - **int → float:** exactly representable values only (2^53 for
    float64, 2^24 for float32).
  - **Scope:** list elements are covered. Without the option,
    cross-kind reads stay an error, as before.
- **`StructRequireColumns()`** makes `ToStructs` return
  `ErrColumnNotFound` when a struct field has no matching column. The
  default still leaves the field at its zero value.

- **`StructRequiredFields()`: parquet-go-style REQUIRED columns.**
  `FromStructs` marks non-pointer fields non-nullable, which parquet
  writes as REQUIRED, the way parquet-go does. Pointer fields stay
  nullable.
  - **Per-field tags:** `optional` keeps one non-pointer field
    nullable; `required` marks one REQUIRED without the option.
    `required` on a pointer field is an error, as are both tags
    together.
  - **Zero values** are written as values, never null: a zero
    `time.Time` becomes the zero instant and a nil slice an empty
    list. An empty geometry or time-layout string in a required field
    is an error, since it has no non-null form.
- **`StructZeroTimeAsValue()`** writes a zero `time.Time` as the zero
  instant instead of NULL, matching parquet-go. The zero instant
  doesn't fit Timestamp[ns], so pair it with a coarser unit such as
  `timestamp(microsecond)`; on an ns column it's an error.
- **`StructAllocator(pool)`** sets the allocator `FromStructs` builds
  with.
- **io `WriteStructs` wrappers accept `...gobi.StructOption`**, as
  `ReadStructs` does, e.g.
  `parquetio.WriteStructs(rows, path, nil, gobi.StructRequiredFields())`.
  This covers `parquetio`, `geojsonio`, `gpkgio`, `kmlio`, `shpio`
  and `pgio.WriteStructsTable`.
- **`WriteOptions.CompressionLevel`:** zstd 1–22, gzip 1–9, brotli
  1–11, checked per codec. 0 keeps the codec default, and setting a
  level for snappy, lz4 or uncompressed is an error.
  - **zstd size isn't monotonic in the level.** The pure-Go encoder
    has four tiers. On 200k text-like rows, level 1 beat the default
    (1.47 vs 1.90 MB), and the best tier was smallest (1.27 MB) but
    about 7× slower. Measure before raising it.
- **`WriteOptions.Allocator`** allocates the writer's buffers
  (pages, dictionaries, bloom filters) and the generated bbox covering
  columns. Tests check with a checked allocator that everything is
  freed by the time `Write` / `Writer.Close` returns.

- **`ToStructsInto(f, dst, opts...)`** decodes into `dst`'s backing
  array when it has room, so a batch loop reuses one slice. Returned
  elements are zeroed first, so fields that a batch leaves null or
  that have no column never carry stale values. On 4,096 rows it cut
  the per-call allocation from 99 KB to 1.3 KB (the `[]T` itself).
- **`Expr.IcebergBucket(n)` / `Series.IcebergBucket(n)`: Iceberg's
  `bucket(n)` partition transform.** It computes
  `(murmur3_x86_32(v) & MaxInt32) % n`, with values serialized as the
  Iceberg spec requires.
  - **Types:** Int8–Int64 and Date32 are hashed as an 8-byte
    little-endian long. s / ms / µs timestamps are converted exactly
    to microseconds first. Strings, binary and fixed-size binary are
    hashed as raw bytes.
  - **Output:** Int32; a null input gives a null bucket.
  - **Rejected:** nanosecond timestamps (iceberg-go has no
    timestamp_ns bucket to match), unsigned, float and decimal
    columns.
  - **Verification:** the test checks 156 values generated by
    iceberg-go v0.6.0's `BucketTransform`, not hand-computed ones, and
    the murmur3 hash is checked against the Iceberg spec's hash
    vectors. The implementation is pure Go and adds no dependency.

### Changed

- **Spatial pushdown reads the covering the file declares.** Pruning
  used to look only for gobi's `<geom>_bbox_*` column names, so a file
  whose covering named other columns got no spatial pruning. This
  covers files gobi now writes with `Coverings`, and third-party
  GeoParquet 1.1 files that declare a flat covering. Files without a
  declared covering behave as before.

- **Only gobi-generated covering columns are hidden on read.**
  `ReadFile` hid every column a flat covering named, so a covering
  that pointed at real data columns (lon / lat) made them vanish from
  results by default. Now a column is hidden only if it has the
  generated `<geom>_bbox_*` name for its geometry column.
  Third-party files with differently named flat covering columns
  now show them.

- **Every io `ReadStructs` wrapper now copies values and releases its
  intermediate Frame.** Before, they returned zero-copy rows and never
  released the Frame. So the rows pinned every read buffer, and a
  pooling `ReadOptions.Allocator` would have handed callers recycled
  memory once the Frame was released. The rows now own their memory,
  at the cost of one allocation per string / `[]byte` cell (+12% in
  the table above). For zero-copy decoding of short-lived rows, call
  `ReadFile` + `gobi.ToStructs` yourself and keep the Frame alive
  while the rows are in use.

### Fixed

- **Timestamps outside 1677–2262 no longer overflow silently.**
  `FromStructs` converted `time.Time` to Timestamp[ns] with `UnixNano`,
  which is undefined outside that range. A year-2500 date, or a zero
  time in a `[]time.Time`, wrote a garbage value. It's now an
  `ErrStructFieldOverflow` error that suggests a coarser unit;
  microsecond and millisecond columns hold these dates fine.
- **io `WriteStructs` wrappers released nothing.** The `geojsonio`,
  `gpkgio`, `kmlio`, `shpio` and `pgio` wrappers never released the
  Frame they built. They now release it after writing, as
  `parquetio.WriteStructs` has since v0.4.9.

- **`Pivot` keeps the source type for type-preserving aggregations.**
  Pivot cells were always typed from the generic output rule
  (Float64), so `Pivot(..., AggFirst)` on a string or bool column, or
  `AggMin`/`AggMax` on a timestamp, failed when writing the cells. The
  cell type is now whatever `GroupBy.Agg` produced for the
  aggregation.

- **`TimeRolling.Agg` rejects unsupported kinds up front.** The check
  used to run only for non-empty windows, so an unsupported kind on
  input where every window was empty returned all nulls instead of an
  error.

- **README listed window aggregates as `.Min()` / `.Max()`.** The
  methods are `MinAgg()` / `MaxAgg()`, and the README now says so.

- **`ScanFile`'s doc said it reads the whole file.** It already
  pushes projection and predicates into the reader, skipping row
  groups by min/max and covering statistics. The comment now says
  what it does, including that bloom filters aren't used yet.
- **README write-tuning example had stale defaults.** It gave the
  default row-group cap as "~1M" and the default false-positive rate
  as 0.05; they are 64Mi rows and 0.01. The README also said gobi's
  reader uses bloom filters, which it doesn't yet.

- **Rewriting a GeoParquet file no longer leaves a stale `geo`
  entry.** A frame read by `parquetio` carries the source file's `geo`
  metadata in its schema. Writing that frame copied the old entry into
  the new footer, and gobi then appended a fresh one after it. The
  result was two `geo` keys, and readers take the first, which is the
  stale one. So a read → sort → write pass republished the old bbox
  and geometry types. With `SkipBboxCovering` it also published a
  covering that pointed at columns the new file doesn't have. When
  gobi writes its own `geo` entry, it now replaces any `geo` key in
  the schema metadata, so the footer has exactly one entry and it
  describes the file being written. Other schema-level metadata keys
  are unaffected.

  If you put a hand-built `geo` value into the schema metadata of a
  frame that has a geometry column, gobi's generated entry now
  replaces it, where before yours came first and won by accident.
  Frames with no geometry column still pass a schema `geo` key
  through unchanged.

- **`ToStructs` reads every integer width `FromStructs` writes.**
  `int8`, `int16`, `uint8` and `uint16` fields, and plain (non-geometry)
  `[]byte` fields, failed to read back with
  `readScalarAt: unsupported type`. The shared cell reader now covers
  Int8/Int16/Uint8/Uint16, Binary and LargeBinary. Grouping and
  aggregation paths that read cells one at a time pick these up too.
  First/Last/Mode on 8- and 16-bit columns now build their output.

- **`ToStructs` no longer truncates values that don't fit the field.**
  An Int64 value read into an `int16` field wrapped silently: `1<<30`
  came back as `0`. Reads into narrower fields still work when every
  value fits. A value that overflows now fails with the new
  `ErrStructFieldOverflow`. This applies to signed and unsigned
  integers, to float64 → float32 (range only; rounding is not an
  error), and to list elements.

- **`ToStructs` list elements whose type doesn't match the slice**
  (for example a `list<uint8>` column read into `[]string`) now return
  an error instead of panicking inside `reflect`. List elements go
  through the same type-checked path as scalar fields.

## [v0.4.10]

### Fixed

- **Bloom filters are sized to the data instead of always 1 MiB.**
  `WriteOptions.BloomFilterColumns` switched filters on without an
  expected distinct count or adaptive sizing. arrow-go then allocates
  every filter at its maximum, 1 MiB, however few distinct values the
  row group holds, so five filtered columns cost 5 MiB per row group.
  gobi now turns on arrow-go's adaptive filter for each filtered
  column, with one candidate size per power of two from the max down
  to the smallest size arrow-go will offer at the target
  false-positive rate. Each row group keeps the smallest candidate
  that meets that rate. Measured on a 10-row-group file at the
  default 1% rate:

  | Column distinct values / row group | Before | After  |
  | ---------------------------------- | ------ | ------ |
  | 100                                | 1 MiB  | 2 KiB  |
  | 20,000                             | 1 MiB  | 64 KiB |

  The whole file went from 24.4 MB to 2.3 MB (1.6 MB without any
  filters).
  - **Floor:** it depends on the false-positive rate, because
    arrow-go drops any candidate it rates below 500 distinct values:
    2 KiB at 1%, 1 KiB at 10%. Candidates are rated conservatively,
    so a filter can be up to 2× the theoretical optimum.
  - **Write time:** every value is inserted into every candidate
    still in play, which took 33 ms → 52 ms in the same measurement.
  - **Write memory:** every candidate stays resident until the row
    group's distinct count rules it out. A low-cardinality column
    therefore holds about 2× the max filter size (~2 MiB at the
    default 1 MiB cap) per column chunk while writing, where it used
    to hold 1 MiB. Five such columns hold ~10 MiB instead of 5 MiB.
  - **Avoiding both costs:** `BloomFilterNDV` sizes a column's filter
    from a known distinct count, as one filter with no candidates.

- **`BloomFilterFPP` doc said the default was 0.05.** arrow-go's
  default is 0.01, and the comment now says so. Behavior is
  unchanged.
- **`RowGroupRows` doc said the default was about 1M rows.**
  arrow-go's default cap is 64Mi rows, which usually means one row
  group per write. Behavior is unchanged.

### Added

- **`WriteOptions.BloomFilterNDV`** (`map[string]int64`) sets a known
  per-row-group distinct count for a column. That column's filter is
  sized from it directly, skipping the adaptive candidates and their
  write cost. An underestimate raises the real false-positive rate.
- **`WriteOptions.BloomFilterMaxBytes`** caps each filter's size.
  The default is still 1 MiB. The value is rounded down to a power of
  two so that no path writes a filter over the cap. A cap such as
  24000 would otherwise give a filter that isn't a whole number of
  32-byte blocks. With adaptive sizing it is the largest candidate.
- **Bloom option validation.** `Write` now returns an error, instead
  of silently writing no filter or a wrapped size, when:
  - a `BloomFilterNDV` key isn't in `BloomFilterColumns` (an NDV
    doesn't enable a filter by itself);
  - an NDV is negative or ≥ 2^32 (arrow-go stores it as a uint32);
  - `BloomFilterMaxBytes` is outside 0 or [32 B, 128 MiB];
  - `BloomFilterFPP` is outside [0, 1).

  All of these are checked before any write work starts.

## [v0.4.9]

### Added

- **`FromStructs` honors parquet-go's `timestamp` tag option.**
  Before, `parquet:"ts,timestamp(microsecond)"` was silently ignored:
  every `time.Time` field became `Timestamp[ns]` with no zone, and
  the file got parquet `TIMESTAMP(NANOS, isAdjustedToUTC=false)`. The
  option now sets the arrow unit and zone with parquet-go's meaning,
  so existing parquet-go structs port unchanged:

  | Tag option                    | Arrow type           | Parquet                            |
  | ----------------------------- | -------------------- | ---------------------------------- |
  | _(none)_                      | `Timestamp[ns]`      | `TIMESTAMP(NANOS, adjusted=false)` |
  | `timestamp`                   | `Timestamp[ms, UTC]` | `TIMESTAMP(MILLIS, adjusted=true)` |
  | `timestamp(microsecond)`      | `Timestamp[us, UTC]` | `TIMESTAMP(MICROS, adjusted=true)` |
  | `timestamp(nanosecond:local)` | `Timestamp[ns]`      | `TIMESTAMP(NANOS, adjusted=false)` |

  The option is read from the same tag that supplies the column name
  (`<format>`, then `gobi`, then `csv`). It also works with an empty
  name part (`parquet:",timestamp(microsecond)"`). It applies to
  `time.Time`, `*time.Time`, time-layout `string` fields, and
  `[]time.Time` / `[]*time.Time` elements, and values are truncated
  to the unit. An unknown unit or zone is an
  `ErrUnsupportedStructField` error. On other field types (such as
  `int64`) the option is still ignored. Untagged fields are
  unchanged.

- **`parquetio.WriteOptions.CoerceTimestamps`** (`TimestampMillis` /
  `TimestampMicros` / `TimestampNanos`) converts every timestamp
  column to one unit on write. This covers frames that don't come
  from structs, such as csvio or Expr output, which are
  `Timestamp[ns]`. Each column keeps its zone. A conversion that
  would drop precision fails unless `AllowTruncatedTimestamps` is
  set, and the file reads back at the new unit.

### Fixed

- `FromStructs` with a ms / µs timestamp unit accepts dates outside
  the int64-nanosecond range (1677–2262).
- `parquetio.WriteStructs` now releases its intermediate Frame.

## [v0.4.8]

### Fixed

- **`ToStructs` reads dictionary-encoded columns.** Spark and Trino
  write low-cardinality string columns as `dictionary<int32, string>`;
  before this, every row of such a file failed with
  `readScalarAt: unsupported type *array.Dictionary`. The shared
  scalar reader (`readScalarAt`, and through it every operator that
  reads cells one at a time) now resolves dictionary indices through
  the dictionary, so callers see the same Go value a plain column
  gives. Dictionary-encoded list elements (`list<dictionary<…>>`)
  resolve the same way, as do dictionary-encoded geometry (WKB)
  columns. A valid index that points at a null dictionary entry reads
  as null everywhere, so a `*string` field comes back nil. The shared
  null check (`isNullAtSeries`) agrees with the reader, so
  check-then-read paths such as `First` / `Last` and `Pivot` headers
  no longer see "non-null" and then read nil. Grouping on a
  dictionary-encoded key, or aggregating into a dictionary-typed
  output, is still unsupported and fails up front as before.
- **`ToStructs` honors the timestamp unit.** Timestamps were read as
  nanoseconds regardless of the column's unit, so a
  `TIMESTAMP_MICROS` column (the Spark / Trino default) came back
  1000× too small, with 2024 dates landing in January 1970. This
  affected `time.Time` fields, string fields with a time layout, and
  `[]time.Time` list elements. All units (s / ms / µs / ns) now
  convert correctly. `FromStructs` output is ns, so round-trips were
  never affected.
- **`ToStructs` reads 64-bit-offset types.** `LargeList` columns
  (read into slice fields) and `LargeBinary` geometry columns now
  read the same as `List` / `Binary`. `LargeString` / `LargeBinary`
  list elements work too.
- **`ToStructs` on a zero-row frame** no longer errors when a column
  has no backing data.
- **`ToStructs` no longer walks the chunk list for every cell.** Each
  cell read used to scan the column's chunks from the start, costing
  rows × fields × chunks. That cost shows up on parquet with many row
  groups and on `Concat` output. `ToStructs` now builds one cursor per
  column holding the cumulative chunk offsets. A sequential scan hits
  the cached chunk in O(1), and a miss falls back to a binary search.

## [v0.4.7]

3D geodesic math + 3D spatial primitives. Fills a real gap in the
ecosystem: no library (PostGIS, GeoPandas/Shapely, polars-st,
DuckDB Spatial, Turf) exposes a first-class geodesic 3D distance
today — the closest analog, PostGIS `ST_3DDistance`, is projected-
Cartesian only and silently returns degrees-mixed-with-meters on
geographic input. gobi's `Distance3D` now dispatches on CRS to
compute the honest answer for either shape.

Also lands the extruded-polygon volumetric model (3D shapes as 2D
footprints × Z ranges — buildings, airspace volumes, bathymetric
prisms), sphere/capsule buffer shapes, prism-approximation convex
hull, and full Series + Expr wiring so 3D operations compose into
LazyFrame pipelines. Every primitive is SoA-first (slab kernels
under scalar wrappers) so Series-level 3D ops never allocate
`[]Point` intermediates.

### Added

#### 3D distance primitives ([`geometry/geodesic3d.go`](geometry/geodesic3d.go))

- **`Ellipsoid` + `WGS84Ellipsoid`** — reference ellipsoid
  parameterization. Exposed as a type so a future release can plumb
  the ellipsoid choice out to callers without an API break;
  day-one is WGS84-only.
- **`LonLatAltToECEFSlabs(...)`** — SoA WGS84 → ECEF conversion.
  Zero-alloc.
- **`Distance3DProjectedFromSlabs(...)`** — pair-wise 3D Cartesian
  Euclidean distance. Zero-alloc.
- **`Distance3DGeodesicFromSlabs(...)`** — pair-wise ECEF-Euclidean
  distance between geographic points (lon/lat/alt inputs, meters
  output). Optional `*ECEFScratch` pooling.
- **`ECEFScratch`** — reusable 6-slab buffer for the geographic-3D
  path.
- **`LineString3DProjectedLengthFromXYZ` / `LineString3DGeodesicLengthFromXYZ`** —
  slab-form line-length kernels.
- **`SampleGeodesic3DFromSlabs(...)`** — N great-circle samples
  with linearly-interpolated altitude (SLERP, endpoint-antipodal-
  safe).

#### Point extensions ([`geometry/point.go`](geometry/point.go))

- **`Point.Distance3D` now dispatches on CRS** (Option C from the
  design conversation):
  - **Projected CRS**: unchanged Cartesian.
  - **Geographic CRS**: NEW — ECEF Euclidean via WGS84. Pre-v0.4.7
    this errored with `ErrCRSMismatch`.
  - **Zero CRS**: unchanged Cartesian.
    Mirrors the shape of the existing 2D `Point.Distance` (which
    already dispatches Euclidean vs Haversine).
- **`Point.Force2D() Point` / `Point.ForceZ(alt) Point`** —
  coordinate-dimension promote/demote. Mirror PostGIS `ST_Force2D`
  and `ST_Force3DZ`.

#### 3D volumetric geometry ([`geometry/extruded_polygon.go`](geometry/extruded_polygon.go))

- **`ExtrudedPolygon{Footprint Polygon; MinZ, MaxZ float64; CRSValue CRS}`** —
  2D polygon footprint × vertical Z extent = prism. Covers the
  practical majority of "3D GIS" workloads (buildings, airspace,
  bathymetry) without a mesh library. `NewExtrudedPolygon`
  validates `MinZ ≤ MaxZ` + non-empty footprint.
- **`Bounds3D`** — axis-aligned 3D bounding box + `EmptyBounds3D()`
  sentinel + `Contains(x, y, z)` + `Intersects(o Bounds3D)`.
- **`ExtrudedPolygon.Contains3D(x, y, z)`** — 2D PIP on footprint
  AND Z range.
- **`ExtrudedPolygon.Intersects3D(o)`** — 2D bbox intersect AND Z
  overlap (necessary-condition approximation).
- **`PointsInPrismFromXYZ`** — SoA batch point-in-prism (rings
  materialized once, vectorized Z band-pass + SoA 2D PIP).
- **`PrismsIntersectFromBounds`** — batch 3D bbox intersect vs one
  query bbox.

#### 3D buffer shapes ([`geometry/buffer3d.go`](geometry/buffer3d.go))

- **`Sphere{X, Y, Z, R, CRSValue}` + `Capsule{Ax…Bz, R, CRSValue}`** —
  swept-sphere shapes for Point and LineString buffers.
- **`Buffer3DPoint(p, r) Sphere`** — Minkowski-sum-with-ball.
- **`Buffer3DLineString(ls, r) []Capsule`** — one Capsule per
  segment.
- **`Buffer3DExtrudedPolygon(p, r) ExtrudedPolygon`** — 2D-buffer
  footprint + expand Z. Square-cornered approximation of the true
  Minkowski sum.
- **`PointsInSphereFromXYZ`** — SoA containment. Projected →
  Cartesian; geographic → batch ECEF convert + Cartesian compare.
- **`PointsInCapsuleFromXYZ` / `PointsInAnyCapsuleFromXYZ`** —
  projected-only day-one.

#### 3D convex hull ([`geometry/convexhull3d.go`](geometry/extruded_polygon.go))

- **`ConvexHull3DFromXYZ(xs, ys, zs, crs) Hull3D`** — extruded-
  prism approximation: 2D hull of XY wrapped in `ExtrudedPolygon`
  spanning `[min(zs), max(zs)]`. Super-set of the true polyhedral
  hull; exact on coplanar-Z inputs.
- **`Hull3D` + `Polyhedron3D`** — return type carries `*Prism`
  (day one) or reserved `*Polyhedron3D`.
- **`PointsInHull3DFromXYZ`** — SoA containment.

#### Series 3D methods ([`series_geom_metrics.go`](series_geom_metrics.go))

- **`Series.GeomDistance3D(other, u) → Float64`** — column of
  Points × scalar Point, CRS-dispatched.
- **`Series.GeomLength3D(u) → Float64`** — 3D arc length of
  LineStrings.
- **`Series.GeomZ() → Float64`** — extract altitude.
- **`Series.GeomForce2D() → geometry`** / **`.GeomForceZ(alt) → geometry`**.
- **`Series.GeomIntersects3D(prism) → Bool`** — point-in-prism
  batch. SoA WKB pass + one `PointsInPrismFromXYZ` call.

#### Expr 3D methods ([`expr_geom.go`](expr_geom.go))

- **`Expr.GeomDistance3D`, `.GeomLength3D`, `.GeomZ`, `.GeomForce2D`,
  `.GeomForceZ`, `.GeomIntersects3D`** — LazyFrame wiring for each
  Series-level 3D method.

### Changed

- **`Point.Distance3D` on geographic CRS input** — pre-v0.4.7
  returned `ErrCRSMismatch`; now dispatches to ECEF-Euclidean.
  Callers that caught the error as "not supported" get correct
  output; callers using the error to route to their own geodesic
  calculation should remove the fallback. Projected and Zero-CRS
  paths are unchanged.

### Explicit non-goals (locked)

- **Haversine-with-altitude approximation.** Wrong-shape footgun.
- **Non-WGS84 geographic 3D.** Ellipsoid parameterization is
  internal; API is WGS84-only day one.
- **Vertical datum handling (EGM96/EGM2008 → ellipsoid heights).**
  Callers convert upstream.
- **Arbitrary polyhedral geometry.** `Polyhedron3D` is a reserved
  return-type field; no operations implemented.
- **Column-level 3D shape encoding.** `GeomBuffer3D` not wired at
  the Series level — 3D shapes have no stable Arrow encoding.
- **Full pairwise `Contains3D` at Series/Expr.** Only
  point-in-prism today; polygon-vs-polygon 3D containment
  deferred.
- **Geographic capsule containment.** Projected-only day one.

### Tests

- **`geometry/geodesic3d_test.go`** — ECEF reference values,
  known-pair distances, altitude sensitivity, sample-geodesic
  endpoints, `Point.Distance3D` CRS-dispatch, `Force2D`/`ForceZ`
  round-trip, ExtrudedPolygon Contains3D + SoA parity, Bounds3D
  semantics, Sphere/Capsule containment, ConvexHull3D prism +
  degenerate input (empty / single / collinear returns empty
  Hull3D sentinel), `Buffer3DLineString` degenerate cases
  (empty / single-vertex / 2D / negative radius),
  `PointsInAnyCapsuleFromXYZ` multi-segment L-shape.
- **`series_geom_3d_test.go`** — Series-level `GeomDistance3D`
  (both dispatch paths + multi-chunk column), `GeomLength3D`
  (projected + geographic), `GeomZ`, `GeomForce2D`/`GeomForceZ`,
  `GeomIntersects3D`; Expr-level round-trip tests.

### Review-cycle fixes (post-initial-implementation)

Correctness:

- **`forceGeometry2D` / `forceGeometryZ` no longer alias caller
  backing arrays.** LineString / Polygon / MultiLineString /
  MultiPolygon branches now defensively copy ring/point slabs
  (matching the pre-existing MultiPoint pattern). Latent bug the
  moment WKB parsing gained caching or interning — closed now
  before it can bite. Factored into `force2DPoints` /
  `forceZPoints` / `force2DRings` / `forceZRings` helpers so every
  branch shares one copy shape.
- **`GeomDistance3D` docstring reconciled with implementation** —
  said non-Point rows returned an error; they actually pass
  through as null. Docstring now describes null passthrough,
  matching the Series geom-family null-propagation contract.
- **`attachCRS` type assertion in `GeomDistance3D` is now
  comma-ok**, not a hard cast. Silent panic path removed.
- **`ConvexHull3DFromXYZ` degenerate-hull guard widened** from
  `len(hullXs) == 0` to `< 4`. Empty / collinear / 2-vertex hulls
  now return the empty `Hull3D{}` sentinel; previously they'd
  produce a Polygon with an invalid open ring that
  `PIPPolygonFromRings` couldn't walk safely.
- **`ExtrudedPolygon` docstring corrected**: `NewExtrudedPolygon`
  errors on inverted Z range or empty footprint; it doesn't panic
  in downstream ops as the prior text claimed. Struct-literal
  callers who bypass the constructor get the documented
  silently-empty semantics.

Perf:

- **`Distance3DProjectedFromSlabsToPoint` +
  `Distance3DGeodesicFromSlabsToPoint` scalar-target kernels
  added.** `Series.GeomDistance3D` now dispatches to these
  directly. Kills the 3 × N broadcast-slab allocation the
  symmetric-kernel path was doing to promote the scalar `other`
  Point to a column — on 1M rows that's ~24 MB of ephemeral heap
  eliminated per call. The now-unused `fillSlab` helper is
  removed.
- **`lengthOfLineString3D` accepts a hoisted `*ECEFScratch`.**
  `Series.GeomLength3D` allocates one scratch for the whole
  column and captures it in the row closure; the ECEF slab
  arrays grow-and-reuse across every row instead of alloc'ing
  fresh per row. On a 1M-row column of 100-vertex LineStrings
  that's the difference between 100M and ~100 float64s of ECEF
  scratch churn.
- **`readWKBPointXYZ` promoted to `geometry.PointXYZFromWKB`**
  and moved to a new [`geometry/wkb_point.go`](geometry/wkb.go).
  Uses `encoding/binary`'s `BigEndian` / `LittleEndian` directly
  instead of the ~40 lines of hand-rolled Uint64 conversion the
  gobi-root copy carried. The three Series-level call sites
  (`GeomDistance3D`, `GeomZ`, `GeomIntersects3D`) now call the
  geometry-package helper; the local `wkbByteOrder` +
  `bigEndianOrder` + `littleEndianOrder` + `readF64` machinery is
  deleted.

Style:

- **Dead reservations removed** — `var _ = math.Sqrt` in
  buffer3d.go, `var _ = zRange` in convexhull3d.go, and the
  unused `errRequiresGeographic` sentinel in geodesic3d.go.
- **`ConvexHull3DFromXYZ` now uses `zRange`** instead of
  duplicating the inline min/max walk.

## [v0.4.6]

Bug fix release: both `gpkgio` and `pgio` write paths were crashing
on multi-chunk Frames — most visibly on Frames produced by
`geojsonio.ReadFile` for FeatureCollections exceeding one batch
(surfaced by the v0.4.5 fix that stopped `Concat` failing on those
upstream). Same root cause and same fix shape in both packages:
compact the incoming Frame up front so the per-column writers see
the single-chunk shape they were built for.

### Fixed

- **`gpkgio.WriteFile` / `WriteMany` no longer error on multi-chunk
  input.** `columnWriter` in [gpkgio/write.go](gpkgio/write.go) only
  ever supported a single-chunk fast path — `chunks := s.Column().
Data().Chunks(); if len(chunks) == 1 { … }` — with the fallback
  returning `unsupported column type %s for column %q`. Any Frame
  with `NumChunks() > 1` (Concat output, streaming parquet reads,
  multi-batch geojson FCs, hand-rolled `NewFrameFromTable` on a
  multi-batch table) hit the fallback on the first non-numeric
  column and aborted the write. The error text was misleading —
  "unsupported column type binary" really meant "unsupported chunk
  count for a binary column here." Fix: `writeLayerToDB` now calls
  `Frame.CompactChunks()` (v0.4.4) up front, before the geometry-
  column detection and DDL build. Single-chunk callers pay only a
  `Retain` / `Release` pair (the idempotent short-circuit) — no
  materialization. Multi-chunk callers pay one `array.Concatenate`
  per column, once, and the writer's per-type fast path then works
  as designed. Applied inside `writeLayerToDB` so both `WriteFile`
  and `WriteMany` are covered by the single fix. Regression:
  `TestRoundTrip_MultiChunkFrame` in
  [gpkgio/roundtrip_test.go](gpkgio/write_test.go) writes a
  Concat'd (guaranteed multi-chunk) frame and round-trips it back.

- **`pgio.WriteTable` no longer errors on multi-chunk input.** Same
  bug pattern as gpkgio — both `scalarExtractor` and
  `geometryExtractor` in [pgio/write.go](pgio/write.go) rejected
  multi-chunk with an error that even referenced the never-shipped
  `frame.Coalesce first` method. Fix: `WriteTable` calls
  `Frame.CompactChunks()` before dispatching to per-column
  extractors. The extractors' `len(chunks) != 1` guards are now
  unreachable through the public API but kept as defensive
  invariant assertions (with the message reworded to reflect that
  hitting them indicates an internal contract violation, not a
  caller-remediable state).

## [v0.4.5]

Bug fix release: multi-batch GeoJSON FeatureCollection reads were
crashing with a `gobi.Concat` schema-mismatch error whenever the FC
exceeded one batch.

### Fixed

- **`geojsonio` FeatureCollection reads no longer crash on files
  exceeding one batch.** `featureBatch.materialize` in
  [geojsonio/frame.go](geojsonio/frame.go) built its property-column
  key list by walking `map[string]any` with `for k := range p`, then
  handed the resulting per-batch schemas to `gobi.Concat`. Because
  Go randomizes map iteration order, two batches drawn from the same
  file would land on different column orderings, and `Concat`'s
  exact-schema check would then reject the concat with a
  `column N name differs: "transit_hours" vs "dwell_hours"`-style
  error. Only bit files whose FC exceeded `DefaultChunkRows`
  (65 536 features) — single-batch reads happened to work because
  there was nothing to concat. Fix: `sort.Strings(keyOrder)` after
  the first-occurrence walk, so every batch produces a
  lexicographically-ordered schema regardless of which key the map
  iterator visited first. Comment updated to spell out why the sort
  is load-bearing (the earlier comment claimed the walk was
  "deterministic order — first-occurrence", which was aspirational,
  not actual).

## [v0.4.4]

Small point release closing a documented gap: `Frame.Concat` produces
multi-chunk output, but no public API existed to flatten that output
back to single-chunk — so downstream ops that require single-chunk
input (`SortBy`, Timestamp column-vs-column comparisons, `ListUnion`,
`RecordBatch` views) errored on Concat output with no in-library
remediation. The `setops.go` docstring even referenced a
`.Coalesce()` method that never shipped (and would've collided with
the existing SQL-semantic `gobi.Coalesce` expression anyway).

### Added

- **`Frame.CompactChunks() (*Frame, error)`** — returns a new Frame
  with every column re-chunked as a single contiguous Arrow array.
  Per-column `array.Concatenate` into a fresh buffer sized to the
  total row count; caller pays the compaction tax explicitly at the
  call site.

  ```go
  stacked, _ := a.Concat(b, c)  // multi-chunk
  compact, _ := stacked.CompactChunks()
  sorted, _  := compact.SortBy(SortKey{Column: "dt"})
  ```

  Idempotent short-circuit: on an already-single-chunk Frame, returns
  the same `*Frame` pointer with a matched `Retain` — no fresh
  allocation. Callers can defensively `f.CompactChunks()` on any
  Frame that might have come from Concat without paying for frames
  that don't need it.

  Preserves `PartitionMetadata` on the returned Frame — compaction
  preserves row order per-column, so any hash / sort claim the source
  carried still holds.

- **`Frame.NumChunks() int`** — max Arrow chunk count across all
  columns. Typically the per-column count (chunk boundaries line
  up with row boundaries), but `max` stays robust against hand-
  constructed frames with mismatched chunk shapes. Returns 1 for
  the common single-chunk shape produced by `Collect` / `SortBy` /
  `Filter`; returns >1 primarily after `Concat`.

- **`Frame.IsSingleChunk() bool`** — trivial wrapper on
  `NumChunks() == 1`. Reads better at call sites that gate on the
  invariant.

### Changed

- **Multi-chunk guard error messages now point at `CompactChunks`.**
  Three call sites — `SortBy` (`newRowComparator` in `sort.go`),
  Timestamp col-vs-col comparisons in `expr_eval.go`, and `ListUnion`
  in `expr_list.go` — previously errored with variants of "multi-chunk
  X not yet supported" that left callers to guess the fix. Error text
  now spells out: `call Frame.CompactChunks() first`.

- **`Frame.Concat` docstring updated** to reference `CompactChunks`
  (and `IsSingleChunk` / `NumChunks`) instead of the never-shipped
  `.Coalesce()` method. The old text described "planned" behavior;
  the new text describes what actually exists.

### Tests

- `TestFrame_NumChunks_SingleAndMulti` — basic bookkeeping and the
  invariant that Concat of two single-chunk frames produces
  `NumChunks == 2`.
- `TestFrame_CompactChunks_ConcatRoundTrip` — the motivating shape.
  Verifies `SortBy` errors on multi-chunk input, error text mentions
  `CompactChunks`, then `Concat → CompactChunks → SortBy` produces
  the correctly-sorted output.
- `TestFrame_CompactChunks_IdempotentNoOp` — same-pointer return on
  already-single-chunk input.
- `TestFrame_CompactChunks_MultiConcat` — 3-frame Concat flattens
  correctly.
- `TestFrame_CompactChunks_PreservesPartitionMeta` — hash / sort
  claims survive compaction.

## [v0.4.2]

Prepared-geometry MultiPolygon rework + K=1 SJoin fast path. The
v0.4.1 `PreparedGeometry` eagerly materialized every ring of every
sub-polygon at `Prepare(MP)` time — a strict regression on
many-small-polys shapes ("landMP" with hundreds of islands under a
single feature), because the upfront view materialization dwarfed
the per-query savings. This release restructures MP prep to lazy
per-sub-polygon slots + an inner R-tree, adds a batch query entry
point (`TestPointsPrepared`), wires the Points × Polygons SJoin
refine kernel onto the new API, and gates a K=1 fast path that
skips both R-trees when the right side has exactly one non-null
polygon.

Every entry below is a **pure addition or internal refactor with
unchanged public signatures** on the AoS surface. The new prepared
APIs (`TestPointPrepared`, `TestPointsPrepared`) sit alongside the
existing `TestPrepared` — no callers forced to migrate.

### Added

#### Prepared-geometry batch API

- **[`geometry.TestPointPrepared(pred, x, y, prep) bool`](geometry/prepared.go)**
  — single-point entry point that skips the `Prepare(Point{...})`
  interface-boxing that `TestPrepared` would incur. Same fast-path
  shapes as `TestPrepared` (Point × Polygon and Point × MultiPolygon
  for `PredIntersects` / `PredWithin`); every other pred/shape
  transparently falls through to per-call `Test`.

- **[`geometry.TestPointsPrepared(pred, xs, ys, prep, out)`](geometry/prepared.go)**
  — batch API for evaluating a predicate over N points against a
  single prepared geometry. Semantics match a per-index
  `Test(pred, Point{X: xs[i], Y: ys[i]}, prep.G)`. Batch wins:
  ring views / R-tree / bounds materialized once; no per-point
  interface-boxing; MultiPolygon R-tree search scratch held for
  the whole batch (single `Pool.Get` at entry, not per point);
  bbox reject inlined into the loop with no dispatch overhead.

  ```go
  prep := geometry.Prepare(landMP)
  out := make([]bool, len(xs))
  geometry.TestPointsPrepared(geometry.PredIntersects, xs, ys, prep, out)
  ```

  Panics on `len(xs) != len(ys)` or `len(out) < len(xs)` — matches
  the compute-package convention.

### Changed

#### PreparedGeometry MultiPolygon layout

- **Eager `multiPolyRings [][]PointsView` → lazy per-slot fields.**
  `PreparedGeometry` now carries `mpSubBounds []Bounds` (always
  populated, ~32 bytes per sub-poly), `mpSubRings []atomic.Pointer[mpRingSlot]`
  (nil until a query touches the slot), and `mpTree *RTree` (built
  when N ≥ `mpTreeMinSubPolys=16`; below that the linear bbox-reject
  scan is faster on the cache-friendly slab).

  Query cost model:
  - **N < 16**: O(N) bbox-compares + k PIPs via linear scan.
  - **N ≥ 16**: O(log N + k) via inner R-tree; ring views for the
    hit sub-polygons materialize on-demand via
    `atomic.Pointer.Store` publish. Concurrent readers on the same
    slot may both allocate — the winning `Store` is observed by
    every reader; the loser's slice is garbage-collected. Both
    writes are semantically identical (same slabs, same order), so
    the race is benign.

  Motivating shape: `Prepare(landMP)` with 200 disjoint island
  squares now pays a bounded upfront cost (200 bounds + 200 atomic
  pointer slots + one R-tree build) plus per-query ring-view
  materialization proportional to hits (~1 per query), not to N.
  The pre-review path materialized 200 sub-polygons' ring views up
  front regardless of query pattern.

- **[`geometry.PrepareFromWKB`](geometry/wkb_view.go)** for
  MultiPolygon inputs now populates the atomic slots eagerly using
  the ring views already produced by the WKB walk, then builds the
  inner R-tree when N ≥ 16. Same slot layout as `Prepare(MP)` so
  downstream `TestPointPrepared` / `TestPointsPrepared` calls
  route identically.

#### SJoin Points × Polygons refine kernel

- **`sjoinPointsScanRange` refine: `PIPInclusiveFromWKB(wkb)` →
  `TestPointPrepared(prep)`.** Right-side polygons are prepared
  once via `PrepareFromWKB` in a sequential pass before the worker
  fan-out; workers then only READ prep. Each candidate hit reads
  pre-materialized SoA slabs instead of re-walking the WKB blob
  per call. Concurrent-safe against the shared prep (lazy MP slots
  use atomic publish per above); the per-worker RTree search
  scratch remains local.

- **K=1 right-driven fast path
  ([`sjoinPointsSinglePrepBatch`](sjoin_fast.go)).** When the right
  frame has exactly one non-null polygon (the common landMP shape:
  millions of query points × one MultiPolygon-with-hundreds-of-islands),
  skip both R-trees and dispatch straight to `TestPointsPrepared`.
  The pre-review path built a 1-item right R-tree, queried it N
  times returning the same candidate each call, then refined via
  `PIPInclusiveFromWKB` — pure overhead vs a direct batch call.
  Parallel shards partition the compacted `(xs, ys, rows)` slabs
  into `out[s:e]` ranges — no cross-worker synchronization.
  Break-even for K > 1 stays on the left-driven path (right-driven
  with a left R-tree does strictly more tree work at typical N ≫ K
  ratios); K=1 is the only shape where skipping both trees wins.

### Performance

- **RTree DFS traversal stack pool
  ([`rtreeSearchStackPool`](geometry/rtree.go)).** Every
  `RTree.SearchInto` call previously allocated a fresh `[]int32`
  stack for the DFS traversal. Now pooled as `*[]int32` (per
  sync.Pool best practice — storing `[]T` directly re-boxes the
  slice header on every `Put`), with initial cap 64 covering
  `RTreeNodeSize * ~4 levels` for typical tree depths. Reset to
  `[:0]` before `Put`, preserving grown capacity. Hot-loop callers
  (SJoin refine, prepared MP query, dissolve) converge on a single
  reused backing array per goroutine.

- **Prepared MP tree-search buffer pool
  ([`mpTreeSearchBufPool`](geometry/prepared.go)).** Amortizes the
  inner-R-tree search scratch across per-call MP queries. Same
  `*[]int32` shape. Batch callers (`TestPointsPrepared`) invoke
  the core with a locally-held scratch to avoid pool `Get`/`Put`
  per point — the pool is held once at batch entry.

### Fixed

- **`multiPolyRings` no longer materialized for MP inputs at
  `Prepare` time**, closing the pre-review regression on
  many-small-polys shapes where eager ring materialization
  dwarfed per-query savings.

### Tests

- Threshold contract
  ([`TestPrepare_MultiPolygon_TreeThreshold`](geometry/prepared_test.go))
  — Prepare(MP) with N < 16 builds no tree; N ≥ 16 builds one.
- Laziness contract
  ([`TestPrepare_MultiPolygon_LazyRingViews`](geometry/prepared_test.go))
  — after one query hitting sub-polygon `i`, only slot `i` is
  populated; every other `mpSubRings` slot stays nil.
- Concurrent-publish contracts
  ([`TestTestPrepared_MP_ConcurrentPublish_NoRace`](geometry/prepared_test.go)
  - `_ConcurrentSameSlot_NoRace`) — 4 goroutines on distinct
    slots + 8 goroutines racing on the SAME slot. `-race` flags
    any regression to a plain assignment; the post-join populated-
    slot invariant catches slot-mixup bugs `-race` can't see.
- Parity across all four SJoin K=1 dispatch paths
  ([sjoin_fast_test.go](sjoin_fast_test.go)):
  `TestSJoin_PointsInSingleMP_ParityWithAoS` (tree branch of
  `mpQueryPointCore`), `_SPWithin_ParityWithAoS` (predicate
  mapping), `_SubThreshold_ParityWithAoS` (linear branch,
  N < 16), `TestSJoin_PointsInSinglePolygon_ParityWithAoS`
  (`testPointsVsPolygonBatch` route). Each uses the indexed-name
  frame builders so pair identity is `(name, name_right)`
  tuple-compared, not just row-counted.
- Parallel K=1 race guard
  ([`TestSJoin_PointsInSingleMP_ParallelPath_NoRace`](sjoin_fast_test.go))
  — `SJoinMinParallelRows + 500` left points force the shard
  fan-out; workers write to disjoint `out[s:e]` sub-slices.
- Benchmarks:
  [`BenchmarkPrepare_MP_LandShape`](geometry/prepared_test.go),
  [`BenchmarkTestPointsPrepared_MP_LandShape`](geometry/prepared_test.go),
  [`BenchmarkSJoin_10kPointsInSingleLandMP`](sjoin_fast_test.go)
  — quantify the eager→lazy transition and the K=1 batch win.

## [v0.4.1]

Geometry-package struct-of-arrays push (Slices 1–4), spatial-predicate
prepared-geometry API (Slice 5), explicit SIMD kernels in `compute/`
(Slice 6), byte-stream planar length/area scanners (Slice 7), SIMD
PIP crossing kernel (Slice 8), iterative SoA Douglas-Peucker
(Slice 9), WKB → PointsView direct-parse (Slice 10), SoA
min-distance kernels (Slice 11), Andrew's monotone-chain convex
hull on slabs (Slice 12), WKB-direct `Series.GeomDistance` fast
path (Slice 13), Series / LazyFrame predicate + accessor coverage
(Slice 14), remaining Series wire-ins (Slice 15),
boundary-inclusive WKB PIP + SJoin Points × Polygons fast path
(Slice 16), clip / difference bbox-reject fast paths (Slice 17),
convex-containment fast paths in the clip engine (Slice 18),
relaxed Sutherland-Hodgman for convex clipper × concave subject
(Slice 19), extended SJoin + Union/Difference containment
coverage (Slice 20), Union/SymDifference Series-level bbox concat + SJoin
SPWithin/SPContains fast paths (Slice 21), LazyFrame AND fusion

- SIMD scalar-compare wire-in (Slice 22), and Int64 comparison
  kernels + CountTrue + Apple-2-lane-NEON regression fix (Slice
  23). Every entry below is a **pure addition or internal refactor
  with unchanged public signatures** — no breaking changes since
  v0.4.0.

The theme: the geometry package's per-point `[]Point` representation
was leaving real perf on the table (40-byte structs where operations
touch only `.X/.Y`; per-row WKB parses even when the caller discarded
the geometry immediately after `.Bounds()`). This release adds
byte-stream-shaped and slab-shaped kernels that skip the `[]Point`
intermediate on hot paths, wired via new APIs that live alongside
the AoS ones. Default methods (`Polygon.Contains`, etc.) stay AoS to
protect single-op callers from fresh-view materialization overhead.

### Added

#### Geometry SoA foundation (Slice 1)

- **[`geometry.PointsView`](geometry/points_view.go)** — struct-of-arrays
  view over a sequence of 2D or 3D points sharing a single CRS:

  ```go
  type PointsView struct {
      Xs, Ys []float64
      Zs     []float64  // nil when HasZ == false
      HasZ   bool
      CRS    CRS
  }
  ```

  Materialized via new methods that walk `[]Point` once and copy into
  parallel slabs:
  - `LineString.View() PointsView`
  - `MultiPoint.View() PointsView`
  - `Polygon.RingViews() []PointsView` — exterior first, then holes
  - `MultiLineString.LineViews() []PointsView`
  - `MultiPolygon.PolygonRingViews() [][]PointsView`

  Amortization break-even is roughly two SoA operations per view. Fresh
  `View() + Bounds()` at n=1M is 3.25 ms vs AoS `Bounds()` at 1.55 ms —
  the O(n) conversion tax outweighs the SoA kernel win for one-shot
  callers. Held-view `Bounds()` on the same n=1M is 1.10 ms (−29% vs
  AoS), which is the shape spatial-join refine loops and other multi-op
  callers should adopt.

- **[`geometry.BoundsFromXY(xs, ys) Bounds`](geometry/points_view.go)** —
  portable-Go SoA-form bbox kernel. Callers holding raw `[]float64`
  slabs (WKB parse-into-slab, arrow-backed coordinate columns) can call
  it directly without constructing a `PointsView`. Semantics match
  `PointsView.Bounds()` exactly.

#### WKB byte-stream scanners (Slices 2 + 3 + 4)

Zero-allocation byte-stream scanners that walk WKB blobs tracking
running accumulators instead of materializing intermediate `[]Point`
/ `Polygon` / etc. structs. Semantics match `ParseWKB(data).<op>()`
exactly for every supported geometry type.

- **[`geometry.BoundsFromWKB(data) (Bounds, error)`](geometry/wkb_scan.go)**
  — Slice 2. Walks the WKB byte stream tracking min/max on X and Y.
  Handles Point / LineString / Polygon / MultiPoint / MultiLineString /
  MultiPolygon / GeometryCollection, both 2D and 3D variants, both
  byte orders. Wired into [`geoparquet.computeBboxColumns`](geoparquet.go)
  — the parquetio GeoParquet write path's bbox-covering-columns compute.

  **Measured on 100k-row 9-vertex-polygon workload**: −31% wall time
  (31.7 ms → 21.9 ms), −47% memory (154 MB → 81 MB), −50% allocs
  (600k → 300k). Microbench: 2–3.5× at all sizes.

- **[`geometry.CentroidFromWKB(data) (Point, error)`](geometry/wkb_scan.go)**
  — Slice 3. Walks the WKB byte stream running per-type centroid
  accumulators. Point / LineString / Polygon / MultiPoint /
  MultiLineString centroids match `g.Centroid()` exactly.

  MultiPolygon and GeometryCollection use bbox-center — documented
  divergence from the AoS `MultiPolygon.Centroid()` which weights by
  geodesic `Area(UnitMeters)`. bbox-center is locality-preserving and
  CRS-independent, correct for the spatial-sort consumers that drove
  the API (Hilbert indexing).

- **[`geometry.CentroidAndBoundsFromWKB(data) (Point, Bounds, error)`](geometry/wkb_scan.go)**
  — Slice 3 fused scanner. Computes centroid + 2D bounds in a single
  byte-stream pass. Wired into [`HilbertSortWithCovering`](sort.go)
  (the fused write-path) and [`SortByHilbertWith`](sort.go)
  (two-pass form uses `CentroidFromWKB`).

  **Measured on 100k-row 9-vertex-polygon workload:**
  - `SortByHilbert`: −24% wall (33.6 → 25.5 ms), −63% memory
    (115.6 → 42.9 MB), 300k → 66 allocs (essentially zero-alloc pass)
  - `HilbertSortWithCovering`: −18% wall (51.1 → 41.8 ms), −36% memory
    (203.5 → 131 MB), −50% allocs (600k → 300k)

- **[`geometry.PIPFromWKB(data, tx, ty) (bool, error)`](geometry/wkb_pip.go)**
  — Slice 4. Point-in-polygon test scanning a Polygon or MultiPolygon
  WKB blob directly. Non-polygon type codes return `(false, nil)`.
  Boundary-inclusive semantics via fall-through pattern matching
  `pointInPolygon → pointOnPolygonBoundary`.

#### SoA PIP kernels (Slice 4)

- **[`geometry.PIPRingFromXY(xs, ys, tx, ty) bool`](geometry/pip.go)** —
  even-odd crossing rule on parallel Xs/Ys slabs. Handles closed +
  unclosed rings via the same `(n-1, 0)` closing-edge walk. Zero alloc.

- **[`geometry.PIPPolygonFromRings(rings []PointsView, tx, ty) bool`](geometry/pip.go)**
  — full polygon (exterior + holes) with early-exit. The high-leverage
  amortized-view API: `polygon.RingViews()` once, `PIPPolygonFromRings`
  per candidate point.

  **Measured amortized-view microbench** (64-vertex polygon, 100
  candidate points — the SJoin-refine-loop shape):
  - AoS `Polygon.Contains` per point: 13.1 μs
  - SoA held-view `PIPPolygonFromRings` per point: **4.4 μs (3× faster)**
  - SoA fresh-view: 23.6 μs (slower — confirms "don't rewire default
    methods" call)

#### Prepared-geometry predicate API (Slice 5)

- **[`geometry.PreparedGeometry`](geometry/prepared.go)** — wraps a
  `Geometry` with a precomputed bbox + `PointsView` ring cache for
  polygon / multi-polygon inputs. Cached slabs let `TestPrepared`
  amortize the O(n) AoS→SoA conversion across many predicate calls.

- **[`geometry.Prepare(g) PreparedGeometry`](geometry/prepared.go)** —
  constructor. Materializes ring views for `Polygon` /
  `MultiPolygon`; caches bounds only for other types.

- **[`geometry.TestPrepared(pred, a, b) bool`](geometry/prepared.go)**
  — pair-predicate dispatch with SoA fast paths for
  Point×Polygon and Point×MultiPolygon (both orderings, all four
  containment/intersection/within predicates). Non-fast-path shapes
  fall through to `Test(a.G, b.G)`.

  **Not used by gobi's built-in SJoin.** Measurement showed SJoin's
  R-tree pre-filter drives the candidate ratio to ~1-per-polygon on
  standard fixtures — below the ~10-per-polygon break-even where
  Prepare's up-front view materialization pays off. Docstring
  documents the amortization guidance explicitly. Advanced callers
  with genuinely dense workloads (overlapping polygons,
  spatial-index-free refine loops, per-polygon many-candidate tests)
  should use these APIs directly.

#### Explicit SIMD kernels in `compute/` (Slice 6)

Scalar + SIMD paired kernels behind the existing
`//go:build goexperiment.simd && (arm64 || amd64)` pattern.

- **[`compute.BoundsF64(xs, ys) (minX, minY, maxX, maxY float64, ok bool)`](compute/geom_scalar.go)**
  — lane-parallel min/max reduce on parallel Xs/Ys. **Arch-divergent
  win:** measured 2.4× faster than scalar on Apple M3 (arm64 NEON,
  deep-OOO), but 48% SLOWER on Ampere Altra (arm64 NEON,
  Neoverse-N-class throughput-tuned). Root cause: Neoverse cores have
  higher vector `Float64.Min/Max` intrinsic latency than Apple silicon.

  **The Slice 6a wire-in into `geometry.BoundsFromXY` was attempted and reverted**
  after the Ampere measurement — a transparent 2.4× win
  on Apple is not worth a 48% regression on production ARM64 server
  hardware. The kernel remains available for explicit callers who
  know their target arch; `BoundsFromXY` is portable scalar.

- **[`compute.PolygonCentroidShoelace(xs, ys) (cx, cy float64, ok bool)`](compute/geom_scalar.go)**
  — lane-parallel shoelace `cross = x0*y1 - x1*y0` + per-lane
  accumulators for areaTwo, cx, cy, sx, sy; horizontal reduce at the
  tail. Staggered coordinate loads break the scalar loop's per-segment
  carry dependency.

  **Arch-divergent, ships as-is** (no regression on any measured
  arch): flat on Apple M3 (deep-OOO already ILP-saturates the
  5-accumulator scalar), **−28% wall time on Ampere Altra** at every
  size ≥64 (narrower Neoverse ILP leaves headroom for SIMD's 2-lane
  parallelism to reclaim). `simdMinSize=64` gate protects small-
  polygon workloads on any arch.

- **[`compute.PIPCrossingCount(xs, ys, tx, ty) bool`](compute/geom_common.go)**
  — the reformulated running-count PIP kernel (breaks the scalar
  `inside = !inside` per-iteration dependency). Scalar in both builds
  today; the SIMD vector body is deferred to a future release pending
  amd64 measurement hardware.

#### Planar length + area WKB scanners (Slice 7)

Zero-allocation byte-stream scanners for the `.Length()` / `.Area()`
side of the write path. Same shape as `BoundsFromWKB` / `CentroidFromWKB`:
walk the WKB blob once with a running accumulator instead of
materializing `[]Point` / `Polygon` structs the caller throws away.

- **[`geometry.PlanarLengthFromWKB(data) ([]byte) → (float64, error)`](geometry/wkb_scan.go)**
  — sums Euclidean segment lengths for LineString / MultiLineString;
  recurses into GeometryCollections. Returns coordinate-unit length;
  callers apply `1 / metersPerUnit(u)` themselves for Unit conversion.
  Geographic CRSes (haversine required) fall back to the AoS path.

- **[`geometry.PlanarAreaFromWKB(data) ([]byte) → (float64, error)`](geometry/wkb_scan.go)**
  — planar shoelace on Polygon (exterior − holes), summed across
  MultiPolygon components. Same GeometryCollection recursion.
  Semantics match `PlanarRingArea` composed via `Polygon.Area` on a
  projected CRS.

- **Wired into [`series_geom.go`](series_geom.go) `GeomArea` / `GeomLength`**
  behind a `CRS.Projected` fast path. Projected CRSes with meter-based
  linear units (the geoparquet default) get the scanner; geographic
  CRSes still take the AoS haversine / spherical-excess path.

  **Microbench on 1M-vertex WKB blob** (Apple M3 Pro, `go test
-bench PlanarLength_FromWKB_SoA / PlanarArea_FromWKB_SoA`):

  | Scanner | Baseline (ParseWKB + AoS) | Scanner | Δ wall | Allocs    |
  | ------- | ------------------------- | ------- | ------ | --------- |
  | Length  | 12.2 ms                   | 4.0 ms  | −67%   | 2 → **0** |
  | Area    | 6.6 ms                    | 3.5 ms  | −48%   | 3 → **0** |

  Delta grows with vertex count — at n=1024 (mid-detail admin
  boundary): −76% length, −61% area.

#### SIMD PIP crossing kernel (Slice 8)

- **[`compute.PIPCrossingCount`](compute/geom_simd.go)** — the
  reformulated running-count PIP kernel promoted from
  build-tag-neutral (`geom_common.go`) to a paired scalar / SIMD
  implementation. Divless SIMD body: rather than compute
  `xInter = (xj-xi)*(ty-yi)/(yj-yi) + xi` and compare `tx <
xInter`, the vector body evaluates
  `pred = (tx-xi)*(yj-yi) - (xj-xi)*(ty-yi)` and checks
  `sign(pred) != sign(dy)` — one mul less per lane, and (critically)
  **no division** on lanes where the straddle mask is false.

  **Arch-gated dispatch**: on measured Apple M3 the SIMD path
  regresses 2.4× at every size because 2-lane NEON pays full
  compute across all lanes while the scalar path branches out on
  ~O(1/n) of segments (convex ring + interior query). Neoverse
  N-class ARM64 (Ampere / Graviton) is expected to behave the same.
  The public dispatch gates the SIMD body behind `lane ≥ 4`, so
  today only amd64 AVX2 (4-lane) / AVX-512 (8-lane) callers hit it.
  2-lane hardware falls back to scalar — no regression.

  Kernel is preserved for future measurement: unmeasured on
  amd64. A test-only entry point
  ([`pipCrossingCountSIMDBody`](compute/geom_simd.go)) lets the
  SIMD body's parity be verified on any build.

#### Iterative SoA Douglas-Peucker (Slice 9)

- **[`geometry.SimplifyDPFromXY(xs, ys, tol) ([]float64, []float64)`](geometry/simplify.go)**
  — iterative Douglas-Peucker on parallel Xs / Ys slabs, replacing
  the AoS `douglasPeucker`'s recursive `[]Point` splice+append
  pattern. Explicit (lo, hi) stack + retain-bitmap; three total
  allocations regardless of split count. The inner argmax loop
  uses squared-cross-product magnitude, deferring the single
  `sqrt` per split to the outside compare — skipped entirely on
  segments where no interior point exceeds tolerance.

- **[`PointsView.SimplifyDP(tol) PointsView`](geometry/simplify.go)**
  — amortized-view entry point. XYZ input retains Z coordinates
  alongside XY at every kept index; the split decision is XY-only,
  matching the AoS shape.

- **Wired into [`douglasPeucker`](geometry/simplify.go)** — the
  internal function every `LineString.Simplify` /
  `Polygon.Simplify` / etc. call site routes through. All
  simplify entry points get the SoA speedup transparently.

  **Measured on a wiggly-sine polyline benchmark** (Apple M3
  Pro, `go test -bench SimplifyDP`):

  | n   | AoS recursive                  | SoA iterative                   | Δ wall   | Allocs        |
  | --- | ------------------------------ | ------------------------------- | -------- | ------------- |
  | 64  | 1.80 μs / 17 allocs            | **302 ns / 3 allocs**           | **−83%** | 17 → **3**    |
  | 1K  | 126 μs / 259 allocs            | **25 μs / 4 allocs**            | **−80%** | 259 → **4**   |
  | 64K | 81.5 ms / 17k allocs / 122 MB  | **16.7 ms / 8 allocs / 242 KB** | **−80%** | 17k → **8**   |
  | 1M  | 3.85 s / 260k allocs / 5.75 GB | **0.75 s / 11 allocs / 3.2 MB** | **−81%** | 260k → **11** |

  Semantics + tie-breaking match the recursive form exactly: strict
  `>` argmax picks the first occurrence, and split order is
  left-then-right via a stack that pushes right first.

#### WKB → PointsView direct parse (Slice 10)

The Slice-1 `.View()` / `.RingViews()` constructors on the concrete
geometry types are AoS-fed — they walk `[]Point` and copy into
fresh `[]float64` slabs. Callers holding raw WKB bytes pay
**two** materializations: `ParseWKB` allocates `[]Point` per ring,
then `.RingViews()` allocates `[]float64` pairs and copies.
Slice 10 adds direct-parse entry points that skip the AoS
intermediate for the polygon-family types.

- **[`geometry.LineStringViewFromWKB(data) (PointsView, error)`](geometry/wkb_view.go)**
  — parses a LineString / LineStringZ WKB directly into a
  `PointsView`. Two allocations (Xs, Ys) instead of three
  (`[]Point` + Xs + Ys copy).

- **[`geometry.PolygonRingViewsFromWKB(data) ([]PointsView, error)`](geometry/wkb_view.go)**
  — parses a Polygon / PolygonZ WKB directly into per-ring
  `PointsView` slabs. **Measured 2.3× faster** than
  `ParseWKB(data).RingViews()` on a 1M-vertex polygon
  (8.4 ms → 3.7 ms), **5× less memory** (80 MB → 16 MB), half
  the allocations (6 → 3).

- **[`geometry.MultiPolygonRingViewsFromWKB(data) ([][]PointsView, error)`](geometry/wkb_view.go)**
  — same shape for MultiPolygon. One `[]PointsView` per
  sub-polygon; ring layout matches
  `MultiPolygon.PolygonRingViews()` exactly.

- **[`geometry.PrepareFromWKB(data) (PreparedGeometry, error)`](geometry/wkb_view.go)**
  — WKB-facing sibling of `Prepare()`. Single byte-stream walk:
  parses to slabs, then materializes the AoS `Polygon` /
  `MultiPolygon` needed for `TestPrepared`'s non-fast-path
  fall-through from the slabs (float64 → Point copy, not a
  second WKB parse).

  **Measured on Apple M3 Pro** vs `Prepare(ParseWKB(data))`:

  | n   | `Prepare(ParseWKB)` | `PrepareFromWKB` | Δ wall   |
  | --- | ------------------: | ---------------: | :------- |
  | 5   |              247 ns |       **168 ns** | **−32%** |
  | 64  |             1.13 μs |       **874 ns** | **−23%** |
  | 1K  |             13.0 μs |      **11.2 μs** | **−14%** |
  | 1M  |             9.52 ms |      **7.40 ms** | **−22%** |

  The win is smaller than the standalone-`RingViews` case
  because `PrepareFromWKB` still retains the AoS geometry for the
  fall-through contract. Advanced callers with polygon-only
  workloads can bypass this by constructing `PreparedGeometry`
  directly with `PolygonRingViewsFromWKB`.

#### SoA min-distance kernels (Slice 11)

The pre-Slice-11 `planarMinDistance` walked geometries via
`forEachVertex` / `forEachSegment` closures and called
`math.Hypot` per (vertex, segment) pair — on a Polygon×Polygon
distance with n=1024 vertices each, that's ~1M `Hypot` calls
(each doing a `sqrt`) per row. Slice 11 defers the sqrt to the
outermost call and moves the inner loop onto flat coordinate
slabs.

- **[`geometry.PointToSegmentDistanceSqXY(px, py, ax, ay, bx, by) float64`](geometry/distance.go)**
  — squared Euclidean distance from a point to a line segment.
  Handles zero-length segments as point-to-point. Zero-alloc,
  branch-free hot path suitable for tight inner loops.

- **[`geometry.PointToPolylineMinDistanceSq(px, py, xs, ys, closed) float64`](geometry/distance.go)**
  — min squared distance from a point to any segment of a
  polyline (or closed ring when `closed=true`). Runs the segment
  loop directly on parallel Xs / Ys slabs.

- **Internal `planarMinDistance` rewrite**: extracts each input's
  polylines + standalone vertices into slab-form once, then
  runs a nested slab loop tracking running-min _squared_ distance
  and calls `math.Sqrt` exactly once at the end. Every
  `GeomDistance` / `dwithin` / `WithinDistance` caller benefits
  transparently — public signatures unchanged.

  **Measured on Apple M3 Pro, disjoint convex Polygon×Polygon**:

  | n    | Legacy AoS (closure + per-pair Hypot) | Slab-form SoA | Δ wall   |
  | ---- | ------------------------------------: | ------------: | :------- |
  | 16   |                                6.9 μs |    **1.7 μs** | **−76%** |
  | 64   |                                106 μs |     **21 μs** | **−80%** |
  | 256  |                               1.60 ms |    **272 μs** | **−83%** |
  | 1024 |                               28.8 ms |    **5.3 ms** | **−82%** |

  The SoA form pays 8 allocs/op for the per-call view
  materialization (816 B → 38 KB depending on n). For workloads
  that call GeomDistance in tight loops (e.g. `Series.GeomDistance`
  per row) a follow-up could pool these — but even with the
  allocs, wall-time drops 4-6× at every measured size.

#### Convex hull on slabs (Slice 12)

- **[`geometry.ConvexHullFromXY(xs, ys) ([]float64, []float64)`](geometry/hull.go)**
  — Andrew's monotone-chain algorithm on parallel Xs / Ys slabs.
  Returns the CCW convex hull with a closing repeat of the first
  vertex. Replaces the AoS Graham scan's polar-angle
  `sort.Slice` on `[]Point` — index-sort on `[]int` (8-byte
  swaps) with coord reads from cache-friendly float64 arrays.

- **[`PointsView.ConvexHull() PointsView`](geometry/hull.go)**
  — amortized-view entry point. XYZ retains Z at every hull
  vertex; XY-only decision.

- **Wired into [`Polygon.ConvexHull`](geometry/polygon.go)** —
  every AoS caller (including `geometry.ConvexHull(g)` on any
  geometry type) gets the SoA speedup transparently. Starting
  vertex may differ from the pre-Slice-12 Graham output
  (Andrew starts leftmost-then-lowest-Y; Graham started
  lowest-Y-then-lowest-X) — vertex set and CCW ordering are
  identical.

  **Measured on Apple M3 Pro, wobbly-circle Polygon exterior**:

  | n   |   AoS Graham (sort []Point) |         SoA Andrew (index sort) | Δ wall   | Δ mem    |
  | --- | --------------------------: | ------------------------------: | :------- | :------- |
  | 64  | 4.6 μs / 12.6 KB / 7 allocs | **2.5 μs / 6.9 KB / 13 allocs** | **−45%** | **−45%** |
  | 1K  |              84 μs / 153 KB |               **39 μs / 47 KB** | **−54%** | **−69%** |
  | 64K |            10.9 ms / 8.4 MB |             **6.8 ms / 2.2 MB** | **−38%** | **−74%** |
  | 1M  |             212 ms / 128 MB |              **148 ms / 32 MB** | **−30%** | **−75%** |

  Allocation _count_ is slightly higher (13 vs 7) because the
  wire-in extracts + reassembles the `[]Point` for the AoS
  return type; the memory _volume_ still drops 3-4× because
  the sort operates on `[]int` indices instead of `[]Point`
  structs. A follow-up could pool the extraction slabs to
  match the AoS alloc count.

#### WKB-direct `Series.GeomDistance` fast path (Slice 13)

- **[`geometry.PlanarMinDistanceFromWKB(a, b []byte) (float64, error)`](geometry/wkb_distance.go)**
  — parses two WKB blobs directly into the slab-form
  `distanceGeometry` representation and runs the Slice-11
  min-distance nested loop. No `[]Point` intermediate on either
  side. Assumes the two inputs are non-intersecting (skips the
  segment-segment intersects check that `geometry.GeomDistance`
  performs) — callers must guarantee this or fall through to
  `GeomDistance` for correctness on overlapping geometries.

- **Wired into [`Series.GeomDistance`](series_geom_metrics.go)**
  as a bbox-disjoint fast path for projected CRSes:
  1. Extract `other`'s bounds + WKB blob once at Series level.
  2. Per row: read the row's bounds via `BoundsFromWKB`
     (Slice 2, zero-alloc).
  3. If the row's bbox is disjoint from `other`'s bbox → **the
     row is definitely non-intersecting**, so dispatch to
     `PlanarMinDistanceFromWKB` and skip the AoS `ParseWKB`
     entirely.
  4. If bboxes overlap → fall through to
     `geometry.GeomDistance` for the correct `Intersects → 0`
     semantics.

  Geographic CRSes (haversine required) still take the AoS path.

  **Measured on Apple M3 Pro, 10k-row × fixed target**:

  | Row shape                    |                          Legacy AoS |                       SoA fast path | Δ wall   | Δ mem    |
  | ---------------------------- | ----------------------------------: | ----------------------------------: | :------- | :------- |
  | 4-vertex squares (`size=4`)  |     5.53 ms / 9.33 MB / 120k allocs | **5.29 ms / 6.86 MB / 100k allocs** | **−4%**  | **−27%** |
  | 4-vertex squares (`size=50`) |     5.84 ms / 9.31 MB / 120k allocs | **5.50 ms / 6.85 MB / 100k allocs** | **−6%**  | **−26%** |
  | 64-vertex circles            | 33.0 ms / **65.3 MB** / 120k allocs | **29.0 ms / 17.6 MB** / 100k allocs | **−12%** | **−73%** |

  Memory is the dominant win — the AoS `ParseWKB` allocates a
  full `[]Point` per row whose size scales with vertex count.
  For 10k rows of 64-vertex polygons that's ~65 MB per call
  that Slice 13 avoids entirely on bbox-disjoint rows.

#### Series / LazyFrame predicate + accessor coverage (Slice 14)

Closes the "wired transparently vs. still-AoS" gap identified
after Slice 13. Previously the SoA byte-stream scanners were
plumbed into a subset of Series operations (GeomArea, GeomLength,
GeomDistance) but the predicate family (GeomIntersects,
GeomContains, GeomWithin) and simple accessors (GeomBounds,
GeomCentroid) still ran the AoS ParseWKB per row — so common
gobi shapes like `Frame.Lazy().Filter(Col("geom").GeomIntersects(x))`
did not benefit from the earlier slices.

- **[`geometry.WKBTypeCode(data) (uint32, bool, error)`](geometry/wkb.go)**
  — zero-alloc WKB type-code peek. Callers dispatching per-shape
  fast paths (SoA scanner vs AoS fallback based on geometry type)
  use this before committing to a full ParseWKB.

- **[`geometry.BoundsCompatible(pred, ab, bb) bool`](geometry/prepared.go)**
  — previously unexported; now public so the per-row bbox-reject
  fast path in Series predicates can call it directly. Reports
  whether two bboxes satisfy pred's necessary-condition.

- **[`Series.GeomBounds`](series_geom.go)** — direct wire to
  `BoundsFromWKB`. Semantics match `g.Bounds()` exactly for every
  shape, so no per-type dispatch needed.

- **[`Series.GeomCentroid`](series_geom.go)** — direct wire to
  `CentroidFromWKB` for Point / LineString / Polygon / MultiPoint /
  MultiLineString / GeometryCollection. MultiPolygon rows fall
  back to AoS ParseWKB → Centroid to preserve the area-weighted
  semantic (CentroidFromWKB uses bbox-center for MultiPolygons —
  a documented Slice-3 divergence acceptable for spatial-sort
  but observable to GeomCentroid callers).

- **[`Series.GeomIntersects` / `GeomContains` / `GeomWithin`](series_geom_predicates.go)**
  — bbox-reject fast path via BoundsFromWKB. Per row: read row's
  bbox zero-alloc, run BoundsCompatible against `other`'s bbox
  under the predicate. Rows failing the necessary-condition emit
  false without a ParseWKB. Bbox-compatible rows fall through to
  the AoS Test path. PredDisjoint excluded (inverted polarity).

- **[`expr_geom.go` `evalColumnRight`](expr_geom.go)** — same
  bbox-reject fast path applied to the `Col('a').GeomIntersects(Col('b'))`
  shape (column × column). Only the `evalConstantRight` shape
  routed through `geomPredicateOp` before, so column×column
  was still fully AoS.

  **Measured on Apple M3 Pro, 5k rows × fixed AOI (10% of corpus
  bbox by area — ~90% of rows expected to reject via bbox)**:

  | Path                         |             Legacy AoS |   Slice 14 SoA fast path | Δ wall   | Δ mem      | Δ allocs      |
  | ---------------------------- | ---------------------: | -----------------------: | :------- | :--------- | :------------ |
  | `Series.GeomIntersects(aoi)` | 802 μs / 2.37 MB / 20k | **205 μs / 36 KB / 281** | **−74%** | **−98.5%** | **71× fewer** |

  The 98.5% memory drop is the dominant metric — the AoS
  ParseWKB allocates a per-row `[]Point` object graph
  proportional to vertex count; Slice 14's bbox-reject skips it
  entirely on the majority of rows.

  LazyFrame filter expressions
  (`Frame.Lazy().Filter(Col("geom").GeomIntersects(x)).Collect()`)
  inherit the win transparently via `evalConstantRight` →
  `geomPredicateOp`.

#### Remaining Series wire-ins (Slice 15)

Sweeps the last non-clip AoS Series entry points onto their SoA
counterparts.

- **[`geometry.BoundsMinDistance(a, b Bounds) float64`](geometry/distance.go)**
  — previously unexported `bboxMinDistance`; now public so the
  Slice-15 GeomDWithin fast path can call it after reading row
  bounds via `BoundsFromWKB`.

- **[`Series.GeomType`](series_geom_metrics.go)** — direct wire
  to `geometry.WKBTypeCode` + `geometry.Type.String()`. Zero-
  alloc header peek; the OGC WKB type codes align 1:1 with the
  `geometry.Type` enum values so no lookup table is needed.

- **[`Series.GeomDWithin`](series_geom_predicates.go)** —
  per-row bbox-min-distance reject. Read row bbox via
  `BoundsFromWKB`, call `BoundsMinDistance` against `other`'s
  bbox; rows farther than `distance` emit false without
  ParseWKB. Same shape as the Slice 14 predicate wire-in.

  **Measured on Apple M3 Pro, 5k rows × fixed AOI**:

  | Path                          |             Legacy AoS |               Slice 15 SoA | Δ wall   | Δ mem    | Δ allocs       |
  | ----------------------------- | ---------------------: | -------------------------: | :------- | :------- | :------------- |
  | `Series.GeomDWithin(aoi, 50)` | 949 μs / 2.44 MB / 21k | **319 μs / 183 KB / 2.2k** | **−66%** | **−93%** | 10× fewer      |
  | `Series.GeomType()`           | 692 μs / 2.27 MB / 15k |    **85 μs / 234 KB / 42** | **−88%** | **−90%** | **358× fewer** |

  `Series.GeomType` was pure ParseWKB waste — decoded the entire
  geometry to read the type code. Now it reads a 5-byte WKB
  header per row.

- **SJoin fast-path deferred**: a Points × Polygons WKB-native
  refine loop was scoped for this slice but skipped after review.
  The AoS `intersectsPointPolygon` includes an on-boundary check
  that `PIPFromWKB` doesn't provide (documented "undefined
  containment" on boundaries) — replacing the refine kernel
  would change SJoin semantics for grid-aligned point workloads.
  Combined with the Slice 5 revert precedent (PreparedGeometry
  under-amortized on real SJoin candidate ratios), SJoin stays
  on the AoS path. Follow-up work would either extend
  `PIPFromWKB` with a boundary-inclusive variant or SoA-ify
  the intersects test end-to-end.

#### Boundary-inclusive PIP + SJoin fast path (Slice 16)

Unblocks the SJoin fast path deferred in Slice 15. The
Slice-4 `PIPFromWKB` has documented undefined behavior on
polygon boundaries — using it as the SJoin refine kernel
would silently flip results for grid-aligned point workloads.
Slice 16 adds a boundary-inclusive variant that matches
AoS `pointInPolygon` semantics exactly, then wires the SJoin
Points × Polygons refine onto it.

- **[`geometry.PIPInclusiveFromWKB(data, tx, ty) (bool, error)`](geometry/wkb_pip.go)**
  — extends the `PIPFromWKB` even-odd crossing walk with a
  per-segment on-boundary check (collinearity + within-segment
  bbox — matches `pointOnSegment` exactly). Any boundary hit on
  any ring (exterior or hole) returns true immediately;
  interior-of-hole containment still disqualifies. Zero-alloc
  single WKB pass.

- **[`gobi.sjoinPointsInPolygonsFastPath`](sjoin_fast.go)** —
  SJoin fast path for the `Points × (Polygons | MultiPolygons)`
  shape with `SPIntersects` or `SPWithin`. Skips both
  `decodeGeometryColumn` passes:
  - Left: extract `(x, y)` per row via a small WKB-Point coord
    scanner (2 float64 reads per row).
  - Right: keep raw WKB bytes + extract bounds via
    `BoundsFromWKB`. R-tree feeds unchanged.
  - Refine: `PIPInclusiveFromWKB(rightWKB, x, y)` per candidate.

  Shape gate: any non-Point row on the left or non-Polygon/Multi-
  Polygon row on the right falls back to the AoS path (no lazy
  hybrid — keeps the fast path simple). `SPContains` also falls
  back (trivially false on this shape, but the AoS path handles
  it uniformly).

  **Measured on Apple M3 Pro across the standard SJoin fixtures**:

  | Bench                         |             AoS (pre-16) |    SoA fast path (Slice 16) | Δ wall   | Δ mem    | Δ allocs      |
  | ----------------------------- | -----------------------: | --------------------------: | :------- | :------- | :------------ |
  | `10kPointsIn100Polygons`      |  1.50 ms / 2.80 MB / 40k | **1.18 ms / 2.20 MB / 30k** | **−21%** | **−21%** | 33%           |
  | `10kPointsIn100LargePolygons` | 584 μs / 1.50 MB / 10.6k |   **224 μs / 452 KB / 317** | **−62%** | **−70%** | **33× fewer** |
  | `100kPointsIn10kPolygons`     |   18.9 ms / 52 MB / 622k |  **16.8 ms / 42 MB / 492k** | **−11%** | **−18%** | 26%           |

  The LargePolygons case is the standout — the AoS path decoded
  100 large polygons to full `[]Point` structures upfront; the
  fast path never touches them.

#### Clip / difference bbox-reject fast paths (Slice 17)

- **[`Series.GeomClip`](series_geom_clip.go)** and
  **`Series.GeomDifference`** now bbox-reject at the Series
  level before entering the AoS clip sweep. The geometry package's
  `Boolean` already had a `trivialReject` shape internally (empty
  Polygon on disjoint intersection; A unchanged on disjoint
  difference); Slice 17 applies it at the Series level so
  bbox-disjoint rows skip the ParseWKB entirely:
  - `OpIntersection` + row bbox disjoint from mask bbox →
    emit a pre-computed empty-Polygon WKB (9 bytes).
  - `OpDifference` + row bbox disjoint from other bbox →
    re-emit the row's own WKB bytes (a - b = a).

  `OpUnion` / `OpSymDifference` don't have clean bbox
  short-circuits (a ∪ b when disjoint is a MultiPolygon of both
  operands — the AoS combineDisjoint path still runs to build
  the combined output) and take the full AoS path.

  **Measured on Apple M3 Pro, 5k rows × small mask (~1% of
  corpus bbox by area — ~99% bbox-reject rate)**:

  | Path                       |               Legacy AoS |               Slice 17 SoA | Δ wall   | Δ mem    | Δ allocs       |
  | -------------------------- | -----------------------: | -------------------------: | :------- | :------- | :------------- |
  | `Series.GeomClip(mask)`    |  1.27 ms / 3.04 MB / 35k |  **237 μs / 242 KB / 105** | **−81%** | **−92%** | **334× fewer** |
  | `Series.GeomDifference(o)` | 5.17 ms / 8.08 MB / 105k | **337 μs / 1.19 MB / 198** | **−93%** | **−85%** | **530× fewer** |

  The Difference win is the biggest — the AoS path ran the full
  Martinez-Rueda sweep for every row (even when the answer was
  just "row unchanged"). The Series-level bbox reject eliminates
  the sweep entirely on disjoint rows.

#### Convex-containment fast paths in the clip engine (Slice 18)

Slice 17 shipped bbox-reject at the Series level; Slice 18 adds
the complementary "return operand unchanged" fast paths INSIDE
`geometry.Boolean()` itself, catching workloads that call
`Clip(a, b)` directly (bypassing the Series layer).

- **[`geometry.boundsInsideBounds(inner, outer)`](geometry/clip_convex.go)**
  and **`allVerticesInsideConvexRing(pts, clip)`** —
  the containment primitives. Bbox test is the cheap gate;
  vertex-in-convex-ring runs a per-edge signed cross product with
  the clip winding hoisted outside the loop.

- **[`geometry.Boolean(a, b, OpIntersection, opts)`](geometry/clip.go)**
  now dispatches:
  1. Bbox disjoint → empty (unchanged trivial reject).
  2. **b convex + a's bbox ⊆ b's bbox + every a-exterior vertex
     inside b → intersection = a unchanged.** Skips the SH loop
     and the output-ring allocation entirely.
  3. Symmetric case: a convex + b ⊆ a → intersection = b.
  4. Both convex → existing Sutherland-Hodgman fast path.

  Correctness: `a ⊆ b` implies `a ∩ b = a`. For convex b, "every
  a-exterior vertex inside b" is sufficient (line segments in
  convex sets stay in convex sets). A with holes preserves its
  holes in the returned polygon.

  **Measured on Apple M3 Pro**:

  | Bench                                    |              Before (SH-only) |              After (containment) | Δ wall   | Δ mem    |
  | ---------------------------------------- | ----------------------------: | -------------------------------: | :------- | :------- |
  | `Clip_ContainmentFastPath` (cell ⊂ disc) |  2.56 μs / 5.46 KB / 4 allocs |   **1.29 μs / 192 B / 3 allocs** | **−50%** | **−96%** |
  | `Clip_MCellLoop` (user disc × 100 cells) | 187 μs / 1.02 MB / 632 allocs | **138 μs / 696 KB / 504 allocs** | **−26%** | **−30%** |

  On MCellLoop, ~25-30 of the 100 cells are fully inside the disc
  and hit the containment path; the remaining crossing-boundary
  cells still run SH. The 96% memory drop on the isolated
  containment bench is the output-ring allocation that SH would
  otherwise materialize.

#### Relaxed Sutherland-Hodgman (Slice 19)

Extends the SH fast path from convex × convex to
**convex clipper × any single-ring subject**, gated by a
correctness check that the intersection is simply connected.
The classic SH is only guaranteed correct when the intersection
has ≤ 1 component; concave subjects can produce multi-component
intersections that SH renders as "zero-width bridges" (degenerate
output).

- **[`geometry.intersectionSimplyConnected(subject, clip, ccw)`](geometry/clip_convex.go)**
  — the safety gate. Counts subject-vertex-inside-status
  transitions around the ring; returns `safe=true` when
  transitions ≤ 2 (single enter/exit pair → 1 component).
  Early-exits at transitions=4 (multi-component detected).
  Zero-alloc single ring walk.

  Correctness rests on convex geometry: for a convex clipper C,
  any straight subject edge crosses C's boundary at most twice.
  When both edge endpoints are inside C, the entire edge is
  inside — no "hidden crossings" between same-status vertices.
  That reduces the general edge-based crossing count to a
  simple vertex-based one.

- **[`geometry.Boolean(a, b, OpIntersection, opts)`](geometry/clip.go)**
  now dispatches (in order):
  1. Bbox disjoint → empty.
  2. Convex containment (Slice 18) → operand unchanged.
  3. **Convex clipper × single-ring subject + safe transitions
     → SH** (new).
  4. Multi-component intersection (transitions ≥ 4) or
     unsafe shape → sweep.

  Polygons with holes on the subject side fall through to
  the sweep (SH doesn't preserve hole semantics).

  **Measured on Apple M3 Pro, concave L-shape × convex AOI**:

  | Bench                        | Sweep baseline (wrap AOI in Multi) |             Slice 19 relaxed SH | Δ wall   | Δ mem    | Δ allocs      |
  | ---------------------------- | ---------------------------------: | ------------------------------: | :------- | :------- | :------------ |
  | `Clip_RelaxedSH_LShapeInAOI` |      3.26 μs / 2.92 KB / 31 allocs | **551 ns / 1.75 KB / 7 allocs** | **−83%** | **−40%** | **77% fewer** |

  Differential parity tests fuzz random star polygons × random
  AOI positions and verify area agreement with the sweep across
  100 iterations — the transition-count gate correctly identifies
  safe vs unsafe shapes on non-convex subjects.

#### Extended SJoin + Union/Difference containment (Slice 20)

Sweeps the SJoin fast path from Points-only (Slice 16) to
LineString and single-ring Polygon left sides, and adds the
Union/Difference containment fast paths that Slice 18 introduced
for Intersection.

**Slice 20a — [`geometry.Boolean(op=OpUnion)` containment](geometry/clip.go)**:

- Convex operand fully containing the other → union = the
  convex (containing) operand unchanged. Skips the sweep.

**Slice 20b — [`geometry.Boolean(op=OpDifference)` containment](geometry/clip.go)**:

- `a ⊆ convex b` → `a − b = empty`. Skips the sweep and returns
  an empty polygon directly.
- The `a ⊇ b → a − b = a with b-hole` case is NOT a fast path —
  constructing the polygon-with-hole result requires ring
  reconnection logic that would duplicate the sweep.

**Slice 20c — [`gobi.sjoinLinesInPolygonsFastPath`](sjoin_fast.go)**:
LineString × (Polygon | MultiPolygon) with SPIntersects.

- Extract left as `LineStringViewFromWKB` slabs; right as WKB +
  bounds. R-tree over right bounds.
- Refine: any line vertex inside right polygon via
  `PIPInclusiveFromWKB` → match. Miss → AoS fallback (line
  segments might cross polygon boundary without any vertex
  being inside).
- Right-side AoS geometry cached lazily on first fallback.

**Slice 20d — [`gobi.sjoinPolygonsInPolygonsFastPath`](sjoin_fast.go)**:
Single-ring Polygon × single-ring Polygon with SPIntersects.

- Extract both sides as exterior-ring slabs via
  `PolygonRingViewsFromWKB` + bounds.
- Refine: bilateral vertex-inside check (either polygon's
  exterior vertex inside the other → match). Miss → AoS
  fallback for edge-crossing-only pairs.
- Polygons with holes and MultiPolygons fall back to AoS.

**Measured on Apple M3 Pro** (large-polygon workload where
per-row decode dominates AoS cost):

| Bench                                 |           AoS baseline |               Slice 20 SoA | Δ wall   | Δ mem    |
| ------------------------------------- | ---------------------: | -------------------------: | :------- | :------- |
| `SJoin_1kLinesIn100LargePolygons`     | 192 μs / 739 KB / 2.4k | **123 μs / 210 KB / 2.1k** | **−36%** | **−72%** |
| `SJoin_1kPolysIn100LargePolygons`     | 270 μs / 891 KB / 3.4k | **248 μs / 620 KB / 3.5k** | **−8%**  | **−30%** |
| `SJoin_1kLinesIn100Polygons` (5-vert) |        407 μs / 613 KB |            408 μs / 588 KB | flat     | −4%      |
| `SJoin_1kPolysIn100Polygons` (5-vert) |       727 μs / 1.17 MB |           619 μs / 1.29 MB | **−15%** | +10%     |

On small (5-vertex) right polygons the LineString fast path is
essentially flat — the AoS ParseWKB cost is small enough that
the extract-to-slabs step nearly cancels it. On 64-vertex right
polygons the fast path wins clearly on both memory and (for
LineStrings) wall time.

**Deliberately deferred**:

- LineString × Polygon `SPWithin` — requires all-vertices-inside
  check plus convexity-aware guarantee. AoS handles correctly.
- Polygon × Polygon with `SPWithin` or `SPContains` — similar.
- MultiPolygon and Polygon-with-holes on either side of Slice 20d.

#### Union/SymDifference bbox concat + SJoin SPWithin/SPContains (Slice 21)

Two families of fast paths that finish coverage of the Series-
level clip surface and extend the SJoin predicate matrix.

**Slice 21a/b — [`Series.GeomUnion` / `Series.GeomSymDifference`
bbox-disjoint MultiPolygon concat](series_geom_clip.go)**:

- Row bbox disjoint from `other`'s bbox AND both are
  Polygon/MultiPolygon → construct a MultiPolygon WKB inline
  by concatenating the row's WKB and other's WKB. Matches
  AoS `combineDisjoint` shape exactly.
- Slice 17 shipped the same bbox-disjoint shortcut for
  Intersection (→ empty) and Difference (→ row unchanged);
  Slice 21 closes the missing Union and SymDifference cases
  which need the constructed-MultiPolygon output.
- Non-polygon `other` or non-polygon row → fall back to AoS
  (can't build the combined MultiPolygon inline without
  understanding the geometry types).

  **Measured on Apple M3 Pro, 5k rows × small mask
  (~99% bbox-reject)**:

  | Path                  |                Legacy AoS |                Slice 21 SoA | Δ wall   | Δ mem    | Δ allocs      |
  | --------------------- | ------------------------: | --------------------------: | :------- | :------- | :------------ |
  | `Series.GeomUnion(o)` | 5.50 ms / 11.06 MB / 115k | **597 μs / 3.29 MB / 5.2k** | **−89%** | **−70%** | **22× fewer** |

**Slice 21c/d/e — [SJoin SPWithin / SPContains fast paths](sjoin_fast.go)**:

- **21c — `sjoinPolysScanRange` SPWithin**: A ⊆ B fast path
  when B is convex — every A-vertex inside B → match (segments
  in convex sets stay in convex sets). Non-convex B falls back.
- **21d — SPContains**: symmetric — A ⊇ B fast path when A is
  convex.
- **21e — LineString × Polygon SPWithin**: every line vertex
  inside convex polygon → within. Same convex-container gate.

  Convexity of each polygon is pre-computed once during the
  `extractSingleRingPolygons` / `extractRightPolygonsWithConvexity`
  extract pass and cached on `sjoinPoly.convex`. The refine
  loop dispatches per-predicate via `polyPolyRefine` /
  `lineInPolyRefine` helpers.

  Parity: three new parity tests
  (`TestSJoin_PolysInPolygons_SPWithin_ParityWithAoS`,
  `_SPContains_ParityWithAoS`,
  `TestSJoin_LinesInPolygons_SPWithin_ParityWithAoS`)
  verify row counts match the AoS `legacySJoinAoS` reference.

#### LazyFrame AND fusion + SIMD scalar-compare wire-in (Slice 22)

The first non-geometry SoA-shaped work. Gobi outside the geometry
package is already columnar via Arrow, so there's no `[]Point`-style
AoS wart to correct — but the expression executor was still doing
per-op boolean-column materialization on chained filter predicates,
and the scalar-comparison Series ops weren't wired to the existing
`compute/` SIMD kernels.

- **[`Series.cmpScalarF64` SIMD wire-in](series_ops.go)** —
  Float64-column-vs-scalar comparisons (`GtScalar` / `GeScalar` /
  `LtScalar` / `LeScalar`) now dispatch to `compute.CmpF64Gt/Ge/Lt/Le`
  when the input is single-chunk non-null. `EqScalar` / `NeScalar`
  stay scalar because `compute/` doesn't ship SIMD equality
  kernels (float NaN + tolerance gates make them a separate
  design). Same pattern as the Slice-6 explicit SIMD dispatch —
  builds on the `compute/` cmp kernels already shipped in
  [compute/cmp_simd.go](compute/cmp_simd.go).

- **[`tryAndFusionFastPath`](filter_fused.go)** — pattern-
  matches AND-chained scalar comparisons in the LazyFrame
  expression tree and dispatches to fused compute kernels:
  - `Col(x) op1 lit1 AND Col(x) op2 lit2` (same column,
    two-sided range) → `compute.AndChainF64Range` in a single
    pass. No intermediate boolean columns.
  - `Col(a) BETWEEN aLo AND aHi AND Col(b) BETWEEN bLo AND bHi`
    (four-cmp bbox filter) → `compute.AndChainF64BBox`.

  Both kernels use inclusive bounds; strict `>` / `<` inputs are
  converted via `math.Nextafter` so the fused output matches the
  naive two-step composition bit-for-bit. Null-heavy columns and
  non-order comparison ops (Eq / Ne) fall through to the general
  AND path.

  **Measured on Apple M3 Pro, 100k rows**:

  | Bench                            | Naive (per-op + AND) |             Fused (SoA) | Δ wall   | Δ allocs |
  | -------------------------------- | -------------------: | ----------------------: | :------- | :------- |
  | Range: `x >= lo AND x <= hi`     |  1.92 ms / 65 allocs | **1.79 ms / 31 allocs** | **−6%**  | **−52%** |
  | BBox: `xR AND yR` (4 cmps AND'd) | 4.23 ms / 151 allocs | **2.16 ms / 44 allocs** | **−49%** | **−71%** |

  The BBox win is the standout — naive four-cmp composition
  materializes 4 intermediate boolean columns + 3 ANDs = 7
  bool allocations before Filter. Fused kernel does 4 scalar
  broadcasts and a single-pass mask store.

  Range win is modest because the naive path already benefits
  from the Slice-22a SIMD scalar-compare wire-in above — the
  fused kernel saves the third boolean allocation and the AND
  step, but the per-cmp cost is already low.

#### Int64 comparison kernels + CountTrue + SIMD gate (Slice 23)

Adds compute-package coverage for Int64 columns to match the
Float64 kernels shipped in Slices 6 / 22, plus a foundational
CountTrue bool-reduce primitive. Also fixes a pre-existing Apple
2-lane NEON regression that Slice 22a exposed.

- **[`compute.CmpI64Ge / Le / Gt / Lt`](compute/cmp_scalar.go /
  cmp_simd.go)** — Int64 sibling of the Float64 compare kernels.
  Same shape: scalar column vs scalar literal → `[]bool` output.
  SIMD variant uses `simd.Int64s.GreaterEqual` / `Less` / etc.

- **[`compute.CountTrue`](compute/cmp_scalar.go)** — foundational
  bool-reduce. Scalar body only (Go's compiler auto-vectorizes
  byte-sum loops on modern arm64 / amd64 tightly enough that a
  hand-written SIMD popcount doesn't win on realistic mask sizes;
  the SIMD-build variant shares the same body and can be
  replaced with an explicit popcount later if a bench justifies).

- **[`Series.cmpScalar` Int64 fast path](series_ops.go)** —
  routes `Series.GtScalar` / `GeScalar` / `LtScalar` / `LeScalar`
  on Int64 single-chunk columns to `compute.CmpI64*` when the
  scalar literal is a losslessly-representable int64. Non-integer
  literals (e.g. `col > 0.5`) fall through to the widen-and-loop
  path.

- **[`Series.CountTrue`](series_ops.go)** — public wrap of
  `compute.CountTrue` for Boolean columns. The natural
  aggregation on filter masks — `mask.CountTrue()` returns the
  number of surviving rows without materializing a full slice
  or going through the generic Aggregate driver.

- **SIMD compare kernel Apple 2-lane NEON regression fix**
  ([compute/cmp_simd.go](compute/cmp_simd.go)) — measurement
  during Slice 23 bench revealed the existing `CmpF64*` SIMD
  kernels (from Slice 22a's dispatch surface) run **~3× slower
  than scalar on Apple M3** because the per-lane
  `Masked→Store→bool-convert` tail dominates when Go's
  auto-vectorizer already handles the scalar loop well. Same
  shape as the Slice-8 PIP SIMD regression on 2-lane NEON.
  Fix: `cmpKernelSIMDEligible()` gate — SIMD path only fires
  on `lane ≥ 4` (amd64 AVX2 / AVX-512); 2-lane NEON falls
  back to the same tight scalar loop the default build takes.

  Under the gate, the Slice 22a / 23b wire-ins stay safe on
  Apple (scalar path, fast) while amd64 gets the SIMD win
  (unmeasured on this dev machine but architecturally sound).

  **Post-fix bench on Apple M3, 1M rows**:

  | Bench          | Default (scalar) | GOEXPERIMENT=simd | Ratio                    |
  | -------------- | ---------------: | ----------------: | :----------------------- |
  | `CmpF64Ge_1M`  |           328 μs |            391 μs | ~parity                  |
  | `CmpI64Ge_1M`  |           313 μs |            381 μs | ~parity                  |
  | `CountTrue_1M` |           292 μs |            465 μs | scalar body, small noise |

  Pre-fix the SIMD build was 997 μs / 1019 μs / — for the same
  three benches. Same-file constant `cmpKernelSIMDEligible`
  makes the arch-split explicit; future SIMD kernels can adopt
  the same pattern.

#### R-tree internal SoA rewrite

- **[`geometry.RTree`](geometry/rtree.go)** — internal storage
  refactored from AoS `[]rtreeNode` to parallel `[]float64` bbox
  arrays. Public API unchanged (`NewRTree`, `Search`, `SearchInto`,
  `Nearest`, `NearestOne`, `Len`, `Bounds`); only unexported fields
  changed.

  **Measured on 100k-item / 1k-query workload**:
  `RTree.Search` −27% wall time (346 μs → 251 μs). `NearestOne` and
  `Nearest_k1` unchanged (dominated by non-bbox costs).

### Changed

- **[`hilbert_covering_bench_test.go`](sort_bench_test.go)**
  — added `BenchmarkBboxCoveringColumns`, `BenchmarkSortByHilbert`,
  `BenchmarkHilbertSortWithCovering` on 100k-row 9-vertex-polygon
  grids for end-to-end tracking of Slices 2 + 3 wins.

- **[`sjoin_bench_test.go`](sjoin_bench_test.go)** — added
  `BenchmarkSJoin_10kPointsIn100LargePolygons` (64-vertex polygons)
  as the shape Slice 5's PreparedGeometry API was measured against.
  Baseline preserved as the "R-tree pre-filter dominates" reference.

### Notes on cross-arch behavior

The Slice 6 measurements exposed a real gotcha: SIMD wins are
per-kernel AND per-arch, not a strict improvement. Apple M-series
(deep-OOO cores) and AWS Graviton 2 / Ampere Altra (Neoverse N-class,
throughput-tuned) produce **opposite outcomes** on the same 2-lane
NEON hardware category for the vector `Float64.Min/Max` intrinsic.
Users targeting production ARM64 server workloads (Graviton 2,
Ampere Altra) should:

- Build with `GOEXPERIMENT=simd` — no downside now that the
  regressing `BoundsFromXY` wire-in is reverted.
- Call `compute.PolygonCentroidShoelace` directly when they have
  materialized `PointsView` slabs (via `polygon.RingViews()`). The
  Ampere measurement shows 28% wall-time reduction × per-core
  throughput multiplied by however many cores their workload uses.
- **Do NOT** call `compute.BoundsF64` explicitly on Neoverse-class
  hardware — it regresses. Portable `geometry.BoundsFromXY` is
  faster on that hardware.
- Apple-silicon dev machines are NOT a valid proxy for production
  ARM64 SIMD behavior. CI-side benchmarks on the target instance
  class are the honest measurement.

Full arch-vs-kernel decision table + example workloads live in the
"Slice 6" section of [`.vscode/CLAUDE.md`](.vscode/CLAUDE.md).

## [v0.4.0]

Go 1.27 release cycle work: adopt the promoted `encoding/json/v2`,
consolidate SIMD onto the portable `simd` stdlib package, drop the
archsimd-only amd64 kernels.

### Changed

- **`go.mod` now requires Go 1.27.** The 1.27 release cycle brought
  two things gobi has been watching for: the portable `simd` stdlib
  package (arm64 NEON + amd64 AVX2/AVX-512, still behind
  `GOEXPERIMENT=simd`), and `encoding/json/v2` (default-on, opt-out
  via `GOEXPERIMENT=nojsonv2`). Neither `simd/archsimd` nor
  `simd/archsimd`-shaped code remains in the tree.

- **`geojsonio`, `geoparquet.go`, and `geometry/projjson.go` migrated
  to `encoding/json/v2` + `encoding/json/jsontext`.** The v2 API is
  freely importable under Go 1.27 (no `GOEXPERIMENT` flag), so
  downstream users get the migration transparently. Concrete changes:
  - `json.RawMessage` → `jsontext.Value` throughout the geojsonio
    Feature codec (~30 sites — struct field types, decode arguments,
    intermediate raw slices).
  - `json.NewDecoder(r) + .Token() / .Delim / .Decode(&raw)` →
    `jsontext.NewDecoder(r) + .ReadToken() / .Kind() / .ReadValue()`
    in the streaming FeatureCollection walk. The `.PeekKind()`-based
    end-of-array detection replaces the v1 `.More()` idiom.
  - Skipping non-`features` object members inside the FC header
    now uses `dec.SkipValue()` instead of decoding into a throwaway
    `json.RawMessage`.

  Beneficial side effects of the v2 backing (available on any Go 1.27
  build, migration or not):
  - Significantly faster unmarshal on FeatureCollection reads (the
    v1 `encoding/json` package is now internally backed by v2).
  - Marshal performance broadly at parity with v1's old
    implementation.
  - Stricter default validation on the migrated call sites: v2
    rejects invalid UTF-8 in JSON strings and duplicate object
    keys, matching RFC 8259.

  Behavior worth flagging for downstream users: `Feature.Geometry`'s
  type changed from `json.RawMessage` to `jsontext.Value`. Both are
  `[]byte` under the hood and convert cleanly, but code that
  type-asserts on the field type will need an update.

- **`series_ops_simd_amd64.go` deleted; replaced by
  `series_ops_simd.go` on portable `simd`.** The old file used the
  `simd/archsimd` 256-bit AVX2 `Float64x4` API, which was amd64-only
  and had its API revised in 1.27 (would not have compiled
  unchanged). The rewrite:
  - Uses the portable `simd.Float64s` type via `simd.BroadcastFloat64s`
    - `simd.LoadFloat64s` + arithmetic methods + `.Store`.
  - Lane count is queried at runtime (2 on NEON, 4 on AVX2, 8 on
    AVX-512) rather than baked in as 4.
  - Same six elementwise Float64 kernels
    (Add/Sub/Mul/Div/AddScalar/MulScalar) plus `sumF64Kernel`
    delegating to `compute.SumF64`.
  - Build tag `//go:build goexperiment.simd && (arm64 || amd64)` —
    now covers arm64 NEON in addition to amd64. Previously
    `Series.Add` etc. ran scalar on arm64 even under
    `GOEXPERIMENT=simd`; now it gets NEON lane-parallel throughput.
  - The `series_ops_simd_fallback.go` scalar path is unchanged;
    only its build tag simplified (still the strict complement of
    the SIMD file).

- **Miscellaneous doc cleanup.** Removed the `TODO(1.27-simd)`
  blocks in `series_ops_simd*.go` (superseded by this release).
  README and `compute/compute.go` package docs no longer describe
  the SIMD path as "landing via Go 1.27" — it landed. The compute
  README table now shows arm64 SIMD arithmetic as available under
  the experiment flag.

### Migration notes

- **Upgrading is `go 1.27` in go.mod + rebuild.** No source changes
  required in downstream code unless you type-asserted on
  `json.RawMessage` in a Feature (see above).
- **SIMD builds:** `GOEXPERIMENT=simd go build ./...` on arm64 or
  amd64 activates lane-parallel kernels in the compute layer plus
  the six elementwise Series arithmetic kernels. Default builds get
  scalar throughout — no regression from prior releases.
- **JSON v2 opt-out:** if the stricter v1-vs-v2 semantic differences
  cause a compatibility regression (invalid UTF-8 in old
  FeatureCollection blobs, duplicate keys in generated files), build
  with `GOEXPERIMENT=nojsonv2` to restore v1's behavior for the
  transparent `encoding/json` backing. The explicit `encoding/json/v2`
  imports gobi uses will still be v2 semantics — the opt-out only
  affects code paths that go through the v1 package.

## [v0.3.13]

### Fixed

- **`Frame.Concat` / `Series.Concat` single-input short-circuit now
  retains the returned value.** The multi-input path in
  [setops.go](setops.go) explicitly `Retain()`s every chunk it pulls
  from each input so the returned Frame owns its Arrow buffers
  independently of the callers' inputs. The `len(others) == 0`
  short-circuit returned `f` (or `s`) aliased without a matching
  Retain, silently breaking the "caller owns the returned value
  independently of the inputs" contract the multi-input path
  establishes. A caller that immediately Released the input after
  Concat (a reasonable pattern, and the one that motivated this fix)
  drove the shared refcount to zero, freeing the Arrow buffers that
  the returned frame still pointed at — later reads saw a zero-row
  frame with the correct schema (or worse, garbage), and a subsequent
  Release triggered a refcount-underflow panic.

  In practice this bit a streaming merge that used
  `frames[0].Concat(frames[1:]...)` after per-partition reads: when
  exactly one partition was non-empty, the variadic call collapsed to
  the single-input path, and the caller's post-Concat `releaseInputs()`
  dropped the output's buffers on the floor. The merge then wrote a
  schema-only 0-row parquet, logged success, and unlinked the real
  per-partition file — reproducibly turning a 200k-row query into
  0 rows for single-partition workloads. Multi-partition workloads
  took the retaining path and were unaffected, which is why this
  didn't show up in tests.

  Fix: `Frame.Concat` calls `f.Retain()`, `Series.Concat` calls
  `s.col.Retain()` before returning through the short-circuit. Both
  paths now honor the same ownership contract.
  Regression tests in
  [setops_test.go](setops_test.go) (`TestFrame_Concat_SingleFrame_RetainsOutput`,
  `TestSeries_Concat_SingleSeries_RetainsOutput`) drive the exact
  release-input-then-read sequence under a `CheckedAllocator` so the
  invariant stays enforced.

## [v0.3.12]

### Added

- **`LineString.Clip(Polygon)` / `SplitBy(Polygon)` and the same on
  `MultiLineString`.** Planar linestring-vs-polygon clipping in
  [geometry/clip_linestring.go](geometry/clip_linestring.go). `Clip`
  returns just the sub-linestrings that lie inside the polygon
  (inclusive of the boundary), preserving walk order; `SplitBy` returns
  inside and outside fragments in one pass. `MultiLineString` wraps the
  per-component call with a container-level bounds-reject fast path and
  propagates the container's `CRSValue` / `HasZ` onto each component
  (same precedent as `AppendWKB`).

  Convex polygons take a Cyrus-Beck fast path with a per-segment AABB
  short-circuit — the ring's bounding box is hoisted once and each
  segment does a four-scalar reject against it before touching
  Cyrus-Beck's half-plane math. Measured 45-61% faster on
  long-linestring-vs-small-hexagon workloads (the Overture road-vs-h3
  shape); no measurable regression when the whole linestring is inside
  the polygon. See
  [geometry/clip_linestring_bench_test.go](geometry/clip_linestring_bench_test.go);
  the 100-vertex hex clip runs in ~890 ns on M3 Pro against the
  feature-request target of <10 µs.

  Concave / multi-ring polygons take an O(V·E) sort-and-march fallback:
  each linestring segment is intersected with every polygon edge, the
  resulting parameter values are sorted, and each sub-interval is
  classified by testing its midpoint with `Polygon.Contains`. Correct
  except for linestring segments that lie exactly on a polygon edge —
  the midpoint falls on `Polygon.Contains`'s undefined-boundary case, so
  the concave path's behavior for coincident-with-edge input is
  documented as unspecified and tracked with a skip-test
  (`TestLineStringClip_ConcaveCoincidentWithEdge_KnownLimitation`).
  A vertex-marching Weiler-Atherton replacement will land in a
  follow-up.

  Motivated by the Overture-transportation partitioning workflow, which
  clips each road segment against the h3 cells it touches — that shape
  hit polyclip-go's polygon-vs-polygon engine for every row despite
  never needing polygon-vs-polygon topology.

## [v0.3.11]

### Fixed

- **parquetio: GeoParquet 1.1 file-level geometry declarations now
  reach `Series.IsGeometry()`.** GeoParquet 1.1 declares geometry
  columns exclusively in a file-level `"geo"` JSON blob (encoding,
  geometry types, CRS as PROJJSON). gobi's own writer additionally
  stamps per-field arrow metadata via `GeometryField` — so gobi ↔
  gobi round-trips saw the field-level tag `IsGeometry` reads. Files
  written by pyarrow / geopandas / DuckDB spatial / Overture Maps
  don't carry that per-field tag, so every geometry-aware operator
  (`s.IsGeometry()`, `Buffer`, `SJoin`, `HilbertSort`, spatial
  predicates) reported the column as non-geometry after read.

  Fix in [parquetio/parquetio.go](parquetio/parquetio.go): `attachGeoKey`
  now parses the "geo" JSON blob and, for each BINARY-typed top-level
  column declared in `meta.Columns` that isn't already tagged, stamps
  `gobi:geometry_type` (from the blob's `encoding`, defaulting to
  `"WKB"`) and `gobi:crs_epsg` (extracted from the PROJJSON
  `id.{authority:"EPSG", code:N}`; `null`/missing CRS resolves to
  4326 per GeoParquet's OGC:CRS84 default) onto the schema field.
  `frameFromTable` now rebuilds each output `arrow.Column` against
  the stamped schema field via `arrow.NewColumn(field, src.Data())`
  so `Column.Field()` — the source of `Series.field` in `NewSeries`
  — carries the tag; `frameFromRecord` already used the schema-side
  field so no change was needed there. Refcount contract preserved
  (`NewColumn` retains the Chunked once, matching the pre-fix
  `Data().Retain()`).

  Pre-existing per-field tags win over the file-level blob — files
  written by gobi still round-trip byte-identically. Non-BINARY
  fields declared as geometry (WKT / GeoArrow-native encodings)
  aren't stamped: gobi's WKB-only geometry path wouldn't recognise
  them anyway, and silently tagging them would misroute downstream
  operators.

  Regression test in
  [parquetio/chunks_test.go](parquetio/parquetio_test.go)
  (`TestReadFile_GeoParquet_RecognizesFileLevelMetadata`) writes a
  fixture directly via `pqarrow.NewFileWriter` +
  `AppendKeyValueMetadata` — file-level "geo" blob only, no per-field
  metadata on the geometry column, `crs: null` — then verifies
  `IsGeometry()` on both the full-file read path and the
  Columns-projected read path.

### Verified

Both the v0.3.10 projection fix and this release's geometry-recognition
fix were exercised end-to-end against the original bug report's
fixture: Overture Maps `release/2026-08-19.0` transportation-segment
`part-00000-*.zstd.parquet` (~449 MB, 2,728,305 rows, 21 top-level
columns; `bbox` is a 4-leaf struct, 12 of the 21 columns are
list-of-struct types, so top-level arrow field indices diverge from
parquet leaf indices by 40+ positions before reaching `geometry` at
arrow index 18). `ReadReader` with `Columns: {"id", "subtype",
"class", "geometry"}` returns exactly those four columns in the
requested order, and `projected.Column("geometry").IsGeometry()`
reports true — the two symptoms called out in the report.

## [v0.3.10]

### Fixed

- **parquetio: `ReadOptions.Columns` returned the wrong columns on
  files with nested top-level fields.** `resolveColumns` in
  [parquetio/parquetio.go](parquetio/parquetio.go) was treating each
  requested name's arrow top-level field index as a parquet **leaf**
  column index and passing that straight into
  `pqarrow.FileReader.ReadRowGroups` / `GetRecordReader`. Those two
  indices coincide only for fully flat schemas — as soon as a nested
  top-level field (struct, list-of-struct, map) widens the leaf count,
  every field past it is misrouted onto whatever leaf happened to sit
  at the same slot number.

  Reported against Overture Maps 2026-08-19.0 transportation segments
  (`bbox: struct<xmin,xmax,ymin,ymax>` plus several list-of-struct
  fields): `ReadReader(..., &ReadOptions{Columns: {"id", "subtype",
"class", "geometry"}})` returned a Frame with `[id, names,
road_surface]` — three of four requested columns silently absent,
  two unrequested columns present, and the surviving `id` column was
  the only one on the correct leaf. Files written by gobi itself were
  unaffected because the writer only emits flat schemas; the bug was
  strictly a reader-of-third-party-files issue.

  Fix walks the pqarrow `SchemaManifest.Fields` tree for each
  requested name and appends every leaf `ColIndex` beneath it in
  declaration order (new `appendLeafColIndices` helper). Selecting a
  nested top-level field by name pulls in its complete child leaf
  set — matches pyarrow / DuckDB / Polars behavior. Selecting a
  nested descendant by dotted path (`"bbox.xmin"`) remains
  unsupported; only top-level names resolve.

  Regression test in
  [parquetio/chunks_test.go](parquetio/parquetio_test.go)
  (`TestReadFile_ColumnProjection_NestedSchema`) writes a
  struct-containing fixture directly via `pqarrow.NewFileWriter` —
  gobi's own writer is flat, so covering this case required reaching
  past it. Verifies both schema and row-value integrity after
  projection past the struct, and that selecting the struct alone
  round-trips all four child leaves.

- **`ReadOptions.Columns` doc clarifies nested-field behavior.**
  Docstring now spells out that struct / list-of-struct / map
  top-level fields pull their full child tree when selected by name,
  and that dotted-path descendants are not a supported selector.

## [v0.3.9]

### Added

- **`Lit(time.Time)` and end-to-end Timestamp comparison support.**
  Prior to this, `gobi.Lit(t)` returned an "unsupported literal type"
  error and Timestamp columns had no expression-layer comparison path
  at all — `Col("ts").Ge(anything)` failed at `promoteForComparison`
  regardless of the RHS type. Fixed in three layers:
  1. `Lit(time.Time)` at [expr_eval.go](expr_eval.go) now stores the
     value as `arrow.Timestamp` (int64 UnixNano) with dtype
     `Timestamp[ns]`, matching the type from_structs.go produces for
     `time.Time` struct fields. `broadcastLiteral` gains a TIMESTAMP
     case using `array.NewTimestampBuilder`.

  2. `promoteForComparison` now allows Timestamp vs Timestamp when
     units match; unit mismatch (e.g. millisecond col vs nanosecond
     Lit) errors with `"Timestamp unit mismatch — cast one side first"`
     rather than silently reinterpreting.

  3. Two new kernels in [series_ops.go](series_ops.go): `cmpScalarTs`
     for Timestamp-col vs Timestamp-lit and `cmpTsTs` for col-vs-col,
     both operating directly on int64 nanosecond values (no float64
     widening — nanoseconds past 2^53 stay exact). Wired via
     `tryScalarTimestampFastPath` in `binOpNode.Eval` and a
     Timestamp/Timestamp branch in `applyBinaryOp`.

  What now works: `Col("ts").{Eq,Ne,Lt,Le,Gt,Ge}(Lit(t))` on
  Timestamp columns, `Col("start").Lt(Col("end"))` on two Timestamp
  columns, `WithColumnExpr("cutoff", Lit(t))` to broadcast a
  Timestamp scalar to every row.

- **Fused-filter path recognizes Timestamp leaves.**
  `parseFusedLeaf` at [filter_fused.go](filter_fused.go) previously
  rejected `*array.Timestamp` outright ("rare filter shape, keep
  fused semantics tight"). Now it accepts Timestamp columns with
  matching-unit Timestamp literals via a new kind=3 leaf. The
  scaffolding (`fusedFilterLeaf.kind = 3`, both `evalRow` and
  `evalRowNoNull` already routing kind=3 through `cmpI64`) was
  already in place — this wire-up completes it.

  Zero-copy int64 view via `tsValuesAsInt64` using `unsafe.Slice` —
  sound because `arrow.Timestamp` is declared `type Timestamp int64`
  at the arrow-go layer (identical size/alignment/layout). The
  F64/I64 leaves get zero-copy views via `Float64Values` /
  `Int64Values`; the Timestamp leaf needs the same treatment to
  keep the fused-vs-general contract on 100M+ row filters where an
  O(n) leaf-setup copy would dominate. First `unsafe` in the root
  package, tightly scoped to one helper with a stated safety
  argument.

  What now fuses: `Col("ts").Ge(Lit(lo)).And(Col("ts").Lt(Lit(hi)))`
  goes through the single fused row-loop with short-circuit AND,
  rather than materializing two Boolean Series and a separate AND.
  Unit-mismatched leaves fall through to the general path (which
  errors clearly at Type()).

## [v0.3.8]

### Performance

- **[compute/](compute/) gains reduction kernels: `SumF64`, `SumI64`,
  `MinF64`, `MaxF64`, `MinI64`, `MaxI64`.** Portable scalar +
  Go 1.27 SIMD (arm64 NEON, amd64 AVX2/AVX-512) paths behind the
  same `//go:build goexperiment.simd` gate as the existing compare
  kernels. Fills a gap arrow-go/compute doesn't cover at all
  (arrow-go has no aggregate/reduction kernels).

  Measured on arm64 (Apple M3 Pro, n=10M, GOEXPERIMENT=simd
  vs default build):

  ```
                  scalar         SIMD           delta
  SumF64          1409 Mrows/s   3005 Mrows/s   2.1×
  MinF64           906 Mrows/s   3726 Mrows/s   4.1×   ← branch-free lane-Min
  MaxF64           977 Mrows/s   3726 Mrows/s   3.8×
  SumI64          3603 Mrows/s   3639 Mrows/s   ~flat  (compiler ILP saturates)
  MinI64          1715 Mrows/s   1813 Mrows/s   ~flat  (scalar in both — no Int64s.Min)
  MaxI64          1728 Mrows/s   1828 Mrows/s   ~flat
  ```

  Float64 Min/Max benefits most because `simd.Float64s.Min` /
  `Float64s.Max` are lane-parallel branch-free operations, versus
  scalar's `if v < m { m = v }` which the compiler can't vectorize.
  Float64 Sum is 2× because scalar `s += v` already extracts some
  ILP via the compiler. Int64 doesn't have `Min` / `Max` methods
  in Go 1.27's `simd` stdlib, so those stay scalar in the SIMD build.

  Wired into `Series.Min` / `Series.Max` / `Series.Sum` null-free
  fast paths ([series_ops.go](series_ops.go) `minMaxF64` + the
  `sumF64Kernel` fallback). Default builds get the identical
  scalar inner loop (no regression); `GOEXPERIMENT=simd` builds
  on arm64/amd64 pick up the SIMD path automatically.

  Also wired into the aligned GroupBy fast path
  ([groupby_aligned.go](groupby_aligned.go) `tryEmitContiguousSIMD`):
  when the input carries `PartitionMetadata` proving per-group row
  contiguity (aligned + sorted + SortEnforced=true) AND an agg is
  Sum/Min/Max/Mean on a null-free single-chunk Float64 or Int64
  column, the group's `vals[start:end]` slice goes directly to
  `compute.SumF64` / `MinF64` / `MaxF64`. Skips the per-group
  `rowsBuf []int` construction + the per-row indexed-access
  Welford loop.

  Pipeline-level impact caveat: on typical GroupBy workloads
  (hundreds-to-thousands of groups, ~100 rows each), the boundary-
  detection cost over 1M+ rows dominates the reduce cost, so
  wall-time savings are within noise. The wire-in delivers real
  savings only when per-group cardinality is large (thousands+
  rows per group) and the reduce is a meaningful fraction of the
  work. The Series.Sum/Min/Max wire-in above is where the
  measurable per-op wins land today (2-4× on null-free Float64
  columns).

  Streaming aggregate integration is NOT covered here — the
  `map[key]*aggGroup` + per-batch bucket → per-group Update path
  walks scattered row indices, not contiguous slices. Adding SIMD
  there would require either sort-then-reduce (O(n log n) sort
  dwarfs the reduce win) or per-batch per-group gather into
  scratch (memory-bandwidth-limited on arm64, no gather
  instruction). Neither is on the roadmap.

- **`Expr.Cast` dispatches through `arrow.compute.CastArray`.**
  Pre-fix, gobi's Cast walked chunks with a per-target builder
  loop (`castToFloat64`, `castToInt64`, `castToFloat32`,
  `castToInt32`, `castToUint64`, `castToUint32` — six ~50-line
  helpers, ~300 lines total). Every element paid a null-check +
  arrow-array typed `Value(i)` accessor + builder `Append`. Scalar.
  Slow.

  arrow-go ships hand-written NEON SIMD (`internal/kernels/
cast_numeric_neon_arm64.s`) and AVX2/SSE4 (`cast_numeric_avx2_
amd64.s`) for numeric casts. Routing gobi's Cast through
  `arrow.compute.CastArray` gets us the SIMD kernel on both
  architectures for free.

  Measured on arm64 (Apple M3 Pro, arrow-go v18.7.0, Go 1.27rc1)
  via `benchmarks/arrow_compute/main.go`:

  ```
                                  before      after       delta
  Cast Float64→Int64, n=10M       38.4 ms     2.83 ms     -13.6×
  Cast Float64→Int64, n=1M         3.54 ms    0.30 ms     -11.8×
  Cast Float64→Int64, n=100K       0.475 ms   0.052 ms    -9.1×
  ```

  gobi's Cast now matches `arrow.compute.CastArray` throughput
  directly (3530 vs 3547 Mrows/s at 10M — the ~0.5% delta is
  gobi's chunked-wrapper overhead). Removed ~300 lines of
  hand-rolled scalar cast loops.

  Contract preserved: same supported target types (Float32/64,
  Int32/64, Uint32/64), same silent-wrap / silent-truncate
  overflow semantics (matches Go's built-in numeric conversion),
  same null propagation. Broader arrow-go cast capabilities
  (String↔Int, Date↔Timestamp, etc.) stay out of gobi's public
  Cast API until each path is deliberately exposed with its own
  semantic contract.

  This is the FIRST place gobi calls into `arrow.compute` — see
  the `compute/` subpackage doc for the arrow-go delta table
  (what to route through arrow-go, what to keep bespoke, why).

- **Streaming aggregate: pooled `[]int` payloads flow as `*[]int`
  through the channel path.** Follow-up to the previous item.
  `sync.Pool.Put([]int)` boxes the 3-word slice header into an
  `any` interface — a per-Put heap allocation. And a naive fix
  (`p := s; pool.Put(&p)`) still allocates because the fresh `&p`
  escapes to the heap. The real fix: change `partitionMsg.rows`
  from `[]int` to `*[]int` so the pool's pointer identity flows
  Get → dispatch → channel → worker → Put unchanged. Threaded
  through the append sites via `*partRows[w] = append(*partRows[w],
row)` and through the worker via a one-time `rows := *msg.rows`
  deref at the top of `workerConsume`.

  Additional measured impact on 1BRC beyond the earlier boxed-slice
  pool: aggregation wall 13.6 s → 12.72 s (−6%). Cumulative across
  this session: 16.6 s → 12.72 s (**−23%**), gobi allocations
  13 GB → 540 MB (**−24× less**).

- **Streaming aggregate: pooled the parallel dispatcher's per-worker
  `[]int` row-index buffers.** Every batch the reader partitions
  rows into `workers` slices and hands each to a worker via
  `partitionMsg.rows`. Pre-fix, each dispatch call allocated
  `workers` fresh `[]int` slices at capacity ~`nRows/workers+8`
  — profiled at **12.75 GB of allocations on 1BRC** (from ~500K
  batches × 11 workers), dominating gobi's total allocation
  footprint.

  Added a `sync.Pool` (`rowsPool`) on the exec. Dispatcher `Get`s
  slices at dispatch time (falling back to `make` on cold cache);
  workers `Put` slices back after `workerConsume` returns; empty-
  partition slices bypass the channel and go straight back. Steady-
  state in-flight pool size caps at `workers × chanBuf` ≈ 44 for
  the default config. `Put`s hand back `s[:0]` so the underlying
  array's capacity is preserved for the next dispatch.

  Measured on the 1BRC fixture (1B rows, Apple M3 Pro, 11
  GOMAXPROCS):

  ```
                          before      after       change
  aggregation wall time   15.5 s      13.6 s      −12%
  gobi allocations        13.06 GB    564 MB      −23×
  peak OS RSS             724 MB      611 MB      −16%
  user CPU time           102 s       88 s        −14%
  ```

  Wall-time win comes from reduced GC pressure — with 23× less
  allocation churn, GC background workers do 14% less work, and
  the CPU freed up serves useful compute. Peak Go heap in-use
  is nearly flat (~553 MB → ~569 MB) because the live working
  set didn't change; only the allocation _rate_ dropped.

  Combined with the `buckets` map elimination (previous entry),
  1BRC agg wall drops from 16.6 s → 13.6 s (−18% overall) with
  peak RSS from 1.06 GB → 611 MB (−42% overall).

- **Streaming aggregate: eliminated per-row `map[*aggGroup][]int`
  bucket lookup.** The old `consumeBatch` / `workerConsume` hot
  path did TWO map lookups per row on high-cardinality groupby
  workloads: the primary key→group lookup (`groups[key]`) plus a
  secondary bucket write (`buckets[g] = append(buckets[g], row)`).
  Profiling 1BRC (1B rows, 413 groups) showed the second lookup
  alone consumed ~10 s of CPU time (9% of the profile) with real
  memory-allocation churn from the ephemeral per-batch map.

  Replaced the buckets map with per-`aggGroup` `batchRows []int`
  scratch + a per-batch `touched []*aggGroup` list. Every row now
  does exactly one map lookup (the primary key→group probe) and
  then appends to the group's own reusable slice — no second
  hash. After the row walk, the loop iterates `touched` once,
  calls `Update` on each accumulator, and resets `touched` + each
  group's `batchRows[:0]` for the next batch. `batchRows`
  capacity is retained across batches so steady-state per-row
  cost is one append into an already-allocated slice.

  Measured on the 1BRC fixture (1B rows, Apple M3 Pro, 11
  GOMAXPROCS):

  ```
                          before      after      change
  aggregation wall time   16.6 s      15.5 s     −7%
  peak Go heap in-use     606 MB      553 MB     −9%
  peak OS RSS             1.06 GB     724 MB     −32%
  ```

  The RSS drop dwarfs the wall-time drop because the buckets map
  was allocation-heavy (fresh per batch, keyed on pointer, values
  were growing slices) — removing it drops the working set
  substantially. Wall-time win is modest because the buckets cost
  was already parallelizing across 11 workers; the ~10 s CPU
  saved is ~0.9 s wall on 11 cores.

  Applies to every LazyFrame aggregation, not just 1BRC. Any
  `GroupBy(...).Agg(...)` streaming path benefits — the win
  scales with (rows × groups-touched-per-batch), so highest on
  high-cardinality groupby workloads.

- **Filter fusion for AND-chained scalar comparisons.** Predicates
  of the shape `Col(a) OP lit AND Col(b) OP lit AND …` now evaluate
  in a single row-loop with short-circuit on the first false, rather
  than materializing one Boolean Series per comparison + one more
  per AND. On a 2M-row bbox filter
  (`lat >= a AND lat <= b AND lon >= c AND lon <= d`), filter cost
  dropped from ~98 ms to ~44 ms (~55% faster) on Apple M3 Pro /
  Go 1.26. Predicates that don't match the fused shape
  (column-vs-column comparisons, string equality, OR branches,
  single leaves) fall through to the general `Expr.Eval` path
  unchanged. Null propagation contract preserved: any leaf null on a
  row surfaces as a null in the mask, which `Frame.Filter` treats as
  false — same behavior as the pre-fusion path.

- **Scalar-comparison fast path covers `Ne` / `Le` / `Ge`.** The
  `binOpNode.Eval` fast path that skips literal-broadcasting for
  `(col OP lit)` previously only fired on `Eq` / `Lt` / `Gt` — the
  other three comparisons fell through to the general path, which
  broadcasts the literal to N rows before comparing (allocates one
  N-element float64 slice per literal). Added `Series.NeScalar` /
  `LeScalar` / `GeScalar` and extended `tryScalarFastPath` to
  dispatch them. Independent of the AND-fusion above — helps every
  filter using those operators, even single-leaf predicates.

- **Group-by fast path (`aggFast`) now covers `AggNUnique` and
  `AggMin` / `AggMax` on Timestamp columns.** Previously the fast
  path bailed to the slow per-row `numericAt` loop whenever any
  aggregation was `NUnique` or when Min/Max targeted a Timestamp
  column — the "one bad agg disables the whole call" pattern.
  `aggView` is now a discriminated union covering count-star,
  numeric, timestamp, and hashable shapes, one per aggregation.
  NUnique dispatches to per-group direct-hash maps
  (`map[string]` / `map[int64]` / `map[float64]`) instead of the
  byte-encoded `keyOfAppend` fallback. Timestamp Min/Max compares
  raw int64 (no lossy float64 cast) and emits back as
  `arrow.Timestamp` preserving the source's TimeUnit + TimeZone.

- **Streaming `nUniqueAcc` type-specializes on first Update.** The
  LazyFrame aggregate executor's per-group NUnique accumulator used
  to run `keyOfAppend` — a chunk walk + type switch + byte encoding
  — for every row. Now it inspects the source column once on first
  non-empty Update and switches to a native `map[string]struct{}` /
  `map[int64]struct{}` / `map[float64]struct{}` path. Falls through
  to the byte-encoded generic path for multi-chunk batches or
  non-primitive types. Bit-equal numerics still collapse identically
  to the pre-fix behavior.

- **Null-check hoisting in the fused filter.** When every leaf's
  source column has `NullN() == 0` at setup (typical for numeric
  columns from parquet reads), the row-loop skips the per-row per-
  leaf `IsNull` calls and the validity-bitmap bookkeeping
  entirely. 8M `IsNull` calls on the 2M-row × 4-leaf bbox filter
  turn into zero. Null-carrying columns transparently fall
  through to the general fused evaluator with validity
  propagation preserved.

- **Combined effect on the h3-agg benchmark:** LazyFrame per-iter
  time on the 2M-row filter+groupby+agg pipeline dropped from
  ~152 ms → ~86 ms (**-43%**), landing gobi_lazy within 0.1 ms of
  pandas (86.01 ms). Filter cost alone: 98 → 40 ms (~-59%).
  Bench methodology: 30 iterations, warmup 3, Apple M3 Pro,
  Go 1.26.

  Final four-way ranking on the h3-agg workload:

  ```
  polars      15.21 ms   (Rust SIMD)
  gobi_lazy   85.90 ms   ← tied with pandas
  pandas      86.01 ms   (compiled C loops)
  gobi_pool  154.64 ms   (hand-written Go worker pool)
  ```

  Note that gobi_lazy also uses ~36% less peak RSS than pandas
  (501 MB vs 792 MB) — same throughput, tighter memory footprint.

### Added

- **`parquetio.Write(f, w, opts)` and `geojsonio.Write(f, w, opts)` /
  `geojsonio.Read(r, opts)` / `geojsonio.ReadChunksFunc(r, opts, fn)`.**
  `io.Writer` / `io.Reader` entry points to complement the existing
  path-based `WriteFile` / `ReadFile` / `ReadFileChunksFunc`. The
  caller owns the stream and is responsible for closing it — enabling
  non-filesystem sinks and sources: object-storage uploads / downloads,
  tar-stream entries, in-memory `bytes.Buffer` round-trips, HTTP
  request/response bodies. `WriteFile` / `ReadFile` are now thin
  wrappers that open the file and delegate.

  `parquetio.Write` wraps the caller's writer in a `writeOnly`
  adapter that hides `io.Closer` from `pqarrow.FileWriter.Close`
  — pqarrow's `Close` calls `Close` on the underlying writer when
  it implements `io.Closer`, which would violate the caller-owns-w
  contract (e.g. a `*gzip.Writer` wrapping a `*os.File`, or a
  caller who intends to append more bytes after the parquet
  payload).

  `geojsonio.Read` / `ReadChunksFunc` default to
  `FormatFeatureCollection` when `opts.Format` is `FormatAuto`
  (path-based readers still sniff `.geojsonl` / `.ndjson`). Set
  `Format: FormatLineDelimited` explicitly to stream line-delimited
  GeoJSON from a reader.

  This brings the write-side API of `parquetio` and `geojsonio` in
  line with `kmlio` (which already had both variants). `csvio`
  has no writer at all today; `gpkgio` needs a seekable file on
  disk (SQLite backend), and `shpio` is a multi-file format —
  neither fits a single `io.Writer` cleanly.

### Shelved

- **Pooled `memory.Allocator` for arrow-go's parquet decode buffers.**
  Prototyped as `parquetio.NewPooledAllocator` — a size-bucketed
  pool implementing arrow-go's `memory.Allocator` interface, opt-in
  via `ReadOptions.Allocator`. Both an unbounded `sync.Pool[[]byte]`
  variant and a bounded `chan *[]byte` variant were measured
  against `-workers=11` on the 1BRC fixture; both **increased**
  peak RSS by 30-50% versus the default `memory.GoAllocator`
  (measured: 659 MB → 950-1046 MB). Alloc-size histogram
  confirmed 100% of arrow-go's requests fell inside the bucketed
  range — the pool was catching allocations, but arrow-go's
  per-batch fresh-output-buffer pattern means the pool retention
  piles up ON TOP of the fresh in-flight allocations rather than
  substituting for them. The earlier "700-900 MB RSS reduction"
  prediction in the Future Work doc was based on a mental model
  that didn't match arrow-go's actual allocation shape.
  Implementation deleted (both `allocator_pool.go` and its test
  file) rather than shipping something that misleads opt-in users
  into worse RSS.

## [v0.3.7]

### Added

- **`AggMin` / `AggMax` on Timestamp columns.** The eager `GroupBy.Agg`
  path, the streaming `LazyFrame.GroupBy(...).Agg(...)` executor, the
  aligned/fast group-by builder, and the `.Over(...)` scalar-agg path
  all now accept Timestamp columns for min/max aggregation. Output
  preserves the source column's arrow.TimestampType — same TimeUnit
  and TimeZone come through, so downstream code doesn't have to
  interpret raw int64 nanoseconds. Nulls skipped; all-null groups
  emit null (parity with the numeric path).

  Under the hood: `minMaxAcc` detects Timestamp on first `Update`
  and switches to an int64 comparison track (no lossy float64 cast).
  A new `timestampAt(s, i)` helper mirrors `numericAt` but for
  Timestamp columns. `newAggregateNode` and both `buildAggBuilders`
  paths declare the output column as the source's TimestampType
  when the aggregation is `AggMin` / `AggMax` on a Timestamp source.

  Before this, `f.Lazy().GroupBy(k).Agg(Aggregation{Column: "dt",
Kind: AggMin})` on a Timestamp column errored with
  `series is not numeric: timestamp[ns, tz=UTC]`. Workaround was
  `WithColumn(UnixNano)` before the GroupBy; that hoop-jump is
  gone. Removing it from benchmarks cut LazyFrame per-
  iter time from ~266 ms to ~152 ms on a 2M-row fixture (Apple M3
  Pro), because the workaround required a full frame-sized cast
  pass.

  `AggSum` / `AggMean` / `AggStd` / `AggVar` on Timestamp still
  error — those have no obviously-correct semantics without a
  Duration return type, and pandas / polars split on the details.

### Fixed

- **Parallel scan executor: race in worker-error path.** In
  `exec_scan_parallel.go`, `e.errs` is buffered at `len(subs)` so
  multiple workers could all successfully send an error, and each
  then called `close(e.done)` — a second-arriving worker panicked
  with `close of closed channel`. Guarded `close(done)` with a
  `sync.Once` (`doneOnce`) shared between the worker error path and
  `Close()`. Also simplified `Close()` since `doneOnce` subsumes
  its check-then-close dance.
- **parquetio: `ErrChunksAborted` wrap dropped the inner sentinel.**
  `ReadFileChunksFunc` / `ReadReaderChunksFunc` wrapped callback
  errors as `fmt.Errorf("%w: %v", ErrChunksAborted, cbErr)` — the
  `%v` verb formatted `cbErr` into a string and severed the wrap
  chain, so `errors.Is(err, cbErr)` returned false. During normal
  parallel-scan teardown (`errScanClosed` returned from the cb after
  `done` fires), the outer scan executor didn't recognize the
  wrapped sentinel and routed it through the "real worker error"
  branch instead of the shutdown branch. Switched to
  `fmt.Errorf("%w: %w", ErrChunksAborted, cbErr)` (Go 1.20+
  multi-`%w`); both sentinel identities now propagate through
  `errors.Is`. The existing `ErrChunksAborted`-in-chain test still
  passes.

## [v0.3.6]

### Added

- **String operations** — 13 row-wise string ops on Arrow String
  columns, at both the Series and Expr layers. Composes with
  LazyFrame.Filter / WithColumn / Select the same way the
  numeric and spatial ops do. All null-propagating.

  Case / trim / length:
  - `StrLower` / `StrUpper` — Unicode-aware case conversion
  - `StrTrim` — strip whitespace both ends (`strings.TrimSpace`)
  - `StrTrimLeft(cutset)` / `StrTrimRight(cutset)` — cutset-based
  - `StrLen` — Unicode codepoint count (not byte length)

  Predicates (Boolean output):
  - `StrContains(substr)` — literal substring match
  - `StrStartsWith(prefix)` / `StrEndsWith(suffix)`
  - `StrRegexMatch(pattern)` — RE2 semantics, pattern compiled once

  Transforms (String output):
  - `StrReplace(old, new)` — literal replace all
  - `StrRegexReplace(pattern, replacement)` — RE2, capture-group
    references (`$1`, `$2`, `${name}`) supported
  - `StrSlice(start, end)` — substring by codepoint index with
    Python-style negative indexing (end=0 → "to end", out-of-range
    clamps)
  - `StrConcat(suffix)` — append a constant suffix to every value

  Example (case-insensitive substring filter):

  ```go
  lf.Filter(gobi.Col("city").StrLower().StrContains("angeles")).Collect()
  ```

  Under the hood: shared `strMapString` / `strMapInt64` /
  `strMapBool` drivers walk each chunk once, apply a Go stdlib
  string function per row, emit a new column. Regex patterns
  compile once, not per row.

- **Datetime operations** — 13 row-wise datetime ops at the Expr
  layer, delegating to Series-level methods (9 extractors already
  existed in `series_time.go`; this release adds the missing
  `Nanosecond` / `DateTruncate` / `DateFormat` at the Series layer
  and lifts all of them to Expr).

  Extractors (Int64 output, timezone-aware):
  - `Year`, `Month`, `Day`, `Hour`, `Minute`, `Second`,
    `Nanosecond`, `Weekday`, `DayOfYear`

  Transforms:
  - `DateTruncate(unit)` — calendar-aware for `year` / `month` /
    `day` (start-of-year at 00:00:00 in the value's timezone) and
    wall-clock aligned for `hour` / `minute` / `second`.
  - `DateFormat(layout)` — Go time layout, empty → RFC3339
  - `AddDuration(d)` / `SubDuration(d)` — Timestamp arithmetic
    preserving the source column's TimeUnit and TimeZone

  Example (rows in Q4 of 2026):

  ```go
  lf.Filter(
      gobi.Col("ts").Year().Eq(gobi.Lit(int64(2026))).
          And(gobi.Col("ts").Month().Ge(gobi.Lit(int64(10)))),
  ).Collect()
  ```

### Changed (post-review)

Six items from two rounds of v0.3.6 code review, addressed before
tagging. First five landed together; the sixth (sub-unit precision
rounding) came from a follow-up round after the type-preservation
fix landed.

- **`AddDuration` / `SubDuration` / `TruncateTo` / `TruncateToCalendar`
  now genuinely preserve the source column's TimeUnit and TimeZone.**
  Previously all four routed through an internal
  `buildTimestampNsSeries` helper that hardcoded
  `{Unit: Nanosecond, TimeZone: ""}` — so a `Timestamp[ms,
"America/New_York"]` source became `Timestamp[ns]` with an empty
  TZ tag, and the plan-declared schema (which claimed preservation)
  disagreed with runtime output. New `buildTimestampSeriesLike`
  helper inherits the source type. Regression coverage: two tests
  build a `Millisecond`-unit source and a `America/New_York`-tagged
  source, run each transform, and assert both the type and the row
  values.

- **Regex patterns on `Expr.StrRegexMatch` / `Expr.StrRegexReplace`
  compile once at Expr-build time**, not per batch at Eval.
  `strOpNode` caches the `*regexp.Regexp` alongside any
  `regexp.Compile` error; the error surfaces at Type() / Eval() —
  matches the deferred-error style of `LitNull` on unsupported
  types. Streaming Filter chains that scan many parquet row groups
  now pay one compile, not N.

- **`Series.StrReplace` renamed parameters** from `(old, new string)`
  to `(find, replacement string)`. Old form was legal Go but shadowed
  the built-in `new` inside the function body — a future intra-
  function `new(T)` call would silently pick up the shadow. Public
  API impact is nil (positional args; identifier names aren't part
  of the signature).

- **Awkward error messages** — `Str%s` and `dt %s` prefixes on
  nil-inner / type-mismatch paths produced strings like
  `"gobi: Strlower on nil inner expression"`. Renamed to
  `"gobi: str.%s"` / `"gobi: dt.%s"` — matches the `strOp.String()`
  / `dtOp.String()` snake-case rendering used everywhere else.

- **Reference to a nonexistent pairwise `Expr.StrConcat(other Expr)`**
  removed from the `Series.StrConcat` docstring. The pairwise
  variant is a v0.3.7 candidate (needs a new binary-op node
  shape since `strOpNode` only carries one inner).

- **Sub-unit precision rescaling in `buildTimestampSeriesLike` now
  uses round-half-away-from-zero, not Go's default truncation
  toward zero.** The type-preservation fix landed with an integer
  `/` division on the ns → source-unit rescale, which quietly
  produces asymmetric error direction across the epoch: a
  post-1970 `AddDuration(500ns)` on a `Timestamp[us]` source rounds
  DOWN (toward zero, magnitude decreases) while the same operation
  on a pre-1970 source rounds UP (also toward zero, but magnitude
  decreases in the negative direction). New `roundedDivTimestamp`
  helper rounds symmetrically. Regression tests: unit tests over
  the ±half / ±just-under-half / ±exact-multiple cases, plus an
  integration test that adds 500ns to a Timestamp[us] value on
  both sides of the epoch and asserts both rounded away from
  zero. Precision loss is still intrinsic to storing sub-unit
  deltas — the fix guarantees the rounding direction is
  consistent regardless of sign.

### Notes

- **General-purpose dataframe posture.** v0.3.6 is the first
  release where gobi's non-geospatial surface is broad enough to
  recommend as a general-purpose Go dataframe library, not just a
  geospatial one. String ops, datetime extractors, and the
  existing LazyFrame optimizer + Parquet / CSV / Postgres I/O
  give a Go team the "read → transform → aggregate → write"
  pipeline they'd otherwise reach for Polars-via-CGo or
  DuckDB-embedded to get.

## [v0.3.5]

### Added

- **Hilbert-curve spatial pre-sort** — the piece that turns v0.3.4's
  row-group bbox pushdown from "works on synthetic clustered files"
  into "works on real-world data." Three layers:
  - `geometry.HilbertIndex(x, y, bounds, order)` — pure-math
    quantized-2D-to-1D space-filling curve index. Order 16 default
    (65,536 × 65,536 grid); iterative quadrant-rotation kernel with
    no lookup tables; ~30 ns/call. Out-of-bounds points clamp to
    the grid edge; empty bounds return 0.
  - `Frame.SortByHilbert(geomCol)` — reorders rows by the Hilbert
    index of each row's geometry centroid. Bounds derived from the
    column's own centroids (self-contained, no caller bbox
    needed). Stable sort, nulls last. Under the hood: two-pass
    O(N) — centroid + bbox computation, then quantize + sort.
  - `parquetio.WriteOptions.HilbertSort` — opt-in flag that runs
    `SortByHilbert` on the primary geometry column before bbox
    covering augmentation and the actual write. Sort runs against
    the pre-augmentation frame so the covering columns are
    computed on the sorted row order.
  - `HilbertSortWithCovering(f, geomCol)` — fused single-pass
    equivalent of `SortByHilbert` followed by
    `WithBboxCoveringColumns`. Parses each row's WKB exactly once
    (vs twice for the two-step form) — the sort's centroid pass
    and the augmentation's bbox pass share a single scan.
    `parquetio.WriteFile` uses this automatically when
    `HilbertSort=true` and `SkipBboxCovering=false` (the common
    combination). Benchmark on a 40k-row 8-vertex-octagon corpus:
    **27.7ms → 23.5ms (1.18× faster), 112MB → 86MB (24% less
    memory), 33% fewer allocs**. Speedup grows with polygon vertex
    count — the sort's f.take gather cost caps the improvement on
    small polygons; on 1000-vertex GSHHS coastlines the WKB parse
    dominates and the fused form wins by a bigger factor.

  Same design principle as the previous release: no assumptions
  about the caller's read pattern in the writer's defaults —
  `HilbertSort` opts in explicitly.

- **Real-world pushdown benchmark**: on a shuffled 40k-polygon
  grid (mirrors the spatial-incoherence shape of a raw
  `shp → parquet` dump), a small AOI query against the same file
  written insertion-order vs. Hilbert-sorted:

  | Read pattern                   |     ns/op |       B/op | allocs/op |
  | ------------------------------ | --------: | ---------: | --------: |
  | Insertion-order, no pushdown   | 2,962,573 | 27,218,131 |     4,297 |
  | Insertion-order, WITH pushdown | 2,958,110 | 27,339,329 |     5,086 |
  | Hilbert-sorted, WITH pushdown  |   632,654 |  2,100,576 |     2,594 |

  Pushdown alone on shuffled data buys ~0% (row-group bboxes are
  too wide to prune anything). Hilbert-sort + pushdown: **4.7×
  faster read, 13× less memory allocated**.

- **GSHHS demo re-benchmarked with sort.** Regenerated
  `experiments/data/GSHHS_i_all.parquet` with `-hilbert=true`
  (the new default in `gshhs_to_geoparquet`). Row-group bboxes went
  from "every group spans ±180°" (pre-v0.3.5) to 9 spatially-
  distinct clusters covering the Americas / North Atlantic / Europe
  / Asia / Antarctica. On a California AOI query: **75.8% of the
  file skipped** (2 of 9 row groups kept), up from ~15% (1 of 9)
  on the insertion-order version.

- **`experiments/gshhs_to_geoparquet` `-hilbert` flag** — defaults
  to `true`. Applies during both single-file conversion and the
  `-merge` step (so the merged file gets globally sorted, not just
  locally sorted per input).

- **`GeomDWithin(other, distance)` — the killer spatial-join
  operator.** Reports whether two geometries are within a given
  planar distance. "Roads within 100m of a coastline", "AOIs within
  5km of a point of interest", "polygons within 50m of a
  track" — all map straight to this call. Three layers:
  - `geometry.WithinDistance(a, b, distance) bool` — pure primitive
    with a bbox-min-distance short-circuit: two shapes whose
    bounding rectangles are already farther apart than `distance`
    return false without walking a single edge.
  - `Series.GeomDWithin(other, distance) (Series, error)` — row-
    wise predicate, null-propagating.
  - `Expr.GeomDWithin(other Expr, distance float64) Expr` — lazy
    composition alongside the seven binary predicates.

  distance is in coordinate units — meters for projected CRSes,
  degrees for lon/lat (project first with `GeomToCRS`). distance=0
  degenerates to `Intersects`; negative or NaN → all-false.

- **DWithin row-group pushdown**. `CanPossiblyMatch` grew a case
  for the new `*geomDWithinNode`: expand the constant's bbox by
  `distance` in all directions, then apply the standard bbox-
  overlap test. Row groups whose bbox is more than `distance`
  from the constant's bbox get pruned before any WKB decode.
  Verified via `TestSpatialPushdown_DWithin_PrunesFarRowGroups`.

- **Two spatial-sort orderings, chosen by access pattern.** Both
  are peers — pick the one that matches how you'll query the file:
  - **`Frame.SortByHilbert(geomCol)` + `SortByHilbertWith(geomCol,
opts)` + `HilbertSortOptions`**. Space-filling-curve ordering
    that preserves 2D locality symmetrically. Best for point
    queries, diagonal AOIs, and multi-file / multi-partition
    sorts that need cross-file locality — pass
    `HilbertSortOptions.Bounds = <union of all partitions'
bounds>` and each partition's Hilbert indices land on the same
    curve, so downstream merges preserve global order.
    `SortByHilbert(geomCol)` is the thin zero-opts wrapper.

  - **`Frame.SortBySTR(geomCol, leafSize)`**. Sort-Tile-Recursive
    partitions rows into ⌈√(N/leafSize)⌉ vertical strips sorted by
    x, then sorts each strip by y — producing rectangular row
    groups. Best for datasets queried predominantly along
    axis-aligned AOIs (latitude bands, admin regions, timeseries
    windows), where STR's rectangular tiles overlap fewer row
    groups than Hilbert's diagonal-crossing curve.

  Both are null-last, stable-within-leaf, and swap into
  `WriteOptions.HilbertSort` interchangeably at the parquet layer
  (though today the writer flag maps only to Hilbert; STR is a
  library-level primitive callers apply before write).

### Fixed

None — v0.3.5 is purely additive.

### Notes

- The v0.3.4 CHANGELOG's description of `ReadOptions.Predicate`
  was accurate but easy to misread: it's a **row-group pruning
  hint**, NOT a row filter. The reader walks each row-group's
  footer stats and skips groups whose bounds prove no match, but
  every surviving group's rows come through untouched. Callers
  wanting only the matching rows still run `Frame.FilterExpr(pred)`
  on the eager path or feed via `LazyFrame.Filter(pred)` on the
  lazy path (which does both — pushdown + row filter — in one
  chain).

## [v0.3.4]

### Added

- **Spatial predicates as `Expr`-form operators** in `expr_geom.go`.
  `GeomIntersects`, `GeomContains`, `GeomWithin`, `GeomDisjoint` now
  exist as fluent methods on `Expr`, so a spatial filter composes into
  the same `LazyFrame.Filter(...)` chain as scalar predicates:

  ```go
  lf.Filter(
      gobi.Col("level").Eq(gobi.Lit(1.0)).
          And(gobi.Col("geometry").GeomIntersects(gobi.Lit(aoi))),
  ).Collect()
  ```

  The right-hand side accepts either a `Lit(geom)` constant (fast
  path — reuses the tested `Series.GeomIntersects` driver, so bbox
  short-circuit and null propagation carry over unchanged) or another
  geometry-column expression (new capability — pair-wise per-row
  `geometry.Test`, not available at the Series level today).

  Under the hood, a new `literalGeomNode` gives geometry literals
  their own expression-tree node — separate from the scalar
  `literalNode` — so a future optimizer can inspect a constant
  geometry's bbox to prune GeoParquet row groups. `Lit(v)` routes any
  value implementing `geometry.Geometry` through `LitGeom` so callers
  don't need a separate constructor for the common shape.

  Null semantics match Polars: any null operand (left null, right
  null, or `Lit(nil)`) yields a null output row rather than false.

  Test corpus: constant-right for all four predicates, column-right
  intersects with null-propagation on both sides, the motivation's
  compound `level == 1 AND intersects(aoi)` filter running end-to-end
  through `LazyFrame.Collect`, `Lit(polygon)` routing to
  `literalGeomNode`, degenerate `LitGeom(nil)` producing all-null
  output, and the `ExprNode` reflection surface (Children / Type /
  String) that tree walkers depend on.

  Full predicate surface exposed in this release (see below).
  `GeomDWithin(other, distance)` — the spatial-join operator — is
  the natural next PR, blocked on a `geometry.MinDistance(a, b)`
  primitive.

- **Three more spatial predicates as `Expr`-form operators** —
  `GeomTouches`, `GeomCrosses`, `GeomOverlaps` — completing the
  four-plus-three surface flagged in the design proposal. Same
  executor path as `GeomIntersects`: constant-right fast path reuses
  the Series driver, column-right runs pair-wise `geometry.Test`,
  nulls propagate from either side.

  `geometry.Predicate` grew three enum values (`PredTouches`,
  `PredCrosses`, `PredOverlaps`) so `geometry.Test(pred, a, b)`
  dispatches to the existing `Touches` / `Crosses` / `Overlaps`
  primitives with no closure-per-op indirection at the executor.

- **GeoParquet 1.1 row-group bbox pushdown**. The design's
  transformative payoff. Writer-side, `gobi.WithBboxCoveringColumns`
  augments every write with per-row bbox columns
  (`<geom>_bbox_xmin` / `_ymin` / `_xmax` / `_ymax`) and declares
  them under `columns[geom].covering.bbox` in the geo metadata —
  standard GeoParquet 1.1 covering-columns spec, so pyogrio /
  geopandas / DuckDB spatial read them idiomatically too. Reader
  side, the existing `CanPossiblyMatch` walker grew a case for
  `*geomPredicateNode`: when the right operand is a `literalGeomNode`,
  look up min/max stats on the four covering columns and skip row
  groups whose bbox is disjoint from the constant's bbox.
  `parquetio.ReadOptions.Predicate` (already `gobi.Expr`) accepts
  spatial predicates now; the `parquetio.ScanFile(path).Filter(pred)`
  lazy shape gets it via the optimizer's `PushPredicateToScan` rule,
  no caller plumbing required.

  **Predicate is a row-group pruning hint, not a row filter.** The
  reader walks each row-group's footer stats and skips groups whose
  bounds prove no match, but every surviving group's rows come
  through untouched. Callers wanting only the matching rows still
  run `Frame.FilterExpr(pred)` on the eager path or feed via
  `LazyFrame.Filter(pred)` on the lazy path (which does both —
  pushdown + row filter — in one chain). Easy trap to fall into
  when `ReadOptions.Predicate` reads like a filter; naming it a
  "hint" would have been more honest.

  New API surface introduced in this feature — see the "Changed
  (post-review)" block below for the round-2 additions that pair
  with the pushdown: `ReadOptions.IncludeCoveringColumns`,
  `WriteOptions.SkipBboxCovering`, `geometry.PredDisjoint`,
  `geometry.PlanarRingArea`. `LitGeom` and the seven `Expr.Geom*`
  builders land under this same v0.3.4 tag from the earlier bullet.

  Predicates supported for pruning: Intersects / Contains / Overlaps
  / Touches / Crosses (all require bbox overlap as a necessary
  condition) plus Within (same necessary condition) plus Disjoint
  (skips when the row group is provably inside the constant).
  Column-right or nested predicates pass through as "possibly
  matches" — never wrongly prune.

  Verified via `parquetio/spatial_pushdown_test.go`: a two-cluster
  corpus written into two row groups; an AOI covering only cluster A
  returns exactly A's rows (cluster B's row group is skipped); an
  AOI covering both returns all rows; covering columns land in the
  output schema; concave (L-shaped) Disjoint literal preserves the
  row group its bbox contains (correctness case for the review-fix
  below); rectangular Disjoint literal prunes cleanly.

### Changed (post-review)

Nine items from two rounds of v0.3.4 code review, addressed before
tagging. First five are the round-1 items (correctness + UX shape);
the next four are round-2 (nits + bugs surfaced during lazy-path
conversion).

- **Disjoint pruning correctness**: the naive rule "row group inside
  lit's bbox → no row is disjoint" is only sound when lit's polygon
  area equals its bbox area (a filled rectangle). For concave / holed
  / country-boundary literals, a row inside lit's bbox but outside
  lit's shape IS genuinely disjoint, and the naive prune would
  silently drop it. Gated on `litIsBboxRectangle` — the common
  AOI-rectangle case still prunes, everything else keeps the row
  group and falls back to per-row filtering. Aligns with gobi's
  hard rule: silent-wrong is worse than doing extra work.

- **`geometry.PredDisjoint` enum value** replaces the previous
  `PredIntersects` + `invert=true` side-channel on
  `geomPredicateNode`. `n.pred` is now the single source of truth
  for which predicate applies. `geometry.Test(pred, a, b)`
  dispatches Disjoint directly as `!Intersects(a, b)`; the executor
  drops its post-invert logic; output-column naming drops its
  invert-flag override. Less state, fewer coupling surfaces.

- **`ReadOptions.IncludeCoveringColumns`** (default false).
  Preserves the `WriteFile(f)` ↔ `ReadFile(path)` round-trip
  contract: the bbox covering columns land in the _file_ (for
  pruning) but stay hidden from the returned frame unless the
  caller opts in. Round-trip tests read back with the same column
  count they wrote. The columns are still used for row-group
  skipping regardless of the flag.

- **`WriteOptions.SkipBboxCovering`** (default false). Opt-out for
  workloads where the writer's extra scan + 32 bytes/row aren't
  worth the read-side benefit — tiny frames, streaming append
  loops, or targets whose consumer doesn't do row-group pruning.

- **`LitGeom` is now a predicate-only marker.** The old
  `literalGeomNode.Eval` path materialized N copies of the WKB blob
  as an Arrow Binary column (Arrow's monotonic-offsets constraint
  gives no cheap "N rows point at one buffer" form). Non-predicate
  positions (Select / WithColumn) now error at Eval with a message
  pointing to the workaround (build the broadcast column outside
  the Expr layer). Mirrors GeoPandas' approach — the constant lives
  as a Python-object scalar and never becomes a column. The
  constant-right predicate fast path detects the marker before Eval
  runs, so the common shape is unaffected.

- **Pushdown idempotency fix** in the parquetio
  `WithPredicatePushdown` callback. The optimizer runs a fixed-point
  loop; the callback was rebuilding a fresh `ScanFile` with the
  predicate AND-ed onto `opts.Predicate` on every pass, producing an
  exponentially-nested `(P AND P AND P …)` chain 30+ deep by the
  iteration cap. Fixed by walking the current `opts.Predicate` tree
  for structural equality (via `Expr.String()`) and returning nil
  (`= "no change"`) when the incoming pred is already applied. Only
  surfaced during the lazy-path conversion of the `gshhs_query`
  demo — the eager `ReadFile(path, {Predicate: p})` path never
  exercised the optimizer.

- **Schema/runtime alignment for hidden covering columns** in
  `parquetio.ReadSchema`. `ReadSchema` returned the full file
  schema (including the 4 bbox covering columns), but
  `frameFromRecord` returned batches with those columns dropped
  when `IncludeCoveringColumns` was false. The scan node's declared
  `Schema()` (from `ReadSchema`) then disagreed with the batches
  actually flowing through the executor, and downstream operators
  walked column indices into the wrong types — the `utf8 vs
float64` concat panic. Fixed by applying the same
  covering-column projection in `ReadSchema` so plan schema and
  runtime frames stay in agreement. Same reachability caveat:
  eager path never triggered this.

- **`geometry.PlanarRingArea`** exported (was internal
  `planarRingArea`). Deduplicated `predicate_stats.go`'s local
  shoelace implementation — the invariant "planar area of a ring"
  now lives in one place. Callers wanting spherical geographic area
  should still use `Polygon.Area(u Unit)`; `PlanarRingArea` is
  planar-only and CRS-agnostic.

- **Doc + test polish** from the round-2 review: refreshed the
  Disjoint-branch docstring in `canMatchGeomPredicate` (it still
  described the pre-fix `invert=true` shape); tightened the concave
  Disjoint test to prove upper-right cluster IDs specifically
  survive (`>= 200 rows` alone would have passed a bug that kept
  both row groups); annotated the empty-bounds branch to cover both
  the nil-literal and empty-Polygon degenerate cases; noted the
  rectangle check's representation-strictness; documented
  `coveringColumnNames`'s deliberate error-swallowing behavior on
  malformed geo metadata.

### Benchmarks

- **`BenchmarkSpatialFilter_*`** in `expr_geom_bench_test.go` —
  synthetic 5000-polygon corpus, three shapes:

  | Pattern                              |   ns/op |    B/op | allocs/op |
  | ------------------------------------ | ------: | ------: | --------: |
  | Compound Expr (v0.3.4, one shot)     | 867,854 | 2.44 MB |    20,175 |
  | Two-phase eager (cached + Series op) | 401,204 | 1.22 MB |    10,086 |
  | Cached scalar + Expr geom filter     | 410,708 | 1.23 MB |    10,159 |

  Takeaway: routing through the Expr executor costs essentially
  nothing (411μs vs 401μs, within 2.5%). The 2× cost of the
  compound one-shot comes entirely from re-scanning the scalar
  predicate each iteration.

- **`BenchmarkSpatialPushdown_ClusteredFile`** in
  `parquetio/spatial_pushdown_bench_test.go` — 10k-polygon two-cluster
  parquet, two row groups, AOI over cluster A only:

  | Read                          |   ns/op |    B/op | allocs/op |
  | ----------------------------- | ------: | ------: | --------: |
  | No predicate (both groups)    | 931,492 | 5.09 MB |     1,170 |
  | With predicate (1 group skip) | 598,045 | 2.49 MB |     1,080 |

  **1.56× faster read, 51% less memory** when pushdown prunes a
  row group. Practical benefit scales with how spatially-clustered
  the row groups are: files sorted by Hilbert / R-tree ordering see
  the full effect; files in insertion order (a raw SHP → parquet
  dump) see modest gains because continent-spanning polygons leak
  their bboxes into every row group. Spatial-sort is a v0.3.5+
  candidate.

## [v0.3.3]

### Added

- **First-class `Ellipse` type** in `geometry/ellipse.go`. Companion
  to Circle (same "lightweight value, deliberately NOT a Geometry —
  OGC has no ellipse encoding" shape). Two constructors, standard
  methods, closed-form Ramanujan circumference:

  ```go
  type Ellipse struct {
      Center   Point
      SemiA    float64 // "first" semi-axis, along +X in local frame
      SemiB    float64 // "second" semi-axis, along +Y in local frame
      Rotation float64 // CCW radians from +X axis
  }

  e := geometry.NewEllipse(center, semiA, semiB, rotation)
  e, err := geometry.EllipseFromFoci(f1, f2, majorAxis)  // classic definition

  e.Contains(p)               // (x'/a)² + (y'/b)² ≤ 1 in local frame
  e.Area()                    // πab (exact)
  e.Circumference()           // Ramanujan II approximation
  e.Bounds()                  // axis-aligned bbox of rotated ellipse
  e.Boundary(n) Polygon       // closed CCW n-gon
  e.BoundaryLine(n) LineString
  ```

  `EllipseFromFoci` validates that `majorAxis >= |f1 - f2|` (returns
  `ErrEllipseFromFoci` otherwise — the two foci must fit inside the
  would-be ellipse) and handles the coincident-foci case as a
  circle. Rotation aligns with the f1→f2 direction; SemiB is
  perpendicular; center is the midpoint of the foci.

  Ramanujan II circumference: `π(a+b)(1 + 3h/(10 + √(4-3h)))` where
  `h = ((a-b)/(a+b))²`. Exact for the circle case (h=0); ~1e-9
  relative on moderate eccentricity (2:1 axis ratio); degrades to
  ~1e-4 at extreme eccentricity. No closed-form solution exists —
  the exact perimeter is an incomplete elliptic integral of the
  second kind.

  Bounds derived from the parametric extremum:
  `x_half = √(a²cos²θ + b²sin²θ)`, `y_half = √(a²sin²θ + b²cos²θ)`.

  Test corpus: axis-aligned Contains at boundary + diagonal
  outside; 90°-rotated Contains verifying axis swap; area /
  circumference agreement vs analytic; bounds for axis-aligned +
  rotated; Boundary output vertex count / closure / on-ellipse
  invariant; EllipseFromFoci for axis-aligned + rotated + coincident
  (circle) + too-small majorAxis + non-positive majorAxis.

- **Series-level Ellipse containment** in
  `series_geom_ellipse.go`: `Series.GeomEllipseContains(e) Series`
  — Boolean per row, matching the shape of GeomCircleContains.
  Points tested directly; non-Point rows tested via their centroid.
  Null rows pass through as null.

- **Two-circle intersection + lens polygon** in
  `geometry/circle_intersect.go`. Analytic — no sweep-line involved,
  no dependency on the Martinez-Rueda machinery — since a two-arc
  intersection has a closed-form solution:

  ```go
  // Zero, one, or two boundary crossing points. One point =
  // externally or internally tangent; zero = disjoint, nested, or
  // concentric.
  pts := geometry.CircleIntersectionPoints(c1, c2)

  // The overlap region as a Polygon, sampled arcSegments per arc.
  // ~2·arcSegments vertices, wound CCW, CRS inherited from c1.
  lens := geometry.LensPolygon(c1, c2, arcSegments)
  ```

  Intersection points computed from the standard chord-midpoint
  construction: project c2's center onto the line from c1's center,
  the chord's perpendicular half-length falls out of Pythagoras.
  Tangent cases clip `h² < 0` to zero to survive float64 noise near
  the tangent — otherwise a ULP of round-off would return zero
  points instead of one.

  Lens sampling: sample each arc between the two intersection
  points, picking the arc direction that passes _through_ the other
  circle's center (that's the arc bounding the overlap region).
  Direction picking normalizes the CCW sweep between endpoints into
  `[0, 2π)`; if the "through" angle lies in that CCW range, sweep
  CCW, otherwise sweep CW. Endpoints are forced bit-exact
  post-sample so downstream Clip / topology code sees coincident
  vertices as coincident. Ring is post-checked and reversed if the
  reconstruction happened to come out CW — cheap and preserves area.

  Special cases handled directly (never reach the arc sampler):
  disjoint → empty Polygon; nested → smaller circle's Boundary;
  tangent → empty Polygon (zero-area lens indistinguishable from
  empty for consumers).

  Test corpus: overlap (two points at expected coords), disjoint,
  nested (both argument orders), external + internal tangent
  (single-point return), concentric (nil), CRS propagation, lens
  area against the analytic formula
  `r₁²·acos(...) + r₂²·acos(...) − ½·√((-d+r₁+r₂)(d+r₁-r₂)(d-r₁+r₂)(d+r₁+r₂))`
  for equal + unequal radii within 1e-3 rel err at 128–256
  segments/arc, disjoint + tangent → empty polygon, nested → smaller
  circle boundary (order-independent), CCW winding invariant (both
  argument orders), closed ring, vertex count = ~2·arcSegments,
  default-segments fallback.

## [v0.3.2]

### Added

- **Great-circle sampling + densification** in
  `geometry/geodesic.go`. Complements existing Haversine (distance
  only) and pairs with Simplify / the antimeridian-split path —
  polylines can now be densified along their geodesic before
  splitting at ±180°, avoiding the "New York → Tokyo drawn as a
  straight cartesian line through the middle of the Pacific"
  failure mode:

  ```go
  // n points along the great-circle arc from a to b, inclusive
  // of both endpoints. Requires geographic CRS on both sides.
  samples, err := geometry.SampleGeodesic(a, b, n)

  // Replace each segment of a LineString with its geodesic
  // densification at ≤ stepMeters spacing (uses mean Earth radius).
  dense, err := geometry.DensifyGeodesic(line, stepMeters)
  ```

  Implementation: standard spherical linear interpolation (slerp)
  on unit-sphere vectors — ~30 lines of math, no ellipsoidal
  corrections (matches the sphere assumption used by Haversine).
  Antipodal inputs return `ErrAntipodalPoints` (great circle
  isn't unique through antipodes); coincident inputs return the
  point replicated; projected-CRS inputs return
  `ErrGeodesicRequiresGeographic`. Endpoints are preserved
  bit-exact via a post-slerp overwrite (float64 lat/lon
  reconstruction can drift by a ULP otherwise).

  Test corpus covers endpoint preservation, midpoint correctness
  on an equatorial arc, the "NYC↔Tokyo great-circle midpoint sits
  in the Arctic" case, arc-length agreement with Haversine within
  1e-4, coincident + antipodal + projected-CRS + n<2 error paths,
  and the multi-segment "no duplicated joints" invariant for
  DensifyGeodesic.

- **Series wrapper** in `series_geom_geodesic.go`:
  `Series.GeomDensifyGeodesic(stepMeters)` — row-wise geodesic
  densification over a LineString column. Non-LineString rows pass
  through unchanged (Point / MultiPoint / Polygon don't have
  "segments" in the geodesic sense — callers wanting polygon-ring
  densification can extract rings, densify each as a LineString,
  and rebuild). Null rows stay null; projected-CRS Series return
  `ErrGeodesicRequiresGeographic` up front rather than after
  per-row parse.

## [v0.3.1]

### Added

- **First-class `Circle` type + least-squares fit** in
  `geometry/circle.go`. Circle is a lightweight utility value (not
  a Geometry — OGC SFA has no encoding for circles, so forcing it
  into the Geometry interface would break every io format):

  ```go
  type Circle struct {
      Center Point
      Radius float64  // in Center's CRS linear unit
  }

  c, residuals, err := geometry.FitCircle(points, geometry.CircleFitOptions{})
  c.Contains(p)           // bool
  c.Distance(p)           // signed: negative inside, positive outside
  c.Area()                // πr²
  c.Circumference()       // 2πr
  c.Boundary(64)          // closed Polygon (65 vertices, CCW)
  c.BoundaryLine(64)      // open LineString (64 vertices)
  ```

  Two fit methods, selected via `CircleFitOptions.Method`:
  - **Taubin (default)** — Chernov's algebraic fit with a Newton
    step on the characteristic cubic. Unbiased when the point cloud
    covers only a partial arc of the true circle (the common
    real-world case: sensor sweeps, orbit tracks, anchorage
    circles). Preferred.
  - **Kasa** — plain algebraic. Faster (no root-find), but biased
    toward smaller radii on partial-arc inputs. Use when speed
    dominates and inputs span most of the circumference.

  Test corpus: perfect circle (both methods bit-exact), noisy 90°
  arc (Taubin beats Kasa on radius error — this is why Taubin is
  the default), collinear degenerate returns `ErrCircleFit`, <3
  points errors, CRS propagates from input.

- **Series-level Circle ops** in `series_geom_circle.go`:
  - `Series.GeomCircleContains(c) Series` — Boolean per row. Points
    tested directly; non-Point rows tested via their centroid. Null
    rows pass through as null.
  - `Series.GeomDistanceToCircle(c, unit) Series` — Float64 per
    row, signed distance to boundary (negative inside).
  - `Series.GeomFitCircle(opts) Circle` — aggregate fit across
    every non-null row's representative point.

  All follow the established `series_geom_*.go` Arrow-refcount
  discipline.

## [v0.3.0]

### Added

- **Polygon boolean ops** in `geometry/`:
  - `Clip(subject, mask)` (intersection),
  - `Union(a, b)`,
  - `Difference(a, b)`,
  - `SymDifference(a, b)`,
  - `Boolean(a, b, op, opts ClipOptions)` (shared entry point),
  - `Dissolve(geoms []Geometry)` — collection reducer using
    spatially-sorted divide-and-conquer merge (like shapely's
    `unary_union`).

  Implementation is a from-scratch Martinez-Rueda sweepline (event
  queue + status structure + subdivision + inOut classification +
  contour reconnection with hole nesting via PIP + area sort). Pure
  Go — no cgo, no GEOS, no libproj. Events pooled via `sync.Pool`
  so the M-cell hot loop drops per-call allocations.

  A **Sutherland-Hodgman fast path** dispatches automatically when
  both operands are single-ring convex Polygons and the op is
  intersection (`BenchmarkClip_ConvexFastPath` runs at 998 ns/op /
  7 allocs vs the general sweep's 4258 ns/op / 33 allocs).

  Accepted inputs: `Polygon`, `MultiPolygon`. Requires a projected
  CRS on both sides (`ErrGeographicCRS` on geographic input).
  Configurable relative tolerance via `ClipOptions.Tolerance`;
  default (`1e-10`) is chosen for coastal-scale UTM coordinates.

- **Series-level polygon boolean ops** in `series_geom_clip.go`:
  `Series.GeomClip(mask)`, `Series.GeomUnion(other)`,
  `Series.GeomDifference(other)`, `Series.GeomSymDifference(other)`,
  `Series.GeomDissolve()`, `Series.GeomEstimateUTMCRS()` (aggregate
  UTM zone lookup — matches geopandas's `GeoDataFrame.estimate_utm_crs`),
  and `Series.GeomToCRS(target)` (row-wise reprojection).

- **Series batch spatial predicates**: `Series.GeomIntersects`,
  `.GeomContains`, `.GeomWithin`, `.GeomDisjoint`, `.GeomTouches`,
  `.GeomOverlaps`, `.GeomCrosses` — all return a Boolean Series,
  nulls pass through. Match geopandas's `GeoSeries.<predicate>`
  semantics.

- **Series row-wise transforms**: `Series.GeomBuffer(distance, opts)`,
  `Series.GeomSimplify(tolerance)`, `Series.GeomConvexHull()`,
  `Series.GeomEnvelope()`. All produce a new geometry Series with the
  input's CRS metadata.

- **Series row-wise metric**: `Series.GeomDistance(other, unit)` —
  min Euclidean distance from each row's geometry to `other`, in the
  requested unit.

- **Series introspection**: `Series.GeomIsEmpty()`,
  `Series.GeomIsValid()` (Boolean), `Series.GeomType()` (String).
  Validity checks include: line ≥ 2 points with no consecutive
  duplicates, polygon rings ≥ 3 unique vertices with no self-
  intersection (subset of OGC's full rules; sufficient for
  "safe-to-feed-to-Boolean/Buffer" filtering).

- **Antimeridian handling** for geographic-CRS inputs:
  - `geometry.CrossesAntimeridian(g)` — detects |Δlon| > 180° on
    any adjacent-vertex pair.
  - `geometry.AntimeridianCrossings(g)` — returns (±180, lat)
    crossing points.
  - `geometry.SplitAtAntimeridian(g)` — splits crossing
    LineString/Polygon/Multi geometries at ±180° via linear-lon
    interpolation.
  - `Series.GeomCrossesAntimeridian()` and
    `Series.GeomSplitAtAntimeridian()` — Series wrappers.
  - **`EstimateUTMCRS` now returns `ErrAntimeridianCrossing`** on
    crossing input instead of silently picking the wrong zone
    (previously a Fiji-shaped `[178, -178]` bounds landed on UTM
    31N over Africa).

- **Square-style Buffer**: new `BufferOptions.Style` field:
  - `BufferRound` (default, existing behavior) — semicircle caps
    - rounded joins.
  - `BufferSquare` — Point emits an axis-aligned square of
    half-width = distance; LineString gets flat/extended caps +
    mitre joins; Polygon gets mitre corners. Matches shapely's
    `cap_style=square` + `join_style=mitre`. Faster and produces
    fewer vertices — a 1024-segment round buffer emits 1025
    vertices; the square variant emits 5.

- **Per-io struct-tag namespaces on FromStructs / ToStructs.** New
  `StructOption` type with `StructTagFormat(format)` picks the
  primary tag namespace for a call. Resolution fallback:
  format-tag → `gobi:` → `csv:` (legacy) → field name. A tag value
  of `"-"` in any consulted namespace skips the field entirely.
  Exported helper `gobi.ResolveFieldName(sf, format)` for io
  packages that build their own struct convenience wrappers.
  Backward compatible: existing callers with only `csv:"..."` tags
  see identical output.

- **Struct-direct read/write wrappers across every io package.**
  Each package exposes typed convenience methods that route
  through `gobi.FromStructs` / `gobi.ToStructs` with the
  package-specific tag namespace:

  | Package   | Namespace  | Read                                          | Write                  |
  | --------- | ---------- | --------------------------------------------- | ---------------------- |
  | parquetio | `parquet:` | `ReadStructs[T]`                              | `WriteStructs[T]`      |
  | csvio     | `csv:`     | `ReadStructs[T]` / `ReadStructsReader[T]`     | — (read-only pkg)      |
  | geojsonio | `geojson:` | `ReadStructs[T]`                              | `WriteStructs[T]`      |
  | gpkgio    | `gpkg:`    | `ReadStructs[T]`                              | `WriteStructs[T]`      |
  | shpio     | `shp:`     | `ReadStructs[T]`                              | `WriteStructs[T]`      |
  | kmlio     | `kml:`     | `ReadStructs[T]`                              | `WriteStructs[T]`      |
  | pgio      | `pgio:`    | `ReadStructsQuery[T]` / `ReadStructsTable[T]` | `WriteStructsTable[T]` |

  Each wrapper is ~10 lines of glue calling
  `gobi.StructTagFormat("<namespace>")` so the namespaced tag wins
  over `gobi:` / `csv:` / field name. Same struct can carry
  different names per format (shp's 10-char DBF alias,
  `parquet:"-"` to omit from parquet only, etc.). Round-trip tests
  in each package's `structs_test.go`. pgio's is guarded by the
  existing `integration` build tag.

### Changed

- `geometry/buffer.go` no longer names polygon Union/Clipping as
  out-of-scope — the sweep engine shipped in this release.
  Negative buffers and self-intersecting positive buffers on
  concave inputs remain unaddressed and will be handled in a
  follow-up that composes `Union` over the offset outputs.

### Fixed

- **Slow-path Clip mis-classified coincident edges when subject
  and clipping-in-MultiPolygon-wrap represented the same polygon.**
  The general Martinez-Rueda path chose sameTransition vs
  differentTransition by comparing the two coincident partners'
  `inOut` values — but `inOut` is derived from sweep-line state at
  insertion time, and the two partners are inserted against
  different predecessors. On identical CCW octagons, five of eight
  edges survived; the result was a half-octagon with area 141
  instead of 283. Fix: added `polyForward` (a stable per-event
  flag set at enqueue time, recording whether the LEFT sweep event
  corresponds to the ring-order start of that edge) and switched
  `handleOverlap`'s different-role branch to compare polyForward
  instead of inOut. Regressions in
  `geometry/clip_multipoly_dup_test.go`.

- **Hole/exterior misclassification on Dissolve outputs with many
  overlapping intermediate regions.** The contour reconnection used
  to derive each ring's `isHole` flag from a `prevInRes` chain —
  which tracks _sweep-line adjacency_, not geometric enclosure. On
  a Dissolve intermediate with densely-nested overlapping regions
  the chain misclassified rings, producing outputs that either
  dropped area or double-counted it. The bundled bench showed a
  13% area disagreement vs geopandas at N=500 heavily-overlapping
  polygons, with an inverse sign flip at intermediate N counts
  (61% under-report at N=250, 14% over-report at N=500).

  Fix: replaced the `prevInRes`-chain classifier with
  `classifyHolesByContainment`, which sorts rings by absolute
  planar area descending and PIP-tests each ring's first vertex
  against every strictly-larger candidate. All prefix sizes now
  match geopandas to at least 8 significant figures. See
  `benchmarks/gobi/dissolve_bisect.go` for the diagnostic that
  found this.

- **GeoParquet PROJJSON emission** now embeds canonical PROJJSON
  extracted from pyproj for every supported projected CRS
  (EPSG:3857 + WGS 84 / UTM zones 32601–32660 and 32701–32760).
  The previous minimal blob was rejected by pyproj with "Missing
  base_crs", so `geopandas.read_parquet` on gobi-written
  projected-CRS files failed. Data lives in
  `geometry/projjson_data.json` and is bundled at compile time via
  `//go:embed`. Verified end-to-end: gobi writes EPSG:32611 →
  geopandas reads it → CRS round-trips as `WGS 84 / UTM zone 11N`.

### Correctness (validation)

**Bit-exact parity with geopandas** on the bundled two-way bench.
Every op — Clip, Union, Difference, Dissolve, Reproject — reports
0.0000% relative area spread against geopandas at least 8
significant figures. Signature parity on EstimateUTMCRS (returned
EPSG) matches exactly.

**polyclip-go known-bugs regression tests.** polyclip-go's README
calls out two open issues; both are permanent regression tests in
`geometry/clip_polyclip_regressions_test.go` using the exact
inputs from the upstream issues. Both cases: gobi produces the
correct answer where polyclip-go is documented to fail.

- polyclip-go issue #3 (Union of four touching rectangles):
  polyclip returns area 3, gobi returns 4 (correct).
- polyclip-go issue #8 (Intersection of a 227-point inner polygon
  fully inside a 27-point outer, in WGS84 coordinates around LA):
  polyclip returns empty, gobi returns the inner polygon.

### Performance (500 heavily-overlapping polygons, Apple M3 Pro)

Bundled bench pipeline: `EstimateUTMCRS → ToCRS → boolean ops` on
500 WGS84 subject polygons clustered around Los Angeles.

**Where gobi wins:**

- **EstimateUTMCRS: ~83× faster than geopandas** (0.38 ms vs 31.8
  ms). gobi's implementation is direct arithmetic on bounds + a
  WGS84 → zone lookup; pyproj routes through the general PROJ4
  pipeline.
- **Reproject (WGS84 → UTM 11N): ~10× faster than geopandas**
  (2.2 ms vs 21.0 ms). gobi uses ellipsoidal Redfearn formulas
  inline; pyproj/PROJ4 handles the fully general case and pays
  for it. Output areas match to 8 significant figures.
- **Dissolve** (after the divide-and-conquer merge switch): ~45 ms
  for 500 heavily-overlapping polygons (505 MiB allocations, 114
  GCs) — down from an earlier linear-fold implementation at 1130
  ms / 13.7 GiB / 2740 GCs (**26× faster, 27× less allocation**).
  Within ~1.3× of shapely on this op instead of 38× away.
- **Single-shot Clip / Difference / Union wall time is
  competitive with geopandas** — gobi is 1.02× slower on Clip,
  1.23× faster on Difference, 1.44× faster on Union at the
  benchmark's 32-vertex-per-polygon size.

**Bench harness**: `benchmarks/gobi/gobi_clip_bench.go` +
`benchmarks/python/geopandas_clip_bench.py` consume the same
`clip_subject.parquet` + `clip_mask.parquet` fixtures.
`benchmarks/python/compare_clip_parity.py` runs the automated
two-way diff (exits non-zero on >2% area disagreement).
Gobi-side benchmarks include pprof CPU + heap profiles plus
periodic MemStats snapshots so allocation trends are visible
without a profiler.

### Known limitations

- **Antimeridian split**: holes that themselves cross the
  antimeridian are dropped rather than split. Ring crossings > 2
  collapse to a single ring per side rather than potentially
  disjoint rings.
- **Numeric epsilon**: default `1e-10` relative tolerance suits
  UTM-scale (~1e6 m). At larger magnitudes (geocentric coordinates
  or exotic projections) callers should supply an explicit
  `ClipOptions.Tolerance`.
- **Constant-factor sweep tuning** (event-queue heap-vs-slice
  choice, status-structure allocation reuse, sorted-slice `insert`
  copy loop) is on the follow-up list but not urgent given the
  overall performance parity.

## [v0.2.22]

### Fixed

- **`frameToBatch` double-Retained every column, systemically.**
  The exec.go bridge between `*Frame` and `arrow.RecordBatch` called
  `arrs[i].Retain()` on top of `array.NewRecordBatch`'s internal
  Retain — the comment claimed "NewRecord's contract requires a live
  ref" but arrow-go's `NewRecordBatch` already Retains each column
  itself (verified against v18.4.1 through v18.7.0). Result: every
  batch produced by frameToBatch leaked exactly one refcount per
  column. Because frameToBatch is on every hot path in the streaming
  executor (filter, project, withColumn, drop, rename, explode,
  streaming/sort-merge join, materialize wall, fused streaming, scan
  file, scan Frame) this compounded across every batch of every
  Collect. Present since v0.2.9 when the streaming executor landed.
  Fix: rely solely on NewRecordBatch's Retain. Refcount-balance test
  proves the invariant: `TestFrameToBatch_RefcountBalanced`.

- **Streaming exec ops orphaned every intermediate Frame.** Every
  op that ran `batchToFrame(batch)` → compute → `frameToBatch(out)`
  dropped both the input Frame and the output Frame on the floor
  without Release. In isolation each Frame's ref chain was only kept
  alive by Go GC (GoAllocator's `Free` is a no-op), but for
  streaming pipelines that produce many batches through fresh
  arrays (FilterExpr's Take, executeSelect's per-batch column
  construction) this pinned every batch's arrays until process
  exit. Fix: every op releases the intermediate `frame` after the
  compute, the derived Frame after the frameToBatch conversion, and
  the fused-streaming path releases the running Frame between
  ApplyToFrame links. Rename's identity short-circuit is handled
  via pointer equality to avoid a double-Release. New tests:
  `TestScanFrameExec_ReleasesSliceFrames`,
  `TestFilterExec_ReleasesIntermediateFrames`,
  `TestProjectExec_ReleasesIntermediateFrames`,
  `TestWithColumnExec_ReleasesIntermediateFrames`,
  `TestLazy_FilterSelect_RefcountBalanced`.

- **`streamingJoinExec.Close` and `sortMergeJoinExec.Close` leaked
  the materialized build side.** Both ops call `Execute` on the
  right subtree once and stash the resulting Frame for the plan's
  lifetime, but Close never Released it. Every completed join
  pinned one full right-side (or both sides, for sort-merge) Frame
  for the entire Collect. Fix: Close now Releases the materialized
  Frames and nils the fields. Idempotent — safe against double-close.

- **`athenaio.readBucketFiles` pinned every source Frame forever.**
  The `frames` slice accumulated one `*gobi.Frame` per bucket file
  and returned without Releasing any of them. For a 10-bucket
  UnloadAndRead at ~800 MB per bucket, that's ~8 GB of arrow buffers
  pinned per call. The concat path also missed a `chunked.Release()`
  after `arrow.NewColumn(field, chunked)` — the same NewColumn/
  Release dance the v0.2.19 audit had closed at ~35 other sites.
  Fix: extracted the concat portion into `concatFramesSingleChunk`
  which consumes its input frames (Releases them via `defer`) and
  Releases the intermediate chunked. Error paths in the openBucket
  loop also Release previously-loaded frames. New tests:
  `TestConcatFramesSingleChunk_ReleasesInputs` and its error-path
  counterpart guard both the happy path and the schema-mismatch
  path against future regressions.

- **`scanFileExec` had an unnecessary `f.Retain()`/`f.Release()`
  dance around frameToBatch.** With frameToBatch's over-Retain fix,
  `array.NewRecordBatch`'s internal Retain already gives the batch
  an independent ref on each column, so the callback's Frame can
  Release freely after the callback returns without invalidating
  the batch. The dance was harmless but obscured the ownership
  model. Removed; comment updated to point at the frameToBatch
  docstring.

### Added

- **`gobi/exec_refcount_test.go`** — CheckedAllocator-backed tests
  that catch refcount imbalance in the streaming executor. Runs
  each op (filter, project, withColumn) plus the full
  `Filter → Select → Collect` lazy pipeline under a checked pool
  and asserts `pool.AssertSize(t, 0)` — any leaked buffer surfaces
  with a stack trace pointing at the site that failed to Release.
  Would have caught the double-Retain the day it was written.

- **`contrib/athenaio/unload_refcount_test.go`** — same pattern for
  the concat portion of readBucketFiles. Two tests: happy path and
  error path (schema mismatch), both under CheckedAllocator.

## [v0.2.21]

### Changed

- **Bumped `github.com/apache/arrow-go/v18` from v18.6.0 to v18.7.0.**
  All tests pass unchanged. Free wins delivered by the upgrade
  (no gobi code change required):
  - `pqarrow.ReadRowGroups` now caps `batchSize` to
    `NextPowerOf2(nrows)`, so small row groups no longer allocate
    buffers sized for the default `Props.BatchSize` — relevant for
    the 50-row-group GeoParquet experiment.
  - `columnChunkReader.Close()` nils `curPage`/`rdr` fields before
    Release, closing a double-release window on error paths.
  - `Data.SetDictionary` releases the old dictionary before
    installing the new one — was leaking on re-set.
  - Comparison kernel bounds fix: arrays smaller than 8 elements
    no longer read past their end.
  - ByteArray statistics min/max are now copied instead of
    aliased, closing a use-after-free.
  - `RecordReader.Read`'s batch is capped to actual row count.
  - `ReserveData(0)` no-alloc — cheap hot-path win.
  - zstd writes get `WithAllLitEntropyCompression(true)` — tighter
    output on all-literal blocks.
  - Parquet writer's magic-header path now returns errors instead
    of panicking (via `NewParquetWriterWithError`, used internally
    by `pqarrow.NewFileWriter`).

  Transitive bumps that came along: `thrift 0.22 → 0.24`,
  `grpc 1.80 → 1.82`, `golang.org/x/net 0.52 → 0.55`,
  `klauspost/compress 1.18.5 → 1.19`, `modernc.org/sqlite
1.49.1 → 1.53.0` (carrying `modernc.org/libc 1.72 → 1.73.4`).
  None break API.

### Performance

- **`parquetio` now sets `PreAllocBinaryData: true` on
  `pqarrow.ArrowReadProperties`.** New in arrow-go v18.7.0. The
  reader pre-sizes each row group's BinaryBuilder data buffer
  from the column chunk's `TotalUncompressedSize` and `NumRows`
  metadata, eliminating the O(log n) realloc-and-copy cycles that
  dominated WKB geometry column reads. Zero downside for narrow
  columns — the metadata is already fetched during footer parsing.

- **`parquetio` now sets `PageStreamingEnabled: true` on the
  `parquet.ReaderProperties` passed to `file.NewParquetReader`.**
  Also new in v18.7.0. Eligible pages (PLAIN-encoded V1/V2 data
  pages larger than 1 MiB, using UNCOMPRESSED/GZIP/BROTLI/ZSTD)
  are decoded incrementally into a `min(1 MiB, page-size)` rolling
  buffer instead of materializing the whole uncompressed page.
  Pages ≤1 MiB continue on the old whole-page path (streaming
  would only add overhead). Peak memory drops on files with wide
  row groups; decoded values are identical.

## [v0.2.20]

### Fixed

- **`parquetio.ReadFile` and `parquetio.ReadReader` leaked the
  `arrow.Table` from `pqarrow.FileReader.ReadRowGroups`.**
  `frameFromTable` copied Column values into the returned Frame
  without incrementing the underlying `*Chunked` refcount, and
  neither caller ever called `table.Release()` — so the Table's
  refs stayed at 1 indefinitely (arrays never freed) while the
  Frame borrowed the same pointers. On multi-GB parquet reads at
  high call frequency (per-bucket athenaio flows, snap-to-graph
  reads) the pinned arrow buffers accumulated per call.

  Fix: `frameFromTable` now
  Retains each column's Chunked so the Frame owns its own ref,
  and both callers `defer table.Release()` immediately after the
  `ReadRowGroups` call succeeds. Net refcount balance:
  Table.Release drops Table's ownership; Frame retains via the
  explicit `c.Data().Retain()`; Frame.Release eventually decrements
  to zero.

  `ReadFileChunksFunc` and `ReadReaderChunksFunc` are unaffected —
  they route through `frameFromRecord`, which already uses
  `arrow.NewColumnFromArr` (Retains per array internally), and the
  record reader is `defer rr.Release()`'d.

- **`gobi.NewFrameFromTable` had the same shape leak as
  `frameFromTable`.** Copied Column values into the returned Frame
  without Retaining, so callers who Released the source Table
  triggered use-after-free on the Frame's buffers, and callers who
  didn't leaked the Table's refs. Fix: `NewFrameFromTable` now
  Retains each column's Chunked; callers manage the source Table
  independently, as arrow's ownership contract expects.

- **`parquetio.WriteFile` leaked the transient `arrow.Table` from
  `frame.Table()`.** `frame.Table()` produces a Table with each
  column Retained (arrow.NewTable's internal Retain); the previous
  code passed this to `writer.WriteTable(...)` and never Released
  it, so every parquet write pinned one extra ref on every column
  of the source Frame — effectively doubling the source Frame's
  memory footprint until Frame collection ran. Same bug in
  `experiments/gpkg_to_geoparquet/main.go`. Fix: capture the Table
  in a variable, `Release()` on both success and error paths.

- **`Frame.Table()` doc comment was actively wrong.** Claimed
  "releasing one releases the other" — the reality is the two are
  independent ref-holders (NewTable Retains, so Frame and Table
  each Release once). Corrected the docstring so callers stop
  building on the false invariant.

## [v0.2.19]

### Added

- **`gobi.SeriesFromArray(field arrow.Field, arr arrow.Array) Series`** —
  public helper for wrapping a freshly-built arrow.Array in a Series
  with a caller-supplied field. Handles the full ref-count dance
  (Chunked construction + retain balancing + Column construction +
  release of intermediates) so downstream code doesn't have to
  hand-roll the ceremony. Motivating shape: sibling packages
  building custom column types (geometry, hash, ML feature) that
  previously wrote:

      chunked := arrow.NewChunked(arr.DataType(), []arrow.Array{arr})
      col := arrow.NewColumn(field, chunked)
      arr.Release()
      chunked.Release()
      return gobi.NewSeries(col)

  Collapse to:

      return gobi.SeriesFromArray(field, arr)

  Same ref-count semantics either way. Callers transfer ownership
  of arr into the function (do NOT `arr.Release()` afterward);
  returned Series owns the underlying buffers via its Column
  reference.

  Internal helpers `arrayToSeries`, `newSeriesFromArray`, and
  `buildSeries` now delegate to this one canonical implementation
  — every ref-count bug fix lives in exactly one place.

## [v0.2.18]

### Fixed

- **Arrow reference-count hygiene audit.** Systematic sweep of every
  `arrow.NewChunked` / `arrow.NewColumn` construction site in gobi
  core + IO codecs (csvio, geojsonio, shpio, kmlio) added the missing
  `chunked.Release()` calls that pair with `NewColumn`'s internal
  Retain. Same story for the intermediate `arr` from `builder.NewArray()`
  when the caller was passing it into `NewChunked` — now Released
  after NewChunked's own Retain runs.

  Under gobi's default `memory.GoAllocator` these were latent
  refcount leaks masked by Go's GC — no observable memory-growth
  regression. Under a CGo-backed allocator (which nothing in the
  codebase uses today but a downstream might), every fix here
  converts an actual per-call byte leak into a clean drop. Ships as
  hygiene regardless: refcount balance is the honest contract the
  Arrow model asks for, and future allocator swaps stop being
  hazardous.

  Fix pattern (applied ~15 sites):

      // Before
      chunked := arrow.NewChunked(arr.DataType(), []arrow.Array{arr})
      col := arrow.NewColumn(field, chunked)
      // (chunked leaks its constructor ref)

      // After
      chunked := arrow.NewChunked(arr.DataType(), []arrow.Array{arr})
      col := arrow.NewColumn(field, chunked)
      chunked.Release()

  Shared helpers (`arrayToSeries`, `newSeriesFromArray`,
  `buildSeries`) now do both the transferred-array Release and the
  intermediate-chunked Release inline, so every caller through
  those paths inherits the fix without local changes. Direct
  `NewChunked` sites in `groupby.go`, `groupby_aligned.go`,
  `groupby_fast.go`, `join.go`, `sjoin.go`, `frame_ops.go`,
  `exec.go`, `explode.go`, `points.go`, `series_shift.go`,
  `series_geom.go`, `resample.go`, `setops.go`, `unique.go`,
  `lazy.go`, `pivot.go`, `csvio/csvio.go`, `shpio/shp.go`,
  `kmlio/kmlio.go`, `geojsonio/frame.go` all updated in place.

## [v0.2.17]

### Added

- **`(*geometry.RTree).NearestOne(x, y float64) (id int32, ok bool)`** —
  zero-allocation single-nearest fast path. Depth-first descent
  with a running best-so-far distance + bbox pruning; children
  ordered by ascending bbox distance so the tightest bound gets
  found early and prunes remaining siblings hard. No priority
  queue; recursion depth is O(log_M(N)) which for RTreeNodeSize=16
  handles a billion items in ~8 levels.

  Motivating shape: high-frequency single-nearest lookups (snap-
  to-graph, per-point classification, road-network path finding)
  at 1M+ calls per request. `Nearest(x, y, 1)` on the same shape
  was allocating ~8.6 slice-grow heap objects per call from the
  priority queue plumbing.

  Measured on Apple M3 Pro, 100k-item tree × 10k queries per iter:

  | Path               | ns/query | allocs/query |
  | ------------------ | -------: | -----------: |
  | `NearestOne`       |      942 |            0 |
  | `Nearest(x, y, 1)` |    2,153 |          8.6 |

  2.3× faster wall time; zero allocations vs 4,962 B/query. Callers
  doing single-nearest lookups at scale should migrate — the
  general `Nearest(k)` path remains for k>1.

### Changed

- **`Nearest`'s internal priority queue is now hand-rolled, not
  `container/heap`.** The `heap.Push(pq, entry)` / `heap.Pop()`
  interface API boxed every rtreeQueue struct (24 bytes, doesn't
  fit in an interface word — one heap alloc per push). Replaced
  with a directly-typed `rtreePQ` (min-heap of `[]rtreeQueue`) with
  private `push` / `pop` methods that do the sift-up / sift-down
  in place. Same complexity, no boxing, no per-op alloc beyond the
  slice's own capacity growth. No API change on `Nearest`.

## [v0.2.16]

### Changed (breaking)

- **`geometry.Haversine` and `geometry.Euclidean` now take `Point`
  arguments instead of separate coordinate floats.** Aligns the
  scalar signatures with `HaversineBatch` and `Point.Distance`, so
  callers holding geometry types can pass them directly without
  decomposing into parallel lat/lon slices at every call site.

  Migration:

      // Before
      d, err := geometry.Haversine(a.X, a.Y, b.X, b.Y, geometry.UnitKilometers)
      d, err := geometry.Euclidean(a.X, a.Y, b.X, b.Y, geometry.UnitMeters)

      // After
      d, err := geometry.Haversine(a, b, geometry.UnitKilometers)
      d, err := geometry.Euclidean(a, b, geometry.UnitMeters)

  Semantics unchanged: same math, same Earth-radius constant, same
  unit conversion table. `Point.Z` and `Point.CRSValue` are ignored
  (both functions have always been pure lon/lat / planar math);
  callers who need CRS-aware dispatch should keep using
  `Point.Distance` which picks Haversine vs Euclidean based on the
  Point's CRS.

- **`HaversineExpr` now takes two `PointExpr` values instead of
  four positional `Expr` arguments.** `PointExpr{Lat, Lon Expr}` is
  a named-field wrapper — the two coordinate components can't be
  accidentally swapped at the call site, killing the classic
  lat/lon-vs-lon/lat footgun the old signature enabled.

  Migration:

      // Before
      HaversineExpr(
          Col("lat"), Col("lon"),
          Col("lat").Shift(1).Over("eid"),
          Col("lon").Shift(1).Over("eid"),
          geometry.UnitKilometers,
      )

      // After
      HaversineExpr(
          PointExpr{Lat: Col("lat"), Lon: Col("lon")},
          PointExpr{
              Lat: Col("lat").Shift(1).Over("eid"),
              Lon: Col("lon").Shift(1).Over("eid"),
          },
          geometry.UnitKilometers,
      )

  Internals unchanged: still four Float64 columns under the hood
  with zero-copy `Float64Values()` fast path on single-chunk input
  and hoisted scale constant. `PointExpr` is a value-type wrapper,
  not an ExprNode — it doesn't compose with arithmetic combinators
  (there's no sensible arithmetic on coordinate pairs at the Expr
  layer).

- **`geometry.MetersPerUnit(u Unit) (float64, error)` exported.**
  The scale-factor lookup table (`km → 1000`, `mi → 1609.344`, etc.)
  is now a public helper so callers building their own bulk
  distance kernels can hoist the constant outside a hot loop
  instead of paying a per-call `metersPerUnit` lookup. Formerly the
  unexported `metersPerUnit`; the unexported alias is kept so
  internal call sites don't churn.

### Added

- **`geometry.HaversineBatch(from, to []Point, u Unit) ([]float64, error)`.**
  Bulk-loop-optimized great-circle distance over paired point
  slices. Semantically equivalent to calling scalar `Haversine`
  per row, but the unit conversion + Earth-radius constant +
  degree-to-radian factor are hoisted out of the inner loop, and
  the per-call error-check overhead is amortized across the batch.

  Measured on Apple M3 Pro, N=10k point pairs, warm cache:
  235 µs/op batch vs 307 µs/op scalar-loop — **~30% faster**,
  identical allocation profile (one output `[]float64`). No SIMD;
  the win is entirely scalar loop scaffolding + constant hoisting.

  Signature takes `[]Point` so callers already holding geometry
  types can call it directly without decomposing into parallel
  lat/lon slices. CRS is not consulted (Haversine is a pure lon/lat
  sphere computation — points in a projected CRS give nonsensical
  distances; convert to WGS84 first).

  Returns a flat `[]float64` — the shape a downstream SIMD kernel
  or arrow buffer wants. Groundwork for a future SIMD-vectorized
  trig kernel once Go's `simd` package stabilizes trig support.

## [v0.2.15]

### Added

- **`gpkgio.WriteMany(path, layers ...Layer) error`** — batch
  multi-layer write on a single SQLite connection. Amortizes the
  Open + WAL PRAGMA + application_id/user_version + metadata-table
  scaffolding across the whole batch — the ~1-3ms of per-`WriteFile`
  ceremony collapses to one pass regardless of layer count.

  Semantically equivalent to N sequential `WriteFile` calls: each
  layer's per-layer transaction is preserved (one bad layer doesn't
  roll back siblings), each `Layer.Opts.Replace` is honored
  independently, output files are byte-compatible with the
  loop-of-WriteFile shape (regression-tested against a
  side-by-side fixture).

  Failure model: **first-error-wins**. Layers before the failing
  one stay written; layers after aren't attempted; the returned
  error wraps `WriteMany[<index>] layer %q` for pinpointing.
  Empty layer slice is a legal no-op.

  Refactor along the way: `WriteFile` now delegates to two internal
  helpers (`openWriteDB` + `writeLayerToDB`) that both API entry
  points share. No behavior change on the `WriteFile` side; just
  factors the ceremony out so `WriteMany` can call it once.

## [v0.2.14]

### Added

- **`(*GeoPackage)` scalar-aggregate helpers.** `LayerNames()`,
  `CountRows(layer)`, `SumColumn(layer, col)`, `MeanColumn(...)`,
  `MinColumn(...)`, `MaxColumn(...)`. Each runs a single scalar
  SQL query — constant memory, no WKB decode, no Go-side row
  iteration. Return types match `Series.Sum` / `Mean` / `Min` /
  `Max` conventions: Sum returns 0 on empty (sum of nothing = 0);
  Mean / Min / Max return NaN on empty or all-null (matching the
  existing Series behavior — `math.IsNaN` to check). Integer
  columns promote to Float64.

  Motivating shape: "rank layers by a summary metric, keep top-N,
  drop the rest" patterns previously had to materialize every
  feature just to compute one number per layer. The new helpers
  collapse that inner loop to a single scalar query per layer,
  followed by `RemoveLayer` for the dropped ones. `LayerNames` is
  the string-slice shortcut; `FeatureTables` is still there for
  the richer per-layer struct.

  All aggregate helpers guard against SQLite's "double-quoted
  identifier falls back to string literal" quirk by verifying the
  column exists via `PRAGMA table_info` before running the
  aggregate — a typo yields a clean "column not found" error
  instead of a silent 0.

- **`gpkgio.RemoveLayer(path, layer)` + `(*GeoPackage).RemoveLayer`.**
  Public primitive for dropping a single layer from a GeoPackage:
  the feature table, its RTree shadow, and the gpkg_contents +
  gpkg_geometry_columns metadata rows. Externally-installed
  triggers (GDAL / QGIS) drop automatically via SQLite when the
  feature table goes.

  Previously only the internal `dropLayer` existed, wired into
  `WriteFile(...)` via `WriteOptions.Replace=true`. Callers doing
  in-place filter-and-rewrite or out-of-band cleanup had no way
  to drop a specific layer without also writing a replacement.

  Returns `ErrLayerNotFound` (a package sentinel wrapped via `%w`)
  when the layer isn't in gpkg_contents — distinguishes "already
  gone" from "file not a valid GeoPackage." Callers who want an
  idempotent drop check via `errors.Is(err, gpkgio.ErrLayerNotFound)`.

### Fixed

- **`PartitionMetadata` now survives a Collect → re-lift boundary.**
  Two-part fix; both were needed for the claim to actually reach
  downstream ops.
  1. `LazyFrame.Collect()` propagates the plan's `PartitionMetadata`
     onto the returned Frame via `Frame.WithPartitionMeta`.
     Previously the plan's alignment claim was computed but dropped
     at the Execute boundary. `CollectRaw` (via `collectPlan`)
     already did this; Collect now agrees.
  2. `scanFrameNode.PartitionMetadata()` reads from the wrapped
     Frame instead of returning nil. Comment predated Frames
     carrying metadata — `Frame.partitionMeta` has existed since
     v0.2.0. `frame.Lazy()` now yields a plan whose root scan
     reports whatever claim the frame carries.

  Without (2), (1) is a paper fix: the Frame carried the claim but
  `frame.Lazy()` produced a plan with `PartitionMetadata() = nil`,
  so downstream `Over` / `GroupBy` / `Join` still fell through to
  the general (unaligned) paths. Both pieces landed together.

  Confirmed impact: a workload with 5 `Shift.Over("eid")` × 8
  bucket workers was hitting the general Over path on every wall —
  `collectHashedPartitions` at 14.7 GB flat alloc_space,
  `evalContiguous` (aligned) barely present at 1.4 GB cum. With
  the claim actually flowing, the aligned path fires and the
  general-path hash-partition build drops to near zero.

  Callers who want to strip a frame's claim (rare — mutating the
  frame in ways that invalidate the partitioning) call
  `f.WithPartitionMeta(nil)` before re-lifting.

## [v0.2.11]

### Fixed

- **`materializeExecOp` retained its concatenated Frame for the
  entire `Collect` lifetime.** After the materialize wall streamed
  its output downstream (batch-by-batch via `frameToBatch`, which
  `Retain`s each column it hands off), the op's own `e.out` pointer
  never dropped its reference — arrow ref-counts stayed above zero,
  the full-frame buffers stayed allocated, and every materialize
  wall in the plan pinned an additional full-frame copy in memory
  until the whole `Collect` returned.

  Compounds on plans with multiple `Over` / `Shift.Over` /
  `SortBy` walls: N walls × plan-width × row-count is the pinned
  cost, and with parallel bucket execution it multiplies again by
  the worker count. A real-world workload with ~8 materialize
  points × ~1 GB per pinned frame × 8 parallel bucket workers
  matched a ~58 GB observed peak — exactly the "direct-LazyFrame
  path is worse than the old materialize-then-loop path" surprise.

  Fix: `Next` releases `e.out` on the EOF path (downstream already
  `Retain`ed what it kept, so the drop is safe); `Close` releases
  defensively for cancelled / errored / partially-iterated plans.
  Also releases the intermediate `in` Frame in `materialize`
  immediately after `compute` returns — `NewFrame` retains what
  it keeps, so identity-compute results stay alive via `out` while
  the orphaned concat-frame columns get freed.

## [v0.2.10]

### Added

- **`Expr.Cast(arrow.DataType)` — numeric-to-numeric expression
  conversion.** Widens or narrows numeric columns inside an expression
  tree. Matrix: Float64 ← {Float32, Int64, Int32, Uint64, Uint32};
  Int64 ← {Float64, Float32, Int32, Uint32}; Float32 ← {Float64,
  Int64, Int32}; Int32 ← {Int64, Float64, Float32}; Uint64 ← {Int64,
  Uint32}; Uint32 ← {Uint64, Int64}. Same-type is a no-op (returns
  the input Series unchanged). Narrowing follows Go's numeric
  conversion semantics (truncation, no overflow check). Nulls
  propagate. Unsupported source/target combinations error with
  `ErrExprTypeMismatch`.

  Primary motivating shape: unblocking `If` / `Coalesce` with mixed
  numeric literals — those require exact type match, and `Cast`
  provides the explicit widening step:

      gobi.If(cond,
          gobi.Col("int_col").Cast(arrow.PrimitiveTypes.Float64),
          gobi.Lit(1.5))

- **`AggMedian` — per-group sample median.** Buffers non-null numeric
  values per group, sorts, emits the middle (or the average of the
  two middle values on even-sized groups). Output is Float64. Empty
  groups (or all-null groups) emit null. Memory is proportional to
  group size — no way to compute exact median in bounded space. For
  approximate-quantile workloads the future t-digest aggregator will
  trade exactness for memory. Fluent Expr surface: `Col("v").Median()`
  (composes with `Over(...)` for per-partition medians).

- **`AggMode` — per-group most-frequent value.** Tracks per-value
  counts; emits the value with the highest count. Ties are broken by
  first-seen order (deterministic across runs). Output type follows
  the source column (String, Int64, etc. — not always Float64).
  Fluent Expr surface: `Col("label").Mode()` composes with `Over(...)`.
  Empty or all-null groups emit null. Memory is O(distinct values
  per group).

  Both new aggregators fire on the eager `GroupBy.Agg` path AND the
  streaming aggregate executor (via `aggAccumulator` implementations
  `medianAcc` + `modeAcc` registered in `newAccumulator`). The single-
  primitive-key `aggFast` bailout list gained both kinds — they
  intentionally sit on the general path, since their accumulators
  aren't compatible with the numeric-slice iteration `aggFast` uses.

- **Zero-copy typed value accessors on `Series`.** New public methods
  `Float64Values() ([]float64, bool)`, `Int64Values() ([]int64, bool)`,
  `Float32Values()`, `Int32Values()`, `Uint64Values()`,
  `Uint32Values()`. Each returns a zero-copy view of the underlying
  arrow buffer when the Series is single-chunk and the type matches;
  `(nil, false)` otherwise (multi-chunk or type mismatch — callers
  should either `Rechunk` or fall back to the generic `numericAt`
  walker). Companion to the existing copy accessors
  `Int64s()`/`Float64s()`/etc.

  Motivating use case: users writing their own numeric kernels
  (custom SIMD via cgo alternatives, hand-rolled Go loops, hooks
  into external Go-native numeric libraries) want the raw slice,
  not a per-row `Value(i)` accessor. This surface folds the
  single-chunk assertion into the return so the caller doesn't
  have to type-assert the chunk itself.

- **`Series.HasNulls()` + `Series.NullCount()`.** Cheap null-metadata
  accessors that consult arrow's cached `NullN` without touching the
  bitmap.

- **Bitwise integer expressions: `Expr.BitAnd`, `Expr.BitOr`,
  `Expr.BitXor`.** Distinct from the existing logical `And` / `Or`
  (which operate on Boolean columns). Both operands must be
  integer-typed (Int32/Int64/Uint32/Uint64); mixed-integer or
  float/bool operands error at Type-check with
  `ErrExprTypeMismatch`. Output type is Int64. Composes with
  comparison + cast for flag-unpack patterns:

      gobi.Col("flags").BitAnd(gobi.Lit(int64(1 << 3))).
          Ne(gobi.Lit(int64(0))).
          Cast(arrow.PrimitiveTypes.Int64)

  Runtime dispatches to a new `scalarI64` bitwise path when the
  RHS is a literal, and to the extended `arithI64I64` kernel for
  col-vs-col. Both share the same op switch shape via the new
  `applyI64Op` / `applyI64OpScalar` helpers.

- **`Expr.UnixNano()` — Timestamp → Int64 nanoseconds (unit-
  normalized).** Handles Second / Millisecond / Microsecond /
  Nanosecond source units, always emitting Int64 nanoseconds.
  Distinct from `Cast(Int64)` on a Timestamp — that returns the
  raw underlying value in the source unit; `UnixNano` normalizes.
  Errors at Type-check on non-Timestamp inputs. Composes with
  arithmetic to derive time-delta expressions inline:

      // hours-since-epoch as Float64
      gobi.Col("ts").UnixNano().Cast(arrow.PrimitiveTypes.Float64).
          Div(gobi.Lit(float64(time.Hour)))

- **`Expr.Cast(Int64)` / `Cast(Float64)` now accept Timestamp
  sources.** Emits the raw underlying epoch value in the source
  column's `TimeUnit`. Together with `UnixNano()` gives callers
  both "raw in source unit" and "normalized to nanoseconds" as
  first-class options.

- **`HaversineExpr(lat1, lon1, lat2, lon2 Expr, u geometry.Unit) Expr`
  — great-circle distance between two lon/lat point columns.**
  Composes with `Shift(1).Over(K)` for prev-row coordinate lookups,
  so per-segment ground-track distance is expressible entirely in
  LazyFrame land without a Custom ExprNode:

      speedKMH := gobi.HaversineExpr(
          gobi.Col("lat"), gobi.Col("lon"),
          gobi.Col("lat").Shift(1).Over("eid"),
          gobi.Col("lon").Shift(1).Over("eid"),
          geometry.UnitKilometers,
      ).Div(gobi.Col("delta_hours"))

  All four operands must be Float64. Nulls propagate. Fast path
  uses `Series.Float64Values` for zero-copy access and
  `HasNulls`/`Nulls` to skip null-checks on all-valid inputs; a
  multi-chunk fallback uses `Series.Float64s`. Internally routes to
  `geometry.Haversine` for the scalar math — same accuracy, same
  Earth-radius constant.

### Fixed

- **Arithmetic on integer columns with integer literals now preserves
  Int64 at runtime.** `binOpNode.Type()` reported `Int64` for
  `Int64Col.Add(Lit(int64(1)))` per `promoteNumeric`, but
  `binOpNode.Eval` dispatched to `Series.AddScalar(float64)` which
  unconditionally emitted Float64. The mismatch was latent on
  single-chunk pipelines and surfaced as a `NewColumn: inconsistent
data type float64 vs int64` panic in `concatBatchesToFrame` the
  moment a multi-chunk source Frame flowed through the executor.

  Fix: `binOpNode.Eval` now routes `(IntCol op IntLit)` (op ∈
  {Add, Sub, Mul, BitAnd, BitOr, BitXor}) through a new
  `tryScalarIntFastPath` that calls the `scalarI64` kernel,
  preserving the source column's Int64 dtype to match `Type()`.
  Div still widens to Float64 per IEEE semantics (matching
  `Series.Div`'s `wantFloat=true`), and `binOpNode.Type()` now
  returns Float64 for Div explicitly so Div-in-schema and
  Div-at-runtime agree.

  `Series.AddScalar` / `SubScalar` / `MulScalar` / `DivScalar`
  public contract is unchanged — they still emit Float64. The
  integer-preserving path lives in the expression layer where the
  literal's original dtype is visible.

- **`scanFrameExec` panicked on multi-chunk input Frames.** The scan
  split Frames into fixed `batchRows`-sized ranges and handed each
  slice to `frameToBatch`, which grabbed `chunks[0]` and paired it
  with `f.NumRows()` in `array.NewRecordBatch`. When the slice
  straddled an underlying chunk boundary, arrow's `NewColumnSlice`
  preserved the multi-chunk structure — `chunks[0]` returned only
  the first sub-chunk while `NumRows()` still reported the whole
  slice, and Arrow panicked with a row-count mismatch.

  Fix: `scanFrameExec` now precomputes chunk-aligned boundaries at
  construction (the union of every column's chunk-end offsets, plus
  `batchRows`-spaced cuts inside any remaining large spans) and
  emits one batch per adjacent pair. Every slice sits within a
  single underlying chunk for every column, so `frameToBatch`'s
  single-chunk assumption always holds. `batchRows` is now a cap,
  not a fixed size — batches shrink when a chunk boundary falls
  before the cap.

  Also added a defensive `panic` in `frameToBatch` naming the
  offending column when the invariant is ever violated in the
  future (previously the failure surfaced as an opaque Arrow
  runtime panic several stack frames away from the cause).

### Performance

- **`Series.Nulls()` bitmap walk (2-4× faster on typical mixed-null
  input).** The `[]bool` mask builder now consults the raw arrow
  validity bitmap directly rather than calling `chunk.IsNull(i)` per
  row (each such call re-derives the chunk offset into the bitmap).
  Chunks with `NullN == 0` skip the walk entirely and leave output
  slots at their zero value — zero cost on the common all-valid
  case. No API change.

## [v0.2.9]

### Performance

- **Vectorized numeric accumulators — 7× faster on single-chunk Sum
  (and Mean / Min / Max).** `sumAcc.Update`, `meanAcc.Update`, and
  `minMaxAcc.Update` grew per-type single-chunk fast paths. When the
  aggregation input is a single-chunk Float64 / Int64 / Float32 /
  Int32 column (the common shape after `concatBatchesToFrame` /
  materialize / most eager Frame ops), the accumulator now
  type-switches once on the chunk and iterates rows with direct
  typed accessors — bypassing the per-row `Series.numericAt` walker
  and its chunk-lookup + type-switch overhead.

  Multi-chunk and non-numeric-shortlist columns fall through to the
  existing generic walker unchanged. No API changes.

  Measured on a 1M-row single-chunk Float64 column via `sumAcc.Update`:

  | Path                           |  ns/op | B/op | allocs/op |
  | ------------------------------ | -----: | ---: | --------: |
  | numericAt walker (multi-chunk) | 7.23ms |    0 |         0 |
  | Vectorized (single-chunk)      | 1.05ms |    0 |         0 |

  85% reduction in wall time on the hot inner loop. Zero-alloc on
  both paths. Benchmarks landed as `BenchmarkSumAcc_VectorizedSingleChunk`
  vs `BenchmarkSumAcc_NumericAtMultiChunk`.

## [v0.2.8] — 2026-07-26

### Changed

- **Streaming batch-transform ops now fuse.** Adjacent chains of
  `filter` / `project` / `withColumn` / `drop` / `rename` / `explode`
  streaming exec ops are coalesced by a post-Compile pass into a
  single `fusedStreamExecOp` that runs one `batch → Frame → all ops
→ Frame → batch` cycle per input batch, instead of the previous
  N cycles (one per op). Non-fusable ops (limit, materialize, scan,
  aggregate, join) are boundaries — fusion stops at them.

  Each fusable exec op now implements the `frameApplier` interface
  (single method: `ApplyToFrame(*Frame) (*Frame, error)`). The fusion
  walker sits at the tail of `Compile` and rewrites the exec tree
  bottom-up. Filter-in-the-middle-of-a-chain short-circuits the
  remaining ops when the running Frame reaches 0 rows and pulls the
  next input batch — matches pre-fusion filter behavior.

### Performance

- **Fused chained streaming ops — 22% fewer allocations.** Measured
  on a 200k × 20-column Float64 input with a
  `WithColumn.WithColumn.WithColumn.Filter` chain:

  | Path    |  ns/op |     B/op | allocs/op |
  | ------- | -----: | -------: | --------: |
  | Unfused | 7.42ms | 165.9 MB |     4,029 |
  | Fused   | 6.88ms | 165.8 MB |     3,156 |

  Wall-time delta is 7% at 20 columns, scaling with column count
  (each boundary conversion allocates one `arrow.Column` header per
  column). At narrow frames (~2 columns) wall time is roughly flat
  and only the 22% alloc reduction remains. Benchmarks landed as
  `BenchmarkFusion_ChainedOps` vs `BenchmarkFusion_ChainedOpsUnfused`
  (invokes the private `compileNode` bypassing the fusion pass).

## [v0.2.7]

### Added

- **`IncrementalAggregator` interface — streaming custom
  aggregators.** New optional interface (extends `Aggregator`) that
  signals per-batch incremental support:

  ```go
  type IncrementalAggregator interface {
      Aggregator
      Clone() IncrementalAggregator
      Update(col Series, rows []int) error
      Finalize() any
  }
  ```

  Custom aggregators that implement it route through
  `streamingAggregateExec` instead of the materializing fallback —
  each group gets a `Clone()`-produced instance at first-touch, and
  the executor calls `Update` per batch, then `Finalize` once per
  group. Legacy `Aggregator`-only custom Fns continue to route
  through materialize (additive change, non-breaking).

  All shipped `NewStringSetAggregator` / `NewInt64SetAggregator` /
  `NewInt32SetAggregator` / `NewUint64SetAggregator` /
  `NewUint32SetAggregator` factories now implement
  `IncrementalAggregator`. Existing code using them gets streaming
  execution automatically.

### Fixed

- **`Over` in a streaming pipeline no longer splits partitions
  across batch boundaries.** Previously `Col("v").Shift(1).Over("id")`
  (or any Over expression) inside a lazy `WithColumn` / `Filter` /
  `Select` evaluated against each batch's Frame independently — a
  partition with rows in batches 1 and 2 was treated as two disjoint
  partitions, and Shift's "first row of the partition" semantics
  wrongly fired at every batch boundary. Same shape broke scalar-
  aggregate `Sum().Over("id")` (per-batch sum instead of partition-
  wide) and predicates like `Filter(Col("v").Eq(Col("v").MaxAgg().Over("id")))`
  (per-batch max instead of partition max).

  Fix: at Compile time, `withColumnNode` / `filterNode` /
  `projectNode` inspect their expression via a new
  `exprContainsOver` walker; if any `overNode` is present anywhere
  in the tree, they route through `materializeExecOp` instead of
  their streaming counterparts. `Over` needs to see the whole input
  Frame at once for correctness — no way to stream it without
  partition-aware batch splitting, which is not something the
  executor supports.

  Cost: any WithColumn / Filter / Select containing Over now
  materializes its input. In practice this rarely regresses real
  pipelines because upstream operations that produce cross-batch
  partitions (Full/Right joins, sorts) already materialize. The
  fix is strictly a correctness gate — previously wrong-quiet
  became correct-materialized.

  Regression tests: `TestOver_StreamingCrossBatchCorrectness`
  (Shift row-64K boundary), `TestOver_StreamingScalarAggCrossBatch`
  (Sum partition-wide across batches),
  `TestOver_StreamingInFilterPredicate` (Max-based filter).

### Changed

- **`Explode` now runs per-batch in the streaming executor.** The
  `explodeNode` no longer compiles to `materializeExecOp`; it now
  uses a new `explodeExecOp` that calls `Frame.Explode` on each
  input batch independently. Correctness is preserved because
  per-parent-row expansion has no cross-batch dependency. Output
  batches may exceed the batch-size soft cap when dense multi-part
  geometries or long lists arrive — downstream operators handle
  variable batch sizes fine. Segment-branch pipelines like
  `h3CellExprNode → gridPathExprNode → Explode → GroupBy` now
  stream end-to-end (with CollectSet's IncrementalAggregator
  support below).

### Performance

- **Shape-preserving `Over` — projection + aligned slice fast path.**
  Two cuts to `overNode.evalShapePreserving`'s per-partition
  allocation:
  1. **Referenced-column projection.** `Over` now inspects the
     inner expression's referenced columns via
     `referencedColumns(...)` and `SelectCols`-narrows the input
     Frame before the per-partition loop. On a 22-column input
     where the inner reads only 1 column (typical
     `Col("v").Shift(1).Over("id")` shape), per-partition
     mini-Frame construction now copies just the referenced
     columns instead of all 22.

  2. **Aligned slice.** When `PartitionMetadata` proves aligned
     - sorted contiguity, `evalShapePreservingAligned` replaces
       the per-partition `take` (O(N) copy) with `Frame.slice`
       (zero-copy ref-count). Partitions become Frame views, not
       Frame copies.

  Measured on 10k rows / 100 partitions / 20 payload columns,
  eager `Col("v").Shift(1).Over("id")`:

  | Path                    | ns/op |    B/op | allocs/op |
  | ----------------------- | ----: | ------: | --------: |
  | General (w/ projection) | 745µs | 1.62 MB |    23,815 |
  | Aligned + slice         | 498µs | 0.98 MB |    12,097 |

  33% faster, 40% smaller footprint, 49% fewer allocations on the
  aligned path. Benchmarks landed as
  `BenchmarkOver_ShapePreserving_WideFrame` vs
  `BenchmarkOver_ShapePreserving_AlignedSlice`.

- **`Explode` streaming — 12.5% faster, 19% fewer allocations.**
  Measured on 10k rows × 3 list-element = 30k exploded rows,
  streaming (`explodeExecOp`) vs the previous materialize path:

  | Path                   | ns/op |    B/op | allocs/op |
  | ---------------------- | ----: | ------: | --------: |
  | Materialize (baseline) | 456µs | 3.12 MB |       180 |
  | Streaming (new)        | 399µs | 2.75 MB |       146 |

  Modest per-op delta because `takeArray` inside `Frame.Explode`
  dominates the cost — both paths pay it. What streaming removes is
  the pre-Explode `concatBatchesToFrame` copy plus the
  post-Explode output-batch slicing. On larger fixtures the
  qualitative win compounds: downstream operators start consuming
  exploded batches immediately instead of after a full buffered
  materialize. Benchmarks landed as `BenchmarkExplode_Streaming`
  vs `BenchmarkExplode_Materialize`.

- **collect-set aggregation now streams — 75% faster, 98.7% fewer
  allocations.** Measured on 100k rows / 100 groups with
  `NewStringSetAggregator`:

  | Path                    |  ns/op |     B/op | allocs/op |
  | ----------------------- | -----: | -------: | --------: |
  | Materialize (baseline)  | 7.64ms | 14.16 MB |   302,873 |
  | Streaming (Incremental) | 1.92ms |  9.60 MB |     4,043 |

  The allocation count reduction (~75× fewer) comes from removing
  the `concatBatchesToFrame` copy inside `materializeExecOp` —
  every input batch used to be concatenated into one giant Frame
  before the aggregator ran on it; now each batch's `Update` runs
  in place. Benchmarks landed as `BenchmarkAggregator_CollectSet_Materialize`
  vs `BenchmarkAggregator_CollectSet_Streaming` — same fixture,
  only difference is whether the aggregator hides its
  `IncrementalAggregator` methods.

## [v0.2.6] — 2026-07-25

### Fixed

- **`Frame.Join` now carries `List<T>` columns across.** Previously
  any join whose payload included a `List<T>` (String / Int64 /
  Uint64 / ...) errored with
  `ErrColumnTypeMismatch: join not implemented for list<...>` (for
  Left/Right/Full) or `take not implemented for %T` (for Inner). The
  three take-family helpers — `takeArrayFast` (single-chunk),
  `takeArraySlow` (multi-chunk), and `takeArrayWithNulls` (unmatched-
  side null-emit for outer joins) — gained a `LIST` case that copies
  each row via a new shared `appendListRowFromArray` helper. Null
  lists are preserved; `-1` unmatched-side indexes emit a null list.
  Also fixes any pipeline that Explodes a Frame with a companion
  `List<T>` column (Explode's `takeArray` call now works too).

  Nested `List<List<T>>` and `List<Struct<...>>` fall through
  `appendArrayValueAt`'s primitive-only element dispatch and surface
  a clear error — noted as a follow-up.

## [v0.2.5] — 2026-07-25

### Added

- **`gobi.Coalesce(exprs ...Expr) — SQL-style first-non-null.`**
  Variadic. Per row, returns the first operand whose value is non-
  null; if every operand is null at a given row, the output is null.
  All operands must produce the same arrow type — no automatic
  widening; cast explicitly or match `Lit` types. Zero operands
  errors; a single operand is a passthrough. Not short-circuit: every
  operand is evaluated in full (`gobi.If` splits pipelines if that
  matters). Supports primitives + `List<T>` (list values are copied
  per-row via `copyRowValue`, which walks the offsets and reuses
  `appendArrayValueAt` for elements). Polars parity: `coalesce()`.
- **`gobi.LitEmptyList(elemType arrow.DataType)` — empty-list
  literal.** Companion to `LitNull` for the "coalesce list-null to
  empty-list" pattern. Broadcasts a non-null zero-length list of the
  given element type to every input row. Distinct from
  `LitNull(ListOf(elemType))`, which produces null-list rows —
  `LitEmptyList` produces non-null empty rows. Enables the full-
  outer-join + `ListUnion` shape without a Go-side merge:

  ```go
  segSafe  := gobi.Coalesce(gobi.Col("seg_providers"),  gobi.LitEmptyList(arrow.BinaryTypes.String))
  pingSafe := gobi.Coalesce(gobi.Col("ping_providers"), gobi.LitEmptyList(arrow.BinaryTypes.String))
  merged   := segSafe.ListUnion(pingSafe)
  ```

## [v0.2.4]

### Added

- **`gobi.LitNull(dtype)` — typed-null literal.** Broadcasts a
  null of the given arrow type to every input row. Complements
  `Lit(v)` for the case where the value is null but a specific
  type is required (e.g. filling a `List<String>`-shaped column on
  one branch of a union). Works with any type `builderForType`
  supports (all primitives, List, Struct).
- **`LazyFrame.SelectCols(names ...string)` + `Frame.SelectCols(names ...string)`.**
  Name-based Select shorthand — equivalent to
  `Select(Col(n0), Col(n1), ...)` on the lazy side, a fresh Frame
  with reordered columns on the eager side. Handles column
  reordering as a side effect (output order = argument order).
  Missing columns error with `ErrColumnNotFound`.
- **`LazyFrame.Rename(old, new)` + `Frame.Rename(old, new)`.**
  Single-op column rename that preserves column position and
  buffers (schema field's Name changes; arrow arrays are shared
  via ref-count). `LazyFrame.Rename` compiles to a streaming
  `renameExecOp` — per-batch relabel, no buffering. `renameNode`
  in the plan tree carries partition metadata across the rename:
  if the renamed column is a partition column, `PartitionMetadata.Columns`
  and `SortedBy` entries are rewritten to the new name so alignment
  proofs stay valid. Same-name rename (old == new) is a no-op that
  returns the receiver.
- **Filtered aggregation — `Aggregation.Filter Expr` field.** Optional
  per-agg predicate; when set, only rows where the filter evaluates
  to TRUE (non-null) participate in that aggregation. Different aggs
  in the same `Agg` call may carry different filters — each is
  applied independently. SQL FILTER (WHERE cond) semantics: null cond
  → row excluded. Polars parity:
  `pl.col("x").sum().filter(pl.col("source") == "seg")`.

  Filtered aggregations route through the eager `GroupBy.Agg` path
  today. `allBuiltInAggs` treats a Filter-having agg as "not built-
  in", so `LazyFrame.Collect()` falls back to the materializing
  executor — the streaming hash-aggregate hot path stays unchanged
  for filter-free workloads. Both the general and aligned linear-
  scan paths honor filters via a precomputed per-agg `[]bool` mask.
  `aggFast` (single-primitive-key path) bails when any agg has a
  filter — falls through to the general path.

- **Typed row extraction on `Series`.** Ergonomic accessors that
  copy a Series' values into a fresh `[]T` Go slice without needing
  to walk arrow chunks by hand:
  - `Series.Int64s()` / `Int32s()` / `Uint64s()` / `Uint32s()`
  - `Series.Float64s()` / `Float32s()`
  - `Series.Strings()` (String + LargeString)
  - `Series.Bools()`
  - `Series.Timestamps()` (returns `[]arrow.Timestamp`)
  - `Series.Nulls()` — parallel `[]bool` mask (true = null); pair
    with any value extractor to distinguish arrow-null from a
    zero-valued row.

  Errors on arrow-type mismatch (`ErrColumnTypeMismatch`). Returned
  slices own their memory — safe to mutate, safe to hold past the
  source Frame's `Release`. Walks multi-chunk sources internally.
  Sits between the raw arrow chunk API (fast but needs walking +
  type-asserting each Series) and `ToStructs[T]` (which needs a
  matching Go struct).

- **`Expr.ListUnion(other)` — per-row deduplicated list union.**
  Both sides must be `List<T>` with the same element type; row `i`'s
  output is the union of left[i] and right[i] with duplicates removed,
  preserving first-seen order (left elements first, then any new
  elements from right). Nulls inside a list are skipped; a null list
  itself propagates (null on either side → null output). Enables the
  "join two aggregated sets and combine them" pattern in-plan —
  combines with `NewStringSetAggregator` / `NewInt64SetAggregator`
  outputs to produce cross-branch distinct sets without a Go-side
  merge step. Polars `list.set_union` / Spark `array_union` parity.
- **`gobi.If(cond, a, b)` — SQL CASE-WHEN expression.** Package-level
  constructor that evaluates to `a` where `cond` is true, `b` where
  false, and null where `cond` itself is null (SQL semantics — users
  can wrap `cond` in `.IsNotNull().And(cond)` to force false-on-null).
  `cond` must be Boolean; `a` and `b` must have identical arrow
  output types — no automatic numeric widening in v1 (cast explicitly
  or match Lit types). Chains for nested else-if:

  ```go
  gobi.If(cond1, valA,
      gobi.If(cond2, valB, valC))
  ```

  Composes with `IsNull` / `IsNotNull` for mean-fill / null-fallback
  patterns. Not short-circuit — all three subtrees are evaluated in
  full; split into filtered pipelines if that matters.

- **Built-in distinct-set aggregators — `List<T>` collect_set.**
  Ready-to-use `Aggregator` factories for the common "give me the set
  of distinct X per group" pattern, matching polars `.list.unique()`
  / Spark `collect_set(x)`:
  - `NewStringSetAggregator()` → `List<String>`
  - `NewInt64SetAggregator()` → `List<Int64>`
  - `NewInt32SetAggregator()` → `List<Int32>`
  - `NewUint64SetAggregator()` → `List<Uint64>` (h3 cell-id shape)
  - `NewUint32SetAggregator()` → `List<Uint32>`

  Passed via `Aggregation{Column: "x", Fn: gobi.NewStringSetAggregator(), Alias: "..."}`.
  Per-group output is deduplicated and sorted (stable, equality-
  friendly). Nulls are skipped. `Merge` combines peer sets as a union
  (used by future parallel/window paths). All variants share a
  generic `setAggregator[T]` under the hood; adding a new type is a
  ~15-line constructor. Adding this ships the aggregator layer that
  `appendCustomListValue`'s typed-slice dispatch (v0.2.1) was
  originally built to support.

## [v0.2.3] — 2026-07-25

### Added

- **`Expr.IsNull()` / `Expr.IsNotNull()`.** Return a Boolean
  expression that's true where the inner evaluates to null / non-
  null. Output is never itself null. Composes with `And` / `Or` /
  `Not` and works anywhere an Expr does — `Filter` predicates,
  `WithColumn` derived columns, `Select` projections. Default
  output name via `Namer` is `<inner>_is_null` /
  `<inner>_is_not_null` when the inner has a stable name (e.g.
  `Col("x").IsNull()` → `x_is_null`).

## [v0.2.2]

### Added

- **Shape-preserving `.Over(K)` + `Expr.OverOrdered(cols, keys...)`.**
  `.Over(...)` now accepts shape-preserving inner expressions
  (`Shift`, arithmetic chains, custom row-order-preserving
  ExprNodes) in addition to the existing scalar aggregate shape.
  The inner is evaluated separately on each partition's mini-Frame
  and scattered back to original row positions — input row order is
  preserved (polars-parity). `OverOrdered(partitionCols, orderBy...)`
  is the ordered-window variant: rows within each partition are
  sorted by `orderBy` (stable, per-key `Descending`, nulls-last)
  before the inner runs, so
  `Col("v").Shift(1).OverOrdered([]string{"K"}, SortKey{Column: "t"})`
  gives the previous `v` within each `K` ordered by `t`. Aligned
  fast path fires when `PartitionMetadata` proves both contiguity
  and matching within-partition sort (columns + `Descending` flags)
  — skips the hash-bucket build and the per-partition sort. Scalar-
  aggregate Over is unchanged; `orderBy` is silently ignored on
  order-invariant aggregates (Sum / Mean / Min / Max / Count).

### Changed

- **`Expr.Over(K)` with a non-aggregate inner no longer errors.**
  Previously `Col("v").Over("K")` (or any chain whose immediate
  inner wasn't `*scalarAggNode`) failed with
  `ErrExprTypeMismatch: Over requires a scalar aggregate`.
  It now dispatches to the shape-preserving path. Downstream users
  who relied on the error to catch mistyped expressions should
  switch to explicit type checks or reject in a lint layer — the
  eval-time gate is no longer available.

## [v0.2.1]

### Added

- **`LazyFrame.Explode(col)`.** Exposes the eager `Frame.Explode`
  through the lazy plan surface. Same semantics — geometry columns
  expand multi-part geometries to their constituents; `List<T>`
  columns expand one row per element (empty and null lists both
  produce a single output row with a null element, polars-parity);
  non-exploded columns duplicate across the expansion. Plan-time
  schema propagates the list element type so downstream lazy
  operators see the post-explode column shape. Partition metadata
  drops `SortedBy` unconditionally (row cardinality changes), drops
  the whole claim if the exploded column is itself a partition
  column. Wired through the optimizer walkers, `CascadeEmpty`, and
  the projection-pushdown rule; the executor compiles it via
  `materializeExecOp` since the WKB-decode / element-scatter needs
  the whole batch at hand.
- **`Expr.Shift(n)`.** First-class expression wrapper around
  `Series.Shift` — positive `n` shifts forward (lag), negative
  shifts back (lead). Composes with `WithColumn` / `Select` and
  other Expr combinators (e.g.
  `Col("price").Sub(Col("price").Shift(1))` for period-over-period
  deltas). Works on any column type `Series.Shift` supports
  (numeric, string, timestamp, ...). Per-group shifts via `.Over(K)`
  don't chain in v0.2.1 — see v0.2.2 where the shape-preserving
  Over lands.

### Fixed

- **`AggCount` on non-numeric hashable columns.** The eager
  `GroupBy.Agg` path called `Series.numericAt` in the AggCount
  branch, which rejects UINT64 / UINT32 / STRING / TIMESTAMP (and any
  other type outside the numeric shortlist). Counting non-null values
  in those columns produced `ErrNotNumeric`. Now routes through
  `isNullAtSeries`, so AggCount works on any hashable column type.
  The streaming executor's `countAcc` already had a fallback for this
  case, so `LazyFrame.Collect()` was unaffected — the bug hit only the
  eager `Frame.GroupBy(...).Agg(...)` path.
- **Custom aggregators returning `List<T>` or `Struct<...>`.**
  `builderForType` has supported `arrow.LIST` and `arrow.STRUCT`
  since Track 1a and Track 4 (respectively), but `appendCustomValue`
  had no matching dispatch arm — every custom Aggregator declaring
  one of those output types crashed at emit time with
  `"unhandled builder type *array.ListBuilder"` (or `*array.StructBuilder`).
  Added `appendCustomListValue` (accepts typed slices — `[]string`,
  `[]int64`, `[]float64`, `[]bool`, `[]uint64`, ... — plus `[]any`
  for heterogeneous elements) and `appendCustomStructValue` (accepts
  `[]any` of positional field values, dispatched recursively through
  `appendCustomValue`). Unblocks patterns like "distinct providers
  per group as `List<String>`" and "summary struct per group as
  `Struct<Count, First>`".

## [v0.2.0]

### Added

- **List<T> column support (Level 3).** `arrow.ListType` columns are
  now first-class. `FromStructs` / `ToStructs` round-trip slice fields
  (`[]T` for non-nullable elements, `[]*T` for nullable) as List
  columns; `Frame.Explode` accepts any List column in addition to
  geometry columns; new expression ops `Expr.ListLen()`, `.ListGet(i)`,
  `.ListSlice(start, stop)`, `.ListContains(elem)`, `.ListSum()`,
  `.ListMean()`, `.ListMin()`, `.ListMax()`, `.ListFirst()`,
  `.ListLast()`. `builderForType` covers LIST + Int8/16 + Uint8/16.
  Nested slices and `*[]T` fields are rejected with a clear error.
- **`Expr.Over(partitionCols...)` window functions.** Polars-style
  windowed aggregations that compute a group aggregate and broadcast
  it back to every input row. Chains with the new scalar aggregate
  methods `Expr.Sum()`, `.Mean()`, `.MinAgg()`, `.MaxAgg()`, `.Count()`
  — e.g. `Col("v").Sum().Over("group")` broadcasts each group's sum
  back to its rows. Row order preserved (unlike GroupBy which
  collapses). Multi-key partitions supported. Composes with arithmetic
  for mean-centering, z-score, and similar per-group transforms.
- **Struct-typed columns.** `builderForType` handles `arrow.STRUCT`,
  so Custom ExprNodes can construct and return `Struct<...>` columns
  end-to-end (see [struct_column_test.go](frame_test.go) for
  a `Struct<List<Uint64>, Bool>` UDF pattern matching road-snap-shaped
  outputs). `List<Struct<...>>` also carries through Frame
  construction and `ListLen`/other list ops. FromStructs/ToStructs
  don't yet round-trip nested struct fields — a Custom ExprNode is
  the current path for producing Struct columns.
- **Verified: Custom ExprNodes returning List columns.** The Expr
  framework's `Eval(input) (Series, error)` contract accommodates any
  Arrow type on the output side — including variable-length List
  columns produced by user UDFs (H3 GridPath / KRing / PolyfillCells
  patterns). Added a reference test so this stays wired.
- **Partition-aware `LazyFrame` infrastructure.** New
  `gobi.PartitionMetadata{Columns, HashFn, SortedBy, SortEnforced}`
  type attached to scan nodes + propagated through every plan
  operator (`Filter`, `Project`, `WithColumn`, `Drop`, `Limit`,
  `Tail`, `Sort`, `Aggregate`, `Join` — full propagation rule table
  covered by 16 unit-tested subtests). Two alignment predicates:
  `Aligned(meta, cols)` for single-source shuffle-skip checks (Over,
  aligned GroupBy) and `AlignedWith(l, r)` for two-source checks
  (partition-wise Join). `HashFn` uses versioned, source-namespaced
  string tags (`"gobi/xxhash64/v1"` etc.); cross-tag comparisons
  always fail so different sources can't be accidentally assumed
  hash-compatible.
- **`LazyFrame.WithPartitionAssertion(meta)`** escape hatch for
  opaque sources (custom UDFs, hand-crafted parquet scans, external
  ETL). Narrowing-only rule — refuses to widen an existing claim.
  User owns correctness (gobi never verifies against actual data).
- **`parquetio.ReadReader` / `ReadReaderChunksFunc`** — new public
  entry points that accept `io.ReaderAt + int64` size alongside the
  existing path-based API. Enables non-file sources (S3, HTTP,
  in-memory `bytes.Reader`) to feed parquetio without disk
  round-trips. Same options/geo-metadata/predicate-pushdown surface
  as the path-based API. Internal refactor: `openReader` split into
  path-based + reader-based paths that share `openReaderFromRS`.

### Changed

- **BREAKING: `gobi.Aggregator` interface gained a `Merge(other
Aggregator) error` method.** Every custom aggregator must now
  implement Merge, which combines a peer instance's state into the
  receiver (used by future parallel/window paths — v0.2 hash-partition
  aggregate never splits a group across workers, so the current
  executor never invokes Merge). Aggregator implementations must also
  reset internal state at the start of Aggregate; the eager engine
  reuses a single instance across every group.

### Performance

Four alignment-based fast paths land on top of the new
`PartitionMetadata` infrastructure. All fire only when the input
carries a matching partition claim (via a scan source's
`WithPartitionMetadata` or a user's `WithPartitionAssertion`) —
un-annotated inputs run the existing paths unchanged.

Hardware for measurements: Apple M3 Pro (11 cores), Go 1.26,
`go test -bench -benchtime=3s -count=3`. Median across 3 runs.

- **`.Over(K)` aligned linear-scan fast path — 34% faster.**
  `overFastPathApplicable` (aligned + `SortedBy` starts with
  partition cols + `SortEnforced=true`) triggers a single-pass
  linear-scan reducer in place of the row→group-id hash-map path.
  3.73ms → 2.47ms on 100k-row / 100-group `Sum().Over("group")`.
  Composes end-to-end through the streaming executor —
  `withColumnExecOp` propagates the input plan node's
  `PartitionMetadata` to per-batch Frames.
- **Sort-merge Inner join fast path — 31% faster.**
  `canMergeJoin` (both sides `AlignedWith` + `SortedBy` starts with
  join key + `SortEnforced=true`) selects `sortMergeJoinExec` in
  place of `streamingJoinExec`. Two-pointer merge over encoded keys
  eliminates the hash-index build. 1.98ms → 1.36ms on 10k×10k
  Int64-keyed Inner join. Inner-only for v1; Left/Semi/Anti stay on
  the hash path.
- **Aligned `GroupBy.Agg` linear-scan fast path — 74% faster.**
  `groupByFastPathApplicable` triggers a linear-scan aggregate that
  detects group boundaries via composite-key comparison of
  consecutive rows — skips the `rowKeys []string` alloc, the
  `map[string][]int` group buffer, and the terminal `sort.Strings`
  order pass. 12.4ms → 3.25ms on 100k-row / 1k-group two-column-key
  `AggSum`. Sits after the existing `aggFast` single-primitive-key
  hot path (single-string-key 1BRC workloads keep their tuned
  performance); the new fast path lights up on shapes `aggFast`
  bails on (multi-column keys, First/Last, custom Fn).
- **Streaming hash-join build-side index cache — 49% faster.**
  `streamingJoinExec.buildIfNeeded` now builds the right-side hash
  index once alongside materializing the right Frame; `Next` reuses
  it per probe batch via the new `Frame.joinHashRightWithIndex`
  helper. Previously the exec called `Frame.Join` per batch, which
  rebuilt the full hash index each time (a real bug on any
  workload where the probe side spans multiple `defaultBatchRows`-
  sized batches). 48.1ms → 24.6ms on 200k probe × 100k build
  (4-probe-batch workload). Fires for every Inner/Left/Semi/Anti
  hash join — no alignment claim required.

## [0.1.1] — 2026-07-23

### Added

- **`kmlio` KMZ (zipped KML) support.** `ReadFile` / `WriteFile`
  auto-detect the format from the file extension (`.kmz` → zip
  archive with `doc.kml`); `Read` / `Write` accept
  `Format: FormatKMZ` for io.Reader / io.Writer flows. The reader
  prefers `doc.kml` but falls back to the first `.kml` entry so
  KMZs produced by other tools still parse.
- **`gobi.FromStructs[T]` / `gobi.ToStructs[T]`.** Round-trip
  between a slice of Go structs and a Frame using the same
  struct-tag conventions as csvio (`csv:"col"`, `geom:"true"`,
  `time:"layout"`). Supports every arrow-mappable Go type plus
  pointer-wrapped nullability.

### Changed

- `kmlio.ReadOptions` / `kmlio.WriteOptions` gained a `Format`
  field (`FormatAuto` / `FormatKML` / `FormatKMZ`). Previously
  empty stubs.

## [0.1.0] — 2026-07-22

First tagged release. Everything below is what a caller sees when
`go get`ting this module at `v0.1.0`.

### Core

- `Frame` + `Series` on top of Apache Arrow (`arrow-go/v18`), with
  eager and lazy execution paths sharing the same operator set.
- Expression IR (`gobi.Expr` / `gobi.ExprNode`) with fluent
  combinators (`Col`, `Lit`, `Custom`, arithmetic, comparison,
  logical, `Not`, `Alias`) — data, not code.
- `LazyFrame` with a rule-based optimizer (nine rules: FoldConstants,
  RemoveTrivialFilter, CombineFilters, PushFilterBelowProject,
  PushFilterBelowSort, ProjectionPushdown, PushPredicateToScan,
  CascadeEmpty, plus expression-simplification variants).
- Native streaming executor (`Compile` → `ExecOperator` tree):
  Filter / Project / WithColumn / Drop / Limit / ScanFrame / ScanFile
  stream natively. Streaming hash aggregate for built-in kinds.
  Streaming hash join for Inner / Left / Semi / Anti (Right / Full
  still materialize).
- Data-parallel parquet scan across row-groups (`parquetio.ReadOptions.ScanWorkers`).
- Partitioned parallel streaming aggregate (`resolveWorkers()` at
  Compile time). Fast paths for single-string-key and single-int-key
  groupings.

### DataFrame + Series ops

- Aggregations: `Count`, `Sum`, `Mean`, `Min`, `Max`, `First`,
  `Last`, `Std`, `Var`, `NUnique` — plus custom `Aggregator`
  interface for user-defined reductions.
- `Frame.Unique`, `Frame.ValueCounts`, `Series.Unique`, `Series.NUnique`.
- `Frame.Pivot(index, columns, values, agg)`.
- `Series.Shift(n)`, `Series.Diff(n)`.
- Set ops: `Frame.Concat` (variadic), `gobi.Concat`, `Frame.Union`,
  `Frame.Intersect`, `Frame.Difference`, plus `Series` counterparts.
  Null-equal semantics; type-mismatch errors carry a cast hint.
- Sort (multi-key, stable, nulls-last), Join (all six kinds),
  Explode, Head, Tail, Filter, Take, WithColumn, DropColumn.

### Geometry

- `Point`, `LineString`, `Polygon`, `MultiPoint`, `MultiLineString`,
  `MultiPolygon`, `GeometryCollection`. 2D + optional XYZ.
- Own WKB / WKT codec — no cgo, no GEOS.
- WGS84 ↔ Web Mercator ↔ all 120 UTM zones via Snyder / Redfearn
  formulas.
- Static Sort-Tile-Recursive R-tree with bbox + k-NN queries.
- Area, length, centroid, convex hull, Simplify (Douglas-Peucker),
  Buffer.

### IO subpackages

Every subpackage exposes a consistent `ReadOptions` + `WriteOptions`
struct and (where applicable) `ReadFile` / `WriteFile` / `ScanFile`
entry points.

- **`parquetio`** — Parquet + GeoParquet 1.1 read/write. Column
  projection, row-group predicate pushdown via footer stats,
  bloom-filter write. Parallel scan. `ScanFile` returns a LazyFrame
  with projection + predicate pushdown.
- **`csvio`** — Typed CSV via struct tags. `.gz` / `.zst` / `.bz2`
  auto-detect. Streaming callback API. `ScanFile[T]` returns a
  LazyFrame.
- **`geojsonio`** — Full RFC 7946 GeoJSON: every geometry type
  (Point, LineString, Polygon, MultiPoint, MultiLineString,
  MultiPolygon, GeometryCollection) with optional XYZ. Frame-level
  `ReadFile` / `WriteFile` / `ScanFile`. `.geojsonl` / `.ndjson`
  line-delimited streaming, auto-detected by extension.
- **`gpkgio`** — OGC GeoPackage 1.3 read/write via pure-Go
  `modernc.org/sqlite`. Batch-inserted (`pgx.CopyFrom` alternative
  via transactions), RTree spatial index maintained inline,
  spec-compliant metadata (`application_id`, `user_version`,
  `gpkg_spatial_ref_sys`, `gpkg_contents`, `gpkg_geometry_columns`,
  `gpkg_extensions`). Multi-layer files supported. `ScanFile`
  supports predicate pushdown via `gobi.ExprToSQL`.
- **`pgio`** — **BETA.** PostgreSQL + PostGIS via `pgx/v5` in
  native mode. `ReadQuery` / `ReadTable` / `ScanTable` for reads;
  `WriteTable` uses `pgx.CopyFrom` for 10-100× bulk-insert
  throughput. Geometry columns wrapped in `ST_AsEWKB` on read to
  preserve SRID. Integration tests are `//go:build integration`
  gated — run with `PGIO_TEST_DSN=postgres://...` against a
  PostGIS instance.
- **`kmlio`** — KML (OGC 12-007r2) read/write with Placemarks +
  ExtendedData. Empty `ReadOptions` / `WriteOptions` stubs
  reserved for future config.
- **`shpio`** — ESRI Shapefile read/write (`.shp` + `.shx` + `.dbf`
  - optional `.prj`). Empty `ReadOptions` / `WriteOptions` stubs.

### Cross-format

- `gobi.ExprToSQL(expr) (sql, args, ok)` — translates gobi.Expr
  trees to parameterized SQL fragments. Handles arithmetic +
  comparison + logical + NOT + Alias unwrap; rejects `Custom`
  nodes as untranslatable. Null-safe rewrite for `= NULL` →
  `IS NULL`. Consumed by gpkgio + pgio for predicate pushdown.
- `gobi.SplitConjuncts(expr)` — breaks an expression at top-level
  ANDs so translatable parts can be pushed while untranslatable
  parts stay in the executor.

### Design constraints

- **Pure Go, no cgo.** No GDAL, no GEOS, no libproj. SQLite via
  `modernc.org/sqlite` (pure-Go port). PostgreSQL via `pgx/v5`
  (pure-Go, no libpq).
- **No disk spilling.** If a working set doesn't fit in RAM, the
  process OOMs — that's the accepted failure mode.

### Known limitations (planned, not blocking v0.1.0)

- Polygon set operations (union / intersection / difference),
  dissolve, clip — not implemented. Blocked on a pure-Go polygon
  clipping decision (Martinez-Rueda hand-roll vs adopting an
  existing library).
- Streaming Right / Full joins — materialize their build side
  today. A two-phase streaming variant is possible but hasn't
  landed.
- Vectorized numeric accumulator kernels — deferred until Go
  1.27's stdlib `simd` package ships arm64 support (August 2026).
