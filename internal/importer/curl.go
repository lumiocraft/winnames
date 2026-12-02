package importer

import (
	"encoding/base64"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// tokenizeShell splits a shell-style command text into commands of words.
// It understands '...', "...", $'...', backslash escapes and line
// continuations. A pipe, && or ; ends a command.
func tokenizeShell(src string) ([][]string, []string, error) {
	var cmds [][]string
	var warns []string
	var cur []string
	var w strings.Builder
	inWord := false
	flushWord := func() {
		if inWord {
			cur = append(cur, w.String())
			w.Reset()
			inWord = false
		}
	}
	endCmd := func() {
		flushWord()
		if len(cur) > 0 {
			cmds = append(cmds, cur)
			cur = nil
		}
	}
	rs := []rune(src)
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		switch {
		case c == '\\':
			if i+1 < len(rs) && rs[i+1] == '\n' {
				i++
				continue
			}
			if i+2 < len(rs) && rs[i+1] == '\r' && rs[i+2] == '\n' {
				i += 2
				continue
			}
			if i+1 < len(rs) {
				i++
				w.WriteRune(rs[i])
				inWord = true
			}
		case c == '\'':
			inWord = true
			i++
			for ; i < len(rs) && rs[i] != '\''; i++ {
				w.WriteRune(rs[i])
			}
			if i >= len(rs) {
				return nil, nil, fmt.Errorf("unterminated single quote")
			}
		case c == '"':
			inWord = true
			i++
			for ; i < len(rs) && rs[i] != '"'; i++ {
				if rs[i] == '\\' && i+1 < len(rs) {
					switch rs[i+1] {
					case '"', '\\', '$', '`':
						i++
						w.WriteRune(rs[i])
						continue
					case '\n':
						i++
						continue
					}
				}
				w.WriteRune(rs[i])
			}
			if i >= len(rs) {
				return nil, nil, fmt.Errorf("unterminated double quote")
			}
		case c == '$' && i+1 < len(rs) && rs[i+1] == '\'':
			inWord = true
			i += 2
			for ; i < len(rs) && rs[i] != '\''; i++ {
				if rs[i] != '\\' || i+1 >= len(rs) {
					w.WriteRune(rs[i])
					continue
				}
				i++
				switch rs[i] {
				case 'n':
					w.WriteByte('\n')
				case 't':
					w.WriteByte('\t')
				case 'r':
					w.WriteByte('\r')
				case '\\', '\'', '"':
					w.WriteRune(rs[i])
				case 'x':
					if i+2 < len(rs) {
						if n, err := strconv.ParseUint(string(rs[i+1:i+3]), 16, 8); err == nil {
							w.WriteByte(byte(n))
							i += 2
							continue
						}
					}
					w.WriteRune('x')
				case 'u':
					if i+4 < len(rs) {
						if n, err := strconv.ParseUint(string(rs[i+1:i+5]), 16, 32); err == nil {
							w.WriteRune(rune(n))
							i += 4
							continue
						}
					}
					w.WriteRune('u')
				default:
					w.WriteRune('\\')
					w.WriteRune(rs[i])
				}
			}
			if i >= len(rs) {
				return nil, nil, fmt.Errorf("unterminated $'...' string")
			}
		case c == '\n':
			endCmd()
		case c == ' ' || c == '\t' || c == '\r':
			flushWord()
		case c == '#' && !inWord:
			for i < len(rs) && rs[i] != '\n' {
				i++
			}
			i--
		case c == ';' || c == '|' || c == '&':
			if c == '&' && i+1 < len(rs) && rs[i+1] != '&' && inWord {
				w.WriteRune(c) // a lone & inside an unquoted URL
				continue
			}
			endCmd()
			if i+1 < len(rs) && (rs[i+1] == '|' || rs[i+1] == '&') {
				i++
			}
			if c == '|' {
				warns = append(warns, "a pipe was found: only the curl part before it was read")
			}
		default:
			inWord = true
			w.WriteRune(c)
		}
	}
	endCmd()
	return cmds, warns, nil
}

var curlArgOpts = map[string]bool{
	"-X": true, "--request": true, "-H": true, "--header": true, "-d": true, "--data": true, "--data-raw": true,
	"--data-binary": true, "--data-ascii": true, "--data-urlencode": true, "-F": true, "--form": true, "--form-string": true,
	"-u": true, "--user": true, "-b": true, "--cookie": true, "-c": true, "--cookie-jar": true, "-A": true, "--user-agent": true,
	"-e": true, "--referer": true, "--url": true, "-o": true, "--output": true, "-m": true, "--max-time": true,
	"--connect-timeout": true, "--retry": true, "-x": true, "--proxy": true, "--cacert": true, "--cert": true, "--key": true,
	"-E": true, "--json": true, "--max-redirs": true, "--resolve": true, "--connect-to": true, "-w": true, "--write-out": true,
	"--retry-delay": true, "--limit-rate": true, "-T": true, "--upload-file": true, "--oauth2-bearer": true, "-K": true, "--config": true,
	"--proxy-user": true, "-U": true, "--interface": true, "--dns-servers": true, "--hostname": true, "--cookie-jar-file": true,
	"--expect100-timeout": true, "-r": true, "--range": true, "-y": true, "--speed-time": true, "-Y": true, "--speed-limit": true,
}

var curlFlagOpts = map[string]bool{
	"-s": true, "--silent": true, "-S": true, "--show-error": true, "-v": true, "--verbose": true, "-i": true, "--include": true,
	"-L": true, "--location": true, "-k": true, "--insecure": true, "--compressed": true, "-I": true, "--head": true, "-G": true,
	"--get": true, "-O": true, "--remote-name": true, "-f": true, "--fail": true, "-g": true, "--globoff": true, "--http1.1": true,
	"--http2": true, "--http1.0": true, "--http2-prior-knowledge": true, "--http3": true, "-N": true, "--no-buffer": true,
	"--tr-encoding": true, "-#": true, "--progress-bar": true, "--path-as-is": true, "--fail-with-body": true, "-4": true, "-6": true,
	"--ipv4": true, "--ipv6": true, "--no-keepalive": true, "--tcp-nodelay": true, "--raw": true, "-n": true, "--netrc": true,
	"--location-trusted": true, "-V": true, "--version": true, "--post301": true, "--post302": true, "--basic": true, "--digest": true,
	"--ntlm": true, "--negotiate": true, "--anyauth": true, "--tlsv1.2": true, "--tlsv1.3": true,
}

// FromCurl converts one or more curl commands (Chrome's "Copy as cURL
// (bash)" works) into a scenario.
func FromCurl(src string, opt Options) (*Scenario, error) {
	if strings.Contains(src, "^\"") || strings.Contains(src, " ^\r\n") {
		return nil, fmt.Errorf("this looks like 'Copy as cURL (cmd)' (caret escapes). Use 'Copy as cURL (bash)' instead; cmd escaping is ambiguous and is not guessed")
	}
	cmds, warns, err := tokenizeShell(src)
	if err != nil {
		return nil, err
	}
	sc := &Scenario{Name: opt.Name, Source: "curl"}
	if sc.Name == "" {
		sc.Name = "imported-curl"
	}
	sc.Warnings = append(sc.Warnings, warns...)
	om := newOriginMap()
	sec := newSecrets()
	names := map[string]int{}
	for _, w := range cmds {
		base := w[0]
		if i := strings.LastIndexAny(base, `/\`); i >= 0 {
			base = base[i+1:]
		}
		if strings.ToLower(strings.TrimSuffix(base, ".exe")) != "curl" {
			sc.Warnings = append(sc.Warnings, fmt.Sprintf("skipped a command that is not curl: %q", base))
			continue
		}
		st, ws, err := parseCurl(w[1:], om, sec)
		if err != nil {
			return nil, err
		}
		sc.Warnings = append(sc.Warnings, ws...)
		b := st.Method + " " + pathOf(strings.Replace(st.URL, "${", "http://x/${", 0))
		if i := strings.Index(st.URL, "}"); i >= 0 && strings.HasPrefix(st.URL, "${") {
			b = st.Method + " " + pathOf("http://x"+trimQuery(st.URL[i+1:]))
		}
		names[b]++
		st.Name = b
		if names[b] > 1 {
			st.Name = fmt.Sprintf("%s (%d)", b, names[b])
		}
		warnCorrelation(sc, st)
		sc.Steps = append(sc.Steps, *st)
	}
	if len(sc.Steps) == 0 {
		return nil, fmt.Errorf("no curl command found")
	}
	om.finish(sc)
	sec.finish(sc)
	return sc, nil
}

func parseCurl(args []string, om *originMap, sec *secrets) (*Step, []string, error) {
	var warns []string
	st := &Step{}
	var urlStr, user string
	var data []string
	var urlenc []string
	var forms []string
	method := ""
	get, head := false, false
	var jsonBody bool
	ctypeSet := false
	setHeader := func(n, v string) {
		for i, h := range st.Headers {
			if strings.EqualFold(h.Name, n) {
				st.Headers[i].Value = v
				return
			}
		}
		st.Headers = append(st.Headers, Header{n, v})
	}
	next := func(i *int, opt string) (string, error) {
		if *i+1 >= len(args) {
			return "", fmt.Errorf("option %s needs a value", opt)
		}
		*i++
		return args[*i], nil
	}
	handle := func(name, val string) {
		switch name {
		case "-X", "--request":
			method = strings.ToUpper(val)
		case "-H", "--header":
			k, v, ok := strings.Cut(val, ":")
			if !ok {
				if strings.HasSuffix(val, ";") {
					return
				}
				warns = append(warns, fmt.Sprintf("header %q has no colon and was skipped", val))
				return
			}
			k, v = strings.TrimSpace(k), strings.TrimSpace(v)
			if strings.EqualFold(k, "cookie") {
				warns = append(warns, "a Cookie header was removed (session secret). classload keeps cookies per virtual user.")
				return
			}
			if !keepHeader(k) {
				return
			}
			if strings.EqualFold(k, "content-type") {
				ctypeSet = true
			}
			setHeader(k, v)
		case "-d", "--data", "--data-raw", "--data-ascii", "--data-binary":
			if strings.HasPrefix(val, "@") && name != "--data-raw" {
				st.BodyFile = val[1:]
				warns = append(warns, fmt.Sprintf("the body comes from the file %q. Keep that file next to the scenario.", val[1:]))
				return
			}
			data = append(data, val)
		case "--data-urlencode":
			urlenc = append(urlenc, val)
		case "--json":
			jsonBody = true
			data = append(data, val)
		case "-F", "--form", "--form-string":
			forms = append(forms, val)
		case "-u", "--user":
			user = val
		case "-b", "--cookie":
			warns = append(warns, "a cookie option was dropped (session secret). classload keeps cookies per virtual user.")
		case "-A", "--user-agent":
			setHeader("User-Agent", val)
		case "-e", "--referer":
			setHeader("Referer", val)
		case "--oauth2-bearer":
			setHeader("Authorization", "Bearer "+val)
		case "--url":
			urlStr = val
		case "-I", "--head":
			head = true
		case "-G", "--get":
			get = true
		case "-k", "--insecure":
			warns = append(warns, "-k (skip TLS verification) was NOT carried over. Turn verification off in the run options if you really need it.")
		case "-x", "--proxy", "--proxy-user", "-U":
			warns = append(warns, "a proxy option was ignored")
		case "--cacert", "--cert", "--key", "-E":
			warns = append(warns, name+" (client certificate or custom CA) was ignored: set it in the run options")
		case "-m", "--max-time", "--connect-timeout":
			warns = append(warns, name+" was ignored: set timeouts in the run options")
		case "--retry", "--retry-delay":
			warns = append(warns, name+" was ignored: retries hide errors in a load test")
		case "-T", "--upload-file":
			warns = append(warns, "an upload file option was ignored")
		case "--http2", "--http2-prior-knowledge":
			st.Note = "recorded with HTTP/2"
		case "--resolve", "--connect-to":
			warns = append(warns, name+" (DNS override) was ignored: it would point the test at a different machine than the URL says")
		case "-K", "--config":
			warns = append(warns, "a curl config file was not read")
		}
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case curlArgOpts[a]:
			v, err := next(&i, a)
			if err != nil {
				return nil, nil, err
			}
			handle(a, v)
		case strings.HasPrefix(a, "--") && strings.Contains(a, "=") && curlArgOpts[a[:strings.Index(a, "=")]]:
			k, v, _ := strings.Cut(a, "=")
			handle(k, v)
		case curlFlagOpts[a]:
			handle(a, "")
		case strings.HasPrefix(a, "--"):
			warns = append(warns, fmt.Sprintf("unknown option %s was ignored. If it takes a value, the next word may be misread.", a))
		case strings.HasPrefix(a, "-") && len(a) > 1:
			// short options, possibly combined: -sSL, -XPOST, -H'x: y'
			rest := a[1:]
			for len(rest) > 0 {
				o := "-" + rest[:1]
				rest = rest[1:]
				if curlArgOpts[o] {
					v := rest
					rest = ""
					if v == "" {
						var err error
						if v, err = next(&i, o); err != nil {
							return nil, nil, err
						}
					}
					handle(o, v)
				} else if curlFlagOpts[o] {
					handle(o, "")
				} else {
					warns = append(warns, fmt.Sprintf("unknown option %s was ignored", o))
				}
			}
		default:
			if urlStr == "" {
				urlStr = a
			} else {
				warns = append(warns, fmt.Sprintf("a second URL %q was ignored (one curl command is one request)", trimQuery(a)))
			}
		}
	}
	if urlStr == "" {
		return nil, nil, fmt.Errorf("a curl command has no URL")
	}
	if !strings.Contains(urlStr, "://") {
		host := strings.SplitN(strings.SplitN(urlStr, "/", 2)[0], ":", 2)[0]
		if !IsLoopbackHost(host) {
			return nil, nil, fmt.Errorf("URL %q has no scheme. curl would guess http://; write the full URL so the scenario is not guessed", trimQuery(urlStr))
		}
		urlStr = "http://" + urlStr
	}
	if user != "" {
		if _, err := base64.StdEncoding.DecodeString(""); err == nil {
			setHeader("Authorization", "Basic "+sec.use("AUTH_BASIC"))
		}
		warns = append(warns, "the -u user:password was replaced by the ${AUTH_BASIC} placeholder (base64 of user:password, set it in the environment)")
	}
	// body assembly
	body := strings.Join(data, "&")
	if len(urlenc) > 0 {
		var parts []string
		for _, u := range urlenc {
			k, v, ok := strings.Cut(u, "=")
			if !ok {
				parts = append(parts, url.QueryEscape(u))
			} else if k == "" {
				parts = append(parts, url.QueryEscape(v))
			} else {
				parts = append(parts, k+"="+url.QueryEscape(v))
			}
		}
		if body != "" {
			parts = append([]string{body}, parts...)
		}
		body = strings.Join(parts, "&")
	}
	if len(forms) > 0 {
		warns = append(warns, "multipart form data (-F) cannot be rebuilt faithfully and was dropped from the body. Fields: "+strings.Join(formNames(forms), ", "))
	}
	if get && body != "" {
		if strings.Contains(urlStr, "?") {
			urlStr += "&" + body
		} else {
			urlStr += "?" + body
		}
		body = ""
	}
	switch {
	case head:
		method = "HEAD"
	case method == "":
		if body != "" || st.BodyFile != "" || len(forms) > 0 {
			method = "POST"
		} else {
			method = "GET"
		}
	}
	if !ctypeSet && (body != "" || st.BodyFile != "") && len(forms) == 0 {
		if jsonBody {
			setHeader("Content-Type", "application/json")
			setHeader("Accept", "application/json")
		} else {
			setHeader("Content-Type", "application/x-www-form-urlencoded")
		}
	}
	if jsonBody {
		setHeader("Accept", "application/json")
	}
	rewritten, err := om.rewrite(urlStr)
	if err != nil {
		return nil, nil, err
	}
	st.Method = method
	st.URL = sec.query(rewritten)
	ct := ""
	for i, h := range st.Headers {
		ct = map[bool]string{true: h.Value, false: ct}[strings.EqualFold(h.Name, "content-type")]
		st.Headers[i].Value = sec.header(h.Name, h.Value)
		if (strings.EqualFold(h.Name, "origin") || strings.EqualFold(h.Name, "referer")) && strings.HasPrefix(h.Value, "http") {
			if rv, err := om.rewrite(h.Value); err == nil {
				st.Headers[i].Value = rv
			}
		}
	}
	st.Body = sec.body(body, ct)
	return st, warns, nil
}

func formNames(forms []string) []string {
	var out []string
	for _, f := range forms {
		k, _, _ := strings.Cut(f, "=")
		out = append(out, k)
	}
	return out
}
