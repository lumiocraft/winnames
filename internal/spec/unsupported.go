package spec

// Unsupported lists spec features a test uses that the engine does not run
// yet. The loader refuses them, so a test never silently ignores a field.
// Remove an entry here in the same change that implements it.
func (t *Test) Unsupported() []string {
	var out []string
	add := func(c bool, n string) {
		if c {
			out = append(out, n)
		}
	}
	// Every parsed field is implemented now. Add new gaps here as
	// add(cond, "field.name") so they are refused by name.
	_ = add
	// de-duplicate, keep order
	seen := map[string]bool{}
	var u []string
	for _, n := range out {
		if !seen[n] {
			seen[n] = true
			u = append(u, n)
		}
	}
	return u
}
