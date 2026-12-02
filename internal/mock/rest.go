package mock

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"sync"
)

type item struct {
	ID    int      `json:"id"`
	Name  string   `json:"name"`
	Price float64  `json:"price"`
	Tags  []string `json:"tags"`
	Stock int      `json:"stock"`
}

type restStore struct {
	mu     sync.RWMutex
	items  map[int]item
	nextID int
}

func newREST(o SuiteOptions) *http.ServeMux {
	st := &restStore{items: map[int]item{}}
	seed := func() {
		st.items = map[int]item{}
		g := newRNG(o.Seed)
		tags := []string{"new", "sale", "hot", "eco", "pro"}
		for i := 1; i <= o.ItemsSeeded; i++ {
			st.items[i] = item{ID: i, Name: fmt.Sprintf("Item %03d", i),
				Price: float64(100+g.Intn(9900)) / 100, Tags: []string{tags[i%len(tags)]}, Stock: g.Intn(50)}
		}
		st.nextID = o.ItemsSeeded + 1
	}
	seed()
	mux := http.NewServeMux()

	mux.HandleFunc("POST /__reset", func(w http.ResponseWriter, r *http.Request) {
		st.mu.Lock()
		seed()
		st.mu.Unlock()
		writeJSON(w, 200, map[string]any{"reset": true, "items": o.ItemsSeeded})
	})

	mux.HandleFunc("GET /items", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		limit, offset := 20, 0
		if v := q.Get("limit"); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > 1000 {
				apiError(w, 422, "limit must be 1..1000")
				return
			}
			limit = n
		}
		if v := q.Get("offset"); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				apiError(w, 422, "offset must be 0 or more")
				return
			}
			offset = n
		}
		tag := q.Get("tag")
		st.mu.RLock()
		ids := make([]int, 0, len(st.items))
		for id, it := range st.items {
			if tag != "" {
				found := false
				for _, t := range it.Tags {
					found = found || t == tag
				}
				if !found {
					continue
				}
			}
			ids = append(ids, id)
		}
		sort.Ints(ids)
		total := len(ids)
		if offset > total {
			offset = total
		}
		end := offset + limit
		if end > total {
			end = total
		}
		page := make([]item, 0, end-offset)
		for _, id := range ids[offset:end] {
			page = append(page, st.items[id])
		}
		st.mu.RUnlock()
		w.Header().Set("x-total-count", strconv.Itoa(total))
		writeJSON(w, 200, page)
	})

	mux.HandleFunc("GET /items/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.Atoi(r.PathValue("id"))
		if err != nil {
			apiError(w, 400, "id must be a number")
			return
		}
		st.mu.RLock()
		it, ok := st.items[id]
		st.mu.RUnlock()
		if !ok {
			apiError(w, 404, "no item "+r.PathValue("id"))
			return
		}
		body, _ := json.Marshal(it)
		sum := sha1.Sum(body)
		etag := `"` + hex.EncodeToString(sum[:8]) + `"`
		w.Header().Set("etag", etag)
		if r.Header.Get("if-none-match") == etag {
			w.WriteHeader(304)
			return
		}
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write(append(body, '\n'))
	})

	decode := func(w http.ResponseWriter, r *http.Request) (item, bool) {
		var in item
		dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
		if err := dec.Decode(&in); err != nil {
			apiError(w, 400, "body is not valid JSON")
			return in, false
		}
		if in.Name == "" || in.Price < 0 {
			apiError(w, 422, "name is required and price must not be negative")
			return in, false
		}
		return in, true
	}

	mux.HandleFunc("POST /items", func(w http.ResponseWriter, r *http.Request) {
		in, ok := decode(w, r)
		if !ok {
			return
		}
		st.mu.Lock()
		if in.ID != 0 {
			if _, exists := st.items[in.ID]; exists {
				st.mu.Unlock()
				apiError(w, 409, fmt.Sprintf("id %d already exists", in.ID))
				return
			}
		} else {
			in.ID = st.nextID
		}
		if in.ID >= st.nextID {
			st.nextID = in.ID + 1
		}
		st.items[in.ID] = in
		st.mu.Unlock()
		w.Header().Set("location", "/items/"+strconv.Itoa(in.ID))
		writeJSON(w, 201, in)
	})

	mux.HandleFunc("PUT /items/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.Atoi(r.PathValue("id"))
		if err != nil {
			apiError(w, 400, "id must be a number")
			return
		}
		in, ok := decode(w, r)
		if !ok {
			return
		}
		in.ID = id
		st.mu.Lock()
		_, exists := st.items[id]
		if exists {
			st.items[id] = in
		}
		st.mu.Unlock()
		if !exists {
			apiError(w, 404, "no item "+r.PathValue("id"))
			return
		}
		writeJSON(w, 200, in)
	})

	mux.HandleFunc("DELETE /items/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.Atoi(r.PathValue("id"))
		if err != nil {
			apiError(w, 400, "id must be a number")
			return
		}
		st.mu.Lock()
		_, exists := st.items[id]
		delete(st.items, id)
		st.mu.Unlock()
		if !exists {
			apiError(w, 404, "no item "+r.PathValue("id"))
			return
		}
		w.WriteHeader(204)
	})
	return mux
}
