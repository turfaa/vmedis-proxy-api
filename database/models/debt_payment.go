package models

import (
	"time"

	"github.com/shopspring/decimal"
	"gorm.io/datatypes"
)

// SupplierBankAccount is the account a supplier is paid to by BI-FAST. Vmedis
// keeps only a free-text account number with no bank, so it is kept here,
// one per supplier, and every change is logged in SupplierBankAccountChange.
type SupplierBankAccount struct {
	ID        uint      `gorm:"primarykey"`
	CreatedAt time.Time `gorm:"not null"`
	UpdatedAt time.Time `gorm:"not null"`

	SupplierVmedisID int `gorm:"uniqueIndex;not null"`
	// BankBIC is the bank's BIC on OCBC's BI-FAST participant list.
	BankBIC       string `gorm:"not null"`
	AccountNumber string `gorm:"not null"`
	AccountName   string `gorm:"not null"`
	// UpdatedByEmail is the login account of the last change.
	UpdatedByEmail string `gorm:"not null"`
}

// BankAccountSnapshot is a bank account as it was at some point.
type BankAccountSnapshot struct {
	BankBIC       string `json:"bankBIC"`
	AccountNumber string `json:"accountNumber"`
	AccountName   string `json:"accountName"`
}

// SupplierBankAccountChange records one creation or change of a supplier's
// saved bank account. Rows are never updated or deleted.
type SupplierBankAccountChange struct {
	ID        uint      `gorm:"primarykey"`
	CreatedAt time.Time `gorm:"index;not null"`

	SupplierVmedisID int `gorm:"index;not null"`
	// Old is nil when the account was first saved.
	Old            datatypes.JSONType[*BankAccountSnapshot]
	New            datatypes.JSONType[BankAccountSnapshot]
	ChangedByEmail string `gorm:"not null"`
	// DebtPaymentFileID is the file whose creation saved the account, nil
	// when it was saved on its own.
	DebtPaymentFileID *uint
}

// DebtPaymentPayee is a saved payee of manual transfers who is not a
// supplier, with the account they are paid to. Its name is unique, ignoring
// case. Every change is logged in DebtPaymentPayeeChange; a deleted payee's
// row is removed, and its transfers keep their snapshots.
type DebtPaymentPayee struct {
	ID        uint      `gorm:"primarykey"`
	CreatedAt time.Time `gorm:"not null"`
	UpdatedAt time.Time `gorm:"not null"`

	Name string `gorm:"not null"`
	// NameKey is Name in lower case, unique.
	NameKey string `gorm:"uniqueIndex;not null"`

	BankBIC       string `gorm:"not null"`
	AccountNumber string `gorm:"not null"`
	AccountName   string `gorm:"not null"`

	CreatedByEmail string `gorm:"not null"`
	// UpdatedByEmail is the login account of the last change.
	UpdatedByEmail string `gorm:"not null"`
}

// PayeeSnapshot is a saved payee as it was at some point.
type PayeeSnapshot struct {
	Name          string `json:"name"`
	BankBIC       string `json:"bankBIC"`
	AccountNumber string `json:"accountNumber"`
	AccountName   string `json:"accountName"`
}

// DebtPaymentPayeeChange records one creation, change or deletion of a saved
// payee. Rows are never updated or deleted, and outlive the payee.
type DebtPaymentPayeeChange struct {
	ID        uint      `gorm:"primarykey"`
	CreatedAt time.Time `gorm:"index;not null"`

	PayeeID uint `gorm:"index;not null"`
	// Old is nil when the payee was created.
	Old datatypes.JSONType[*PayeeSnapshot]
	// New is nil when the payee was deleted.
	New            datatypes.JSONType[*PayeeSnapshot]
	ChangedByEmail string `gorm:"not null"`
}

// DebtPaymentFile is an OCBC BI-FAST upload file paying supplier debts
// (pembayaran hutang). It keeps the exact bytes it was downloaded with, so a
// re-download is identical. Files are never edited or deleted.
type DebtPaymentFile struct {
	ID        uint      `gorm:"primarykey"`
	CreatedAt time.Time `gorm:"index;not null"`

	// Year, Month and Sequence number the file in its month of creation, in
	// Asia/Jakarta.
	Year     int    `gorm:"not null;uniqueIndex:idx_debt_payment_file_sequence,priority:1"`
	Month    int    `gorm:"not null;uniqueIndex:idx_debt_payment_file_sequence,priority:2"`
	Sequence int    `gorm:"not null;uniqueIndex:idx_debt_payment_file_sequence,priority:3"`
	Filename string `gorm:"uniqueIndex;not null"`

	// ValueDate is the transfer date (a date in Asia/Jakarta), e.g.
	// 2026-12-10.
	ValueDate string `gorm:"not null"`

	TransferCount int             `gorm:"not null"`
	InvoiceCount  int             `gorm:"not null"`
	Total         decimal.Decimal `gorm:"type:numeric;not null"`

	// CreatedByEmail is the login account that generated it.
	CreatedByEmail string `gorm:"index;not null"`

	// RequestID is chosen by the client once per attempt, so a retry or a
	// double-click returns this file instead of creating another.
	RequestID string `gorm:"uniqueIndex;not null"`

	// SHA256 is the hex SHA-256 of Content, checked on every download.
	SHA256  string `gorm:"not null"`
	Content []byte `gorm:"not null"`

	Transfers []DebtPaymentTransfer `gorm:"foreignKey:FileID"`
}

// DebtPaymentSequence holds the last sequence used for files in a month.
type DebtPaymentSequence struct {
	Year         int `gorm:"primaryKey;autoIncrement:false"`
	Month        int `gorm:"primaryKey;autoIncrement:false"`
	LastSequence int `gorm:"not null"`
}

// Where the account of a debt payment transfer came from.
const (
	// DebtPaymentAccountSaved is the supplier's or saved payee's saved
	// account, including one saved permanently while making the file.
	DebtPaymentAccountSaved = "saved"
	// DebtPaymentAccountOneTime is an account typed for this transfer only.
	DebtPaymentAccountOneTime = "one_time"
	// DebtPaymentAccountManual is the account of a payee typed for this
	// transfer only, not a supplier nor a saved payee.
	DebtPaymentAccountManual = "manual"
)

// DebtPaymentTransfer is one line of a DebtPaymentFile: one transfer to one
// payee, with snapshots of everything written in the line.
type DebtPaymentTransfer struct {
	ID     uint `gorm:"primarykey"`
	FileID uint `gorm:"index;not null"`
	// Position is the 1-based line number in the file.
	Position int `gorm:"not null"`
	// CustomerRef is the line's customer reference, unique forever so OCBC
	// refuses a second upload.
	CustomerRef string `gorm:"uniqueIndex;not null"`

	// SupplierVmedisID is nil for a payee that is not a supplier.
	SupplierVmedisID *int `gorm:"index"`
	// PayeeID is the saved payee (DebtPaymentPayee) of a manual transfer, nil
	// for a supplier or a payee typed for this transfer only.
	PayeeID *uint `gorm:"index"`
	// Manual is set for a transfer not paying Vmedis invoices.
	Manual    bool   `gorm:"not null"`
	PayeeName string `gorm:"not null"`

	BankBIC       string `gorm:"not null"`
	BankName      string `gorm:"not null"`
	AccountNumber string `gorm:"not null"`
	AccountName   string `gorm:"not null"`
	// AccountSource is DebtPaymentAccountSaved, DebtPaymentAccountOneTime or
	// DebtPaymentAccountManual.
	AccountSource string `gorm:"not null"`

	Amount decimal.Decimal `gorm:"type:numeric;not null"`
	// OutstandingTotal is the sum of the invoices' outstanding amounts when
	// the file was made; zero for a manual transfer.
	OutstandingTotal decimal.Decimal `gorm:"type:numeric;not null"`
	// Remark is as written to the file.
	Remark       string `gorm:"not null"`
	AmountEdited bool   `gorm:"not null"`
	RemarkEdited bool   `gorm:"not null"`

	Invoices []DebtPaymentTransferInvoice `gorm:"foreignKey:TransferID"`
}

// DebtPaymentTransferInvoice is a Vmedis supplier invoice paid by a
// DebtPaymentTransfer, as it was when the file was made.
type DebtPaymentTransferInvoice struct {
	ID         uint `gorm:"primarykey"`
	TransferID uint `gorm:"index;not null"`

	// VmedisDebtID is the debt's ID in Vmedis (hutoid).
	VmedisDebtID  int             `gorm:"index;not null"`
	InvoiceNumber string          `gorm:"index;not null"`
	InvoiceDate   time.Time       `gorm:"not null"`
	DebtTotal     decimal.Decimal `gorm:"type:numeric;not null"`
	Outstanding   decimal.Decimal `gorm:"type:numeric;not null"`
}
