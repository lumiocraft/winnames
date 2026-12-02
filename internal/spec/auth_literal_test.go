package spec

import "testing"

func TestLiteralSecretFields(t *testing.T) {
	ok := Auth{Kind: "bearer", Token: "${API_TOKEN}"}
	if got := ok.LiteralSecretFields(); len(got) != 0 {
		t.Fatal(got)
	}
	bad := Auth{Kind: "basic", User: "u", Password: "hunter22", Secret: "${A}x"}
	if got := bad.LiteralSecretFields(); len(got) != 2 {
		t.Fatal(got)
	}
}
