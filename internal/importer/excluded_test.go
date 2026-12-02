package importer

import "testing"

func TestExcludedHostVariants(t *testing.T) {
	for _, h := range []string{"duoforge.online", "duoforge.online.", "DUOFORGE.ONLINE", "www.duoforge.online.", "duoforge\u3002online", "duoforge\uff0eonline", "a.b.duoforge.online"} {
		if !IsExcludedHost(h) {
			t.Errorf("BYPASS: %q not excluded", h)
		}
		_, err := NewRecorder(RecordOptions{Listen: "127.0.0.1:0", Target: "https://" + h, ConfirmHost: h})
		if err == nil {
			t.Errorf("BYPASS: recorder accepts target %q", h)
		}
	}
}
