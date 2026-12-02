package report

import (
	"math"
	"strconv"
)

// Diff compares two documents (baseline first) into CompareRows.
// "same" absorbs noise within a small tolerance; latency and error
// metrics count lower as better, throughput counts higher as better,
// request volume is neutral.
func Diff(base, now *RunDoc) []CompareRow {
	if base == nil || now == nil {
		return nil
	}
	var rows []CompareRow
	for _, key := range []string{MetricRequests, MetricFailures, MetricLatency, MetricLatencySvc} {
		bm, okB := base.Metrics[key]
		nm, okN := now.Metrics[key]
		if !okB || !okN {
			continue
		}
		switch key {
		case MetricRequests:
			rows = append(rows,
				diffRow("Requests", float64(bm.Count), float64(nm.Count), neutral, countFmt),
				diffRow("Avg RPS", bm.Rate, nm.Rate, higherBetter, numFmt))
		case MetricFailures:
			bPct, nPct := pctOf(bm), pctOf(nm)
			rows = append(rows, diffPointsRow("Error rate", bPct, nPct))
		case MetricLatency:
			rows = append(rows,
				diffRow("p50", bm.Med, nm.Med, lowerBetter, msFmt),
				diffRow("p95", bm.P95, nm.P95, lowerBetter, msFmt),
				diffRow("p99", bm.P99, nm.P99, lowerBetter, msFmt))
		case MetricLatencySvc:
			rows = append(rows, diffRow("p95 (uncorrected)", bm.P95, nm.P95, lowerBetter, msFmt))
		}
	}
	return rows
}

func pctOf(m Metric) float64 {
	if m.Rate != 0 {
		return m.Rate * 100
	}
	if m.Count == 0 {
		return 0
	}
	return 0 // failures metric always carries a rate; count alone says nothing
}

type direction int

const (
	neutral direction = iota
	higherBetter
	lowerBetter
)

// tolerance under which a relative change is reported as "same".
const sameTol = 0.02

func diffRow(label string, base, now float64, dir direction, format func(float64) string) CompareRow {
	row := CompareRow{Label: label, Base: format(base), Now: format(now)}
	if base == 0 {
		row.Change = "-"
		row.Cls = "neutral"
		return row
	}
	rel := (now - base) / base
	row.Change = strconv.FormatFloat(rel*100, 'f', 1, 64)
	if rel >= 0 {
		row.Change = "+" + row.Change
	}
	row.Change += "%"
	switch {
	case math.Abs(rel) <= sameTol || dir == neutral:
		row.Cls = "neutral"
	case (rel < 0) == (dir == lowerBetter):
		row.Cls = "down-good"
	default:
		row.Cls = "up-bad"
	}
	return row
}

// diffPointsRow handles error rates: percentage-point change reads
// better than a ratio.
func diffPointsRow(label string, base, now float64) CompareRow {
	row := CompareRow{
		Label: label,
		Base:  strconv.FormatFloat(base, 'f', 2, 64) + "%",
		Now:   strconv.FormatFloat(now, 'f', 2, 64) + "%",
	}
	d := now - base
	row.Change = strconv.FormatFloat(d, 'f', 2, 64)
	if d >= 0 {
		row.Change = "+" + row.Change
	}
	row.Change += " pt"
	switch {
	case math.Abs(d) < 0.005:
		row.Cls = "neutral"
	case d < 0:
		row.Cls = "down-good"
	default:
		row.Cls = "up-bad"
	}
	return row
}

func countFmt(v float64) string { return comma(int64(v)) }
func numFmt(v float64) string   { return comma(int64(v)) }
func msFmt(v float64) string    { return trimNum(v) + " ms" }

// FillDeltas attaches baseline deltas to the KPI cards that have a
// matching compare row, so the cards and the compare table agree.
func FillDeltas(doc *RunDoc) {
	byLabel := map[string]string{}
	cls := map[string]string{}
	for _, r := range doc.Compare {
		byLabel[r.Label] = r.Change
		cls[r.Label] = r.Cls
	}
	match := map[string]string{
		"Errors":      "Error rate",
		"p95 latency": "p95",
		"p99 latency": "p99",
		"Requests":    "Requests",
		"Peak RPS":    "", // peak RPS is not in the metric diff
	}
	for i, k := range doc.KPIs {
		label, ok := match[k.Label]
		if !ok || label == "" {
			continue
		}
		if change, found := byLabel[label]; found {
			doc.KPIs[i].Delta = &Delta{Text: change, Cls: cls[label]}
		}
	}
}

// WithCompare returns a copy of doc with the compare section filled
// against base and the KPI deltas attached.
func WithCompare(doc, base *RunDoc) *RunDoc {
	out := *doc
	out.Compare = Diff(base, doc)
	FillDeltas(&out)
	return &out
}
