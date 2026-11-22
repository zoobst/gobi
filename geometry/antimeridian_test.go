package geometry

import (
	"errors"
	"math"
	"slices"
	"testing"
)

func TestCrossesAntimeridian(t *testing.T) {
	cases := []struct {
		name string
		g    Geometry
		want bool
	}{
		{
			name: "polygon near 0° — no cross",
			g: SimplePolygon([]Point{
				{X: -1, Y: 0}, {X: 1, Y: 0}, {X: 1, Y: 1}, {X: -1, Y: 1}, {X: -1, Y: 0},
			}, WGS84),
			want: false,
		},
		{
			name: "polygon straddling ±180°",
			g: SimplePolygon([]Point{
				{X: 170, Y: 0}, {X: -170, Y: 0}, {X: -170, Y: 1}, {X: 170, Y: 1}, {X: 170, Y: 0},
			}, WGS84),
			want: true,
		},
		{
			name: "linestring straddling",
			g:    LineString{Points: []Point{{X: 179, Y: 0}, {X: -179, Y: 0}}, CRSValue: WGS84},
			want: true,
		},
		{
			name: "projected CRS — always false",
			g: SimplePolygon([]Point{
				{X: 0, Y: 0}, {X: 400, Y: 0}, {X: 400, Y: 1}, {X: 0, Y: 1}, {X: 0, Y: 0},
			}, PseudoMercator),
			want: false,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := CrossesAntimeridian(c.g); got != c.want {
				t.Errorf("CrossesAntimeridian = %v, want %v", got, c.want)
			}
		})
	}
}

func TestSplitAtAntimeridian_LineString(t *testing.T) {
	l := LineString{Points: []Point{{X: 179, Y: 5}, {X: -179, Y: 5}}, CRSValue: WGS84}
	got, err := SplitAtAntimeridian(l)
	if err != nil {
		t.Fatalf("SplitAtAntimeridian: %v", err)
	}
	mls, ok := got.(MultiLineString)
	if !ok {
		t.Fatalf("got %T, want MultiLineString", got)
	}
	if len(mls.Lines) != 2 {
		t.Fatalf("component count = %d, want 2", len(mls.Lines))
	}
	// First sub-line: (179, 5) → (180, 5). Second: (-180, 5) → (-179, 5).
	l0 := mls.Lines[0]
	l1 := mls.Lines[1]
	if l0.Points[1].X != 180 || math.Abs(l0.Points[1].Y-5) > 1e-9 {
		t.Errorf("first sub-line end = %v, want (180, 5)", l0.Points[1])
	}
	if l1.Points[0].X != -180 || math.Abs(l1.Points[0].Y-5) > 1e-9 {
		t.Errorf("second sub-line start = %v, want (-180, 5)", l1.Points[0])
	}
}

func TestSplitAtAntimeridian_Polygon(t *testing.T) {
	// Rectangle straddling ±180°, from (170, -10) to (-170, 10). CCW.
	// After split, we expect two rectangles: one on the east side
	// (170..180) and one on the west side (-180..-170), each 10°×20°.
	p := SimplePolygon([]Point{
		{X: 170, Y: -10}, {X: -170, Y: -10}, {X: -170, Y: 10}, {X: 170, Y: 10}, {X: 170, Y: -10},
	}, WGS84)
	got, err := SplitAtAntimeridian(p)
	if err != nil {
		t.Fatalf("SplitAtAntimeridian: %v", err)
	}
	mp, ok := got.(MultiPolygon)
	if !ok {
		t.Fatalf("got %T, want MultiPolygon", got)
	}
	if len(mp.Polygons) < 2 {
		t.Fatalf("component count = %d, want >= 2", len(mp.Polygons))
	}
	// The strip spans 10° east of the antimeridian + 10° west of it,
	// 20° in latitude → total area 20° × 20° = 400 in degrees². Split
	// preserves total.
	var totalArea float64
	for _, poly := range mp.Polygons {
		totalArea += polyPlanarArea(poly)
	}
	if math.Abs(totalArea-400) > 1e-6 {
		t.Errorf("total area = %v, want 400", totalArea)
	}
	// Every polygon's bounding box should sit entirely on one side.
	for i, poly := range mp.Polygons {
		b := poly.Bounds()
		if b.MinX < 0 && b.MaxX > 0 {
			t.Errorf("component %d bounds %v spans the antimeridian", i, b)
		}
	}
}

func TestEstimateUTMCRS_AntimeridianCrossing(t *testing.T) {
	// Polygon straddling ±180° — should return ErrAntimeridianCrossing.
	p := SimplePolygon([]Point{
		{X: 170, Y: -10}, {X: -170, Y: -10}, {X: -170, Y: 10}, {X: 170, Y: 10}, {X: 170, Y: -10},
	}, WGS84)
	_, err := p.EstimateUTMCRS()
	if !errors.Is(err, ErrAntimeridianCrossing) {
		t.Errorf("EstimateUTMCRS on antimeridian-crossing polygon: got %v, want ErrAntimeridianCrossing", err)
	}
	// Non-crossing polygon should still work.
	q := SimplePolygon([]Point{
		{X: -1, Y: 0}, {X: 1, Y: 0}, {X: 1, Y: 1}, {X: -1, Y: 1}, {X: -1, Y: 0},
	}, WGS84)
	if _, err := q.EstimateUTMCRS(); err != nil {
		t.Errorf("EstimateUTMCRS on non-crossing polygon: %v", err)
	}
}

func TestAntimeridianCrossings_Positions(t *testing.T) {
	// LineString crosses at lat=5 (going east) and lat=-5 (going west).
	l := LineString{
		Points: []Point{
			{X: 179, Y: 5},
			{X: -179, Y: 5},
			{X: -179, Y: -5},
			{X: 179, Y: -5},
		},
		CRSValue: WGS84,
	}
	crossings := AntimeridianCrossings(l)
	if len(crossings) != 2 {
		t.Fatalf("crossings = %d, want 2", len(crossings))
	}
	// Both crossings should have X = ±180.
	for i, c := range crossings {
		if math.Abs(math.Abs(c.X)-180) > 1e-9 {
			t.Errorf("crossing %d X = %v, want ±180", i, c.X)
		}
	}
}

// wrappedArea is the planar area (degrees²) of the polygon whose rings
// are given with longitudes in -180..180: each ring unwrapped to be
// continuous, and closed through the pole when it goes around one.
// Holes are subtracted. Worked out independently of the split.
func wrappedArea(t *testing.T, rings ...[]Point) float64 {
	t.Helper()
	var total float64
	for i, r := range rings {
		u := []Point{r[0]}
		for _, p := range r[1:] {
			x := p.X
			for x-u[len(u)-1].X > 180 {
				x -= 360
			}
			for x-u[len(u)-1].X < -180 {
				x += 360
			}
			u = append(u, Point{X: x, Y: p.Y})
		}
		if turn := u[len(u)-1].X - u[0].X; turn != 0 { // around a pole
			var sum float64
			for _, p := range u {
				sum += p.Y
			}
			pole := math.Copysign(90, sum)
			u = append(u, Point{X: u[len(u)-1].X, Y: pole}, Point{X: u[0].X, Y: pole}, u[0])
		}
		a := planarRingArea(u)
		if i > 0 {
			a = -a
		}
		total += a
	}
	return total
}

// splitParts splits g and checks the parts are polygons that don't
// cross, have no repeated consecutive vertices and no empty area.
func splitParts(t *testing.T, g Geometry) []Polygon {
	t.Helper()
	got, err := SplitAtAntimeridian(g)
	if err != nil {
		t.Fatalf("SplitAtAntimeridian: %v", err)
	}
	mp, ok := got.(MultiPolygon)
	if !ok {
		t.Fatalf("got %T, want MultiPolygon", got)
	}
	for i, p := range mp.Polygons {
		if CrossesAntimeridian(p) {
			t.Errorf("part %d still crosses the antimeridian: %v", i, p.Rings)
		}
		for j, r := range p.Rings {
			for k := 1; k < len(r); k++ {
				if r[k].X == r[k-1].X && r[k].Y == r[k-1].Y {
					t.Errorf("part %d ring %d repeats (%v, %v) at %d", i, j, r[k].X, r[k].Y, k)
				}
				if math.Abs(r[k].X) > 180 {
					t.Errorf("part %d ring %d has longitude %v", i, j, r[k].X)
				}
			}
		}
		if polyPlanarArea(p) <= 0 {
			t.Errorf("part %d has no area: %v", i, p.Rings)
		}
	}
	return mp.Polygons
}

func partsArea(parts []Polygon) float64 {
	var a float64
	for _, p := range parts {
		a += polyPlanarArea(p)
	}
	return a
}

func lonlat(xy ...float64) []Point {
	out := make([]Point, 0, len(xy)/2)
	for i := 0; i+1 < len(xy); i += 2 {
		out = append(out, Point{X: xy[i], Y: xy[i+1], CRSValue: WGS84})
	}
	return out
}

// TestSplitAtAntimeridian_PolygonCrossingOnEveryEdge splits a ring that
// crosses ±180° twice, starting it at each vertex in turn so that every
// edge, the closing one (last vertex back to the first) included, is
// at some point a crossing edge. Before v0.5.10, a crossing on the
// closing edge lost its point on the meridian, cutting a notch out of
// one half: H3 cell 825ba7fffffffff came out 28% short.
func TestSplitAtAntimeridian_PolygonCrossingOnEveryEdge(t *testing.T) {
	cell := lonlat( // H3 cell 825ba7fffffffff (resolution 2)
		-178.61562603393995, 9.792952304051285, -177.85589279867577, 11.138663792966048,
		-178.72069983449612, 12.343247039532914, 179.6239575544149, 12.171203279101901,
		178.88265930944007, 10.789436708939089, 179.7769314420263, 9.615942399155198,
	)
	want := wrappedArea(t, append(cell, cell[0]))
	for start := range cell {
		r := append(append([]Point{}, cell[start:]...), cell[:start]...)
		parts := splitParts(t, SimplePolygon(append(r, r[0]), WGS84))
		if len(parts) != 2 {
			t.Fatalf("start %d: %d parts, want 2", start, len(parts))
		}
		for _, p := range parts {
			onMeridian := 0
			for _, v := range p.Rings[0][:len(p.Rings[0])-1] {
				if math.Abs(v.X) == 180 {
					onMeridian++
				}
			}
			if onMeridian != 2 {
				t.Errorf("start %d: part %v has %d vertices on ±180°, want 2", start, p.Rings[0], onMeridian)
			}
		}
		if got := partsArea(parts); math.Abs(got-want) > 1e-9*want {
			t.Errorf("start %d: parts' area %v, want %v (%.1f%% short)", start, got, want, 100*(1-got/want))
		}
	}
}

// A band 200° wide spans the prime meridian as well: only ±180° cuts it.
func TestSplitAtAntimeridian_AlsoSpanningThePrimeMeridian(t *testing.T) {
	band := lonlat(-10, 0, 10, 0, 170, 0, -170, 0, -170, 10, 170, 10, 10, 10, -10, 10, -10, 0)
	parts := splitParts(t, SimplePolygon(band, WGS84))
	if len(parts) != 2 {
		t.Fatalf("%d parts, want 2: %v", len(parts), parts)
	}
	if got := partsArea(parts); math.Abs(got-2000) > 1e-9 {
		t.Errorf("area %v, want 2000 (200° × 10°)", got)
	}
}

// A vertex exactly on ±180° with neighbours on the other side touches
// the meridian; it isn't two crossings, and makes no sliver.
func TestSplitAtAntimeridian_VertexOnTheMeridian(t *testing.T) {
	p := lonlat(-170, -5, -160, -5, -160, 5, -170, 5, 180, 0, -170, -5)
	parts := splitParts(t, SimplePolygon(p, WGS84))
	if len(parts) != 1 {
		t.Fatalf("%d parts, want 1: %v", len(parts), parts)
	}
	if got, want := partsArea(parts), 100.0+50; math.Abs(got-want) > 1e-9 {
		t.Errorf("area %v, want %v", got, want)
	}
	// The ring starts on the meridian and its closing edge crosses there:
	// no repeated point (splitParts checks), the area intact.
	q := lonlat(180, 5, 179, 0, 179, 10, -170, 10, -170, 5, 180, 5)
	if got, want := partsArea(splitParts(t, SimplePolygon(q, WGS84))), wrappedArea(t, q); math.Abs(got-want) > 1e-9 {
		t.Errorf("starting on the meridian: area %v, want %v", got, want)
	}
}

func TestSplitAtAntimeridian_Holes(t *testing.T) {
	ext := lonlat(170, -10, -170, -10, -170, 10, 170, 10, 170, -10)
	// A hole that crosses becomes a notch in each half.
	crossing := lonlat(175, -5, 175, 5, -175, 5, -175, -5, 175, -5)
	parts := splitParts(t, Polygon{Rings: [][]Point{ext, crossing}, CRSValue: WGS84})
	if len(parts) != 2 {
		t.Fatalf("%d parts, want 2", len(parts))
	}
	if got := partsArea(parts); math.Abs(got-300) > 1e-9 {
		t.Errorf("with a crossing hole: area %v, want 400 - 100", got)
	}
	// A hole that doesn't cross stays a hole of the part it's in.
	inside := lonlat(-178, -2, -172, -2, -172, 2, -178, 2, -178, -2)
	parts = splitParts(t, Polygon{Rings: [][]Point{ext, inside}, CRSValue: WGS84})
	if got := partsArea(parts); math.Abs(got-(400-24)) > 1e-9 {
		t.Errorf("with a hole on one side: area %v, want 400 - 24", got)
	}
	// Either way round: the hole's orientation doesn't matter.
	reversed := slices.Clone(crossing)
	slices.Reverse(reversed)
	if got := partsArea(splitParts(t, Polygon{Rings: [][]Point{ext, reversed}, CRSValue: WGS84})); math.Abs(got-300) > 1e-9 {
		t.Errorf("with the hole reversed: area %v, want 300", got)
	}
}

// A ring around a pole crosses once; it's closed through that pole.
func TestSplitAtAntimeridian_AroundAPole(t *testing.T) {
	for _, lat := range []float64{80, -75} {
		polar := lonlat(-150, lat, -90, lat, -30, lat, 30, lat, 90, lat, 150, lat, -150, lat)
		parts := splitParts(t, SimplePolygon(polar, WGS84))
		if got, want := partsArea(parts), 360*(90-math.Abs(lat)); math.Abs(got-want) > 1e-9 {
			t.Errorf("cap at %v°: area %v, want %v", lat, got, want)
		}
		pole := math.Copysign(90, lat)
		reached := false
		for _, p := range parts {
			for _, v := range p.Rings[0] {
				reached = reached || v.Y == pole
			}
		}
		if !reached {
			t.Errorf("cap at %v°: no part reaches the pole", lat)
		}
	}
	// A hole around a pole can't be split.
	ext := lonlat(-170, 60, 170, 60, 170, 89, -170, 89, -170, 60)
	hole := lonlat(-150, 70, -30, 70, 90, 70, -150, 70)
	if _, err := SplitAtAntimeridian(Polygon{Rings: [][]Point{ext, hole}, CRSValue: WGS84}); !errors.Is(err, ErrAntimeridianCrossing) {
		t.Errorf("hole around the pole: err = %v, want ErrAntimeridianCrossing", err)
	}
}

func TestSplitAtAntimeridian_KeepsZ(t *testing.T) {
	r := lonlat(170, -10, -170, -10, -170, 10, 170, 10, 170, -10)
	for i := range r {
		r[i].Z, r[i].HasZ = 100, true
	}
	parts := splitParts(t, Polygon{Rings: [][]Point{r}, CRSValue: WGS84, HasZ: true})
	for _, p := range parts {
		for _, v := range p.Rings[0] {
			if !v.HasZ || v.Z != 100 {
				t.Fatalf("vertex %+v: want Z 100", v)
			}
		}
	}
	// A ring closed in X/Y but not in Z still closes once.
	r[len(r)-1].Z = 7
	splitParts(t, Polygon{Rings: [][]Point{r}, CRSValue: WGS84, HasZ: true})

	// Lines: Z is interpolated at the cut.
	l := LineString{Points: []Point{{X: 170, Y: 0, Z: 0, HasZ: true}, {X: -170, Y: 0, Z: 20, HasZ: true}}, CRSValue: WGS84, HasZ: true}
	got, err := SplitAtAntimeridian(l)
	if err != nil {
		t.Fatal(err)
	}
	mls := got.(MultiLineString)
	if len(mls.Lines) != 2 {
		t.Fatalf("%d lines, want 2", len(mls.Lines))
	}
	if cut := mls.Lines[0].Points[1]; cut.X != 180 || cut.Z != 10 || !cut.HasZ {
		t.Errorf("cut point %+v, want (180, 0, 10)", cut)
	}
}

// A line through a vertex on ±180° breaks there without empty pieces.
func TestSplitAtAntimeridian_LineThroughAMeridianVertex(t *testing.T) {
	l := LineString{Points: lonlat(170, 0, 180, 1, -170, 2), CRSValue: WGS84}
	got, err := SplitAtAntimeridian(l)
	if err != nil {
		t.Fatal(err)
	}
	mls := got.(MultiLineString)
	if len(mls.Lines) != 2 || len(mls.Lines[0].Points) != 2 || len(mls.Lines[1].Points) != 2 {
		t.Fatalf("lines = %v, want [(170,0)-(180,1)] and [(-180,1)-(-170,2)]", mls.Lines)
	}
	if a, b := mls.Lines[0].Points[1], mls.Lines[1].Points[0]; a.X != 180 || b.X != -180 || a.Y != 1 || b.Y != 1 {
		t.Errorf("cut at %v / %v, want (±180, 1)", a, b)
	}
}
