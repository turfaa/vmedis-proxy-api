package drug

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/turfaa/vmedis-proxy-api/auth"
	"github.com/turfaa/vmedis-proxy-api/cui"
)

// testDrug has a tablet cheap enough to be hidden, so the strip is the
// smallest unit shown and the box holds 10 strips.
func testDrug() Drug {
	return Drug{
		VmedisCode:   "D1",
		Name:         "Obat Uji",
		MinimumStock: Stock{Unit: "Strip", Quantity: 5},
		Units: []Unit{
			{Unit: "Box", UnitOrder: 2, ConversionToParentUnit: 10, PriceOne: 95_000, PriceTwo: 90_000, PriceThree: 85_000},
			{Unit: "Tablet", UnitOrder: 0, PriceOne: 500, PriceTwo: 450, PriceThree: 400},
			{Unit: "Strip", UnitOrder: 1, ConversionToParentUnit: 10, PriceOne: 10_000, PriceTwo: 9_000, PriceThree: 8_000},
		},
		Stocks: []Stock{{Unit: "Box", Quantity: 3}, {Unit: "Strip", Quantity: 4}},
	}
}

var roles = []auth.Role{auth.RoleAdmin, auth.RoleStaff, auth.RoleReseller, auth.RoleGuest}

// TestDrugColumnsV2ByRole checks that each role gets only its own price
// columns and details, with one value per column for every unit.
func TestDrugColumnsV2ByRole(t *testing.T) {
	want := map[auth.Role]struct {
		columns []string
		strip   []string
		details bool
		hidden  []string
	}{
		auth.RoleAdmin: {[]string{"Harga Normal", "Harga Diskon", "Harga Resep"}, []string{"Rp 10.000", "Rp 9.000", "Rp 8.000"}, true, nil},
		auth.RoleStaff: {[]string{"Harga Normal", "Harga Diskon", "Harga Resep"}, []string{"Rp 10.000", "Rp 9.000", "Rp 8.000"}, true, nil},
		auth.RoleReseller: {[]string{"Harga Normal", "Harga Diskon"}, []string{"Rp 10.000", "Rp 9.000"}, false,
			[]string{"Harga Resep", "Rp 8.000", "Rp 85.000", "Stok Minimum", "Kode Obat"}},
		auth.RoleGuest: {[]string{"Harga Normal"}, []string{"Rp 10.000"}, false,
			[]string{"Harga Diskon", "Harga Resep", "Rp 9.000", "Rp 90.000", "Rp 8.000", "Rp 85.000", "Stok Minimum", "Kode Obat"}},
	}

	for _, role := range roles {
		t.Run(string(role), func(t *testing.T) {
			w := want[role]
			drug := testDrug()
			res := drugColumnsV2(auth.User{Role: role}, []Drug{drug})

			if !reflect.DeepEqual(res.PriceColumns, w.columns) {
				t.Fatalf("priceColumns: got %v, want %v", res.PriceColumns, w.columns)
			}

			got := res.Drugs[0]
			if got.VmedisCode != "D1" || got.Name != "Obat Uji" {
				t.Errorf("drug: got %q %q", got.VmedisCode, got.Name)
			}

			if len(got.Prices) != 2 {
				t.Fatalf("prices: want strip and box, got %+v", got.Prices)
			}
			if p := got.Prices[0]; p.Unit != "Strip" || p.UnitDetail != "" || !reflect.DeepEqual(p.Values, w.strip) {
				t.Errorf("strip: got %+v, want values %v and no detail", p, w.strip)
			}
			box := got.Prices[1]
			if box.Unit != "Box" || box.UnitDetail != "isi 10 Strip" || len(box.Values) != len(w.columns) {
				t.Errorf("box: got %+v", box)
			}

			if got.Stock != (DrugStock{Text: "3 Box 4 Strip", Tone: StockToneNormal}) {
				t.Errorf("stock: got %+v", got.Stock)
			}

			wantDetails := []cui.LabeledValue{}
			if w.details {
				wantDetails = []cui.LabeledValue{
					{Label: "Stok Minimum", Value: drug.MinimumStock.String()},
					{Label: "Kode Obat Vmedis", Value: "D1"},
				}
			}
			if !reflect.DeepEqual(got.Details, wantDetails) {
				t.Errorf("details: got %+v, want %+v", got.Details, wantDetails)
			}

			// Nothing a role may not see may appear anywhere in its response.
			body, err := json.Marshal(res)
			if err != nil {
				t.Fatal(err)
			}
			for _, hidden := range w.hidden {
				if strings.Contains(string(body), hidden) {
					t.Errorf("%q leaked to %s: %s", hidden, role, body)
				}
			}
		})
	}
}

// TestDrugColumnsV2EmptyStock checks that a drug without stock is marked.
func TestDrugColumnsV2EmptyStock(t *testing.T) {
	drug := testDrug()
	drug.Stocks = nil

	got := drugColumnsV2(auth.User{Role: auth.RoleGuest}, []Drug{drug}).Drugs[0].Stock
	if got != (DrugStock{Text: "Stok habis", Tone: StockToneDanger}) {
		t.Errorf("stock: got %+v", got)
	}
}

// TestDrugColumnsV2JSON checks the field names the dashboard reads, and that
// details is an empty list rather than null for roles without details.
func TestDrugColumnsV2JSON(t *testing.T) {
	body, err := json.Marshal(drugColumnsV2(auth.User{Role: auth.RoleGuest}, []Drug{testDrug()}))
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{
		`"priceColumns":["Harga Normal"]`,
		`"prices":[{"unit":"Strip","unitDetail":"","values":["Rp 10.000"]}`,
		`"stock":{"text":"3 Box 4 Strip","tone":"normal"}`,
		`"details":[]`,
	} {
		if !strings.Contains(string(body), want) {
			t.Errorf("JSON lacks %s: %s", want, body)
		}
	}
}

// TestDrugSectionsV2Unchanged pins the default format, which /v1 and the
// drug pickers still read.
func TestDrugSectionsV2Unchanged(t *testing.T) {
	drug := testDrug()
	normal := Section{Title: "Harga Normal", Rows: []string{"Rp 10.000 / Strip", "Rp 95.000 / Box (10 Strip)"}}
	discount := Section{Title: "Harga Diskon", Rows: []string{"Rp 9.000 / Strip", "Rp 90.000 / Box (10 Strip)"}}
	prescription := Section{Title: "Harga Resep", Rows: []string{"Rp 8.000 / Strip", "Rp 85.000 / Box (10 Strip)"}}
	stock := Section{Title: "Sisa Stok", Rows: []string{"3 Box 4 Strip"}}
	minimum := Section{Title: "Stok Minimum", Rows: []string{drug.MinimumStock.String()}}
	code := Section{Title: "Kode Obat Vmedis", Rows: []string{"D1"}}

	want := map[auth.Role][]Section{
		auth.RoleAdmin:    {normal, discount, prescription, stock, minimum, code},
		auth.RoleStaff:    {normal, discount, prescription, stock, minimum, code},
		auth.RoleReseller: {normal, discount, stock},
		auth.RoleGuest:    {normal, stock},
	}

	for _, role := range roles {
		got := drugSectionsV2(auth.User{Role: role}, []Drug{testDrug()})[0]
		if got.VmedisCode != "D1" || got.Name != "Obat Uji" || !reflect.DeepEqual(got.Sections, want[role]) {
			t.Errorf("%s: got %+v, want %+v", role, got.Sections, want[role])
		}
	}
}
