// Package pricing computes order totals in minor units.
package pricing

import "errors"

// Item is an order line.
type Item struct {
	SKU      string
	Quantity int
	Price    int64 // minor units
}

// ErrInvalid reports an invalid order line.
var ErrInvalid = errors.New("pricing: invalid item")

// Subtotal sums quantity × price.
func Subtotal(items []Item) (int64, error) {
	var sum int64
	for _, it := range items {
		if it.Quantity <= 0 || it.Price < 0 {
			return 0, ErrInvalid
		}
		sum += int64(it.Quantity) * it.Price
	}
	return sum, nil
}

// Tax returns tax in basis points, rounded half up.
func Tax(amount int64, bps int64) int64 {
	return (amount*bps + 5000) / 10000
}

// Total returns subtotal plus tax.
func Total(items []Item, taxBps int64) (int64, error) {
	s, err := Subtotal(items)
	if err != nil {
		return 0, err
	}
	return s + Tax(s, taxBps), nil
}
