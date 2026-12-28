package procurement

import (
	"slices"
	"testing"
	"time"

	"github.com/turfaa/vmedis-proxy-api/drug"
)

func TestSearchRecommendations(t *testing.T) {
	rec := func(code, name, supplier, from string) Recommendation {
		return Recommendation{
			DrugStock:    drug.WithStock{Drug: drug.Drug{VmedisCode: code, Name: name, Supplier: supplier}},
			FromSupplier: from,
		}
	}
	all := RecommendationsResponse{
		Recommendations: []Recommendation{
			rec("OBT1", "Paracetamol", "PT Anugerah", ""),
			rec("OBT2", "Amoxicillin", "", "CV Paracetamol Jaya"),
			rec("OBT3", "Vitamin C", "PT Cahaya", ""),
			rec("PCT4", "Antasida", "", ""),
		},
		ComputedAt: time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC),
	}
	codes := func(res RecommendationsSearchResponse) []string {
		var out []string
		for _, r := range res.Recommendations {
			out = append(out, r.DrugStock.Drug.VmedisCode)
		}
		return out
	}

	tests := []struct {
		search        string
		offset, limit int
		want          []string
		total         int
	}{
		{search: "", offset: 0, limit: 50, want: []string{"OBT1", "OBT2", "OBT3", "PCT4"}, total: 4},
		{search: "PARACETAMOL", offset: 0, limit: 50, want: []string{"OBT1", "OBT2"}, total: 2},
		{search: "pct", offset: 0, limit: 50, want: []string{"PCT4"}, total: 1},
		{search: "cahaya", offset: 0, limit: 50, want: []string{"OBT3"}, total: 1},
		{search: "obt", offset: 1, limit: 1, want: []string{"OBT2"}, total: 3},
		{search: "obt", offset: 3, limit: 1, want: nil, total: 3},
		{search: "tidak ada", offset: 0, limit: 50, want: nil, total: 0},
	}
	for _, tt := range tests {
		res := SearchRecommendations(all, tt.search, tt.offset, tt.limit)
		if got := codes(res); !slices.Equal(got, tt.want) || res.Total != tt.total {
			t.Errorf("%q [%d:%d] = %v total %d, want %v total %d", tt.search, tt.offset, tt.limit, got, res.Total, tt.want, tt.total)
		}
		if res.Recommendations == nil {
			t.Errorf("%q: recommendations is nil, want an empty list", tt.search)
		}
		if !res.ComputedAt.Equal(all.ComputedAt) {
			t.Errorf("computedAt = %v", res.ComputedAt)
		}
	}
}
