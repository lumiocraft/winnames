package spec

import (
	"encoding/json"
	"testing"
	"time"
)

func TestDurationJSONRoundTrip(t *testing.T) {
	b, _ := json.Marshal(Duration(1500 * time.Millisecond))
	var d Duration
	if err := json.Unmarshal(b, &d); err != nil || d.D() != 1500*time.Millisecond {
		t.Fatalf("%s %v %v", b, d, err)
	}
}
