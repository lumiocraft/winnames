package importer

import (
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"
)

type harFile struct {
	Log struct {
		Version string                `json:"version"`
		Creator struct{ Name string } `json:"creator"`
		Entries []harEntry            `json:"entries"`
	} `json:"log"`
}

type harEntry struct {
	Started  string  `json:"startedDateTime"`
	Time     float64 `json:"time"`
	Resource string  `json:"_resourceType"`
	WS       []any   `json:"_webSocketMessages"`
	Request  struct {
		Method      string                         `json:"method"`
		URL         string                         `json:"url"`
		HTTPVersion string                         `json:"httpVersion"`
		Headers     []struct{ Name, Value string } `json:"headers"`
		PostData    *struct {
			MimeType string                         `json:"mimeType"`
			Text     string                         `json:"text"`
			Params   []struct{ Name, Value string } `json:"params"`
		} `json:"postData"`
	} `json:"request"`
	Response struct {
		Status  int                            `json:"status"`
		Headers []struct{ Name, Value string } `json:"headers"`
		Content struct {
			MimeType string `json:"mimeType"`
			Text     string `json:"text"`
			Encoding string `json:"encoding"`
		} `json:"content"`
	} `json:"response"`
}

// FromHAR converts a HAR 1.2 file into a scenario.
func FromHAR(data []byte, opt Options) (*Scenario, error) {
	opt.defaults()
	var h harFile
	if err := json.Unmarshal(data, &h); err != nil {
		return nil, fmt.Errorf("not a valid HAR file: %w", err)
	}
	if h.Log.Entries == nil {
		return nil, fmt.Errorf("not a HAR file: no log.entries (is this a HAR export?)")
	}
	sc := &Scenario{Name: opt.Name, Source: "har"}
	if sc.Name == "" {
		sc.Name = "imported-har"
	}
	ents := h.Log.Entries
	type timed struct {
		e harEntry
		t time.Time
		i int
	}
	ts := make([]timed, len(ents))
	allParsed := true
	for i, e := range ents {
		t, err := time.Parse(time.RFC3339Nano, e.Started)
		if err != nil {
			allParsed = false
		}
		ts[i] = timed{e, t, i}
	}
	if allParsed {
		sort.SliceStable(ts, func(a, b int) bool { return ts[a].t.Before(ts[b].t) })
	}

	om := newOriginMap()
	sec := newSecrets()
	names := map[string]int{}
	skippedStatic, skippedOther := 0, 0
	var prevEnd time.Time
	cookieWarn, wsWarn := false, 0
	var origs []Step
	var respBodies []respInfo // for correlation hints, parallel to sc.Steps

	for _, tt := range ts {
		e := tt.e
		method := strings.ToUpper(e.Request.Method)
		if method == "" || e.Request.URL == "" {
			skippedOther++
			continue
		}
		if len(e.WS) > 0 || strings.HasPrefix(e.Request.URL, "ws://") || strings.HasPrefix(e.Request.URL, "wss://") {
			wsWarn++
			continue
		}
		if method == "OPTIONS" || method == "CONNECT" {
			skippedOther++
			continue
		}
		if e.Response.Status == 0 {
			skippedOther++
			sc.Warnings = append(sc.Warnings, fmt.Sprintf("skipped %s %s: the recording shows no response (cancelled or failed).", method, trimQuery(e.Request.URL)))
			continue
		}
		rt := strings.ToLower(e.Resource)
		static := rt == "image" || rt == "stylesheet" || rt == "font" || rt == "script" || rt == "media" || rt == "manifest" ||
			isStaticURL(e.Request.URL)
		mt := strings.ToLower(e.Response.Content.MimeType)
		if strings.HasPrefix(mt, "image/") || strings.HasPrefix(mt, "font/") || mt == "text/css" || strings.Contains(mt, "javascript") {
			static = true
		}
		if static && !opt.IncludeStatic {
			skippedStatic++
			continue
		}
		raw, err := om.rewrite(e.Request.URL)
		if err != nil {
			if _, ok := err.(*ExcludedError); ok {
				return nil, err
			}
			sc.Warnings = append(sc.Warnings, "skipped one entry: "+err.Error())
			skippedOther++
			continue
		}
		rawURL := raw
		raw = sec.query(raw)
		st := Step{Method: method, URL: raw}
		og := Step{Method: method, URL: rawURL}
		ctype := ""
		for _, hd := range e.Request.Headers {
			if strings.EqualFold(hd.Name, "cookie") {
				cookieWarn = true
				continue
			}
			if !keepHeader(hd.Name) {
				continue
			}
			if strings.EqualFold(hd.Name, "content-type") {
				ctype = hd.Value
			}
			val := sec.header(hd.Name, hd.Value)
			if (strings.EqualFold(hd.Name, "origin") || strings.EqualFold(hd.Name, "referer")) && strings.HasPrefix(val, "http") {
				if rv, err := om.rewrite(val); err == nil {
					val = rv
				}
			}
			st.Headers = append(st.Headers, Header{hd.Name, val})
			og.Headers = append(og.Headers, Header{hd.Name, hd.Value})
		}
		if pd := e.Request.PostData; pd != nil {
			body := pd.Text
			if body == "" && len(pd.Params) > 0 {
				var parts []string
				for _, p := range pd.Params {
					parts = append(parts, url.QueryEscape(p.Name)+"="+url.QueryEscape(p.Value))
				}
				body = strings.Join(parts, "&")
			}
			if ctype == "" {
				ctype = pd.MimeType
			}
			if strings.Contains(strings.ToLower(ctype), "multipart/form-data") {
				sc.Warnings = append(sc.Warnings, fmt.Sprintf("%s %s is a multipart upload. The body was dropped because the boundary and file content are not reproducible from a HAR.", method, trimQuery(e.Request.URL)))
				body = ""
			}
			st.Body = sec.body(body, ctype)
			og.Body = body
		}
		base := method + " " + pathOf(e.Request.URL)
		names[base]++
		st.Name = base
		if names[base] > 1 {
			st.Name = fmt.Sprintf("%s (%d)", base, names[base])
		}
		switch s := e.Response.Status; {
		case s >= 200 && s < 300:
			st.ExpectStatus = s
		case s >= 300 && s < 400:
			st.Note = fmt.Sprintf("recorded redirect %d, no status check set", s)
		default:
			st.Note = fmt.Sprintf("recorded status %d, no status check set", s)
		}
		if allParsed && !opt.NoThink && !prevEnd.IsZero() && len(sc.Steps) > 0 {
			gap := tt.t.Sub(prevEnd)
			if gap >= opt.MinThink {
				if gap > opt.MaxThink {
					gap = opt.MaxThink
				}
				sc.Steps[len(sc.Steps)-1].Think = gap.Round(100 * time.Millisecond)
			}
		}
		prevEnd = tt.t.Add(time.Duration(e.Time * float64(time.Millisecond)))
		warnCorrelation(sc, &st)
		sc.Steps = append(sc.Steps, st)
		origs = append(origs, og)
		ri := respInfo{status: e.Response.Status, mime: mt}
		if e.Response.Content.Encoding == "" {
			ri.body = e.Response.Content.Text
		}
		respBodies = append(respBodies, ri)
	}
	if len(sc.Steps) == 0 {
		return nil, fmt.Errorf("no usable requests in the HAR (%d static assets skipped, %d other entries skipped). Use -include-static to keep static files", skippedStatic, skippedOther)
	}
	if skippedStatic > 0 {
		sc.Warnings = append(sc.Warnings, fmt.Sprintf("%d static asset request(s) (images, css, fonts, scripts) were left out. Use include-static to keep them.", skippedStatic))
	}
	if wsWarn > 0 {
		sc.Warnings = append(sc.Warnings, fmt.Sprintf("%d WebSocket entr(y/ies) were left out: a HAR does not hold enough to replay a socket conversation.", wsWarn))
	}
	if cookieWarn {
		sc.Warnings = append(sc.Warnings, "Cookie headers were removed (they hold session secrets). classload keeps cookies per virtual user: log in with a step instead.")
	}
	if allParsed && !opt.NoThink {
		sc.Warnings = append(sc.Warnings, fmt.Sprintf("think times come from the recorded gaps between requests (gaps under %s are dropped, gaps over %s are capped).", opt.MinThink, opt.MaxThink))
	}
	correlate(sc, origs, respBodies, opt.Correlate)
	om.finish(sc)
	sec.finish(sc)
	return sc, nil
}

func trimQuery(raw string) string {
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		return raw[:i]
	}
	return raw
}

func pathOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Path == "" {
		return "/"
	}
	return u.Path
}
