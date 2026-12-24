package dashboard

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// BarChart is a server-rendered daily column chart (inline SVG), stacked
// when it has two series. It follows the dataviz rules: columns at most
// 24px wide with a 4px rounded top and a square baseline, a 2px surface
// gap between stacked segments, one y-axis with recessive gridlines, a
// legend for two series, a hover tooltip, and a table view.
type BarChart struct {
	Label       string // accessible name
	Unit        string // header of the table view's first column
	Width       float64
	Height      float64
	PlotLeft    float64
	PlotTop     float64
	PlotBottom  float64
	PlotRight   float64
	PlotH       float64
	TickX       float64
	Bars        []Bar
	Ticks       []Tick
	XLabels     []XLabel
	Lines       []ChartLine // drawn over the columns
	Series      []Series
	HideLegend  bool // the page shows one of its own
	Rows        []TableRow
	Empty       bool
	TotalLatest int64
}

// Series is one legend entry.
type Series struct {
	Name  string
	Class string // CSS class carrying the series color
}

// Bar is one step's column, a day unless the chart says otherwise.
type Bar struct {
	HitX, HitW float64
	Segments   []Segment
	Tip        string
}

// Segment is one stacked part of a column, drawn as an SVG path.
type Segment struct {
	Path  string
	Class string
}

// ChartLine is one series drawn as a line. Steps without a value break it.
type ChartLine struct {
	Class string
	Path  string       // SVG path
	Dots  [][2]float64 // points with no neighbour to draw a line to
	alone bool         // the last point is one, so far
}

// add continues the line, or starts a new part of it after a gap.
func (l *ChartLine) add(x, y float64, connected bool) {
	if !connected {
		l.Path += fmt.Sprintf("M%g %g", x, y)
		l.Dots = append(l.Dots, [2]float64{x, y})
		l.alone = true
		return
	}
	l.Path += fmt.Sprintf("L%g %g", x, y)
	if l.alone {
		l.Dots, l.alone = l.Dots[:len(l.Dots)-1], false
	}
}

// Tick is a horizontal gridline with its value label.
type Tick struct {
	Y     float64
	Label string
}

// XLabel is a date label under the axis.
type XLabel struct {
	X     float64
	Label string
}

// TableRow is one row of the table view.
type TableRow struct {
	Day    string
	Values []int64
}

const (
	chartW      = 720.0
	chartH      = 200.0
	sideChartW  = 270.0
	sideChartH  = 140.0
	padLeft     = 40.0
	padRight    = 8.0
	padTop      = 10.0
	padBottom   = 24.0
	maxBarWidth = 24.0
	segmentGap  = 2.0
	topRadius   = 4.0
)

// chartScale is how a chart names the steps of its time axis.
type chartScale struct {
	tip, row, label string // time layouts: tooltip, table row, axis
	unit            string // what a table row is
	every           int    // steps between axis labels, so they never crowd
}

var (
	dayScale    = chartScale{tip: "Mon 2 Jan", row: "2006-01-02", label: "2 Jan", unit: "Day", every: 7}
	hourScale   = chartScale{tip: "Mon 15:04 UTC", row: "2006-01-02 15:04", label: "15:04", unit: "Hour (UTC)", every: 6}
	minuteScale = chartScale{tip: "15:04 UTC", row: "2006-01-02 15:04", label: "15:04", unit: "From (UTC)", every: 3}
)

// newBarChart builds a chart from daily counts. With names of length 2 the
// columns stack Errors (bottom) and QueueFailures (top).
func newBarChart(label string, days []store.DayCount, names []string) BarChart {
	return newSizedBarChart(label, days, names, chartW, chartH)
}

// newSideChart is a bar chart for a narrow column. The text scales with the
// drawing, so a wide chart squeezed into a small space would be unreadable.
func newSideChart(label string, days []store.DayCount, names []string) BarChart {
	return newSizedBarChart(label, days, names, sideChartW, sideChartH)
}

func newSizedBarChart(label string, days []store.DayCount, names []string, width, height float64) BarChart {
	return newScaledBarChart(label, days, names, width, height, dayScale)
}

func newScaledBarChart(label string, days []store.DayCount, names []string, width, height float64, axis chartScale) BarChart {
	classes := []string{"series-1", "series-2"}
	var series []Series
	for i, n := range names {
		series = append(series, Series{Name: n, Class: classes[i]})
	}
	steps := make([]chartStep, len(days))
	for i, d := range days {
		steps[i] = chartStep{d.Day, []int64{d.Errors}}
		if len(names) > 1 {
			steps[i].Values = append(steps[i].Values, d.QueueFailures)
		}
	}
	c := newStackedChart(label, steps, series, width, height, axis)
	if n := len(days); n > 0 {
		c.TotalLatest = days[n-1].Errors + days[n-1].QueueFailures
	}
	return c
}

// chartStep is one step of a chart's time axis, with a value per series.
type chartStep struct {
	At     time.Time
	Values []int64
}

func (s chartStep) total() int64 {
	var n int64
	for _, v := range s.Values {
		n += v
	}
	return n
}

// newStackedChart stacks each step's values in the order of series. One
// value without a series is a count of events.
func newStackedChart(label string, steps []chartStep, series []Series, width, height float64, axis chartScale) BarChart {
	c := BarChart{
		Label: label, Unit: axis.unit, Width: width, Height: height, Series: series,
		PlotLeft: padLeft, PlotTop: padTop, PlotBottom: height - padBottom, PlotRight: width - padRight,
	}
	if len(series) == 0 {
		series = []Series{{Name: "Events", Class: "series-1"}}
	}
	var maxTotal int64
	for _, s := range steps {
		maxTotal = max(maxTotal, s.total())
	}
	c.Empty = maxTotal == 0
	top, step := niceScale(maxTotal)
	plotH := c.PlotBottom - c.PlotTop
	c.PlotH, c.TickX = plotH, padLeft-6
	scale := func(v int64) float64 { return float64(v) / float64(top) * plotH }

	for v := int64(0); v <= top; v += step {
		c.Ticks = append(c.Ticks, Tick{Y: round1(c.PlotBottom - scale(v)), Label: compact(v)})
	}

	every := axis.every
	if every >= len(steps) {
		every = 2 // a week of days would only name today
	}
	slot := (c.PlotRight - c.PlotLeft) / float64(max(len(steps), 1))
	barW := math.Min(maxBarWidth, math.Floor(slot*0.62))
	for i, s := range steps {
		x := c.PlotLeft + float64(i)*slot + (slot-barW)/2
		values := s.Values
		bar := Bar{HitX: round1(c.PlotLeft + float64(i)*slot), HitW: round1(slot)}
		// Find the topmost non-zero segment: only it gets the rounded end.
		topIdx := -1
		for j := len(values) - 1; j >= 0; j-- {
			if values[j] > 0 {
				topIdx = j
				break
			}
		}
		base := c.PlotBottom
		for j, v := range values {
			if v == 0 {
				continue
			}
			h := scale(v)
			y := base - h
			segH := h
			if base < c.PlotBottom {
				segH -= segmentGap // surface gap between stacked parts
			}
			if segH < 1 {
				segH = 1
			}
			// The segment spans y..y+segH; for upper segments the missing
			// 2px at the bottom is the surface gap above the part below.
			bar.Segments = append(bar.Segments, Segment{
				Path:  columnPath(x, y, barW, segH, j == topIdx),
				Class: series[j].Class,
			})
			base = y
		}

		tip := []string{s.At.Format(axis.tip)}
		row := TableRow{Day: s.At.Format(axis.row)}
		for j, v := range values {
			tip = append(tip, fmt.Sprintf("%s: %d", series[j].Name, v))
			row.Values = append(row.Values, v)
		}
		bar.Tip = strings.Join(tip, " · ")
		c.Bars = append(c.Bars, bar)
		c.Rows = append(c.Rows, row)

		// Labels are counted back from the latest step, so it always has one.
		if (len(steps)-1-i)%every == 0 {
			c.XLabels = append(c.XLabels, XLabel{X: round1(x + barW/2), Label: s.At.Format(axis.label)})
		}
	}
	return c
}

// linePoint is one step of a line chart.
type linePoint struct {
	At    time.Time
	Value int64
	Row   int64  // the value in the table view
	Tip   string // after the time
	Any   bool   // false leaves a gap
}

// newLineChart draws one figure over time. scale picks the axis maximum and
// step, and text formats the axis labels. A limit is drawn as a dashed line,
// unless it is so far above the values that they would flatten at the bottom;
// it reports whether it was.
func newLineChart(label string, points []linePoint, series Series, axis chartScale, limit int64, scale func(int64) (int64, int64), text func(int64) string) (BarChart, bool) {
	var highest int64
	steps := make([]chartStep, len(points))
	for i, p := range points {
		steps[i] = chartStep{At: p.At}
		highest = max(highest, p.Value)
	}
	c := newStackedChart(label, steps, nil, jobChartW, requestChartH, axis)
	c.Series, c.HideLegend, c.Empty, c.Ticks = []Series{series}, true, false, nil
	limited := limit > 0 && limit <= highest*2
	if limited {
		highest = max(highest, limit)
	}
	top, step := scale(highest)
	y := func(v int64) float64 { return round1(c.PlotBottom - float64(v)/float64(top)*c.PlotH) }
	for v := int64(0); v <= top; v += step {
		c.Ticks = append(c.Ticks, Tick{Y: y(v), Label: text(v)})
	}
	if limited {
		c.Lines = append(c.Lines, ChartLine{Class: "chart-limit", Path: fmt.Sprintf("M%g %gH%g", c.PlotLeft, y(limit), c.PlotRight)})
	}
	line, open := ChartLine{Class: series.Class}, false
	for i, p := range points {
		c.Rows[i].Values = []int64{p.Row}
		c.Bars[i].Tip = p.At.Format(axis.tip) + " · " + p.Tip
		if p.Any {
			line.add(round1(c.Bars[i].HitX+c.Bars[i].HitW/2), y(p.Value), open)
		}
		open = p.Any
	}
	c.Lines = append(c.Lines, line)
	return c, limited
}

// columnPath draws a column of height h whose bottom sits at y+h. A rounded
// column has 4px top corners and square bottom corners.
func columnPath(x, y, w, h float64, rounded bool) string {
	f := func(v float64) string { return strconv.FormatFloat(round1(v), 'f', -1, 64) }
	if !rounded || h < topRadius*2 || w < topRadius*2 {
		return fmt.Sprintf("M%s %sh%sv%sh-%sz", f(x), f(y), f(w), f(h), f(w))
	}
	r := topRadius
	return fmt.Sprintf("M%s %sv-%sq0 -%s %s -%sh%sq%s 0 %s %sv%sz",
		f(x), f(y+h), f(h-r), f(r), f(r), f(r), f(w-2*r), f(r), f(r), f(r), f(h-r))
}

// niceScale picks an axis maximum and step (1, 2 or 5 × 10^n) with 3–5 ticks.
func niceScale(maxVal int64) (top, step int64) {
	if maxVal <= 0 {
		return 4, 1
	}
	raw := float64(maxVal) / 4
	mag := math.Pow(10, math.Floor(math.Log10(raw)))
	for _, m := range []float64{1, 2, 5, 10} {
		if s := m * mag; s >= raw {
			step = int64(math.Max(1, math.Ceil(s)))
			break
		}
	}
	top = ((maxVal + step - 1) / step) * step
	return top, step
}

// bytesScale is niceScale for sizes: its steps are powers of two, so the axis
// reads 512 MiB, 1 GiB and not 477 MiB, 954 MiB.
func bytesScale(maxVal int64) (top, step int64) {
	step = 1 << 10
	for maxVal > 4*step {
		step *= 2
	}
	return max(1, (maxVal+step-1)/step) * step, step
}

// compact formats 1284 as 1.3K, like the stat tiles.
func compact(v int64) string {
	switch {
	case v >= 1_000_000:
		return strings.TrimSuffix(strconv.FormatFloat(float64(v)/1e6, 'f', 1, 64), ".0") + "M"
	case v >= 10_000:
		return strconv.FormatInt(v/1000, 10) + "K"
	case v >= 1_000:
		return strings.TrimSuffix(strconv.FormatFloat(float64(v)/1e3, 'f', 1, 64), ".0") + "K"
	default:
		return strconv.FormatInt(v, 10)
	}
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }

// sparkline returns SVG polyline points for a small trend, 100×20 units.
func sparkline(values []int64) string {
	if len(values) == 0 {
		return ""
	}
	var peak int64 = 1
	for _, v := range values {
		peak = max(peak, v)
	}
	pts := make([]string, len(values))
	for i, v := range values {
		x := 0.0
		if len(values) > 1 {
			x = float64(i) / float64(len(values)-1) * 100
		}
		y := 19 - float64(v)/float64(peak)*17
		pts[i] = strconv.FormatFloat(round1(x), 'f', -1, 64) + "," + strconv.FormatFloat(round1(y), 'f', -1, 64)
	}
	return strings.Join(pts, " ")
}
