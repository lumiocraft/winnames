package mock

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"testing"
)

func jsonOf(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("not JSON: %q", s)
	}
	return m
}

func TestHealthAndSearch(t *testing.T) {
	u := serve(t, Options{})
	if r, b := do(t, http.DefaultClient, "GET", u+"/health", ""); r.StatusCode != 200 || jsonOf(t, b)["status"] != "ok" {
		t.Fatalf("/health: %d %s", r.StatusCode, b)
	}
	_, b := do(t, http.DefaultClient, "GET", u+"/search?q=lamp&size=5", "")
	m := jsonOf(t, b)
	if m["total"].(float64) != 20 || m["pages"].(float64) != 4 || len(m["results"].([]any)) != 5 {
		t.Fatalf("search lamp: %s", b)
	}
	_, b = do(t, http.DefaultClient, "GET", u+"/search?q=lamp&size=5&page=4", "")
	if len(jsonOf(t, b)["results"].([]any)) != 5 {
		t.Fatalf("last page: %s", b)
	}
	_, b = do(t, http.DefaultClient, "GET", u+"/search?q=lamp&size=5&page=9", "")
	if m := jsonOf(t, b); len(m["results"].([]any)) != 0 || m["total"].(float64) != 20 {
		t.Fatalf("page past the end must be empty: %s", b)
	}
	_, b = do(t, http.DefaultClient, "GET", u+"/search?q=zzzz", "")
	if jsonOf(t, b)["total"].(float64) != 0 || !strings.Contains(b, `"results":[]`) {
		t.Fatalf("no hits: %s", b)
	}
	if r, _ := do(t, http.DefaultClient, "GET", u+"/search?size=500", ""); r.StatusCode != 422 {
		t.Fatalf("size 500 gave %d", r.StatusCode)
	}
	if r, _ := do(t, http.DefaultClient, "GET", u+"/search?page=0", ""); r.StatusCode != 422 {
		t.Fatalf("page 0 gave %d", r.StatusCode)
	}
}

func TestGradesPaging(t *testing.T) {
	u := serve(t, Options{})
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	if r, _ := do(t, c, "GET", u+"/grades", ""); r.StatusCode != 401 {
		t.Fatalf("grades without login: %d", r.StatusCode)
	}
	do(t, c, "POST", u+"/login", `{"user":"user7","password":"password"}`)
	_, b := do(t, c, "GET", u+"/grades?page=2&size=15", "")
	m := jsonOf(t, b)
	if m["total"].(float64) != 40 || m["pages"].(float64) != 3 || len(m["grades"].([]any)) != 15 || m["page"].(float64) != 2 {
		t.Fatalf("grades page 2: %s", b)
	}
	_, b = do(t, c, "GET", u+"/grades?page=3&size=15", "")
	if len(jsonOf(t, b)["grades"].([]any)) != 10 {
		t.Fatalf("last grades page should have 10 rows: %s", b)
	}
}

func TestCartPerSession(t *testing.T) {
	u := serve(t, Options{})
	mk := func(user string) *http.Client {
		jar, _ := cookiejar.New(nil)
		c := &http.Client{Jar: jar}
		do(t, c, "POST", u+"/login", `{"user":"`+user+`","password":"password"}`)
		return c
	}
	a, b := mk("user1"), mk("user2")
	if r, _ := do(t, http.DefaultClient, "GET", u+"/cart", ""); r.StatusCode != 401 {
		t.Fatalf("cart without login: %d", r.StatusCode)
	}
	do(t, a, "POST", u+"/cart/add", `{"sku":"A1","qty":2}`)
	do(t, a, "POST", u+"/cart/add", `{"sku":"A1"}`)
	_, body := do(t, a, "GET", u+"/cart", "")
	if m := jsonOf(t, body); m["count"].(float64) != 3 {
		t.Fatalf("user1 cart: %s", body)
	}
	_, body = do(t, b, "GET", u+"/cart", "")
	if m := jsonOf(t, body); m["count"].(float64) != 0 {
		t.Fatalf("user2 must have an empty cart: %s", body)
	}
	if r, _ := do(t, a, "DELETE", u+"/cart", ""); r.StatusCode != 204 {
		t.Fatalf("DELETE /cart: %d", r.StatusCode)
	}
	_, body = do(t, a, "GET", u+"/cart", "")
	if jsonOf(t, body)["count"].(float64) != 0 {
		t.Fatalf("cart not empty after DELETE: %s", body)
	}
	if r, _ := do(t, a, "POST", u+"/cart/add", `{}`); r.StatusCode != 422 {
		t.Fatalf("add without sku: %d", r.StatusCode)
	}
}

func multipartBody(t *testing.T, files map[string][]byte, fields map[string]string) (string, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		mw.WriteField(k, v)
	}
	for name, data := range files {
		fw, _ := mw.CreateFormFile(name, name+".bin")
		fw.Write(data)
	}
	mw.Close()
	return mw.FormDataContentType(), &buf
}

func TestUpload(t *testing.T) {
	u := serve(t, Options{MaxUploadBytes: 64 << 10})
	data := bytes.Repeat([]byte("abc"), 1000)
	ct, body := multipartBody(t, map[string][]byte{"doc": data}, map[string]string{"title": "hello"})
	req, _ := http.NewRequest("POST", u+"/upload", body)
	req.Header.Set("content-type", ct)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Files []struct {
			Field, Filename, SHA256 string
			Size                    int64
		}
		Fields map[string]string
		Bytes  int64
	}
	json.NewDecoder(resp.Body).Decode(&m)
	resp.Body.Close()
	sum := sha256.Sum256(data)
	if resp.StatusCode != 201 || len(m.Files) != 1 || m.Files[0].Size != 3000 || m.Files[0].SHA256 != hex.EncodeToString(sum[:]) || m.Fields["title"] != "hello" || m.Files[0].Filename != "doc.bin" {
		t.Fatalf("upload: %d %+v", resp.StatusCode, m)
	}
	// over the cap
	ct, big := multipartBody(t, map[string][]byte{"doc": bytes.Repeat([]byte("x"), 200<<10)}, nil)
	req, _ = http.NewRequest("POST", u+"/upload", big)
	req.Header.Set("content-type", ct)
	resp, err = http.DefaultClient.Do(req)
	if err == nil {
		if resp.StatusCode != 413 {
			t.Fatalf("200 KiB upload with a 64 KiB cap gave %d", resp.StatusCode)
		}
		resp.Body.Close()
	} // a reset connection is also an acceptable way to refuse
	// not multipart
	if r, _ := do(t, http.DefaultClient, "POST", u+"/upload", `{"a":1}`); r.StatusCode != 415 {
		t.Fatalf("JSON body to /upload gave %d", r.StatusCode)
	}
}
