package gobi

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/memory"
)

// LazyFrame is a Frame that hasn't been computed yet — a chain of
// operations expressed as a plan tree. Building a LazyFrame does no
// work; each fluent method appends a node to the plan. Call Collect()
// to actually run it.
//
// Today (Slice 1 of Layer 2-3) Collect() dispatches each plan node to
// the existing eager Frame methods. There is no optimizer yet — a
// LazyFrame chain runs at exactly the same speed as the equivalent
// eager code. The value here is API shape:
//
//   - Inspect a plan without running it: Explain() / Schema().
//   - Compose complex pipelines without naming intermediate Frames.
//   - Ready surface for Layer 4 optimizer passes and Layer 6
//     vectorized executor.
type LazyFrame struct {
	plan LogicalPlan
}

// Lazy wraps f in a LazyFrame anchored at a Scan[frame] leaf. Fluent
// operations on the returned LazyFrame append nodes to the plan;
// Collect() replays them against f.
func (f *Frame) Lazy() *LazyFrame {
	return &LazyFrame{plan: &scanFrameNode{frame: f}}
}

// NewLazyFrame constructs a LazyFrame from an arbitrary LogicalPlan.
// Reserved for advanced users building their own plan trees (custom
// scan nodes, plan-tree rewrites). Most callers should use
// Frame.Lazy() and the fluent builders.
func NewLazyFrame(plan LogicalPlan) *LazyFrame {
	return &LazyFrame{plan: plan}
}

// Plan returns the underlying plan tree. Used by tree walkers and by
// tests exercising plan structure directly.
func (lf *LazyFrame) Plan() LogicalPlan { return lf.plan }

// -----------------------------------------------------------------------------
// Fluent builders
// -----------------------------------------------------------------------------

// Filter appends a Filter node. cond must produce a Boolean Series
// when evaluated; the error surfaces at Collect() time, not here.
func (lf *LazyFrame) Filter(cond Expr) *LazyFrame {
	return &LazyFrame{plan: &filterNode{input: lf.plan, cond: cond}}
}

// Select appends a Project node — the resulting LazyFrame contains
// only the columns produced by exprs, in that order. Each expression's
// output column name comes from Namer.OutputName if the expression
// has one (Col("id") → "id", something.Alias("x") → "x"); otherwise
// a positional default ("expr_0", "expr_1", ...) is used.
//
// Zero expressions is a valid but empty Select — the resulting Frame
// has 0 columns. Add an Alias if you want a non-default output name
// for computed columns.
func (lf *LazyFrame) Select(exprs ...Expr) *LazyFrame {
	return &LazyFrame{plan: newProjectNode(lf.plan, exprs)}
}

// SelectCols is a name-based shorthand for Select — picks the given
// columns from the input plan, in the given order. Equivalent to
// Select(Col(names[0]), Col(names[1]), ...).
//
// Also handles column reordering: SelectCols("b", "a") returns a
// LazyFrame whose output has "b" before "a". Missing columns surface
// at Collect() (colRefNode's Eval reports the not-found error).
func (lf *LazyFrame) SelectCols(names ...string) *LazyFrame {
	exprs := make([]Expr, len(names))
	for i, n := range names {
		exprs[i] = Col(n)
	}
	return lf.Select(exprs...)
}

// Rename appends a Rename step that changes the column named old to
// new, preserving column order and buffers. Missing old surfaces
// ErrColumnNotFound at Collect(). Same-name rename (old == new) is a
// no-op.
func (lf *LazyFrame) Rename(old, new string) *LazyFrame {
	if old == new {
		return lf
	}
	return &LazyFrame{plan: newRenameNode(lf.plan, old, new)}
}

// WithColumn appends a WithColumn node. If a column named name
// already exists at this point in the plan, it will be replaced;
// otherwise the new column is appended.
func (lf *LazyFrame) WithColumn(name string, e Expr) *LazyFrame {
	return &LazyFrame{plan: newWithColumnNode(lf.plan, name, e)}
}

// Limit appends a Limit node that keeps the first n rows. Negative
// or zero n produces an empty result at Collect() time.
func (lf *LazyFrame) Limit(n int) *LazyFrame {
	return &LazyFrame{plan: &limitNode{input: lf.plan, n: n}}
}

// SortBy appends a Sort node. Semantics match Frame.SortBy: multi-key
// stable, nulls-last, direction per-key.
func (lf *LazyFrame) SortBy(keys ...SortKey) *LazyFrame {
	return &LazyFrame{plan: &sortNode{input: lf.plan, keys: keys}}
}

// GroupBy returns a lazy group-by builder. Chain .Agg(aggs...) to get
// back a LazyFrame whose Collect() runs Frame.GroupBy(keys...).Agg(aggs...).
//
// The two-step shape mirrors the eager API — no ambiguity about what
// gb, err := lf.GroupBy(...) means (there's no error return here,
// missing keys surface at Collect).
func (lf *LazyFrame) GroupBy(keys ...string) *LazyGroupBy {
	return &LazyGroupBy{plan: lf.plan, keys: keys}
}

// Join appends a Join node combining lf and right on (leftKey,
// rightKey). Semantics match Frame.Join for all six JoinType values;
// see that method's documentation for null-key handling and key-
// coalescing on Right/Full joins.
func (lf *LazyFrame) Join(right *LazyFrame, leftKey, rightKey string, kind JoinType) *LazyFrame {
	return &LazyFrame{plan: newJoinNode(lf.plan, right.plan, leftKey, rightKey, kind)}
}

// DropColumn appends a Drop node. If the named column is missing at
// Collect time, the underlying Frame.DropColumn surfaces
// ErrColumnNotFound.
func (lf *LazyFrame) DropColumn(name string) *LazyFrame {
	return &LazyFrame{plan: newDropNode(lf.plan, name)}
}

// Head returns the first n rows. Alias for Limit — the plan node is
// the same. Kept as a separate method for pandas-shaped ergonomics.
func (lf *LazyFrame) Head(n int) *LazyFrame { return lf.Limit(n) }

// Tail returns the last n rows. Unlike Head, this cannot be
// implemented as a plain Limit — offset depends on the total row
// count, which isn't known until the input has been materialized.
// Dispatches to Frame.Tail at Collect time.
func (lf *LazyFrame) Tail(n int) *LazyFrame {
	return &LazyFrame{plan: &tailNode{input: lf.plan, n: n}}
}

// Explode appends an Explode node — one row per component of the named
// geometry or list column. Semantics match Frame.Explode: multi-part
// geometries expand to their constituents; List<T> columns expand to
// one row per element, with null/empty lists producing a single output
// row with a null element (polars-parity); non-exploded columns are
// duplicated across the expansion.
//
// The exploded column's output type is the list element type for
// List<T> columns, or unchanged for geometry columns (Binary/WKB with
// the multi-part reduced to a single part). Errors for non-exploded-
// able column types surface at Collect().
func (lf *LazyFrame) Explode(col string) *LazyFrame {
	return &LazyFrame{plan: newExplodeNode(lf.plan, col)}
}

// LazyGroupBy is the intermediate builder returned by
// LazyFrame.GroupBy. Agg closes the group-by out into a LazyFrame;
// Unordered sets an option first.
type LazyGroupBy struct {
	plan      LogicalPlan
	keys      []string
	unordered bool
}

// Unordered lets the result's rows come out in any order instead of
// sorted by key, which saves sorting the groups — worthwhile when
// there are many and the caller sorts or indexes the result itself.
// The order is unspecified and may change between versions; values
// and schema are the same as the sorted form.
func (lg *LazyGroupBy) Unordered() *LazyGroupBy {
	out := *lg
	out.unordered = true
	return &out
}

// Agg attaches the given aggregations and returns a LazyFrame whose
// output schema is [group keys...] + [agg outputs...] in the order
// given. Naming, type mapping, and null semantics match the eager
// GroupBy.Agg.
func (lg *LazyGroupBy) Agg(aggs ...Aggregation) *LazyFrame {
	n := newAggregateNode(lg.plan, lg.keys, aggs)
	n.unordered = lg.unordered
	return &LazyFrame{plan: n}
}

// -----------------------------------------------------------------------------
// Introspection
// -----------------------------------------------------------------------------

// Schema returns the plan's output schema without executing anything.
// For plans that involve type inference (Project, WithColumn), fields
// whose expressions can't be statically typed are reported with a
// nil Type — Collect() will surface the underlying evaluation error.
func (lf *LazyFrame) Schema() *arrow.Schema {
	return lf.plan.Schema()
}

// PartitionMetadata returns the partition claim on this LazyFrame's
// output, or nil if no claim has been made. The claim is derived
// from the root plan node — scan sources populate it at
// construction time (see NewScanNode's WithPartitionMetadata
// option), intermediate nodes propagate it via rules landing in
// step 2 of the v0.3.0 plan.
//
// Consumers of this method today are primarily test code and
// debugging; the alignment predicate that decides whether
// .Over(K) / Join(K) / GroupBy(K) can skip shuffle lands in step
// 3-4 of the v0.3.0 plan. Users composing hand-annotated claims
// go through LazyFrame.WithPartitionAssertion (step 3).
func (lf *LazyFrame) PartitionMetadata() *PartitionMetadata {
	return lf.plan.PartitionMetadata()
}

// WithPartitionAssertion attaches user-provided PartitionMetadata to
// the LazyFrame. Enables partition-aware operators (.Over(K), future
// partition-wise Join / GroupBy) on sources whose partitioning can't
// be inferred automatically — RawUnload / RawCTAS in athenaio,
// hand-crafted parquet scans, custom UDFs that write partitioned
// output.
//
// Only narrowing is allowed. The assertion must:
//   - Match the input's Columns exactly (can't change what's
//     partitioned on).
//   - Match the input's HashFn exactly (can't change hash function).
//   - Provide a SortedBy that's a (possibly empty) prefix of the
//     input's SortedBy. A writer that enforced [a, b, c] as a lex
//     sort also enforced [a, b] as a prefix, so shorter prefixes are
//     narrowings; different columns or reorderings are not.
//   - Downgrade SortEnforced from true to false, or leave it. It may
//     not upgrade false → true (that would be a stronger claim than
//     the source made).
//
// Nil input claim → any assertion allowed (opaque source, user owns
// the whole claim). Nil assertion → always allowed (narrows any
// claim to "no claim").
//
// User owns correctness. gobi never verifies the assertion against
// actual data. A wrong assertion produces wrong window results with
// no visible error.
func (lf *LazyFrame) WithPartitionAssertion(assertion *PartitionMetadata) (*LazyFrame, error) {
	if err := validateAssertion(lf.plan.PartitionMetadata(), assertion); err != nil {
		return nil, err
	}
	return NewLazyFrame(&partitionAssertionNode{
		input:     lf.plan,
		assertion: assertion,
	}), nil
}

// Explain returns a human-readable representation of the plan tree.
// Deepest node first (which is how the tree evaluates: bottom-up).
// Handy for debugging what a chain of fluent methods actually built.
//
// Example:
//
//	Limit(1000)
//	  Project(col("id"), (col("value") * lit(1.08)) AS "usd")
//	    Filter((col("value") > lit(100)))
//	      Scan[frame](500 rows × 3 cols)
func (lf *LazyFrame) Explain() string {
	var sb strings.Builder
	explainPlan(lf.plan, &sb, 0)
	return sb.String()
}

func explainPlan(p LogicalPlan, sb *strings.Builder, depth int) {
	for range depth {
		sb.WriteString("  ")
	}
	sb.WriteString(p.String())
	sb.WriteByte('\n')
	for _, c := range p.Children() {
		explainPlan(c, sb, depth+1)
	}
}

// -----------------------------------------------------------------------------
// Collect: walk the plan bottom-up, dispatching each node to the
// eager engine. Errors from any node propagate up the walk.
// -----------------------------------------------------------------------------

// Collect materializes the LazyFrame into a concrete *Frame. Runs
// the default optimizer, compiles the plan into a tree of
// ExecOperators, and drives execution via the streaming executor.
//
// Streaming operators (Filter, Project, WithColumn, Drop, Limit)
// pull one batch at a time; blocking operators (Sort, Aggregate,
// Join, Tail) buffer their input to a Frame and delegate to the
// eager engine. Peak memory is bounded to one batch per streaming
// node plus the accumulated Frame at each blocking node.
//
// This is where errors surface: bad expressions, type mismatches,
// unknown columns, scan failures.
func (lf *LazyFrame) Collect() (*Frame, error) {
	plan := Optimize(lf.plan)
	op, err := Compile(plan)
	if err != nil {
		return nil, err
	}
	f, err := Execute(context.Background(), op)
	if err != nil {
		return nil, err
	}
	// Propagate the plan-proved PartitionMetadata claim onto the
	// returned Frame so downstream `frame.Lazy()` chains inherit the
	// alignment context. Without this, Over / GroupBy / Join on the
	// re-lifted LazyFrame fall through to the general (unaligned)
	// path even though the plan already proved contiguity —
	// silently pessimizing hot paths across a Collect boundary.
	// CollectRaw's collectPlan already does the same (see
	// PartitionMetadata's docstring); this brings Collect into
	// agreement.
	//
	// Callers who want to strip the claim can call
	// f.WithPartitionMeta(nil) — cheap opt-out for the rare case
	// where the caller mutates the frame in ways that invalidate
	// the claim before re-lifting.
	if f != nil {
		if meta := plan.PartitionMetadata(); meta != nil {
			f.WithPartitionMeta(meta)
		}
	}
	return f, nil
}

// CollectChunksFunc executes the plan like Collect but hands each
// record batch to fn as it is produced, instead of concatenating them
// into one Frame — so a pipeline of streaming operators (scan,
// Filter, Select, WithColumn, Limit, …) runs in roughly one batch of
// memory, and its output can go straight to a writer
// (parquetio.Sink). Blocking operators (SortBy, GroupBy, Join, Tail)
// still gather their whole input before emitting.
//
// Batches arrive in the executor's order — for a parallel scan that
// isn't file order (as with Collect). Empty batches are skipped. Each
// Frame is released after fn returns; call Retain inside fn to keep
// one. An error from fn stops execution and comes back wrapped in
// ErrChunksAborted; an execution error is returned as-is.
func (lf *LazyFrame) CollectChunksFunc(fn func(*Frame) error) error {
	return lf.CollectChunksFuncContext(context.Background(), fn)
}

// CollectChunksFuncContext is CollectChunksFunc with a context:
// canceling ctx stops the scan and returns ctx's error. A nil return
// means the plan ran to its end with ctx still live; cancellation
// that arrives while the last of it runs is reported, even when every
// batch had already reached fn or there were none.
func (lf *LazyFrame) CollectChunksFuncContext(ctx context.Context, fn func(*Frame) error) error {
	plan := Optimize(lf.plan)
	op, err := Compile(plan)
	if err != nil {
		return err
	}
	defer op.Close()
	meta := plan.PartitionMetadata()
	for {
		// Checked here as well as inside the operators: one that is
		// already exhausted (a satisfied Limit) reports EOF without
		// looking at ctx, and a canceled run must not read as success.
		if err := ctx.Err(); err != nil {
			return err
		}
		batch, err := op.Next(ctx)
		if err == io.EOF {
			// And once more at the end: the operators look at ctx
			// before they work, not after, so a plan canceled during
			// its last step (a blocking operator's compute, a scan's
			// final read) still ends in EOF. With no batch left to
			// bring control back to the check above, this is the only
			// place that sees it.
			return ctx.Err()
		}
		if err != nil {
			return err
		}
		if batch == nil {
			continue
		}
		if batch.NumRows() == 0 {
			batch.Release()
			continue
		}
		frame, err := batchToFrame(batch)
		batch.Release()
		if err != nil {
			return err
		}
		if meta != nil {
			frame.WithPartitionMeta(meta)
		}
		cbErr := fn(frame)
		frame.Release()
		if cbErr != nil {
			return fmt.Errorf("%w: %w", ErrChunksAborted, cbErr)
		}
	}
}

// CollectRaw skips both the optimizer AND the streaming executor,
// executing the plan tree via the bottom-up whole-Frame walker
// used before Layer 6. Useful for debugging optimizer bugs, for
// benchmarks that isolate the eager engine's cost, and as a
// correctness oracle for the executor's tests. Prefer Collect for
// real use.
func (lf *LazyFrame) CollectRaw() (*Frame, error) {
	return collectPlan(lf.plan)
}

// Optimize returns the optimizer-rewritten plan without executing.
// Inspection aid: pair with String() / Explain() to see what a chain
// of fluent methods reduces to.
func (lf *LazyFrame) Optimize() LogicalPlan { return Optimize(lf.plan) }

// ExplainOptimized returns the Explain output for the plan tree
// after the default rule set has been applied.
func (lf *LazyFrame) ExplainOptimized() string {
	var sb strings.Builder
	explainPlan(Optimize(lf.plan), &sb, 0)
	return sb.String()
}

// collectPlan is the recursive CollectRaw walker. It attaches each
// plan node's PartitionMetadata to the emitted Frame so downstream
// consumers (Over's aligned fast path, future partition-wise
// operators) can see the claim at expression-eval time. The primary
// Collect path goes through Compile+Execute and threads metadata via
// each executor op's inputMeta field (see withColumnExecOp) — this
// wrapper covers the CollectRaw / debug-benchmark path with the same
// contract.
func collectPlan(p LogicalPlan) (*Frame, error) {
	f, err := collectPlanRaw(p)
	if err != nil {
		return nil, err
	}
	if f != nil {
		f.WithPartitionMeta(p.PartitionMetadata())
	}
	return f, nil
}

func collectPlanRaw(p LogicalPlan) (*Frame, error) {
	switch n := p.(type) {
	case *scanFrameNode:
		return n.frame, nil
	case *filterNode:
		f, err := collectPlan(n.input)
		if err != nil {
			return nil, err
		}
		return f.FilterExpr(n.cond)
	case *projectNode:
		f, err := collectPlan(n.input)
		if err != nil {
			return nil, err
		}
		return executeSelect(f, n.exprs)
	case *withColumnNode:
		f, err := collectPlan(n.input)
		if err != nil {
			return nil, err
		}
		return f.WithColumnExpr(n.name, n.expr)
	case *limitNode:
		f, err := collectPlan(n.input)
		if err != nil {
			return nil, err
		}
		if n.n <= 0 {
			// Frame.Head(0) treats 0 as the default (5), which is wrong
			// for a lazy Limit(0). Return a same-schema empty frame via
			// take-with-no-indexes instead.
			return f.take(nil)
		}
		return f.Head(n.n), nil
	case *sortNode:
		f, err := collectPlan(n.input)
		if err != nil {
			return nil, err
		}
		return f.SortBy(n.keys...)
	case *aggregateNode:
		f, err := collectPlan(n.input)
		if err != nil {
			return nil, err
		}
		gb, err := f.GroupBy(n.keys...)
		if err != nil {
			return nil, err
		}
		return gb.Agg(n.aggs...)
	case *joinNode:
		left, err := collectPlan(n.input)
		if err != nil {
			return nil, err
		}
		right, err := collectPlan(n.right)
		if err != nil {
			return nil, err
		}
		return left.Join(right, n.leftKey, n.rightKey, n.kind)
	case *dropNode:
		f, err := collectPlan(n.input)
		if err != nil {
			return nil, err
		}
		return f.DropColumn(n.name)
	case *tailNode:
		f, err := collectPlan(n.input)
		if err != nil {
			return nil, err
		}
		if n.n <= 0 {
			return f.Tail(0), nil
		}
		return f.Tail(n.n), nil
	case *explodeNode:
		f, err := collectPlan(n.input)
		if err != nil {
			return nil, err
		}
		return f.Explode(n.name)
	case *renameNode:
		f, err := collectPlan(n.input)
		if err != nil {
			return nil, err
		}
		return f.Rename(n.old, n.new)
	case *scanFileNode:
		if n.read == nil {
			return nil, fmt.Errorf("gobi: scanFileNode has no read function")
		}
		return n.read()
	case *emptyNode:
		return emptyFrame(n.Schema())
	case *partitionAssertionNode:
		// Runtime-transparent — the assertion only affects
		// PartitionMetadata; row-level output equals the input.
		return collectPlan(n.input)
	}
	return nil, fmt.Errorf("gobi: collectPlan: unknown node %T", p)
}

// emptyFrame constructs a zero-row Frame matching schema. Produced by
// Collect when an emptyNode is reached (a Filter(false) that the
// optimizer folded away).
func emptyFrame(schema *arrow.Schema) (*Frame, error) {
	pool := memory.DefaultAllocator
	fields := schema.Fields()
	cols := make([]arrow.Column, len(fields))
	for i, f := range fields {
		b := array.NewBuilder(pool, f.Type)
		defer b.Release()
		arr := b.NewArray()
		chunked := arrow.NewChunked(f.Type, []arrow.Array{arr})
		cols[i] = *arrow.NewColumn(f, chunked)
		arr.Release()
		chunked.Release()
	}
	return NewFrame(schema, cols)
}

// executeSelect is the eager engine for a Project node. Evaluates
// each Expr against f, gathers the resulting Series as columns, and
// assembles a new Frame with just those columns.
//
// Naming rules match projectNode's schema computation: Namer nodes
// win, everything else falls back to expr_N positional.
func executeSelect(f *Frame, exprs []Expr) (*Frame, error) {
	if len(exprs) == 0 {
		// Consistent with an empty Project — no columns, same row count.
		schema := arrow.NewSchema(nil, schemaMetadataPtr(f.Schema()))
		return NewFrame(schema, nil)
	}
	outFields := make([]arrow.Field, len(exprs))
	outCols := make([]arrow.Column, len(exprs))
	for i, e := range exprs {
		if e.node == nil {
			return nil, fmt.Errorf("gobi: Select expression %d is nil", i)
		}
		s, err := e.node.Eval(f)
		if err != nil {
			return nil, fmt.Errorf("gobi: Select[%d]: %w", i, err)
		}
		name := exprOutputName(e, i)
		s = markNullable(renameSeries(s, name))
		outFields[i] = s.field
		outCols[i] = *arrow.NewColumn(s.field, s.col.Data())
	}
	schema := arrow.NewSchema(outFields, schemaMetadataPtr(f.Schema()))
	return NewFrame(schema, outCols)
}
