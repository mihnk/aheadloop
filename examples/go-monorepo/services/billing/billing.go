// Package billing computes invoice totals with the shared money library.
package billing

import "example.com/shop/libs/money"

// Line is one invoice line.
type Line struct {
	Item  string
	Price money.Cents
	Qty   int64
}

// Total returns the net amount, the VAT at vatPercent and the gross total.
func Total(lines []Line, vatPercent int64) (net, vat, gross money.Cents) {
	for _, l := range lines {
		net += l.Price * money.Cents(l.Qty)
	}
	vat = money.Percent(net, vatPercent)
	return net, vat, money.Sum(net, vat)
}
