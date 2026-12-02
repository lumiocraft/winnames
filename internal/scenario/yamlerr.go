package scenario

import (
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/lumiocraft/classload/internal/spec"
)

var (
	yamlPrefix   = regexp.MustCompile(`^yaml: (unmarshal errors:\s*)?`)
	yamlUnknown  = regexp.MustCompile(`^(line \d+: )?field (\S+) not found in type (?:spec\.)?(\w+)$`)
	yamlWrongTyp = regexp.MustCompile("^(line \\d+: )?cannot unmarshal (!!\\w+)(?: `([^`]*)`)? into (?:\\[\\])?(?:spec\\.)?([\\w.]+)$")
)

var (
	keysOnce sync.Once
	keysOf   map[string][]string // Go type name -> YAML keys it accepts
)

func typeKeys() map[string][]string {
	keysOnce.Do(func() {
		keysOf = map[string][]string{}
		seen := map[reflect.Type]bool{}
		var walk func(t reflect.Type)
		walk = func(t reflect.Type) {
			for t.Kind() == reflect.Ptr || t.Kind() == reflect.Slice || t.Kind() == reflect.Array || t.Kind() == reflect.Map {
				t = t.Elem()
			}
			if t.Kind() != reflect.Struct || seen[t] {
				return
			}
			seen[t] = true
			var keys []string
			for i := 0; i < t.NumField(); i++ {
				f := t.Field(i)
				tag := strings.Split(f.Tag.Get("yaml"), ",")[0]
				if tag == "-" {
					continue
				}
				if tag == "" && f.Tag.Get("yaml") == "" {
					tag = strings.ToLower(f.Name)
				}
				if tag != "" {
					keys = append(keys, tag)
				}
				walk(f.Type)
			}
			if t.Name() != "" {
				keysOf[t.Name()] = keys
			}
		}
		walk(reflect.TypeOf(spec.Test{}))
	})
	return keysOf
}

// words turns a Go type name such as HTTPStep into plain words ("http step").
func words(name string) string {
	var sb strings.Builder
	rs := []rune(name)
	for i, r := range rs {
		if i > 0 && r >= 'A' && r <= 'Z' && (rs[i-1] >= 'a' && rs[i-1] <= 'z' || i+1 < len(rs) && rs[i+1] >= 'a' && rs[i+1] <= 'z') {
			sb.WriteByte(' ')
		}
		sb.WriteRune(r)
	}
	return strings.ToLower(sb.String())
}

func kindWords(tag string) string {
	switch tag {
	case "!!seq":
		return "a list"
	case "!!map":
		return "a mapping"
	case "!!str":
		return "text"
	case "!!int", "!!float":
		return "a number"
	case "!!bool":
		return "true or false"
	case "!!null":
		return "an empty value"
	}
	return strings.TrimPrefix(tag, "!!")
}

// didYouMean returns the closest accepted key, or "" when none is close.
func didYouMean(bad string, keys []string) string {
	best, bd := "", 1<<30
	for _, k := range keys {
		if d := editDistance(strings.ToLower(bad), strings.ToLower(k)); d < bd {
			best, bd = k, d
		}
	}
	limit := 2
	if len(bad) > 8 {
		limit = 3
	}
	if bd <= limit {
		return best
	}
	return ""
}

func editDistance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	prev := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur := make([]int, len(rb)+1)
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			c := 1
			if ra[i-1] == rb[j-1] {
				c = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+c)
		}
		prev = cur
	}
	return prev[len(rb)]
}

// cleanYAMLErr rewrites yaml.v3 errors in plain words: no Go type names, and
// a "did you mean" for a misspelt key.
func cleanYAMLErr(err error) string {
	s := yamlPrefix.ReplaceAllString(err.Error(), "")
	parts := strings.Split(s, "\n")
	for i, p := range parts {
		p = strings.TrimSpace(p)
		if m := yamlUnknown.FindStringSubmatch(p); m != nil {
			msg := m[1] + "field " + m[2] + " is not a known setting of " + words(m[3])
			keys := append([]string(nil), typeKeys()[m[3]]...)
			if g := didYouMean(m[2], keys); g != "" {
				msg += " (did you mean " + g + "?)"
			} else if len(keys) > 0 {
				sort.Strings(keys)
				msg += " (known: " + strings.Join(keys, ", ") + ")"
			}
			parts[i] = msg
			continue
		}
		if m := yamlWrongTyp.FindStringSubmatch(p); m != nil {
			typ := m[4]
			found := kindWords(m[2])
			if m[3] != "" && m[2] == "!!str" {
				found = "the text `" + m[3] + "`"
			}
			if keys, ok := typeKeys()[typ]; ok && len(keys) > 0 {
				what := "a " + words(typ)
				if typ == "Test" {
					what = "the test file"
				}
				parts[i] = m[1] + what + " must be a mapping with keys such as " + strings.Join(firstN(keys, 6), ", ") + ", but this is " + found
			} else {
				parts[i] = m[1] + "expected " + goTypeWords(typ) + ", found " + found
			}
			continue
		}
		parts[i] = p
	}
	return strings.TrimSpace(strings.Join(parts, "; "))
}

func firstN(s []string, n int) []string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func goTypeWords(t string) string {
	switch t {
	case "int", "int64", "int32", "uint", "uint64", "float64":
		return "a number"
	case "bool":
		return "true or false"
	case "string":
		return "text"
	case "Duration":
		return "a duration such as 30s"
	}
	return words(t)
}
