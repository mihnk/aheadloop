// Package api exposes pricing over HTTP.
package api

import (
	"encoding/json"
	"net/http"

	"example.com/goservice/pricing"
)

type quoteRequest struct {
	Items  []pricing.Item `json:"items"`
	TaxBps int64          `json:"tax_bps"`
}

// Quote handles POST /quote.
func Quote(w http.ResponseWriter, r *http.Request) {
	var q quoteRequest
	if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	total, err := pricing.Total(q.Items, q.TaxBps)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]int64{"total": total})
}
