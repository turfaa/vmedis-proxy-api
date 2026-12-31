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
	// CoveredSince is the first date (YYYY-MM-DD) the list's data, or some of
	// its figures, exist for. Records before it are missing, not absent.
	// Omitted when the data has no such start.
	CoveredSince *string `json:"coveredSince,omitempty"`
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

	// Links point to related records, e.g. the sale a return came from.
	Links []Link `json:"links,omitempty"`
	// Returns are the records that took something back from this one, e.g.
	// the returns of a sale invoice, oldest first.
	Returns []RecordSection `json:"returns,omitempty"`
}

// RecordSection is a record shown inside another, e.g. a return in its sale
// invoice.
type RecordSection struct {
	ID     string         `json:"id"`
	Title  string         `json:"title"`
	Meta   []LabeledValue `json:"meta"`
	Items  Table          `json:"items"`
	Totals []LabeledValue `json:"totals"`
}

// Link points to another record.
type Link struct {
	Label string `json:"label"`
	// Kind is what is linked to, e.g. "sale-invoice" or "sale-return"; ID
	// is its id in that kind's endpoint.
	Kind LinkKind `json:"kind"`
	ID   string   `json:"id"`
}

// LinkKind is the kind of record a Link points to.
type LinkKind string

const (
	LinkSaleInvoice LinkKind = "sale-invoice"
	LinkSaleReturn  LinkKind = "sale-return"
)
