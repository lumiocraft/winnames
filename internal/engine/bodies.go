package engine

import (
	"bytes"
	"fmt"
	"mime"
	"mime/multipart"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/lumiocraft/classload/internal/spec"
)

const (
	maxFileBytes  = 16 << 20 // one body_file or multipart file
	maxTotalFiles = 64 << 20 // all files held in memory together
)

// fileStore holds every file a test refers to, read once before the run.
// The files stay in memory so a request never touches the disk.
type fileStore struct {
	mu   sync.RWMutex
	data map[string][]byte // key: path as written in the test
}

func collectFiles(t *spec.Test) []string {
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	scan := func(steps []spec.Step) {
		for _, st := range steps {
			if st.HTTP == nil {
				continue
			}
			add(st.HTTP.BodyFile)
			for _, p := range st.HTTP.Multipart {
				add(p.File)
			}
		}
	}
	scan(t.Setup)
	scan(t.Teardown)
	for _, sc := range t.Scenarios {
		scan(sc.Steps)
	}
	return out
}

// newFileStore reads every referenced file. Paths must stay inside the test
// file's directory. It fails before any traffic is sent.
func newFileStore(t *spec.Test) (*fileStore, error) {
	fs := &fileStore{data: map[string][]byte{}}
	var total int64
	for _, p := range collectFiles(t) {
		full, err := spec.ResolvePath(t.BaseDir, p)
		if err != nil {
			return nil, err
		}
		fi, err := os.Stat(full)
		if err != nil {
			return nil, fmt.Errorf("cannot read %s: %w", p, err)
		}
		if fi.IsDir() {
			return nil, fmt.Errorf("%s is a directory", p)
		}
		if fi.Size() > maxFileBytes {
			return nil, fmt.Errorf("%s is larger than %d MiB", p, maxFileBytes>>20)
		}
		total += fi.Size()
		if total > maxTotalFiles {
			return nil, fmt.Errorf("files used by the test add up to more than %d MiB", maxTotalFiles>>20)
		}
		b, err := os.ReadFile(full)
		if err != nil {
			return nil, fmt.Errorf("cannot read %s: %w", p, err)
		}
		fs.data[p] = b
	}
	return fs, nil
}

func (f *fileStore) get(p string) []byte {
	if f == nil {
		return nil
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.data[p]
}

func setContentType(h map[string]string, ct string, force bool) map[string]string {
	if h == nil {
		h = map[string]string{}
	}
	for k := range h {
		if strings.EqualFold(k, "content-type") {
			if !force {
				return h
			}
			delete(h, k)
		}
	}
	h["Content-Type"] = ct
	return h
}

// buildBody turns form, multipart and body_file into a plain body and
// Content-Type on a copy of the step's http section. Values are rendered with
// the step's renderer, so a bad variable fails the step like anywhere else.
func buildBody(h *spec.HTTPStep, render func(string) (string, error), files *fileStore) error {
	switch {
	case len(h.Form) > 0:
		keys := make([]string, 0, len(h.Form))
		for k := range h.Form {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		vals := url.Values{}
		for _, k := range keys {
			rk, err := render(k)
			if err != nil {
				return err
			}
			rv, err := render(h.Form[k])
			if err != nil {
				return err
			}
			vals.Add(rk, rv)
		}
		h.Body = vals.Encode()
		h.Headers = setContentType(h.Headers, "application/x-www-form-urlencoded", false)
	case len(h.Multipart) > 0:
		var buf bytes.Buffer
		w := multipart.NewWriter(&buf)
		for _, p := range h.Multipart {
			name, err := render(p.Name)
			if err != nil {
				return err
			}
			if p.File != "" {
				data := files.get(p.File)
				ct := p.ContentType
				if ct == "" {
					ct = mime.TypeByExtension(filepath.Ext(p.File))
				}
				if ct == "" {
					ct = "application/octet-stream"
				}
				mh := textproto.MIMEHeader{}
				mh.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, quoteEsc(name), quoteEsc(filepath.Base(p.File))))
				mh.Set("Content-Type", ct)
				pw, _ := w.CreatePart(mh)
				pw.Write(data)
				continue
			}
			val, err := render(p.Value)
			if err != nil {
				return err
			}
			if p.ContentType != "" {
				mh := textproto.MIMEHeader{}
				mh.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"`, quoteEsc(name)))
				mh.Set("Content-Type", p.ContentType)
				pw, _ := w.CreatePart(mh)
				pw.Write([]byte(val))
				continue
			}
			_ = w.WriteField(name, val)
		}
		_ = w.Close()
		h.Body = buf.String()
		h.Headers = setContentType(h.Headers, w.FormDataContentType(), true)
	case h.BodyFile != "":
		data := files.get(h.BodyFile)
		if utf8.Valid(data) && !bytes.Contains(data, []byte{0}) {
			body, err := render(string(data))
			if err != nil {
				return err
			}
			h.Body = body
		} else {
			h.Body = string(data) // binary: sent as is, no {{var}} replacement
		}
		ct := mime.TypeByExtension(filepath.Ext(h.BodyFile))
		if ct == "" {
			ct = "application/octet-stream"
		}
		h.Headers = setContentType(h.Headers, ct, false)
	}
	h.Form, h.Multipart, h.BodyFile = nil, nil, ""
	return nil
}

func quoteEsc(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\r", "", "\n", "").Replace(s)
}
