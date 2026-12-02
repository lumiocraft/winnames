package mock

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

type session struct {
	user    string
	expires time.Time
	cart    map[string]int
}

type authStore struct {
	mu       sync.Mutex
	sessions map[string]*session
	users    map[string]string // registered users: name -> password
	ttl      time.Duration
}

func token() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// lookup returns the live session for a request (cookie sid or Bearer token).
func (a *authStore) lookup(r *http.Request) (*session, string) {
	tok := ""
	if c, err := r.Cookie("sid"); err == nil {
		tok = c.Value
	}
	if h := r.Header.Get("authorization"); strings.HasPrefix(h, "Bearer ") {
		tok = strings.TrimPrefix(h, "Bearer ")
	}
	if tok == "" {
		return nil, ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	s, ok := a.sessions[tok]
	if !ok {
		return nil, tok
	}
	if time.Now().After(s.expires) {
		delete(a.sessions, tok)
		return nil, tok
	}
	return s, tok
}

// validUser accepts registered users, user1..user9999 with the password
// "password", and "admin"/"admin".
func (a *authStore) validUser(user, pass string) bool {
	a.mu.Lock()
	pw, registered := a.users[user]
	a.mu.Unlock()
	if registered {
		return pw == pass
	}
	return builtinUser(user, pass)
}

func builtinUser(user, pass string) bool {
	if user == "admin" {
		return pass == "admin"
	}
	if !strings.HasPrefix(user, "user") || len(user) == 4 || len(user) > 8 {
		return false
	}
	for _, c := range user[4:] {
		if c < '0' || c > '9' {
			return false
		}
	}
	return pass == "password"
}

func newAuth(o SuiteOptions) *http.ServeMux {
	a := &authStore{sessions: map[string]*session{}, users: map[string]string{}, ttl: o.SessionTTL}
	mux := http.NewServeMux()

	mux.HandleFunc("POST /login", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			User     string `json:"user"`
			Password string `json:"password"`
		}
		if ct := r.Header.Get("content-type"); strings.HasPrefix(ct, "application/x-www-form-urlencoded") {
			_ = r.ParseForm()
			in.User, in.Password = r.PostForm.Get("user"), r.PostForm.Get("password")
		} else if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in); err != nil {
			apiError(w, 400, "body is not valid JSON")
			return
		}
		if !a.validUser(in.User, in.Password) {
			apiError(w, 401, "wrong user or password")
			return
		}
		tok := token()
		a.mu.Lock()
		a.sessions[tok] = &session{user: in.User, expires: time.Now().Add(a.ttl), cart: map[string]int{}}
		a.mu.Unlock()
		http.SetCookie(w, &http.Cookie{Name: "sid", Value: tok, Path: "/", HttpOnly: true, MaxAge: int(a.ttl.Seconds())})
		writeJSON(w, 200, map[string]any{"token": tok, "user": in.User, "expires_in": int(a.ttl.Seconds())})
	})

	need := func(next func(http.ResponseWriter, *http.Request, *session, string)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			s, tok := a.lookup(r)
			if s == nil {
				w.Header().Set("www-authenticate", `Bearer realm="classload-mock"`)
				if tok != "" {
					apiError(w, 401, "session expired or unknown")
				} else {
					apiError(w, 401, "login required")
				}
				return
			}
			next(w, r, s, tok)
		}
	}

	mux.HandleFunc("GET /me", need(func(w http.ResponseWriter, r *http.Request, s *session, _ string) {
		writeJSON(w, 200, map[string]any{"user": s.user, "expires_at": s.expires.UTC().Format(time.RFC3339)})
	}))

	mux.HandleFunc("POST /logout", need(func(w http.ResponseWriter, r *http.Request, _ *session, tok string) {
		a.mu.Lock()
		delete(a.sessions, tok)
		a.mu.Unlock()
		http.SetCookie(w, &http.Cookie{Name: "sid", Value: "", Path: "/", MaxAge: -1})
		w.WriteHeader(204)
	}))

	mux.HandleFunc("GET /cart", need(func(w http.ResponseWriter, r *http.Request, s *session, _ string) {
		a.mu.Lock()
		defer a.mu.Unlock()
		n := 0
		for _, q := range s.cart {
			n += q
		}
		writeJSON(w, 200, map[string]any{"user": s.user, "lines": s.cart, "count": n})
	}))

	mux.HandleFunc("POST /cart/add", need(func(w http.ResponseWriter, r *http.Request, s *session, _ string) {
		var in struct {
			SKU string `json:"sku"`
			Qty int    `json:"qty"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in); err != nil || in.SKU == "" {
			apiError(w, 422, "sku is required")
			return
		}
		if in.Qty == 0 {
			in.Qty = 1
		}
		a.mu.Lock()
		s.cart[in.SKU] += in.Qty
		cnt := s.cart[in.SKU]
		a.mu.Unlock()
		writeJSON(w, 200, map[string]any{"sku": in.SKU, "qty": cnt})
	}))

	// POST /register {"user","password"}: creates an account that /login accepts.
	mux.HandleFunc("POST /register", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			User     string `json:"user"`
			Password string `json:"password"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in); err != nil {
			apiError(w, 400, "body is not valid JSON")
			return
		}
		if len(in.User) < 3 || len(in.User) > 40 || len(in.Password) < 4 {
			apiError(w, 422, "user needs 3 to 40 characters and password at least 4")
			return
		}
		a.mu.Lock()
		_, exists := a.users[in.User]
		taken := exists || in.User == "admin" || builtinUser(in.User, "password")
		if !taken {
			a.users[in.User] = in.Password
		}
		a.mu.Unlock()
		if taken {
			apiError(w, 409, "user already exists")
			return
		}
		writeJSON(w, 201, map[string]any{"user": in.User})
	})

	// GET /grades?page=1&size=10: a per-user table of 40 rows (10 subjects x 4 terms), paged.
	mux.HandleFunc("GET /grades", need(func(w http.ResponseWriter, r *http.Request, s *session, _ string) {
		page, size, ok := pageParams(w, r, 10)
		if !ok {
			return
		}
		sum := 0
		for _, c := range s.user {
			sum += int(c)
		}
		subjects := []string{"Math", "Physics", "History", "Art", "Biology", "Chemistry", "Music", "Geography", "English", "Sport"}
		var all []map[string]any
		for term := 1; term <= 4; term++ {
			for i, sub := range subjects {
				all = append(all, map[string]any{"subject": sub, "term": term, "grade": 60 + (sum*(i+3)+term*7)%41})
			}
		}
		lo, hi, pages := pageWindow(len(all), page, size)
		writeJSON(w, 200, map[string]any{"user": s.user, "page": page, "size": size, "total": len(all), "pages": pages, "grades": all[lo:hi]})
	}))

	// DELETE /cart empties the caller's cart.
	mux.HandleFunc("DELETE /cart", need(func(w http.ResponseWriter, r *http.Request, s *session, _ string) {
		a.mu.Lock()
		s.cart = map[string]int{}
		a.mu.Unlock()
		w.WriteHeader(204)
	}))

	// An admin-only route, to test 403 handling.
	mux.HandleFunc("GET /admin", need(func(w http.ResponseWriter, r *http.Request, s *session, _ string) {
		if s.user != "admin" {
			apiError(w, 403, "admin only")
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true})
	}))
	return mux
}
