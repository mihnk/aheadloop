package pricing

import "testing"

func TestTotal(t *testing.T) {
	got, err := Total([]Item{{"a", 2, 1000}, {"b", 1, 550}}, 2000)
	if err != nil {
		t.Fatal(err)
	}
	if got != 3060 {
		t.Fatalf("Total = %d, want 3060", got)
	}
}

func TestTaxRounding(t *testing.T) {
	cases := []struct{ amount, bps, want int64 }{{100, 2000, 20}, {199, 250, 5}, {0, 2000, 0}, {1, 5000, 1}}
	for _, c := range cases {
		if got := Tax(c.amount, c.bps); got != c.want {
			t.Errorf("Tax(%d,%d) = %d, want %d", c.amount, c.bps, got, c.want)
		}
	}
}

func TestRejectsInvalid(t *testing.T) {
	if _, err := Subtotal([]Item{{"a", 0, 100}}); err != ErrInvalid {
		t.Fatal(err)
	}
}
