package httpx

import "testing"

func TestExpandEnvDefaultSyntax(t *testing.T) {
	t.Setenv("CL_SET", "real")
	t.Setenv("CL_EMPTY", "")
	for in, want := range map[string]string{
		"${CL_SET:-d}": "real", "${CL_EMPTY:-d}": "d", "${CL_UNSET_X:-d}": "d", "pre-${CL_SET}": "pre-real",
	} {
		got, err := expandEnv(in)
		if err != nil || got != want {
			t.Errorf("%q -> %q %v, want %q", in, got, err, want)
		}
	}
	if _, err := expandEnv("${CL_UNSET_X}"); err == nil {
		t.Error("an unset variable without a default must be an error")
	}
}
