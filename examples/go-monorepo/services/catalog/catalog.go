// Package catalog is an independent service of the example monorepo (it
// does not use the shared money library).
package catalog

import "strings"

// Product is a catalog entry.
type Product struct {
	SKU  string
	Name string
}

var products = []Product{{"bk-1", "Book"}, {"pn-2", "Pen"}}

// Find returns products whose name contains q (case-insensitive).
func Find(q string) []Product {
	var out []Product
	for _, p := range products {
		if strings.Contains(strings.ToLower(p.Name), strings.ToLower(q)) {
			out = append(out, p)
		}
	}
	return out
}
