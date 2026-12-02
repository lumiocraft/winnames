package importer

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/lumiocraft/classload/internal/spec"
)

// FillEnv gives every test variable that is empty the value of the
// environment variable with the same name. Imported credentials are written
// as empty variables, so this is how they reach a run without ever being in
// the file. It returns the empty variables that a step still uses after
// filling; the caller should refuse to run while any are left.
func FillEnv(t *spec.Test, getenv func(string) string) (missing []string) {
	if getenv == nil {
		getenv = os.Getenv
	}
	for k, v := range t.Vars {
		if v == "" {
			if e := getenv(k); e != "" {
				t.Vars[k] = e
			}
		}
	}
	used := map[string]bool{}
	scan := func(s string) {
		for _, m := range envPlaceholder.FindAllStringSubmatch(s, -1) {
			used[m[1]] = true
		}
	}
	for _, sc := range t.Scenarios {
		for _, st := range sc.Steps {
			if st.HTTP != nil {
				scan(st.HTTP.Path)
				scan(st.HTTP.Body)
				for _, v := range st.HTTP.Headers {
					scan(v)
				}
			}
			if st.WS != nil {
				scan(st.WS.Path)
				scan(st.WS.Message)
			}
		}
	}
	for k, v := range t.Vars {
		if v == "" && used[k] {
			missing = append(missing, k)
		}
	}
	sort.Strings(missing)
	return missing
}

// MissingEnvError describes the variables FillEnv could not fill.
func MissingEnvError(missing []string) error {
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("these variables are empty and used by a request: %s. Set them as environment variables or give them a value under vars", strings.Join(missing, ", "))
}
