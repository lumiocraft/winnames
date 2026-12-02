package importer

import (
	"context"
	"errors"
	"fmt"
	"github.com/lumiocraft/classload/internal/scenario"
	"github.com/lumiocraft/classload/internal/spec"
	"gopkg.in/yaml.v3"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func real(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("../../testdata/real/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func conv(t *testing.T, format string, data []byte, base string, opt Options) *Result {
	t.Helper()
	r, err := Convert(format, strings.NewReader(string(data)), base, opt)
	if err != nil {
		t.Fatalf("%s: %v", format, err)
	}
	return r
}

// yamlOf returns the test body without the leading comment notes, which may
// name the source origin on purpose.
func yamlOf(t *testing.T, r *Result) string {
	t.Helper()
	y, err := r.YAML()
	if err != nil {
		t.Fatal(err)
	}
	var keep []string
	for _, l := range strings.Split(string(y), "\n") {
		if !strings.HasPrefix(l, "#") {
			keep = append(keep, l)
		}
	}
	return strings.Join(keep, "\n")
}

func TestRegistry(t *testing.T) {
	for _, n := range []string{"har", "curl", "openapi", "postman"} {
		if _, ok := Get(n); !ok {
			t.Errorf("importer %s not registered", n)
		}
	}
}

func TestOpenAPIPetstore3(t *testing.T) {
	r := conv(t, "openapi", real(t, "petstore3.json"), "", Options{})
	steps := r.Test.Scenarios[0].Steps
	if len(steps) != 19 {
		t.Fatalf("want 19 operations, got %d", len(steps))
	}
	if r.Test.Target.BaseURL != "" {
		t.Errorf("a public origin must not become base_url, got %q", r.Test.Target.BaseURL)
	}
	y := yamlOf(t, r)
	for _, want := range []string{"/api/v3/pet", "{{AUTH_TOKEN}}", "{{API_KEY}}", "/api/v3/pet/findByStatus?status="} {
		if !strings.Contains(y, want) {
			t.Errorf("output lacks %q", want)
		}
	}
	if strings.Contains(y, "${") || strings.Contains(y, "swagger.io") {
		t.Errorf("leaked a raw placeholder or origin:\n%s", y)
	}
}

func TestOpenAPISwagger2(t *testing.T) {
	r := conv(t, "openapi", real(t, "petstore-v2.json"), "", Options{})
	if n := len(r.Test.Scenarios[0].Steps); n != 20 {
		t.Fatalf("want 20, got %d", n)
	}
	y := yamlOf(t, r)
	if !strings.Contains(y, "/v2/pet") || strings.Contains(y, "petstore.swagger.io\n") && strings.Contains(y, "base_url: https") {
		t.Errorf("bad v2 output")
	}
	if r.Test.Target.BaseURL != "" {
		t.Errorf("base_url must be empty, got %q", r.Test.Target.BaseURL)
	}
}

func TestOpenAPIBaseURLArg(t *testing.T) {
	r := conv(t, "openapi", real(t, "petstore3.json"), "http://localhost:8787", Options{})
	if r.Test.Target.BaseURL != "http://localhost:8787" {
		t.Errorf("base url arg not used: %q", r.Test.Target.BaseURL)
	}
	if r.Test.Safety.IOwnThis {
		t.Error("the importer must never set i_own_this")
	}
	r = conv(t, "openapi", real(t, "petstore3.json"), "https://api.example.test", Options{})
	if r.Test.Safety.IOwnThis || r.Test.Safety.Host != "" {
		t.Error("ownership must not be filled in for a remote target")
	}
}

func TestOpenAPIHostile(t *testing.T) {
	cases := map[string]string{
		"not a doc":    `{"hello":"world"}`,
		"bad version":  `{"openapi":"4.0.0","paths":{"/a":{"get":{}}}}`,
		"no paths":     `{"openapi":"3.0.0","paths":{}}`,
		"garbage":      "\x00\x01\x02",
		"excluded":     `{"openapi":"3.0.0","servers":[{"url":"https://api.duoforge.online"}],"paths":{"/a":{"get":{}}}}`,
		"excluded v2":  `{"swagger":"2.0","host":"duoforge.online","paths":{"/a":{"get":{}}}}`,
		"excluded 2nd": `{"openapi":"3.0.0","servers":[{"url":"http://localhost"},{"url":"https://duoforge.online/x"}],"paths":{"/a":{"get":{}}}}`,
	}
	for name, doc := range cases {
		if _, err := Convert("openapi", strings.NewReader(doc), "", Options{}); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	var ex *ExcludedError
	_, err := Convert("openapi", strings.NewReader(cases["excluded"]), "", Options{})
	if !errors.As(err, &ex) {
		t.Errorf("want ExcludedError, got %v", err)
	}
}

func TestOpenAPIRefCycleAndRemote(t *testing.T) {
	doc := `{"openapi":"3.0.0","servers":[{"url":"http://localhost:9"}],"paths":{"/n":{"post":{
	 "parameters":[{"$ref":"https://elsewhere.test/p.json"}],
	 "requestBody":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Node"}}}},
	 "responses":{"201":{"description":"ok"}}}}},
	 "components":{"schemas":{"Node":{"type":"object","properties":{"name":{"type":"string"},"next":{"$ref":"#/components/schemas/Node"}}}}}}`
	r := conv(t, "openapi", []byte(doc), "", Options{})
	st := r.Test.Scenarios[0].Steps[0]
	if st.HTTP.Body != `{"name":"string"}` {
		t.Errorf("cycle not cut: %s", st.HTTP.Body)
	}
	if r.Test.Target.BaseURL != "http://localhost:9" {
		t.Errorf("loopback server should be the default, got %q", r.Test.Target.BaseURL)
	}
	if !strings.Contains(strings.Join(r.Warnings, "\n"), "outside the document") {
		t.Error("remote ref should warn")
	}
}

func TestPostmanReal(t *testing.T) {
	for _, f := range []string{"postman-nested.json", "postman-single-get-v2.0.json", "postman-newman-report.json", "postman-http-status-v2.json"} {
		r := conv(t, "postman", real(t, f), "", Options{})
		if len(r.Test.Scenarios[0].Steps) == 0 {
			t.Errorf("%s: no steps", f)
		}
		if r.Test.Target.BaseURL != "" {
			t.Errorf("%s: public origin leaked into base_url: %q", f, r.Test.Target.BaseURL)
		}
		y := yamlOf(t, r)
		if strings.Contains(y, "postman-echo.com\n") && strings.Contains(y, "base_url: http") {
			t.Errorf("%s: origin baked in", f)
		}
	}
	r := conv(t, "postman", real(t, "postman-nested.json"), "", Options{})
	if !strings.Contains(strings.Join(r.Warnings, "\n"), "Scripts are NOT run") {
		t.Error("scripts must warn")
	}
}

func TestPostmanRejectsVariablesFile(t *testing.T) {
	_, err := Convert("postman", strings.NewReader(string(real(t, "postman-simple-variables.json"))), "", Options{})
	if err == nil || !strings.Contains(err.Error(), "not a collection") {
		t.Fatalf("want a clear rejection, got %v", err)
	}
}

const pmCollection = `{"info":{"name":"shop","schema":"https://schema.getpostman.com/json/collection/v2.1.0/collection.json"},
"variable":[{"key":"baseUrl","value":"%s"},{"key":"apiToken","value":"s3cr3t-value"}],
"auth":{"type":"bearer","bearer":[{"key":"token","value":"hardcoded-token-123"}]},
"item":[{"name":"orders","item":[
 {"name":"create","request":{"method":"POST","header":[{"key":"Content-Type","value":"application/json"},{"key":"X-Api-Key","value":"abc123secret"},{"key":"Cookie","value":"sid=zzz"}],
  "body":{"mode":"raw","raw":"{\"password\":\"hunter2\",\"qty\":2}"},"url":{"raw":"{{baseUrl}}/orders?api_key=KEY999","host":["{{baseUrl}}"],"path":["orders"]}}},
 {"name":"upload","request":{"method":"POST","body":{"mode":"formdata","formdata":[{"key":"f","type":"file"}]},"url":"{{baseUrl}}/up"}},
 {"name":"get","request":"{{baseUrl}}/orders/:id"}]}]}`

func TestPostmanSecretsAndOrigins(t *testing.T) {
	r := conv(t, "postman", []byte(fmt.Sprintf(pmCollection, "https://shop.example.test")), "", Options{})
	y := yamlOf(t, r)
	for _, leak := range []string{"hardcoded-token-123", "abc123secret", "hunter2", "KEY999", "sid=zzz", "s3cr3t-value", "shop.example.test"} {
		if strings.Contains(y, leak) {
			t.Errorf("leaked %q:\n%s", leak, y)
		}
	}
	if r.Test.Target.BaseURL != "" {
		t.Errorf("remote origin must not become base_url")
	}
	if len(r.Test.Scenarios[0].Steps) != 3 {
		t.Errorf("want 3 steps")
	}
	if !strings.Contains(strings.Join(r.Warnings, "\n"), "formdata") {
		t.Error("formdata should warn")
	}
	r = conv(t, "postman", []byte(fmt.Sprintf(pmCollection, "http://127.0.0.1:8787")), "", Options{})
	if r.Test.Target.BaseURL != "http://127.0.0.1:8787" {
		t.Errorf("loopback collection origin should be kept, got %q", r.Test.Target.BaseURL)
	}
}

func TestPostmanExcluded(t *testing.T) {
	for _, base := range []string{"https://duoforge.online", "https://app.duoforge.online/v1"} {
		if _, err := Convert("postman", strings.NewReader(fmt.Sprintf(pmCollection, base)), "", Options{}); err == nil {
			t.Errorf("%s must be refused", base)
		}
	}
	lit := `{"info":{"name":"x","schema":"https://schema.getpostman.com/json/collection/v2.1.0/collection.json"},"item":[{"name":"a","request":{"method":"GET","url":"https://duoforge.online/x"}}]}`
	if _, err := Convert("postman", strings.NewReader(lit), "", Options{}); err == nil {
		t.Error("literal excluded URL must be refused")
	}
	if _, err := Convert("postman", strings.NewReader(fmt.Sprintf(pmCollection, "http://localhost:1")), "https://duoforge.online", Options{}); err == nil {
		t.Error("excluded base url argument must be refused")
	}
}

func TestPostmanHostile(t *testing.T) {
	for name, doc := range map[string]string{
		"v1":        `{"id":"x","name":"old","order":["a"],"requests":[{"id":"a","url":"http://x"}]}`,
		"no schema": `{"info":{"name":"x"},"item":[]}`,
		"empty":     `{"info":{"name":"x","schema":"https://schema.getpostman.com/json/collection/v2.1.0/collection.json"},"item":[]}`,
		"not json":  `<html>`,
		"array":     `[]`,
	} {
		if _, err := Convert("postman", strings.NewReader(doc), "", Options{}); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

func TestCurl(t *testing.T) {
	src := "curl 'https://api.example.test/v1/login?x=1' -H 'Authorization: Bearer abc.def.ghi' -H 'Cookie: sid=1' -H 'Content-Type: application/json' --data-raw '{\"user\":\"a\",\"password\":\"p4ss\"}' -k\n" +
		"curl -u bob:pw1 https://api.example.test/v1/me"
	r := conv(t, "curl", []byte(src), "", Options{})
	y := yamlOf(t, r)
	for _, leak := range []string{"abc.def.ghi", "sid=1", "p4ss", "bob", "pw1", "api.example.test\n"} {
		if strings.Contains(y, leak) {
			t.Errorf("leaked %q", leak)
		}
	}
	body := r.Test.Scenarios[0].Steps[0].HTTP.Body
	if strings.Contains(body, "p4ss") || !strings.Contains(body, "{{PASSWORD}}") {
		t.Errorf("body not redacted: %s", body)
	}
	if r.Test.Target.BaseURL != "" || len(r.Test.Scenarios[0].Steps) != 2 {
		t.Errorf("bad curl result")
	}
	if r.Test.Target.InsecureSkipVerify {
		t.Error("-k must not switch off verification silently")
	}
	for _, bad := range []string{"curl https://duoforge.online/x", "curl https://sub.duoforge.online:8443/x", "curl -X POST --url=https://DUOFORGE.ONLINE./a", "wget http://x", "curl ^\"http://x^\""} {
		if _, err := Convert("curl", strings.NewReader(bad), "", Options{}); err == nil {
			t.Errorf("%q must fail", bad)
		}
	}
}

// TestRecordedHAR records a real session through the recorder against a local
// server, then imports the HAR it produced.
func TestRecordedHAR(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(b), "alice") {
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"token":"tok_9f8e7d6c5b4a","user":{"id":421700}}`))
	})
	mux.HandleFunc("/orders/421700", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok_9f8e7d6c5b4a" {
			w.WriteHeader(403)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"orders":[]}`))
	})
	mux.HandleFunc("/logo.png", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("x")) })
	srv := httptest.NewServer(mux)
	defer srv.Close()

	rec, err := NewRecorder(RecordOptions{Listen: "127.0.0.1:0", Target: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if err := rec.Start(); err != nil {
		t.Fatal(err)
	}
	proxy := "http://" + rec.Addr()
	do := func(method, path, body, auth string) int {
		req, _ := http.NewRequest(method, proxy+path, strings.NewReader(body))
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if c := do("POST", "/login", `{"user":"alice","password":"pw-alice-1"}`, ""); c != 200 {
		t.Fatalf("login status %d", c)
	}
	time.Sleep(150 * time.Millisecond)
	do("GET", "/orders/421700", "", "Bearer tok_9f8e7d6c5b4a")
	do("GET", "/logo.png", "", "")
	har, err := rec.Stop(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(har), "tok_9f8e7d6c5b4a\"") && strings.Contains(string(har), "Bearer tok_9f8e7d6c5b4a") {
		t.Error("recorder wrote an Authorization value into the HAR")
	}

	r := conv(t, "har", har, "", Options{})
	st := r.Test.Scenarios[0].Steps
	if len(st) != 2 {
		t.Fatalf("static asset should be skipped, got %d steps", len(st))
	}
	if r.Test.Target.BaseURL != srv.URL {
		t.Errorf("loopback origin should be the default: %q vs %q", r.Test.Target.BaseURL, srv.URL)
	}
	y := yamlOf(t, r)
	if strings.Contains(y, "pw-alice-1") {
		t.Errorf("password leaked:\n%s", y)
	}
	if st[0].Think == nil && st[0].Name == "" {
		t.Error("unexpected")
	}
	// suggestion only by default
	if len(st[0].Extract) != 0 {
		t.Error("correlation must not apply unless asked")
	}
	if !strings.Contains(strings.Join(r.Warnings, "\n"), "earlier response") {
		t.Errorf("expected a correlation suggestion:\n%s", y)
	}
	r = conv(t, "har", har, "", Options{Correlate: true})
	st = r.Test.Scenarios[0].Steps
	if len(st[0].Extract) == 0 || !strings.Contains(st[1].HTTP.Path, "{{") {
		t.Errorf("correlate should extract and reuse: %+v / %s", st[0].Extract, st[1].HTTP.Path)
	}
	t.Log("\n" + yamlOf(t, r))
}

func TestRecorderRefusals(t *testing.T) {
	bad := []RecordOptions{
		{Listen: "0.0.0.0:8899", Target: "http://localhost:3000"},
		{Listen: ":8899", Target: "http://localhost:3000"},
		{Listen: "192.168.1.5:8899", Target: "http://localhost:3000"},
		{Listen: "127.0.0.1:8899", Target: "https://duoforge.online"},
		{Listen: "127.0.0.1:8899", Target: "https://x.duoforge.online", ConfirmHost: "x.duoforge.online"},
		{Listen: "127.0.0.1:8899", Target: "https://api.example.test"},
		{Listen: "127.0.0.1:8899", Target: "https://api.example.test/with/path", ConfirmHost: "api.example.test"},
	}
	for _, o := range bad {
		if _, err := NewRecorder(o); err == nil {
			t.Errorf("%+v must be refused", o)
		}
	}
	if _, err := NewRecorder(RecordOptions{Listen: "127.0.0.1:8899", Target: "https://api.example.test", ConfirmHost: "api.example.test"}); err != nil {
		t.Errorf("confirmed remote target should pass: %v", err)
	}
}

func TestHARHostile(t *testing.T) {
	for name, doc := range map[string]string{
		"not har":  `{"foo":1}`,
		"empty":    `{"log":{"entries":[]}}`,
		"garbage":  `not json`,
		"excluded": `{"log":{"entries":[{"startedDateTime":"2024-01-01T00:00:00Z","request":{"method":"GET","url":"https://duoforge.online/a","headers":[]},"response":{"status":200,"content":{}}}]}}`,
		"excl sub": `{"log":{"entries":[{"startedDateTime":"2024-01-01T00:00:00Z","request":{"method":"GET","url":"https://WWW.DuoForge.Online:443/a","headers":[]},"response":{"status":200,"content":{}}}]}}`,
	} {
		if _, err := Convert("har", strings.NewReader(doc), "", Options{}); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

func TestUnknownFormatAndLimits(t *testing.T) {
	if _, err := Convert("soap", strings.NewReader("x"), "", Options{}); err == nil {
		t.Error("unknown format must fail")
	}
	if _, err := Convert("curl", strings.NewReader("curl http://localhost/x"), "ftp://localhost", Options{}); err == nil {
		t.Error("non-http base url must fail")
	}
}

func TestHARHeaderCorrelation(t *testing.T) {
	har := `{"log":{"entries":[
	{"startedDateTime":"2024-01-01T00:00:00Z","request":{"method":"POST","url":"http://localhost:3000/login","headers":[{"name":"Content-Type","value":"application/json"}],"postData":{"mimeType":"application/json","text":"{}"}},"response":{"status":200,"content":{"mimeType":"application/json","text":"{\"access\":\"abcdef123456\"}"}}},
	{"startedDateTime":"2024-01-01T00:00:01Z","request":{"method":"GET","url":"http://localhost:3000/me","headers":[{"name":"Authorization","value":"Bearer abcdef123456"}]},"response":{"status":200,"content":{"text":"{}"}}}]}}`
	r := conv(t, "har", []byte(har), "", Options{Correlate: true})
	st := r.Test.Scenarios[0].Steps
	if len(st[0].Extract) != 1 || st[0].Extract[0].Expr != "access" || st[0].Extract[0].From != "body_json" {
		t.Fatalf("extract: %+v", st[0].Extract)
	}
	if st[1].HTTP.Headers["Authorization"] != "Bearer {{access}}" {
		t.Errorf("header: %q", st[1].HTTP.Headers["Authorization"])
	}
	if strings.Contains(yamlOf(t, r), "abcdef123456") {
		t.Error("token leaked")
	}
}

func TestYAMLRoundTrip(t *testing.T) {
	r := conv(t, "openapi", real(t, "petstore3.json"), "http://localhost:8787", Options{})
	y, err := r.YAML()
	if err != nil {
		t.Fatal(err)
	}
	var back spec.Test
	if err := yaml.Unmarshal(y, &back); err != nil {
		t.Fatal(err)
	}
	if len(back.Scenarios[0].Steps) != 19 || back.Target.BaseURL != "http://localhost:8787" {
		t.Errorf("round trip lost data")
	}
}

// TestLoaderAcceptsImports feeds every importer's output through the real
// strict scenario loader (unknown keys are errors there).
func TestLoaderAcceptsImports(t *testing.T) {
	cases := []struct {
		format string
		data   []byte
	}{
		{"openapi", real(t, "petstore3.json")},
		{"openapi", real(t, "petstore-v2.json")},
		{"postman", real(t, "postman-nested.json")},
		{"curl", []byte("curl -X POST http://localhost:8787/api/x -H 'Content-Type: application/json' -d '{\"a\":1}'")},
	}
	for _, c := range cases {
		r := conv(t, c.format, c.data, "http://localhost:8787", Options{})
		y, err := r.YAML()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := scenario.Load("t.yaml", strings.NewReader(string(y))); err != nil {
			t.Errorf("%s: loader rejected the output: %v", c.format, err)
		}
	}
}

func TestFillEnv(t *testing.T) {
	r := conv(t, "curl", []byte("curl http://localhost:1/x -H 'Authorization: Bearer abc'"), "", Options{})
	miss := FillEnv(r.Test, func(string) string { return "" })
	if len(miss) != 1 || miss[0] != "AUTH_TOKEN" {
		t.Fatalf("missing: %v", miss)
	}
	miss = FillEnv(r.Test, func(k string) string {
		if k == "AUTH_TOKEN" {
			return "real"
		}
		return ""
	})
	if len(miss) != 0 || r.Test.Vars["AUTH_TOKEN"] != "real" {
		t.Errorf("fill failed: %v %v", miss, r.Test.Vars)
	}
}
