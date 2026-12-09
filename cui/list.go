package cui

import "time"

// FilteredList is one page of a searchable, filterable list of records, with
// figures computed over every record that matches, not only the page.
type FilteredList struct {
	Summary    []Stat     `json:"summary"`
	Table      Table      `json:"table"`
	Filters    []Filter   `json:"filters"`
	Pagination Pagination `json:"pagination"`

	// LastUpdatedAt is when the data was last refreshed from its source.
	// Omitted when unknown.
	LastUpdatedAt *time.Time `json:"lastUpdatedAt,omitempty"`
	// Stale is true when the list covers today and the data hasn't been
	// refreshed for longer than expected, so recent records may be missing.
	Stale bool `json:"stale"`
}

// Record is the detail of one record of a list, e.g. an invoice: a header of
// labeled values, its lines, and a breakdown of its total.
type Record struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// Date is the record's date as YYYY-MM-DD, e.g. to link to other pages.
	Date   string         `json:"date"`
	Meta   []LabeledValue `json:"meta"`
	Items  Table          `json:"items"`
	Totals []LabeledValue `json:"totals"`
}
