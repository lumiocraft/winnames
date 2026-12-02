package importer

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
)

var pmVarRe = regexp.MustCompile(`\{\{\s*([^{}]+?)\s*\}\}`)

type pmCtx struct {
	sc        *Scenario
	sec       *secrets
	vars      map[string]string
	varList   []string
	used      map[string]bool
	origin    map[string]string // origin variable -> BASE_URL or BASE_URL_n
	warns     map[string]int
	names     map[string]int
	skip      map[string]bool
	scripts   int
	excluded  string
	originLit map[string]string
}

func (c *pmCtx) warn(f string, a ...any) { c.warns[fmt.Sprintf(f, a...)]++ }

func (c *pmCtx) setVar(k, v string) {
	if _, ok := c.vars[k]; !ok {
		c.varList = append(c.varList, k)
	}
	c.vars[k] = v
}

func pmVars(list []any, c *pmCtx, only func(string) bool) {
	for _, v := range list {
		m := asObj(v)
		k := asStr(m["key"])
		if k == "" || m["disabled"] == true || m["enabled"] == false {
			continue
		}
		c.setVar(k, asStr(m["value"]))
	}
}

// FromPostman converts a Postman collection (v2.0 or v2.1). Scripts are
// not run. Environment files are rejected as the main input; pass one in
// Options.PostmanEnv to read variables from it.
func FromPostman(data []byte, opt Options) (*Scenario, error) {
	var root obj
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("not valid JSON: %w", err)
	}
	info := asObj(root["info"])
	if info == nil || root["item"] == nil {
		switch {
		case root["values"] != nil && (root["name"] != nil || root["_postman_variable_scope"] != nil):
			return nil, fmt.Errorf("this is a Postman variables file (environment or globals), not a collection. Import the collection and pass this file as the environment")
		case root["requests"] != nil && root["order"] != nil:
			return nil, fmt.Errorf("this is a Postman collection v1 file. Export it again as v2.1 (v1 is not supported)")
		}
		return nil, fmt.Errorf("not a Postman collection: no info and item fields")
	}
	schema := asStr(info["schema"])
	if schema == "" {
		schema = asStr(info["_postman_schema"])
	}
	if !strings.Contains(schema, "2.0.0") && !strings.Contains(schema, "2.1.0") {
		return nil, fmt.Errorf("unsupported Postman collection schema %q (supported: v2.0 and v2.1)", schema)
	}
	c := &pmCtx{sc: &Scenario{Name: opt.Name, Source: "postman"}, sec: newSecrets(), vars: map[string]string{},
		used: map[string]bool{}, origin: map[string]string{}, warns: map[string]int{}, names: map[string]int{}, originLit: map[string]string{}, skip: map[string]bool{}}
	for _, g := range opt.SkipGroups {
		c.skip[g] = true
	}
	if c.sc.Name == "" {
		c.sc.Name = "imported-postman"
		if n := asStr(info["name"]); n != "" {
			c.sc.Name = "imported-" + envNameLower(n)
		}
	}
	pmVars(asList(root["variable"]), c, nil)
	if len(opt.PostmanEnv) > 0 {
		var env obj
		if err := json.Unmarshal(opt.PostmanEnv, &env); err != nil || env["values"] == nil {
			return nil, fmt.Errorf("the environment file is not a Postman environment export")
		}
		pmVars(asList(env["values"]), c, nil)
	}
	items := asList(root["item"])
	if len(items) == 0 {
		return nil, fmt.Errorf("the collection has no requests")
	}
	c.walk(items, nil, asObj(root["auth"]))
	if c.excluded != "" {
		return nil, &ExcludedError{Host: c.excluded}
	}
	if len(c.sc.Steps) == 0 {
		return nil, fmt.Errorf("the collection has no requests to import")
	}
	// variables: origin variables follow the loopback rule, secrets go to env
	var vars []KV
	for _, k := range c.varList {
		v := c.vars[k]
		if bn, ok := c.origin[k]; ok {
			kv := c.originVar(bn, k, v)
			if strings.HasPrefix(kv.Value, "\x00excluded:") {
				return nil, &ExcludedError{Host: strings.TrimPrefix(kv.Value, "\x00excluded:")}
			}
			vars = append(vars, kv)
			continue
		}
		if !c.used[k] && v == "" {
			continue
		}
		if strings.Contains(strings.ToLower(v), "duoforge.online") {
			return nil, &ExcludedError{Host: "duoforge.online"}
		}
		if secretNameRe.MatchString(k) && v != "" {
			c.sec.use(k)
			c.warn("variable %q looked like a credential, its value was dropped. Set %s in the environment.", k, envName(k))
			vars = append(vars, KV{envName(k), ""})
			c.rename(k, envName(k))
			continue
		}
		vars = append(vars, KV{k, v})
	}
	for k := range c.used {
		if _, ok := c.vars[k]; !ok && !strings.HasPrefix(k, "$") {
			if _, o := c.origin[k]; !o {
				vars = append(vars, KV{k, ""})
				c.warn("{{%s}} has no value in the collection. Set it under vars or in the environment.", k)
			}
		}
	}
	for bn, origin := range c.originLit {
		if u, _ := url.Parse(origin); u != nil && IsLoopbackHost(u.Hostname()) {
			vars = append(vars, KV{bn, origin})
		} else {
			vars = append(vars, KV{bn, ""})
			c.warn("%s was %s in the collection. It is left EMPTY on purpose: set it only to a system you own or may test.", bn, origin)
		}
	}
	c.sc.Variables = append(c.sc.Variables, vars...)
	if c.scripts > 0 {
		c.warn("%d request(s) have pre-request or test scripts. Scripts are NOT run, so values they set are missing and their assertions are gone.", c.scripts)
	}
	var ws []string
	for w, n := range c.warns {
		if n > 1 {
			w += fmt.Sprintf(" (%d times)", n)
		}
		ws = append(ws, w)
	}
	sort.Strings(ws)
	c.sc.Warnings = append(c.sc.Warnings, ws...)
	c.sec.finish(c.sc)
	hasBase := false
	for _, v := range c.sc.Variables {
		if v.Name == "BASE_URL" {
			hasBase = true
		}
	}
	if !hasBase {
		c.sc.Variables = append(c.sc.Variables, KV{"BASE_URL", ""})
		c.sc.Warnings = append(c.sc.Warnings, "no request starts with a base url variable, so BASE_URL is empty. Absolute URLs stay in the steps only if they are local.")
	}
	sort.SliceStable(c.sc.Variables, func(i, j int) bool { return c.sc.Variables[i].Name < c.sc.Variables[j].Name })
	return c.sc, nil
}

// rename updates {{old}} to {{new}} in every step after a variable is renamed.
func (c *pmCtx) rename(old, nw string) {
	re := regexp.MustCompile(`\{\{\s*` + regexp.QuoteMeta(old) + `\s*\}\}`)
	r := func(s string) string { return re.ReplaceAllString(s, "{{"+nw+"}}") }
	for i := range c.sc.Steps {
		st := &c.sc.Steps[i]
		st.URL, st.Body = r(st.URL), r(st.Body)
		for j := range st.Headers {
			st.Headers[j].Value = r(st.Headers[j].Value)
		}
	}
}

func (c *pmCtx) originVar(name, src, val string) KV {
	if val == "" {
		c.warn("{{%s}} (the base url) has no value. BASE_URL is empty on purpose.", src)
		return KV{name, ""}
	}
	u, err := url.Parse(val)
	if err != nil || u.Host == "" {
		c.warn("{{%s}} is not an absolute URL, BASE_URL is empty.", src)
		return KV{name, ""}
	}
	if IsExcludedHost(u.Hostname()) {
		return KV{name, "\x00excluded:" + u.Hostname()}
	}
	if IsLoopbackHost(u.Hostname()) {
		return KV{name, strings.TrimRight(val, "/")}
	}
	c.warn("{{%s}} was %s in the collection. BASE_URL is left EMPTY on purpose: set it only to a system you own or may test.", src, u.Scheme+"://"+u.Host)
	return KV{name, ""}
}

func (c *pmCtx) walk(items []any, path []string, auth obj) {
	for _, it := range items {
		m := asObj(it)
		if m == nil {
			continue
		}
		name := asStr(m["name"])
		if sub, ok := m["item"]; ok {
			if c.skip[name] {
				c.warn("folder %q was skipped as requested.", name)
				continue
			}
			a := auth
			if fa := asObj(m["auth"]); fa != nil {
				a = fa
			}
			c.walk(asList(sub), append(append([]string{}, path...), name), a)
			continue
		}
		a := auth
		req := m["request"]
		if rm := asObj(req); rm != nil && rm["auth"] != nil {
			a = asObj(rm["auth"])
		}
		c.request(m, req, path, a)
	}
}

func pmKV(list []any) [][2]string {
	var out [][2]string
	for _, v := range list {
		m := asObj(v)
		if m["disabled"] == true {
			continue
		}
		out = append(out, [2]string{asStr(m["key"]), asStr(m["value"])})
	}
	return out
}

func (c *pmCtx) markUsed(s string) {
	for _, m := range pmVarRe.FindAllStringSubmatch(s, -1) {
		c.used[m[1]] = true
		if strings.HasPrefix(m[1], "$") {
			c.warn("dynamic variable {{%s}} is not supported by classload and will not be filled.", m[1])
		}
	}
}

func (c *pmCtx) request(item obj, req any, path []string, auth obj) {
	name := strings.Join(append(append([]string{}, path...), asStr(item["name"])), " / ")
	if c.names[name]++; c.names[name] > 1 {
		name = fmt.Sprintf("%s (%d)", name, c.names[name])
	}
	st := Step{Name: name}
	var rawURL string
	var rm obj
	switch r := req.(type) {
	case string:
		rawURL, st.Method = r, "GET"
	case map[string]any:
		rm = r
		st.Method = strings.ToUpper(asStr(r["method"]))
		if st.Method == "" {
			st.Method = "GET"
		}
		switch u := r["url"].(type) {
		case string:
			rawURL = u
		case map[string]any:
			rawURL = pmURL(u)
		}
	default:
		c.warn("an item without a request (%q) was skipped.", name)
		return
	}
	if rawURL == "" {
		c.warn("request %q has no URL and was skipped.", name)
		return
	}
	if len(asList(item["event"])) > 0 {
		c.scripts++
	}
	// path variables :id
	if um := asObj(func() any { return rm["url"] }()); um != nil {
		for _, pv := range pmKV(asList(um["variable"])) {
			rawURL = strings.ReplaceAll(rawURL, "/:"+pv[0], "/"+pv[1])
		}
	}
	rawURL = strings.TrimSpace(rawURL)
	// leading {{var}} is the origin
	if m := regexp.MustCompile(`^\{\{\s*([^{}]+?)\s*\}\}`).FindStringSubmatch(rawURL); m != nil {
		v := m[1]
		bn, ok := c.origin[v]
		if !ok {
			bn = "BASE_URL"
			if len(c.origin) > 0 {
				bn = fmt.Sprintf("BASE_URL_%d", len(c.origin)+1)
			}
			c.origin[v] = bn
		}
		rawURL = "${" + bn + "}" + strings.TrimPrefix(rawURL, m[0])
		c.used[v] = true
	} else if strings.Contains(rawURL, "://") {
		pu, err := url.Parse(rawURL)
		if err != nil || pu.Host == "" {
			c.warn("request %q has an unreadable URL and was skipped.", name)
			return
		}
		if IsExcludedHost(pu.Hostname()) {
			c.excluded = pu.Hostname()
			return
		}
		origin := pu.Scheme + "://" + pu.Host
		bn := ""
		for k, v := range c.originLit {
			if v == origin {
				bn = k
			}
		}
		if bn == "" {
			bn = "BASE_URL"
			if len(c.originLit)+len(c.origin) > 0 {
				bn = fmt.Sprintf("BASE_URL_%d", len(c.originLit)+len(c.origin)+1)
			}
			c.originLit[bn] = origin
		}
		rawURL = "${" + bn + "}" + strings.TrimPrefix(rawURL, origin)
	} else if !strings.HasPrefix(rawURL, "/") {
		rawURL = "/" + rawURL
	}
	if m := regexp.MustCompile(`/:([A-Za-z_][A-Za-z0-9_]*)`).FindStringSubmatch(strings.SplitN(rawURL, "?", 2)[0]); m != nil {
		c.warn("request %q has the path variable :%s with no value. Replace it before running.", name, m[1])
	}
	c.markUsed(rawURL)
	// strip query secrets
	rawURL = c.sec.query(rawURL)
	st.URL = rawURL
	if rm != nil {
		ctype := ""
		for _, h := range pmKV(asList(rm["header"])) {
			if h[0] == "" || !keepHeader(h[0]) {
				continue
			}
			if strings.EqualFold(h[0], "cookie") {
				c.warn("Cookie headers were removed (they hold session secrets). classload keeps cookies per virtual user: log in with a step instead.")
				continue
			}
			v := h[1]
			if !strings.Contains(v, "{{") {
				v = c.sec.header(h[0], v)
			}
			c.markUsed(v)
			st.Headers = append(st.Headers, Header{h[0], v})
			if strings.EqualFold(h[0], "content-type") {
				ctype = h[1]
			}
		}
		if b := asObj(rm["body"]); b != nil {
			body, ct := c.body(b, name)
			if body != "" {
				st.Body = body
				if ctype == "" && ct != "" {
					st.Headers = append(st.Headers, Header{"Content-Type", ct})
					ctype = ct
				}
				c.markUsed(st.Body)
				st.Body = c.sec.body(st.Body, ctype)
			}
		}
	}
	c.applyAuth(&st, auth)
	if st.ExpectStatus == 0 {
		// a saved example response gives the expected status
		for _, r := range asList(item["response"]) {
			if code, ok := asObj(r)["code"].(float64); ok && code >= 200 && code < 300 {
				st.ExpectStatus = int(code)
				break
			}
		}
	}
	c.sc.Steps = append(c.sc.Steps, st)
}

func pmURL(u obj) string {
	if raw := asStr(u["raw"]); raw != "" {
		return raw
	}
	var host string
	switch h := u["host"].(type) {
	case string:
		host = h
	case []any:
		var p []string
		for _, x := range h {
			p = append(p, asStr(x))
		}
		host = strings.Join(p, ".")
	}
	var segs []string
	switch p := u["path"].(type) {
	case string:
		segs = []string{p}
	case []any:
		for _, x := range p {
			segs = append(segs, asStr(x))
		}
	}
	out := ""
	if host != "" {
		out = host
		if pr := asStr(u["protocol"]); pr != "" {
			out = pr + "://" + out
		}
		if pt := asStr(u["port"]); pt != "" {
			out += ":" + pt
		}
	}
	out += "/" + strings.Join(segs, "/")
	var q []string
	for _, kv := range pmKV(asList(u["query"])) {
		q = append(q, kv[0]+"="+kv[1])
	}
	if len(q) > 0 {
		out += "?" + strings.Join(q, "&")
	}
	return out
}

func (c *pmCtx) body(b obj, name string) (string, string) {
	switch asStr(b["mode"]) {
	case "raw":
		ct := ""
		if lang := asStr(asObj(asObj(b["options"])["raw"])["language"]); lang == "json" {
			ct = "application/json"
		} else if lang == "xml" {
			ct = "application/xml"
		}
		return asStr(b["raw"]), ct
	case "urlencoded":
		var p []string
		for _, kv := range pmKV(asList(b["urlencoded"])) {
			p = append(p, url.QueryEscape(kv[0])+"="+url.QueryEscape(kv[1]))
		}
		out := strings.Join(p, "&")
		return strings.NewReplacer("%7B%7B", "{{", "%7D%7D", "}}").Replace(out), "application/x-www-form-urlencoded"
	case "graphql":
		g := asObj(b["graphql"])
		payload := obj{"query": asStr(g["query"])}
		if vs := asStr(g["variables"]); vs != "" {
			var v any
			if json.Unmarshal([]byte(vs), &v) == nil {
				payload["variables"] = v
			}
		}
		return jsonString(payload), "application/json"
	case "formdata":
		c.warn("multipart form bodies (formdata) are not supported. The body of %q was left out.", name)
	case "file":
		c.warn("file bodies are not supported. The body of %q was left out.", name)
	case "":
	default:
		c.warn("body mode %q is not supported (request %q).", asStr(b["mode"]), name)
	}
	return "", ""
}

func (c *pmCtx) applyAuth(st *Step, auth obj) {
	if auth == nil {
		return
	}
	typ := asStr(auth["type"])
	get := func(key string) string {
		for _, kv := range pmKV(asList(auth[typ])) {
			if kv[0] == key {
				return kv[1]
			}
		}
		return ""
	}
	switch typ {
	case "noauth", "":
	case "bearer":
		v := get("token")
		if strings.HasPrefix(v, "{{") {
			c.markUsed(v)
			st.Headers = append(st.Headers, Header{"Authorization", "Bearer " + v})
		} else {
			st.Headers = append(st.Headers, Header{"Authorization", "Bearer " + c.sec.use("AUTH_TOKEN")})
		}
	case "basic":
		st.Headers = append(st.Headers, Header{"Authorization", "Basic " + c.sec.use("AUTH_BASIC")})
		c.warn("basic auth was replaced by an AUTH_BASIC placeholder: set it to base64(user:password).")
	case "apikey":
		k := get("key")
		if k == "" {
			k = "X-API-Key"
		}
		if get("in") == "query" {
			sep := "?"
			if strings.Contains(st.URL, "?") {
				sep = "&"
			}
			st.URL += sep + url.QueryEscape(k) + "=" + c.sec.use(k)
		} else {
			st.Headers = append(st.Headers, Header{k, c.sec.use(k)})
		}
	default:
		c.warn("auth type %q is not supported. Requests using it have no credentials.", typ)
	}
}
