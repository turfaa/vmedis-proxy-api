package models

import "time"

// VmedisExplorerCall is a vmedis call an admin approved through apotek-mcp's
// Riset Vmedis tools (explorer package). It is kept so the same approval
// never runs twice, and holds no parameters or answers.
type VmedisExplorerCall struct {
	ID        uint      `gorm:"primarykey"`
	CreatedAt time.Time `gorm:"index;not null"`
	UpdatedAt time.Time `gorm:"not null"`

	// ApprovalID is apotek-mcp's approval, sent as the Idempotency-Key.
	ApprovalID string `gorm:"uniqueIndex;not null"`
	Endpoint   string `gorm:"not null"`
	// Email is the admin apotek-mcp called for.
	Email string `gorm:"not null"`
	// Status is running, succeeded, failed or unknown (explorer.Call*).
	Status string `gorm:"not null"`
}
