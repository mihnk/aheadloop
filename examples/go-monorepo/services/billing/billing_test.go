package billing

import "testing"

func TestTotal(t *testing.T) {
	net, vat, gross := Total([]Line{{"book", 1250, 2}, {"pen", 199, 3}}, 19)
	if net != 3097 || vat != 588 || gross != 3685 {
		t.Fatalf("net %v vat %v gross %v", net, vat, gross)
	}
}
