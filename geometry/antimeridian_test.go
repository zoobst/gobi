package geometry

import (
	"errors"
	"math"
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

// TestSplitAtAntimeridian_PolygonCrossingOnEveryEdge splits a ring that
// crosses ±180° twice, starting it at each vertex in turn so that every
// edge, the closing one (last vertex back to the first) included, is
// at some point a crossing edge. The halves must keep the whole area,
// and each must have both crossing points on the meridian. Before
// v0.5.10, a crossing on the closing edge lost one of them, cutting a
// notch out of that half: H3 cell 825ba7fffffffff came out 28% short.
func TestSplitAtAntimeridian_PolygonCrossingOnEveryEdge(t *testing.T) {
	cell := []Point{ // H3 cell 825ba7fffffffff (resolution 2)
		{X: -178.61562603393995, Y: 9.792952304051285}, {X: -177.85589279867577, Y: 11.138663792966048},
		{X: -178.72069983449612, Y: 12.343247039532914}, {X: 179.6239575544149, Y: 12.171203279101901},
		{X: 178.88265930944007, Y: 10.789436708939089}, {X: 179.7769314420263, Y: 9.615942399155198},
	}
	// The cell's area with longitudes unwrapped past 180°.
	unwrapped := make([]Point, len(cell))
	for i, p := range cell {
		unwrapped[i] = p
		if p.X < 0 {
			unwrapped[i].X += 360
		}
	}
	want := polyPlanarArea(SimplePolygon(append(unwrapped, unwrapped[0]), WGS84))

	for start := range cell {
		ring := append(append([]Point{}, cell[start:]...), cell[:start]...)
		ring = append(ring, ring[0])
		got, err := SplitAtAntimeridian(SimplePolygon(ring, WGS84))
		if err != nil {
			t.Fatalf("start %d: %v", start, err)
		}
		mp := got.(MultiPolygon)
		if len(mp.Polygons) != 2 {
			t.Fatalf("start %d: %d components, want 2", start, len(mp.Polygons))
		}
		var area float64
		for _, p := range mp.Polygons {
			area += polyPlanarArea(p)
			onMeridian := 0
			for _, v := range p.Rings[0][:len(p.Rings[0])-1] {
				if math.Abs(v.X) == 180 {
					onMeridian++
				}
			}
			if b := p.Bounds(); onMeridian != 2 || (b.MinX < 0 && b.MaxX > 0) {
				t.Errorf("start %d: half %v has %d vertices on ±180°, want 2", start, p.Rings[0], onMeridian)
			}
		}
		if math.Abs(area-want) > 1e-9*want {
			t.Errorf("start %d: halves' area %v, want %v (%.1f%% short)", start, area, want, 100*(1-area/want))
		}
	}
}
