package catalog

import "testing"

func TestFind(t *testing.T) {
	if got := Find("bo"); len(got) != 1 || got[0].SKU != "bk-1" {
		t.Fatalf("%+v", got)
	}
	if got := Find("x"); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
}
