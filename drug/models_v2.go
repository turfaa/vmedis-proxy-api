package drug

import "github.com/turfaa/vmedis-proxy-api/cui"

type DrugsResponseV2 struct {
	Drugs []DrugsResponseV2_Drug `json:"drugs"`
}

type DrugsResponseV2_Drug struct {
	VmedisCode string    `json:"vmedisCode"`
	Name       string    `json:"name"`
	Sections   []Section `json:"sections"`
}

type Section struct {
	Title string   `json:"title"`
	Rows  []string `json:"rows"`
}

// DrugsColumnsResponseV2 is GET /v2/drugs?format=columns: each drug as one row
// with a price per column. Every value is display-ready text, and a role only
// gets the columns and details it may see.
type DrugsColumnsResponseV2 struct {
	PriceColumns []string                      `json:"priceColumns"`
	Drugs        []DrugsColumnsResponseV2_Drug `json:"drugs"`
}

type DrugsColumnsResponseV2_Drug struct {
	VmedisCode string `json:"vmedisCode"`
	Name       string `json:"name"`
	// Prices has one entry per unit, smallest unit first.
	Prices  []UnitPrices       `json:"prices"`
	Stock   DrugStock          `json:"stock"`
	Details []cui.LabeledValue `json:"details"`
}

// UnitPrices are the prices of one unit. Values has one entry per item of
// PriceColumns, in the same order.
type UnitPrices struct {
	Unit string `json:"unit"`
	// UnitDetail says what the unit holds, e.g. "isi 10 Strip". Empty for the
	// smallest unit shown.
	UnitDetail string   `json:"unitDetail"`
	Values     []string `json:"values"`
}

type StockTone string

const (
	StockToneNormal StockTone = "normal"
	// StockToneDanger marks an empty stock.
	StockToneDanger StockTone = "danger"
)

type DrugStock struct {
	Text string    `json:"text"`
	Tone StockTone `json:"tone"`
}
