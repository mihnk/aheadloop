package money

import "testing"

func TestPercentRoundsHalfAwayFromZero(t *testing.T) {
	cases := []struct {
		c    Cents
		p    int64
		want Cents
	}{{1000, 19, 190}, {1050, 10, 105}, {5, 10, 1}, {-5, 10, -1}, {0, 19, 0}}
	for _, k := range cases {
		if got := Percent(k.c, k.p); got != k.want {
			t.Errorf("Percent(%d, %d) = %d, want %d", k.c, k.p, got, k.want)
		}
	}
}

func TestString(t *testing.T) {
	if s := Cents(1234).String(); s != "12.34" {
		t.Fatal(s)
	}
	if s := Cents(-5).String(); s != "-0.05" {
		t.Fatal(s)
	}
}
