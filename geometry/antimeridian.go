package geometry

import (
	"errors"
	"fmt"
	"math"
	"slices"
)

// ErrAntimeridianCrossing indicates that an operation received a
// geographic-CRS geometry whose vertices span the ±180° meridian and
// cannot be interpreted correctly under gobi's cartesian primitives
// without pre-splitting. Callers should either
//   - route through SplitAtAntimeridian, or
//   - reproject to a projected CRS that avoids the discontinuity.
var ErrAntimeridianCrossing = errors.New("geometry: geometry crosses the antimeridian")

// CrossesAntimeridian reports whether any adjacent vertex pair in g has
// |Δlon| > 180°, which under WGS84 interpretation means the edge
// between them wraps around the ±180° meridian. Returns false for
// projected-CRS inputs (the concept doesn't apply) and for empty
// geometries. Assumes X = longitude, Y = latitude in degrees, matching
// WKB convention.
func CrossesAntimeridian(g Geometry) bool {
	if g == nil {
		return false
	}
	if c := g.CRS(); !c.Zero() && c.Projected() {
		return false
	}
	crossed := false
	forEachSegment(g, func(a, b Point) {
		if crossed {
			return
		}
		if math.Abs(b.X-a.X) > 180 {
			crossed = true
		}
	})
	return crossed
}

// AntimeridianCrossings returns the (lon=±180, lat) points at which g's
// boundary crosses the antimeridian, in the order encountered while
// walking edges. Each physical crossing produces ONE entry (at lon
// matching the edge's starting side); callers building split output
// should mirror to the opposite side themselves.
func AntimeridianCrossings(g Geometry) []Point {
	if g == nil {
		return nil
	}
	if c := g.CRS(); !c.Zero() && c.Projected() {
		return nil
	}
	var out []Point
	forEachSegment(g, func(a, b Point) {
		if lat, ok := antimeridianCrossingLat(a, b); ok {
			side := 180.0
			if a.X < 0 {
				side = -180.0
			}
			out = append(out, Point{X: side, Y: lat, CRSValue: g.CRS()})
		}
	})
	return out
}

// SplitAtAntimeridian returns g split into components that each lie on
// one side of the ±180° meridian. Where an edge crosses it, the edge is
// cut at (±180, interpolated latitude), with Z interpolated too.
// Inputs that don't cross pass through unchanged.
//
// Supported types: LineString → MultiLineString, MultiLineString →
// MultiLineString, Polygon → MultiPolygon, MultiPolygon → MultiPolygon.
// Point / MultiPoint pass through unchanged. GeometryCollection recurses
// into components.
//
// Polygons may cross any even number of times, and so may their holes:
// a hole that crosses becomes a notch in the parts it cuts. A polygon
// whose exterior goes around a pole (it crosses an odd number of times,
// like H3's polar cells) is closed through that pole: the one on the
// side of its average latitude. Vertices exactly on ±180° and polygons
// that also span the prime meridian are fine.
//
// Errors: a ring that winds around the globe more than once, or a hole
// that goes around a pole (both wrap ErrAntimeridianCrossing).
func SplitAtAntimeridian(g Geometry) (Geometry, error) {
	if g == nil {
		return nil, nil
	}
	if !CrossesAntimeridian(g) {
		return g, nil
	}
	switch t := g.(type) {
	case Point, MultiPoint:
		return t, nil // points can't span the antimeridian
	case LineString:
		return splitLineStringAtAntimeridian(t), nil
	case MultiLineString:
		out := make([]LineString, 0, len(t.Lines))
		for _, l := range t.Lines {
			if !CrossesAntimeridian(l) {
				out = append(out, l)
				continue
			}
			mls := splitLineStringAtAntimeridian(l)
			out = append(out, mls.Lines...)
		}
		return MultiLineString{Lines: out, CRSValue: t.CRSValue, HasZ: t.HasZ}, nil
	case Polygon:
		return splitPolygonAtAntimeridian(t)
	case MultiPolygon:
		out := make([]Polygon, 0, len(t.Polygons))
		for _, p := range t.Polygons {
			p.CRSValue = t.CRSValue
			if !CrossesAntimeridian(p) {
				out = append(out, p)
				continue
			}
			mp, err := splitPolygonAtAntimeridian(p)
			if err != nil {
				return nil, err
			}
			out = append(out, mp.Polygons...)
		}
		return MultiPolygon{Polygons: out, CRSValue: t.CRSValue, HasZ: t.HasZ}, nil
	case GeometryCollection:
		out := make([]Geometry, 0, len(t.Geometries))
		for _, inner := range t.Geometries {
			s, err := SplitAtAntimeridian(inner)
			if err != nil {
				return nil, err
			}
			out = append(out, s)
		}
		return GeometryCollection{Geometries: out, CRSValue: t.CRSValue, HasZ: t.HasZ}, nil
	}
	return g, nil
}

// antimeridianCrossingLat returns the latitude at which the edge from
// a to b crosses ±180°, computed by linear interpolation along the
// "short-path" edge (i.e. the one that actually crosses the
// antimeridian, not the long way through the prime meridian). ok is
// false if the edge does not cross.
func antimeridianCrossingLat(a, b Point) (float64, bool) {
	dlon := b.X - a.X
	if math.Abs(dlon) <= 180 {
		return 0, false
	}
	// Unwrap: replace b's longitude with the one on the "same side"
	// as a plus a shift of ±360, whichever makes |b'-a| <= 180.
	var bLon float64
	if a.X > b.X {
		bLon = b.X + 360 // going east
	} else {
		bLon = b.X - 360 // going west
	}
	// Target antimeridian for interpolation is the one nearest a.X.
	targetLon := 180.0
	if a.X < 0 {
		targetLon = -180.0
	}
	t := (targetLon - a.X) / (bLon - a.X)
	return a.Y + float64(t*(b.Y-a.Y)), true
}

// Splitting works on unwrapped longitudes: along a ring or line, each
// vertex's longitude is moved by a multiple of 360° to within 180° of
// the previous one, so the geometry is continuous and the antimeridian
// becomes the lines lon = 180 + 360k. Cutting at those lines, and only
// those, means the sign of a longitude never matters: the prime
// meridian isn't special, and a vertex exactly on ±180° is a point on
// the cut rather than two crossings.

// unwrapped returns pts with continuous longitudes (see above), starting
// from pts[0]'s, and how many times over it went around the globe east
// (negative: west) by its end. Each longitude is its own plus a whole
// multiple of 360°, so a closed ring that doesn't go around ends exactly
// where it started. An edge of exactly 180° is left as it is.
func unwrapped(pts []Point) (out []Point, turns int) {
	out = make([]Point, len(pts))
	copy(out, pts)
	for i := 1; i < len(out); i++ {
		for {
			x := pts[i].X + float64(360*float64(turns))
			switch d := x - out[i-1].X; {
			case d > 180:
				turns--
				continue
			case d < -180:
				turns++
				continue
			}
			out[i].X = x
			break
		}
	}
	return out, turns
}

// lonWindow is the k for which unwrapped longitude x lies in
// [-180 + 360k, 180 + 360k): the copy of the world x is in.
func lonWindow(x float64) int { return int(math.Floor((x + 180) / 360)) }

// onCut reports whether unwrapped longitude x is on the antimeridian.
func onCut(x float64) bool { return math.Mod(math.Abs(x-180), 360) == 0 }

// cutPoint is where the unwrapped edge a → b meets lon = cut, with Y
// and Z interpolated.
func cutPoint(a, b Point, cut float64) Point {
	t := (cut - a.X) / (b.X - a.X)
	p := a
	p.X = cut
	p.Y = a.Y + float64(t*(b.Y-a.Y))
	if a.HasZ || b.HasZ {
		p.Z = a.Z + float64(t*(b.Z-a.Z))
	}
	return p
}

// inWindow returns p moved into the real-world longitudes of window k.
func inWindow(p Point, k int) Point {
	p.X -= float64(360 * float64(k))
	return p
}

// appendDistinct appends p unless it repeats the last point (in X and
// Y): cutting at a vertex already on the meridian would otherwise make
// a zero-length edge.
func appendDistinct(pts []Point, p Point) []Point {
	if n := len(pts); n > 0 && pts[n-1].X == p.X && pts[n-1].Y == p.Y {
		return pts
	}
	return append(pts, p)
}

// cutPath walks the unwrapped path u from window k, cutting it where it
// crosses the antimeridian. It returns the pieces in order, each in
// real-world longitudes (a cut is at +180 on the west piece of the edge
// and -180 on the east one), and the window it ends in.
func cutPath(u []Point, k int) (pieces [][]Point, end int) {
	cur := []Point{inWindow(u[0], k)}
	for i := 1; i < len(u); i++ {
		a, b := u[i-1], u[i]
		for {
			lo, hi := -180+float64(360*float64(k)), 180+float64(360*float64(k))
			var cut float64
			next := k
			switch {
			case b.X > hi:
				cut, next = hi, k+1
			case b.X < lo:
				cut, next = lo, k-1
			}
			if next == k {
				break
			}
			p := cutPoint(a, b, cut)
			cur = appendDistinct(cur, inWindow(p, k))
			pieces = append(pieces, cur)
			k = next
			cur = []Point{inWindow(p, k)}
		}
		cur = appendDistinct(cur, inWindow(b, k))
	}
	return append(pieces, cur), k
}

// splitLineStringAtAntimeridian cuts l where it crosses the
// antimeridian, into a MultiLineString of pieces that each lie on one
// side. A vertex on ±180° stays with the piece it belongs to.
func splitLineStringAtAntimeridian(l LineString) MultiLineString {
	if len(l.Points) < 2 {
		return MultiLineString{Lines: []LineString{l}, CRSValue: l.CRSValue, HasZ: l.HasZ}
	}
	u, _ := unwrapped(l.Points)
	// A line starting on the meridian starts on the side it heads to.
	k := lonWindow(u[0].X)
	if i := slices.IndexFunc(u, func(p Point) bool { return !onCut(p.X) }); i >= 0 {
		k = lonWindow(u[i].X)
	}
	pieces, _ := cutPath(u, k)
	var lines []LineString
	for _, pts := range pieces {
		if len(pts) >= 2 {
			lines = append(lines, LineString{Points: pts, CRSValue: l.CRSValue, HasZ: l.HasZ})
		}
	}
	return MultiLineString{Lines: lines, CRSValue: l.CRSValue, HasZ: l.HasZ}
}

// splitPolygonAtAntimeridian splits p into a MultiPolygon whose parts
// each lie on one side of ±180°.
//
//  1. Each ring is unwrapped (see above) and oriented: exterior
//     counter-clockwise, holes clockwise, so the inside is always on
//     the left. An exterior whose unwrapped longitudes end 360° from
//     where they began goes around a pole (a polar cap, such as H3's
//     polar cells): it's closed through that pole, the one on the side
//     of its average latitude, first.
//  2. Rings are cut where they cross the antimeridian. A ring that
//     doesn't cross stays whole (moved to real-world longitudes).
//  3. The pieces on each side of the meridian are joined into rings by
//     walking along it from a piece's end to the next piece's start,
//     keeping the inside on the left. Holes that cross become notches
//     in those rings; the others go in the ring that contains them.
//
// It fails for a ring that winds around the globe more than once, or a
// hole that goes around a pole.
func splitPolygonAtAntimeridian(p Polygon) (MultiPolygon, error) {
	out := MultiPolygon{CRSValue: p.CRSValue, HasZ: p.HasZ}
	if len(p.Rings) == 0 {
		return out, nil
	}
	var cutPieces [][]Point // pieces from every ring that crossed
	var whole [][]Point     // exteriors that didn't
	var holes [][]Point     // holes that didn't
	for i, ring := range p.Rings {
		pieces, closed, err := cutRing(ring, i == 0)
		if err != nil {
			return out, err
		}
		switch {
		case closed == nil:
			cutPieces = append(cutPieces, pieces...)
		case i == 0:
			whole = append(whole, closed)
		default:
			holes = append(holes, closed)
		}
	}
	// Join each side's pieces: a piece's ends are both at +180 (it lies
	// west of the meridian) or both at -180 (east of it).
	var west, east [][]Point
	for _, pc := range cutPieces {
		if pc[0].X > 0 {
			west = append(west, pc)
		} else {
			east = append(east, pc)
		}
	}
	exteriors := append(whole, joinAlongMeridian(west, true)...)
	exteriors = append(exteriors, joinAlongMeridian(east, false)...)

	polys := make([]Polygon, 0, len(exteriors))
	for _, r := range exteriors {
		polys = append(polys, Polygon{Rings: [][]Point{r}, CRSValue: p.CRSValue, HasZ: p.HasZ})
	}
	for _, h := range holes {
		in := slices.IndexFunc(polys, func(p Polygon) bool { return pointInRing(holeProbe(h), p.Rings[0]) })
		if in < 0 && len(polys) > 0 {
			in = 0 // in none of them (an invalid input): keep it, not lose it
		}
		if in >= 0 {
			polys[in].Rings = append(polys[in].Rings, h)
		}
	}
	out.Polygons = polys
	return out, nil
}

// holeProbe is a point of hole h for finding the ring it's in: a
// vertex off the meridian, which no exterior's edge passes through.
func holeProbe(h []Point) Point {
	for _, v := range h {
		if math.Abs(v.X) != 180 {
			return v
		}
	}
	return h[0]
}

// cutRing unwraps, orients and cuts one ring (see
// splitPolygonAtAntimeridian). A ring that crosses comes back as pieces
// from the meridian to the meridian; one that doesn't comes back
// closed, in real-world longitudes.
func cutRing(ring []Point, exterior bool) (pieces [][]Point, closed []Point, err error) {
	r := closedRing(ring)
	if len(r) < 4 {
		return nil, nil, nil
	}
	// Start at a vertex off the meridian, so the ring starts inside a
	// window, and the first and last pieces can be joined there.
	r = r[:len(r)-1]
	start := slices.IndexFunc(r, func(v Point) bool { return math.Abs(v.X) != 180 })
	if start < 0 {
		return nil, nil, nil // every vertex on the meridian: no area
	}
	r = append(append(append([]Point{}, r[start:]...), r[:start]...), r[start])
	u, turns := unwrapped(r)

	if turns != 0 {
		if !exterior || (turns != 1 && turns != -1) {
			return nil, nil, fmt.Errorf("%w: a ring winds around a pole or the globe, and can't be split", ErrAntimeridianCrossing)
		}
		if u, err = closeThroughPole(u); err != nil {
			return nil, nil, err
		}
	}
	if ccw := ringSignedArea(u) > 0; ccw != exterior {
		slices.Reverse(u)
	}
	pieces, _ = cutPath(u, lonWindow(u[0].X))
	if len(pieces) == 1 {
		return nil, closedCutRing(pieces[0]), nil
	}
	// The ring starts and ends inside the same window: the last piece
	// continues into the first.
	last := pieces[len(pieces)-1]
	pieces[0] = append(last, pieces[0][1:]...)
	return pieces[:len(pieces)-1], nil, nil
}

// closeThroughPole closes an unwrapped ring that goes once around a
// pole: from its end up (or down) to the pole, along the pole back to
// its start's longitude, and down to its start. The pole is the one on
// the side of the ring's average latitude.
func closeThroughPole(u []Point) ([]Point, error) {
	var sum float64
	for _, v := range u[:len(u)-1] {
		sum += v.Y
	}
	pole := 90.0
	switch {
	case sum < 0:
		pole = -90
	case sum == 0:
		return nil, fmt.Errorf("%w: a ring goes around a pole but its average latitude is 0°, so which pole is unclear", ErrAntimeridianCrossing)
	}
	first, last := u[0], u[len(u)-1]
	// Along the pole in steps of at most 90°, so no edge of the result
	// spans more than 180° of longitude (which would read as a crossing).
	steps := int(math.Ceil(math.Abs(last.X-first.X) / 90))
	for i := 0; i <= steps; i++ {
		v := last
		v.X += (first.X - last.X) * float64(i) / float64(steps)
		v.Y = pole
		u = append(u, v)
	}
	return append(u, first), nil
}

// joinAlongMeridian joins pieces whose ends all lie on one meridian
// (+180 when westOfIt, with the inside to the west; -180 otherwise) into
// closed rings, going from a piece's end along the meridian to the
// nearest piece start ahead: north on +180 and south on -180, which
// keeps the inside on the left.
func joinAlongMeridian(pieces [][]Point, westOfIt bool) [][]Point {
	used := make([]bool, len(pieces))
	var rings [][]Point
	for i := range pieces {
		if used[i] {
			continue
		}
		used[i] = true
		ring := append([]Point{}, pieces[i]...)
		for range pieces {
			end := ring[len(ring)-1].Y
			next := -1
			for j, pc := range pieces {
				if used[j] && j != i {
					continue
				}
				y := pc[0].Y
				ahead := (westOfIt && y >= end) || (!westOfIt && y <= end)
				if !ahead {
					continue
				}
				if next < 0 || (westOfIt && y < pieces[next][0].Y) || (!westOfIt && y > pieces[next][0].Y) {
					next = j
				}
			}
			if next < 0 || next == i {
				break
			}
			used[next] = true
			for _, v := range pieces[next] {
				ring = appendDistinct(ring, v)
			}
		}
		if r := closedCutRing(ring); r != nil {
			rings = append(rings, r)
		}
	}
	return rings
}

// closedCutRing returns pts as a closed ring without repeated points,
// or nil when what's left has no area (a sliver along the meridian).
func closedCutRing(pts []Point) []Point {
	var r []Point
	for _, v := range pts {
		r = appendDistinct(r, v)
	}
	if len(r) > 1 && r[0].X == r[len(r)-1].X && r[0].Y == r[len(r)-1].Y {
		r = r[:len(r)-1]
	}
	if len(r) < 3 {
		return nil
	}
	r = append(r, r[0])
	if ringSignedArea(r) == 0 {
		return nil
	}
	return r
}
