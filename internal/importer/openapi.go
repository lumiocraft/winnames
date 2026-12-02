package importer

import (
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

type obj = map[string]any

func asObj(v any) obj {
	switch m := v.(type) {
	case map[string]any:
		return m
	}
	return nil
}
func asList(v any) []any { l, _ := v.([]any); return l }
func asStr(v any) string {
	switch s := v.(type) {
	case string:
		return s
	case int:
		return strconv.Itoa(s)
	case int64:
		return strconv.FormatInt(s, 10)
	case float64:
		return strconv.FormatFloat(s, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(s)
	}
	return ""
}

type oas struct {
	root  obj
	v2    bool
	warns map[string]bool
	order []string
	no2xx int
}

func (o *oas) warn(f string, a ...any) {
	m := fmt.Sprintf(f, a...)
	if !o.warns[m] {
		o.warns[m] = true
		o.order = append(o.order, m)
	}
}

// resolve follows local $ref pointers (#/a/b). A remote or broken ref
// returns nil and a warning. Depth guards against ref loops.
func (o *oas) resolve(v any) any {
	for i := 0; i < 20; i++ {
		m := asObj(v)
		ref, ok := m["$ref"].(string)
		if !ok {
			return v
		}
		if !strings.HasPrefix(ref, "#/") {
			o.warn("the reference %q points outside the document and was not followed", ref)
			return nil
		}
		var cur any = o.root
		for _, part := range strings.Split(ref[2:], "/") {
			part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
			if u, err := url.PathUnescape(part); err == nil {
				part = u
			}
			cur = asObj(cur)[part]
			if cur == nil {
				o.warn("the reference %q does not resolve", ref)
				return nil
			}
		}
		v = cur
	}
	o.warn("a $ref chain is too deep or loops")
	return nil
}

// sample builds an example value from a schema. seen guards $ref cycles.
func (o *oas) sample(schema any, depth int, seen map[string]bool) any {
	if depth > 6 {
		return nil
	}
	m := asObj(schema)
	if m == nil {
		return nil
	}
	if ref, ok := m["$ref"].(string); ok {
		if seen[ref] {
			return nil
		}
		seen2 := map[string]bool{ref: true}
		for k := range seen {
			seen2[k] = true
		}
		return o.sample(o.resolve(m), depth+1, seen2)
	}
	for _, k := range []string{"example", "default"} {
		if v, ok := m[k]; ok {
			return v
		}
	}
	if l := asList(m["enum"]); len(l) > 0 {
		return l[0]
	}
	if l := asList(m["allOf"]); len(l) > 0 {
		out := obj{}
		for _, s := range l {
			if sm, ok := o.sample(s, depth+1, seen).(obj); ok {
				for k, v := range sm {
					out[k] = v
				}
			}
		}
		return out
	}
	for _, k := range []string{"oneOf", "anyOf"} {
		if l := asList(m[k]); len(l) > 0 {
			return o.sample(l[0], depth+1, seen)
		}
	}
	typ := asStr(m["type"])
	if typ == "" {
		if m["properties"] != nil {
			typ = "object"
		} else if m["items"] != nil {
			typ = "array"
		}
	}
	switch typ {
	case "object":
		out := obj{}
		for k, p := range asObj(m["properties"]) {
			if pm := asObj(o.resolve(p)); pm != nil && pm["readOnly"] == true {
				continue
			}
			if v := o.sample(p, depth+1, seen); v != nil {
				out[k] = v
			}
		}
		return out
	case "array":
		if v := o.sample(m["items"], depth+1, seen); v != nil {
			return []any{v}
		}
		return []any{}
	case "integer":
		if f, ok := m["minimum"]; ok {
			return f
		}
		return 1
	case "number":
		if f, ok := m["minimum"]; ok {
			return f
		}
		return 1.5
	case "boolean":
		return true
	case "string":
		switch asStr(m["format"]) {
		case "date-time":
			return "2024-01-01T00:00:00Z"
		case "date":
			return "2024-01-01"
		case "uuid":
			return "00000000-0000-4000-8000-000000000000"
		case "email":
			return "user@example.test"
		case "uri", "url":
			return "http://localhost/"
		case "byte", "binary":
			return "AAAA"
		}
		return "string"
	}
	return nil
}

func jsonString(v any) string {
	var sb strings.Builder
	writeJSON(&sb, v)
	return sb.String()
}

func writeJSON(sb *strings.Builder, v any) {
	switch x := v.(type) {
	case nil:
		sb.WriteString("null")
	case string:
		sb.WriteString(strconv.Quote(x))
	case bool:
		sb.WriteString(strconv.FormatBool(x))
	case int, int64, float64:
		sb.WriteString(asStr(x))
	case []any:
		sb.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				sb.WriteByte(',')
			}
			writeJSON(sb, e)
		}
		sb.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		sb.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				sb.WriteByte(',')
			}
			sb.WriteString(strconv.Quote(k))
			sb.WriteByte(':')
			writeJSON(sb, x[k])
		}
		sb.WriteByte('}')
	default:
		sb.WriteString(strconv.Quote(fmt.Sprint(x)))
	}
}

type oasParam struct {
	name, in string
	required bool
	val      string
	has      bool
}

func (o *oas) paramValue(p obj) (string, bool) {
	for _, k := range []string{"example", "default"} {
		if v, ok := p[k]; ok {
			return asStr(v), true
		}
	}
	if ex := asObj(p["examples"]); len(ex) > 0 {
		keys := make([]string, 0)
		for k := range ex {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if em := asObj(o.resolve(ex[keys[0]])); em != nil && em["value"] != nil {
			return asStr(em["value"]), true
		}
	}
	schema := p["schema"]
	if schema == nil {
		schema = p // swagger 2: type/enum/default live on the parameter
	}
	v := o.sample(schema, 0, map[string]bool{})
	if v == nil {
		return "", false
	}
	if l, ok := v.([]any); ok {
		if len(l) == 0 {
			return "", false
		}
		v = l[0]
	}
	return asStr(v), true
}

var httpMethods = []string{"get", "put", "post", "delete", "patch", "head"}

// FromOpenAPI converts an OpenAPI 3.x or Swagger 2.0 document (JSON or YAML)
// into one step per operation. Only local $refs are followed.
func FromOpenAPI(data []byte, opt Options) (*Scenario, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("not valid JSON or YAML: %w", err)
	}
	var root obj
	if err := doc.Decode(&root); err != nil || root == nil {
		return nil, fmt.Errorf("not an OpenAPI document: expected an object at the top")
	}
	o := &oas{root: root, warns: map[string]bool{}}
	switch {
	case strings.HasPrefix(asStr(root["openapi"]), "3."):
	case asStr(root["swagger"]) == "2.0":
		o.v2 = true
	case root["openapi"] != nil || root["swagger"] != nil:
		return nil, fmt.Errorf("unsupported OpenAPI version %q (supported: 3.x and Swagger 2.0)", asStr(root["openapi"])+asStr(root["swagger"]))
	default:
		return nil, fmt.Errorf("not an OpenAPI or Swagger document: no openapi or swagger field")
	}
	if len(asObj(root["paths"])) == 0 {
		return nil, fmt.Errorf("the document has no paths")
	}
	title := asStr(asObj(root["info"])["title"])
	sc := &Scenario{Name: opt.Name, Source: "openapi"}
	if sc.Name == "" {
		sc.Name = "imported-openapi"
		if title != "" {
			sc.Name = "imported-" + envNameLower(title)
		}
	}
	om := newOriginMap()
	sec := newSecrets()

	// servers
	var origin, prefix string
	if o.v2 {
		host := asStr(root["host"])
		prefix = strings.TrimRight(asStr(root["basePath"]), "/")
		scheme := "https"
		if sl := asList(root["schemes"]); len(sl) > 0 {
			scheme = asStr(sl[0])
			for _, s := range sl {
				if asStr(s) == "https" {
					scheme = "https"
				}
			}
		}
		if host != "" {
			origin = scheme + "://" + host
		}
	} else if sl := asList(root["servers"]); len(sl) > 0 {
		for i, s := range sl {
			sm := asObj(s)
			u := asStr(sm["url"])
			for name, vv := range asObj(sm["variables"]) {
				u = strings.ReplaceAll(u, "{"+name+"}", asStr(asObj(vv)["default"]))
			}
			if i == 0 {
				pu, err := url.Parse(u)
				if err != nil {
					return nil, fmt.Errorf("cannot read server url %q", u)
				}
				if pu.Host != "" {
					origin = pu.Scheme + "://" + pu.Host
				}
				prefix = strings.TrimRight(pu.Path, "/")
				if origin != "" && pu.Scheme != "http" && pu.Scheme != "https" {
					return nil, fmt.Errorf("unsupported server scheme in %q", u)
				}
			}
			if pu, err := url.Parse(u); err == nil && IsExcludedHost(pu.Hostname()) {
				return nil, &ExcludedError{Host: pu.Hostname()}
			}
		}
		if len(sl) > 1 {
			o.warn("the document lists %d servers. Only the first path prefix is used and no server origin is baked in.", len(sl))
		}
	}
	if origin != "" {
		if u, _ := url.Parse(origin); u != nil && IsExcludedHost(u.Hostname()) {
			return nil, &ExcludedError{Host: u.Hostname()}
		}
		om.varFor(origin)
	} else {
		o.warn("the document gives no absolute server. Set target.base_url yourself.")
		om.vars["(none)"] = "BASE_URL"
		om.order = append(om.order, "(none)")
	}

	// secure schemes
	schemes := asObj(root["securityDefinitions"])
	if !o.v2 {
		schemes = asObj(asObj(root["components"])["securitySchemes"])
	}
	globalSec := asList(root["security"])

	// path order from the document
	var pathKeys []string
	for i := 0; i+1 < len(doc.Content[0].Content); i += 2 {
		if doc.Content[0].Content[i].Value == "paths" {
			pn := doc.Content[0].Content[i+1]
			for j := 0; j+1 < len(pn.Content); j += 2 {
				pathKeys = append(pathKeys, pn.Content[j].Value)
			}
		}
	}
	paths := asObj(root["paths"])
	tagOK := func(op obj) bool {
		if len(opt.Tags) == 0 {
			return true
		}
		for _, t := range asList(op["tags"]) {
			for _, w := range opt.Tags {
				if asStr(t) == w {
					return true
				}
			}
		}
		return false
	}
	names := map[string]int{}
	skipped := 0
	for _, p := range pathKeys {
		pi := asObj(o.resolve(paths[p]))
		if pi == nil {
			continue
		}
		for _, m := range httpMethods {
			op := asObj(pi[m])
			if op == nil {
				continue
			}
			if !tagOK(op) {
				skipped++
				continue
			}
			st := o.operation(sc, sec, strings.ToUpper(m), p, prefix, pi, op, schemes, globalSec)
			base := asStr(op["operationId"])
			if base == "" {
				base = st.Method + " " + p
			}
			names[base]++
			st.Name = base
			if names[base] > 1 {
				st.Name = fmt.Sprintf("%s (%d)", base, names[base])
			}
			sc.Steps = append(sc.Steps, st)
		}
	}
	if skipped > 0 {
		o.warn("%d operation(s) were left out by the tag filter.", skipped)
	}
	if len(sc.Steps) == 0 {
		return nil, fmt.Errorf("no operations to import (supported methods: get, put, post, delete, patch, head)")
	}
	o.warn("an OpenAPI file is a description, not a recorded journey: steps run in document order and example values are generated. Edit the order and data to match real user behaviour.")
	if o.no2xx > 0 {
		o.warn("%d operation(s) list no 2xx response, so they have no status check.", o.no2xx)
	}
	sc.Warnings = append(sc.Warnings, o.order...)
	if origin != "" {
		om.finish(sc)
	} else {
		sc.Variables = append(sc.Variables, KV{"BASE_URL", ""})
	}
	sec.finish(sc)
	return sc, nil
}

func envNameLower(s string) string {
	return strings.ToLower(strings.ReplaceAll(envName(s), "_", "-"))
}

func (o *oas) operation(sc *Scenario, sec *secrets, method, path, prefix string, pi, op obj, schemes obj, globalSec []any) Step {
	st := Step{Method: method}
	// merge parameters: operation overrides path level
	params := map[string]oasParam{}
	bodyParams := map[string]obj{}
	var keys []string
	add := func(list []any) {
		for _, pv := range list {
			pm := asObj(o.resolve(pv))
			if pm == nil {
				continue
			}
			key := asStr(pm["in"]) + ":" + asStr(pm["name"])
			if _, ok := params[key]; !ok {
				keys = append(keys, key)
			}
			v, has := o.paramValue(pm)
			params[key] = oasParam{asStr(pm["name"]), asStr(pm["in"]), pm["required"] == true, v, has}
			if asStr(pm["in"]) == "body" || asStr(pm["in"]) == "formData" {
				params[key] = oasParam{name: asStr(pm["name"]), in: asStr(pm["in"]), required: true}
				bodyParams[key] = pm
			}
		}
	}
	add(asList(pi["parameters"]))
	add(asList(op["parameters"]))
	u := prefix + path
	var q []string
	var form []string
	for _, k := range keys {
		p := params[k]
		switch p.in {
		case "path":
			v := p.val
			if !p.has {
				v = "1"
				o.warn("%s %s: path parameter {%s} has no example, 1 was used.", method, path, p.name)
			}
			u = strings.ReplaceAll(u, "{"+p.name+"}", url.PathEscape(v))
		case "query":
			if p.required {
				v := p.val
				if !p.has {
					v = "string"
				}
				q = append(q, url.QueryEscape(p.name)+"="+url.QueryEscape(v))
			}
		case "header":
			if p.required && p.has && keepHeader(p.name) && !strings.EqualFold(p.name, "authorization") {
				st.Headers = append(st.Headers, Header{p.name, sec.header(p.name, p.val)})
			}
		case "formData":
			pm := bodyParams[k]
			v, _ := o.paramValue(pm)
			if asStr(pm["type"]) == "file" {
				o.warn("%s %s: file upload field %q was left out.", method, path, p.name)
				continue
			}
			if pm["required"] == true || v != "" {
				form = append(form, url.QueryEscape(p.name)+"="+url.QueryEscape(v))
			}
		case "body":
			pm := bodyParams[k]
			if v := o.sample(pm["schema"], 0, map[string]bool{}); v != nil {
				st.Body = jsonString(v)
				st.Headers = append(st.Headers, Header{"Content-Type", "application/json"})
			}
		}
	}
	if len(form) > 0 {
		st.Body = strings.Join(form, "&")
		st.Headers = append(st.Headers, Header{"Content-Type", "application/x-www-form-urlencoded"})
	}
	if rb := asObj(o.resolve(op["requestBody"])); rb != nil {
		content := asObj(rb["content"])
		var ct string
		for _, c := range []string{"application/json", "application/x-www-form-urlencoded"} {
			if content[c] != nil {
				ct = c
				break
			}
		}
		if ct == "" {
			for c := range content {
				if strings.Contains(c, "json") {
					ct = c
				}
			}
		}
		if ct == "" && len(content) > 0 {
			var cs []string
			for c := range content {
				cs = append(cs, c)
			}
			sort.Strings(cs)
			o.warn("%s %s: request body type %s is not supported (json and urlencoded are). The body was left out.", method, path, cs[0])
		} else if ct != "" {
			mt := asObj(o.resolve(content[ct]))
			var val any
			if mt != nil {
				if e, ok := mt["example"]; ok {
					val = e
				} else if ex := asObj(mt["examples"]); len(ex) > 0 {
					var ks []string
					for k := range ex {
						ks = append(ks, k)
					}
					sort.Strings(ks)
					if em := asObj(o.resolve(ex[ks[0]])); em != nil {
						val = em["value"]
					}
				}
				if val == nil {
					val = o.sample(mt["schema"], 0, map[string]bool{})
				}
			}
			if val != nil {
				if ct == "application/x-www-form-urlencoded" {
					if mm, ok := val.(obj); ok {
						var ks []string
						for k := range mm {
							ks = append(ks, k)
						}
						sort.Strings(ks)
						var parts []string
						for _, k := range ks {
							parts = append(parts, url.QueryEscape(k)+"="+url.QueryEscape(asStr(mm[k])))
						}
						st.Body = strings.Join(parts, "&")
					}
				} else {
					st.Body = jsonString(val)
				}
				st.Headers = append(st.Headers, Header{"Content-Type", ct})
			}
		}
	}
	// security: first requirement of the operation, else the global one
	secReq := globalSec
	if s, ok := op["security"]; ok {
		secReq = asList(s)
	}
	if len(secReq) > 0 {
		for name := range asObj(secReq[0]) {
			sm := asObj(o.resolve(schemes[name]))
			if sm == nil {
				continue
			}
			typ := asStr(sm["type"])
			switch {
			case typ == "apiKey" && asStr(sm["in"]) == "header":
				st.Headers = append(st.Headers, Header{asStr(sm["name"]), sec.use(asStr(sm["name"]))})
			case typ == "apiKey" && asStr(sm["in"]) == "query":
				q = append(q, url.QueryEscape(asStr(sm["name"]))+"="+sec.use(asStr(sm["name"])))
			case typ == "http" && strings.EqualFold(asStr(sm["scheme"]), "basic"), typ == "basic":
				st.Headers = append(st.Headers, Header{"Authorization", "Basic " + sec.use("AUTH_BASIC")})
			case typ == "http", typ == "oauth2", typ == "openIdConnect":
				st.Headers = append(st.Headers, Header{"Authorization", "Bearer " + sec.use("AUTH_TOKEN")})
				if typ != "http" {
					o.warn("%s needs a token from an OAuth flow. classload does not run the flow: put a valid token in AUTH_TOKEN.", name)
				}
			}
			break
		}
	}
	if len(q) > 0 {
		u += "?" + strings.Join(q, "&")
	}
	st.URL = "${BASE_URL}" + u
	// expected status: lowest 2xx in responses
	best := 0
	for code := range asObj(op["responses"]) {
		if n, err := strconv.Atoi(code); err == nil && n >= 200 && n < 300 && (best == 0 || n < best) {
			best = n
		}
	}
	st.ExpectStatus = best
	if best == 0 {
		o.no2xx++
	}
	return st
}
