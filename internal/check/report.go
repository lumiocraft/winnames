package check

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"html"
	"sort"
	"strings"
)

// Formats the report writers support.
var Formats = []string{"json", "html", "junit", "sarif"}

// WriteJSON is the source report.
func WriteJSON(res *Result) ([]byte, error) {
	b, err := json.MarshalIndent(res, "", "  ")
	return append(b, '\n'), err
}

// ---- JUnit: one test case per check that ran or was skipped ----

type juSuite struct {
	XMLName  xml.Name `xml:"testsuite"`
	Name     string   `xml:"name,attr"`
	Tests    int      `xml:"tests,attr"`
	Failures int      `xml:"failures,attr"`
	Skipped  int      `xml:"skipped,attr"`
	Cases    []juCase `xml:"testcase"`
}
type juCase struct {
	Name    string     `xml:"name,attr"`
	Class   string     `xml:"classname,attr"`
	Failure *juFailure `xml:"failure,omitempty"`
	Skipped *struct {
		Message string `xml:"message,attr"`
	} `xml:"skipped,omitempty"`
}
type juFailure struct {
	Message string `xml:"message,attr"`
	Type    string `xml:"type,attr"`
	Text    string `xml:",chardata"`
}

// WriteJUnit writes one testcase per check. A finding is a failure.
func WriteJUnit(res *Result) ([]byte, error) {
	s := juSuite{Name: "classload check " + res.Target}
	for _, id := range res.Passed {
		s.Cases = append(s.Cases, juCase{Name: id, Class: className(id)})
	}
	for _, f := range res.Findings {
		s.Cases = append(s.Cases, juCase{Name: f.ID, Class: className(f.ID), Failure: &juFailure{
			Message: f.Title, Type: string(f.Severity), Text: fmt.Sprintf("severity: %s\nconfidence: %s\nurl: %s\nevidence: %s\nfix: %s\nref: %s%s%s", f.Severity, f.Confidence, f.URL, f.Evidence, f.Fix, f.Ref, noteLine(f), verdictLine(f))}})
		s.Failures++
	}
	for _, k := range res.Skipped {
		c := juCase{Name: k.ID, Class: className(k.ID)}
		c.Skipped = &struct {
			Message string `xml:"message,attr"`
		}{k.Reason}
		s.Cases = append(s.Cases, c)
		s.Skipped++
	}
	sort.SliceStable(s.Cases, func(i, j int) bool { return s.Cases[i].Name < s.Cases[j].Name })
	s.Tests = len(s.Cases)
	b, err := xml.MarshalIndent(s, "", "  ")
	return append([]byte(xml.Header), append(b, '\n')...), err
}

func className(id string) string {
	if d, ok := ByID(id); ok {
		return "classload.check." + string(d.Category)
	}
	return "classload.check"
}

// ---- SARIF 2.1.0 ----

func sarifLevel(s Severity) string {
	switch s {
	case Critical, High:
		return "error"
	case Medium:
		return "warning"
	}
	return "note"
}

// WriteSARIF writes SARIF 2.1.0 for code-scanning upload. Locations are the
// checked URL (SARIF allows a URI artifact location).
func WriteSARIF(res *Result) ([]byte, error) {
	type m = map[string]any
	var rules []m
	for _, d := range Catalog {
		rule := m{"id": d.ID, "name": d.Title, "shortDescription": m{"text": d.Title}, "fullDescription": m{"text": d.What},
			"help": m{"text": d.Fix}, "helpUri": d.Ref, "defaultConfiguration": m{"level": sarifLevel(d.Severity)},
			"properties": m{"category": string(d.Category), "severity": string(d.Severity)}}
		if d.CWE != "" {
			rule["properties"].(m)["tags"] = []string{"external/cwe/" + strings.ToLower(d.CWE)}
		}
		rules = append(rules, rule)
	}
	var results []m
	for _, f := range res.Findings {
		results = append(results, m{"ruleId": f.ID, "level": sarifLevel(f.Severity),
			"message":    m{"text": f.Title + ". " + f.Evidence + " Fix: " + f.Fix},
			"locations":  []m{{"physicalLocation": m{"artifactLocation": m{"uri": nz(f.URL, res.Target)}}}},
			"properties": m{"confidence": string(f.Confidence), "severity": string(f.Severity), "verified": f.Verified}})
	}
	if results == nil {
		results = []m{}
	}
	doc := m{"$schema": "https://json.schemastore.org/sarif-2.1.0.json", "version": "2.1.0", "runs": []m{{
		"tool":    m{"driver": m{"name": "classload check", "informationUri": "https://github.com/lumiocraft/classload", "rules": rules}},
		"results": results}}}
	b, err := json.MarshalIndent(doc, "", "  ")
	return append(b, '\n'), err
}

func nz(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// ---- HTML: one self-contained file. Solid fills only, no scripts, no external requests. ----

// Severity colours follow function: red for critical and high, amber for medium, grey for low and info.
var sevColour = map[Severity][2]string{
	Critical: {"#7a1f1f", "#f4dcdc"}, High: {"#9b2c2c", "#f8e4e4"}, Medium: {"#8a5a00", "#f7ecd2"}, Low: {"#4a4a4a", "#ececec"}, Info: {"#5c5c5c", "#f3f3f3"}}

// WriteHTML renders the report. Every dynamic string is escaped.
func WriteHTML(res *Result) ([]byte, error) {
	var b bytes.Buffer
	e := html.EscapeString
	count := map[Severity]int{}
	for _, f := range res.Findings {
		count[f.Severity]++
	}
	b.WriteString(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>classload check</title><style>
body{margin:0;background:#f6f5f2;color:#1d1d1b;font:15px/1.5 system-ui,-apple-system,"Segoe UI",Roboto,sans-serif}
main{max-width:920px;margin:0 auto;padding:32px 20px}
h1{font-size:24px;margin:0 0 4px}h2{font-size:17px;margin:32px 0 10px}
.meta{color:#555;font-size:13px}
.sum{display:flex;gap:10px;flex-wrap:wrap;margin:18px 0}
.sum div{background:#fff;border:1px solid #d9d6cf;border-radius:8px;padding:10px 16px;min-width:84px}
.sum b{display:block;font-size:22px}
.f{background:#fff;border:1px solid #d9d6cf;border-left-width:6px;border-radius:8px;padding:14px 16px;margin:10px 0}
.f h3{margin:0 0 6px;font-size:16px}.tag{display:inline-block;font-size:12px;border-radius:4px;padding:1px 8px;margin-right:6px;font-weight:600}
.f p{margin:6px 0}code,pre{font:13px ui-monospace,Menlo,Consolas,monospace;background:#f1efea;border-radius:4px}
pre{padding:8px 10px;white-space:pre-wrap;word-break:break-word;margin:6px 0}
table{border-collapse:collapse;width:100%;background:#fff;border:1px solid #d9d6cf}td,th{text-align:left;padding:6px 10px;border-bottom:1px solid #eceae4;font-size:13px}
a{color:#1d1d1b}
</style></head><body><main>`)
	fmt.Fprintf(&b, "<h1>classload check</h1><div class=meta>Target <code>%s</code> &middot; level %s &middot; %s &middot; %d requests, %d bytes sent</div>",
		e(res.Target), res.Level, e(res.Started.Format("2006-01-02 15:04:05 MST")), res.Requests, res.BytesSent)
	b.WriteString(`<div class=sum>`)
	for _, s := range []Severity{Critical, High, Medium, Low, Info} {
		fmt.Fprintf(&b, `<div><b>%d</b>%s</div>`, count[s], s)
	}
	fmt.Fprintf(&b, `<div><b>%d</b>passed</div><div><b>%d</b>skipped</div></div>`, len(res.Passed), len(res.Skipped))
	for _, w := range res.Warnings {
		fmt.Fprintf(&b, `<p class=meta>Note: %s</p>`, e(w))
	}
	if a := res.Assist; a != nil {
		fmt.Fprintf(&b, `<p class=meta>Assist mode: %s. Model calls: %d. Rule fallbacks: %d. Agent rounds: %d, probes: %d. Sent to providers: %s.`, e(a.Mode), a.Calls, a.Fallbacks, a.Steps, a.Probes, e(a.Sent))
		if len(a.Providers) > 0 {
			fmt.Fprintf(&b, " Providers that answered: %s.", e(strings.Join(a.Providers, ", ")))
		}
		b.WriteString(" Notes are explanations only; they never change a finding or its severity.</p>")
		if a.PlanWhy != "" {
			fmt.Fprintf(&b, `<p class=meta>AI planner note (generated text, not advice): %s</p>`, e(a.PlanWhy))
		}
	}
	if ch := capChains(res.Chains); len(ch) > 0 {
		b.WriteString("<h2>How findings combine</h2><ul>")
		for _, c := range ch {
			fmt.Fprintf(&b, "<li>%s</li>", e(c))
		}
		b.WriteString("</ul>")
	}
	b.WriteString("<h2>Findings</h2>")
	if len(res.Findings) == 0 {
		b.WriteString("<p>No findings from the checks that ran.</p>")
	}
	for _, f := range res.Findings {
		c := sevColour[f.Severity]
		fmt.Fprintf(&b, `<div class=f style="border-left-color:%s"><h3><span class=tag style="background:%s;color:%s">%s</span>%s</h3>`, c[0], c[1], c[0], e(string(f.Severity)), e(f.Title))
		fmt.Fprintf(&b, `<p class=meta><code>%s</code> &middot; %s &middot; confidence %s`, e(f.ID), e(string(f.Category)), e(string(f.Confidence)))
		if f.Verified != "" {
			fmt.Fprintf(&b, " &middot; %s", e("probe verdict: "+f.Verified))
		}
		if f.CWE != "" {
			fmt.Fprintf(&b, " &middot; %s", e(f.CWE))
		}
		b.WriteString("</p>")
		if f.URL != "" {
			fmt.Fprintf(&b, `<p>URL <code>%s</code></p>`, e(f.URL))
		}
		if f.Evidence != "" {
			fmt.Fprintf(&b, `<pre>%s</pre>`, e(f.Evidence))
		}
		fmt.Fprintf(&b, `<p><b>Fix:</b> %s</p>`, e(f.Fix))
		if f.Note != "" {
			fmt.Fprintf(&b, `<p class=meta><b>%s:</b> %s</p>`, noteLabel(f), e(f.Note))
		}
		if strings.HasPrefix(f.Ref, "https://") {
			fmt.Fprintf(&b, `<p class=meta>Reference: <a href="%s" rel="noopener noreferrer">%s</a></p>`, e(f.Ref), e(f.Ref))
		}
		b.WriteString("</div>")
	}
	if len(res.Passed) > 0 {
		b.WriteString("<h2>Checked and clean</h2><p>")
		for i, id := range res.Passed {
			if i > 0 {
				b.WriteString(", ")
			}
			fmt.Fprintf(&b, "<code>%s</code>", e(id))
		}
		b.WriteString("</p>")
	}
	if len(res.Skipped) > 0 {
		b.WriteString("<h2>Not run</h2><table><tr><th>Check</th><th>Reason</th></tr>")
		for _, k := range res.Skipped {
			fmt.Fprintf(&b, "<tr><td><code>%s</code></td><td>%s</td></tr>", e(k.ID), e(k.Reason))
		}
		b.WriteString("</table>")
	}
	b.WriteString(`<p class=meta style="margin-top:32px">Evidence is redacted: cookie values, tokens and file contents are never copied. This report shows weaknesses seen in responses. It is not a penetration test.</p></main></body></html>`)
	return b.Bytes(), nil
}

// Write renders one format.
func Write(format string, res *Result) ([]byte, error) {
	switch format {
	case "json":
		return WriteJSON(res)
	case "html":
		return WriteHTML(res)
	case "junit":
		return WriteJUnit(res)
	case "sarif":
		return WriteSARIF(res)
	}
	return nil, fmt.Errorf("unknown format %q (json, html, junit, sarif)", format)
}

// Ext is the file extension of a format.
func Ext(format string) string {
	switch format {
	case "junit":
		return "junit.xml"
	case "sarif":
		return "sarif"
	}
	return format
}

// Plain removes control characters and angle brackets so model or rule text is
// safe to print in a terminal. HTML, XML and JSON writers escape on their own.
func Plain(s string) string {
	var b strings.Builder
	for _, c := range s {
		if c == '\n' || c == '\t' {
			b.WriteRune(' ')
			continue
		}
		if c < 0x20 || c == 0x7f || (c >= 0x80 && c < 0xa0) || c == '<' || c == '>' || (c >= 0x202a && c <= 0x202e) || (c >= 0x2066 && c <= 0x2069) {
			continue
		}
		b.WriteRune(c)
	}
	return b.String()
}

func noteLabel(f Finding) string {
	if f.NoteBy == "ai" {
		return "AI note"
	}
	return "Note"
}

// NoteLabel names where a finding's note came from, for the terminal report.
func NoteLabel(f Finding) string { return noteLabel(f) }

func capChains(c []string) []string {
	if len(c) > MaxChains {
		return c[:MaxChains]
	}
	return c
}

func noteLine(f Finding) string {
	if f.Note == "" {
		return ""
	}
	return "\n" + strings.ToLower(noteLabel(f)) + ": " + Plain(f.Note)
}

// verdictLine is the JUnit/terminal form of a probe verdict. The word is a
// fixed enum; Plain is belt and braces.
func verdictLine(f Finding) string {
	if f.Verified == "" {
		return ""
	}
	return "\nprobe verdict: " + Plain(f.Verified)
}

func noteSuffix(f Finding) string {
	if f.Note == "" {
		return ""
	}
	return " " + noteLabel(f) + ": " + Plain(f.Note)
}
