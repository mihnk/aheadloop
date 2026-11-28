package api

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestQuote(t *testing.T) {
	w := httptest.NewRecorder()
	Quote(w, httptest.NewRequest("POST", "/quote", strings.NewReader(`{"items":[{"SKU":"a","Quantity":2,"Price":1000}],"tax_bps":1000}`)))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"total":2200`) {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}
