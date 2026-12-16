package parquetio

import (
	"os"
	"runtime"
	"slices"

	"github.com/apache/arrow-go/v18/parquet/file"

	"github.com/zoobst/gobi"
)

// countRowGroups is path's row-group count: from opts.Metadata when
// set (no I/O, as for the reads it partitions), else from the footer.
// ok is false when the footer can't be read: the serial path then
// surfaces the real error at Collect time.
func countRowGroups(path string, opts *ReadOptions) (int, bool) {
	if opts != nil && opts.Metadata != nil {
		return opts.Metadata.NumRowGroups(), true
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	pf, err := file.NewParquetReader(f)
	if err != nil {
		return 0, false
	}
	defer pf.Close()
	return pf.NumRowGroups(), true
}

// partitionRowGroups peeks at path's row-group count and splits it
// into `workers` contiguous ranges. Each range gets its own read
// closure that runs the source's chunked read restricted to that range
// via ReadOptions.RowGroups.
//
// Returns nil when parallel scan doesn't apply: file can't be
// opened (bubble the real error at Collect via the serial path),
// only one row-group present, or ScanWorkers explicitly set to 1.
//
// Worker count resolution:
//
//	opts.ScanWorkers == 0 → runtime.GOMAXPROCS(0), capped at NumRowGroups
//	opts.ScanWorkers == 1 → nil (caller falls back to serial WithStreamRead)
//	opts.ScanWorkers >= 2 → min(opts.ScanWorkers, NumRowGroups)
func partitionRowGroups(path string, opts *ReadOptions) []func(cb func(*gobi.Frame) error) error {
	return partitionSourceRowGroups(fileSource(path), opts)
}

// partitionSourceRowGroups is partitionRowGroups for any scan source.
func partitionSourceRowGroups(src scanSource, opts *ReadOptions) []func(cb func(*gobi.Frame) error) error {
	// The row groups to read: the caller's explicit ReadOptions.RowGroups
	// when set (in their order; a bad index surfaces from the worker
	// that gets it, as it would serially), else every group.
	var groups []int
	if opts != nil && len(opts.RowGroups) > 0 {
		groups = opts.RowGroups
	} else {
		numRG, ok := src.rowGroups(opts)
		if !ok {
			return nil
		}
		groups = make([]int, numRG)
		for i := range groups {
			groups[i] = i
		}
	}

	workers := effectiveScanWorkers(opts, len(groups))
	if workers <= 1 {
		return nil
	}

	subs := make([]func(cb func(*gobi.Frame) error) error, workers)
	perWorker := len(groups) / workers
	remainder := len(groups) % workers

	start := 0
	for i := range workers {
		end := start + perWorker
		if i < remainder {
			end++ // spread the odd row-groups across the first few workers
		}
		rgs := slices.Clone(groups[start:end])
		subs[i] = func(cb func(*gobi.Frame) error) error {
			// Copy opts so we can override RowGroups without racing
			// with sibling workers (opts.ScanWorkers is int, safe
			// to read; but we don't want to write to a shared opts).
			workerOpts := ReadOptions{}
			if opts != nil {
				workerOpts = *opts
			}
			workerOpts.RowGroups = rgs
			// Streaming aggregate/filter/project downstream doesn't
			// care about batch order across workers — no need to
			// preserve it here.
			return src.chunks(&workerOpts, cb)
		}
		start = end
	}
	return subs
}

// effectiveScanWorkers resolves the actual worker count from
// ReadOptions.ScanWorkers + the file's row-group count. See
// ReadOptions.ScanWorkers for the resolution rules.
func effectiveScanWorkers(opts *ReadOptions, numRowGroups int) int {
	if numRowGroups < 2 {
		return 1
	}
	requested := 0
	if opts != nil {
		requested = opts.ScanWorkers
	}
	switch requested {
	case 0:
		// Auto: use all cores, capped at row-group count.
		w := min(runtime.GOMAXPROCS(0), numRowGroups)
		return w
	case 1:
		return 1
	default:
		if requested > numRowGroups {
			return numRowGroups
		}
		return requested
	}
}
