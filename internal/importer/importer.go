// Package importer turns other formats into a spec.Test: HAR, curl commands,
// OpenAPI and Postman collections. Each importer registers itself by name.
package importer

import (
	"errors"
	"io"

	"github.com/lumiocraft/classload/internal/spec"
)

var ErrNotImplemented = errors.New("not implemented")

// Importer converts one input format. Import must never send traffic and must
// not copy secrets (Authorization headers, cookies, tokens) into the result
// unredacted: it replaces them with {{var}} placeholders.
type Importer interface {
	Name() string // "har", "curl", "openapi", "postman"
	Import(r io.Reader, baseURL string) (*spec.Test, error)
}

var registry = map[string]Importer{}

// Register adds an importer (call from init).
func Register(i Importer) { registry[i.Name()] = i }

// Get returns the importer for a format name.
func Get(name string) (Importer, bool) { i, ok := registry[name]; return i, ok }
