package models

import "time"

// DrugRefreshJob asks the drug refresh consumer to re-fetch one drug's details
// from Vmedis. Pending jobs (FailedAt nil) are unique per drug, so enqueueing a
// drug that is already pending adds nothing. A job is deleted once it succeeds,
// or parked with FailedAt set after too many attempts; parked jobs are purged
// after a while.
type DrugRefreshJob struct {
	ID uint64 `gorm:"primaryKey"`

	// KeyKind is "vmedis_id" or "vmedis_code", and Key the drug's ID or code.
	KeyKind string `gorm:"not null;uniqueIndex:idx_drug_refresh_jobs_pending_key,where:failed_at IS NULL"`
	Key     string `gorm:"not null;uniqueIndex:idx_drug_refresh_jobs_pending_key,where:failed_at IS NULL"`

	// RequestKey says what enqueued the job, e.g. "sale:<invoice>:<code>".
	RequestKey string
	// Traceparent is the W3C trace context of the enqueuing span, so the
	// consumer's span can link to it.
	Traceparent string

	EnqueuedAt time.Time `gorm:"not null"`
	// AvailableAt is when the job may next be claimed: claiming moves it
	// ahead by the lease, and failing by the retry backoff.
	AvailableAt time.Time `gorm:"not null;index:idx_drug_refresh_jobs_available,where:failed_at IS NULL"`
	Attempts    int       `gorm:"not null;default:0"`
	LastError   string
	FailedAt    *time.Time `gorm:"index"`
}
