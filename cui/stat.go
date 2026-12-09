package cui

// Stat is a single figure shown as a card, e.g. a period total.
type Stat struct {
	Label string `json:"label"`
	Value string `json:"value"`
	// Sub is a short line under the value, e.g. a count. Omitted when empty.
	Sub string `json:"sub,omitempty"`
}

// LabeledValue is one labeled value of a record, e.g. a field of an invoice
// header or a line of its total breakdown.
type LabeledValue struct {
	Label string `json:"label"`
	Value string `json:"value"`
	// Emphasis marks the value to stand out, e.g. a grand total.
	Emphasis bool `json:"emphasis,omitempty"`
}

// Filter is a multi-select filter of a list. ID is the query parameter its
// selected values are sent in, once per value.
type Filter struct {
	ID      string   `json:"id"`
	Label   string   `json:"label"`
	Options []Option `json:"options"`
}

// Pagination describes the page of a list that a response holds.
type Pagination struct {
	Page     int   `json:"page"`
	PageSize int   `json:"pageSize"`
	Total    int64 `json:"total"`
}
