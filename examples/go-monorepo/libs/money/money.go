// Package money is the shared library of the example monorepo: amounts in
// cents and a banker's-rounding-free percentage helper used by billing.
package money

import "fmt"

// Cents is an amount of money in cents.
type Cents int64

// Percent returns p percent of c, rounded half away from zero.
func Percent(c Cents, p int64) Cents {
	v := int64(c) * p
	if v >= 0 {
		return Cents((v + 50) / 100)
	}
	return Cents((v - 50) / 100)
}

// Sum adds amounts.
func Sum(xs ...Cents) Cents {
	var t Cents
	for _, x := range xs {
		t += x
	}
	return t
}

// String formats an amount as 12.34.
func (c Cents) String() string {
	sign := ""
	if c < 0 {
		sign, c = "-", -c
	}
	return fmt.Sprintf("%s%d.%02d", sign, c/100, c%100)
}
