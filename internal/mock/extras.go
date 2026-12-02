package mock

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
)

// pageParams reads ?page= (default 1) and ?size= (default def, max 100); it
// answers 422 itself when a value is bad.
func pageParams(w http.ResponseWriter, r *http.Request, def int) (page, size int, ok bool) {
	page, size = 1, def
	q := r.URL.Query()
	if v := q.Get("page"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			apiError(w, 422, "page must be 1 or more")
			return 0, 0, false
		}
		page = n
	}
	if v := q.Get("size"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 100 {
			apiError(w, 422, "size must be 1..100")
			return 0, 0, false
		}
		size = n
	}
	return page, size, true
}

// pageWindow returns the slice bounds for a page and the page count. A page
// past the end gives an empty window.
func pageWindow(total, page, size int) (lo, hi, pages int) {
	pages = (total + size - 1) / size
	lo = (page - 1) * size
	if lo > total {
		lo = total
	}
	hi = lo + size
	if hi > total {
		hi = total
	}
	return lo, hi, pages
}

type product struct {
	ID    int      `json:"id"`
	Name  string   `json:"name"`
	Price float64  `json:"price"`
	Tags  []string `json:"tags"`
}

// catalog is a fixed list of 200 products so search results repeat across runs.
var catalog = func() []product {
	kinds := []string{"lamp", "chair", "desk", "mug", "notebook", "backpack", "bottle", "keyboard", "monitor", "headset"}
	tones := []string{"red", "green", "black", "white", "grey"}
	tags := []string{"new", "sale", "hot", "eco", "pro"}
	out := make([]product, 200)
	for i := range out {
		k, c := kinds[i%len(kinds)], tones[(i/len(kinds))%len(tones)]
		out[i] = product{ID: i + 1, Name: fmt.Sprintf("%s %s %03d", c, k, i+1), Price: float64(500+(i*379)%9500) / 100, Tags: []string{tags[i%len(tags)]}}
	}
	return out
}()

// GET /search?q=&page=&size= : case-insensitive match of every word of q in
// the product name or tag. An empty q matches everything.
func searchHandler(w http.ResponseWriter, r *http.Request) {
	page, size, ok := pageParams(w, r, 10)
	if !ok {
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	words := strings.Fields(strings.ToLower(q))
	var hits []product
	for _, p := range catalog {
		hay := strings.ToLower(p.Name + " " + strings.Join(p.Tags, " "))
		match := true
		for _, wd := range words {
			if !strings.Contains(hay, wd) {
				match = false
				break
			}
		}
		if match {
			hits = append(hits, p)
		}
	}
	lo, hi, pages := pageWindow(len(hits), page, size)
	res := hits[lo:hi]
	if res == nil {
		res = []product{}
	}
	writeJSON(w, 200, map[string]any{"q": q, "page": page, "size": size, "total": len(hits), "pages": pages, "results": res})
}

// POST /upload (multipart/form-data): reports each file's name, size and
// sha256 and each plain field. The whole body is capped (default 1 MiB).
func uploadHandler(limit int64) http.HandlerFunc {
	if limit <= 0 {
		limit = 1 << 20
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(strings.ToLower(r.Header.Get("content-type")), "multipart/form-data") {
			apiError(w, 415, "send multipart/form-data")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		mr, err := r.MultipartReader()
		if err != nil {
			apiError(w, 400, "bad multipart body: "+err.Error())
			return
		}
		type fileInfo struct {
			Field    string `json:"field"`
			Filename string `json:"filename"`
			Size     int64  `json:"size"`
			SHA256   string `json:"sha256"`
		}
		files := []fileInfo{}
		fields := map[string]string{}
		var total int64
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				code := 400
				if strings.Contains(err.Error(), "too large") {
					code = 413
				}
				apiError(w, code, uploadErr(err, limit))
				return
			}
			if part.FileName() == "" {
				b, err := io.ReadAll(io.LimitReader(part, 64<<10))
				if err != nil {
					apiError(w, 413, uploadErr(err, limit))
					return
				}
				fields[part.FormName()] = string(b)
				total += int64(len(b))
				continue
			}
			h := sha256.New()
			n, err := io.Copy(h, part)
			if err != nil {
				apiError(w, 413, uploadErr(err, limit))
				return
			}
			total += n
			files = append(files, fileInfo{Field: part.FormName(), Filename: part.FileName(), Size: n, SHA256: hex.EncodeToString(h.Sum(nil))})
		}
		sort.Slice(files, func(i, j int) bool { return files[i].Field < files[j].Field })
		writeJSON(w, 201, map[string]any{"files": files, "fields": fields, "bytes": total, "limit": limit})
	}
}

func uploadErr(err error, limit int64) string {
	if strings.Contains(err.Error(), "too large") {
		return fmt.Sprintf("body larger than the %d byte limit", limit)
	}
	return err.Error()
}
