package cui

type Table struct {
	Header []string `json:"header"`
	Rows   []Row    `json:"rows"`
	// Footer is rendered as a summary row below the rows, e.g. to show totals.
	// It is omitted when empty.
	Footer []string `json:"footer,omitempty"`
	// Align is the alignment of each column, by index: AlignLeft (the
	// default) or AlignRight, e.g. for money. It is omitted when every column
	// is left-aligned.
	Align []Alignment `json:"align,omitempty"`
}

type Row struct {
	ID      string   `json:"id"`
	Columns []string `json:"columns"`
	// Badges mark the row, e.g. a returned invoice. Omitted when none.
	Badges []Badge `json:"badges,omitempty"`
}

// Badge is a short mark on a row.
type Badge struct {
	Label string    `json:"label"`
	Tone  BadgeTone `json:"tone"`
}

// BadgeTone tells how a badge is coloured.
type BadgeTone string

const (
	BadgeNeutral BadgeTone = "neutral"
	BadgeWarning BadgeTone = "warning"
	BadgeDanger  BadgeTone = "danger"
)

type Alignment string

const (
	AlignLeft  Alignment = "left"
	AlignRight Alignment = "right"
)
