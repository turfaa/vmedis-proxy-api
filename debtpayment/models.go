package debtpayment

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/shopspring/decimal"
	bifast "github.com/turfaa/ocbc-bifast-generator"
)

// Config holds the OCBC settings of supplier payment files.
type Config struct {
	// BankTransfer is written on every line. Its SenderName is the one shown
	// to suppliers, which may differ from the salary files'.
	BankTransfer bifast.Config
	// RemarkMaxLen is the longest remark allowed, at most
	// bifast.RemarksLength.
	RemarkMaxLen int
}

// DefaultRemarkMaxLen is the remark limit when none is configured: the width
// of OCBC's Remarks field.
const DefaultRemarkMaxLen = bifast.RemarksLength

// Validate checks the settings that are set. Missing ones only make the file
// endpoints answer 503.
func (c Config) Validate() error {
	if c.RemarkMaxLen < 1 || c.RemarkMaxLen > bifast.RemarksLength {
		return fmt.Errorf("debt_payment.remark_max_len must be 1 to %d, got %d", bifast.RemarksLength, c.RemarkMaxLen)
	}

	if c.BankTransfer.Configured() {
		return c.BankTransfer.Validate()
	}

	return nil
}

var (
	// ErrNotConfigured is returned when the OCBC settings are not set.
	ErrNotConfigured = errors.New("pengaturan transfer OCBC belum diisi")
	// ErrVmedis wraps a failure to fetch the debts from vmedis.
	ErrVmedis = errors.New("gagal mengambil data hutang dari Vmedis")
	// ErrNotFound is returned when a file does not exist.
	ErrNotFound = errors.New("not found")
	// ErrPayeeNotFound is returned when a saved payee does not exist.
	ErrPayeeNotFound = errors.New("penerima tersimpan tidak ditemukan")
	// ErrCorrupt is returned when a stored file no longer matches its hash.
	ErrCorrupt = errors.New("isi file tidak cocok dengan SHA-256 yang disimpan")
)

// BadRequestError is a request that cannot be read at all.
type BadRequestError struct {
	Message string
}

func (e *BadRequestError) Error() string { return e.Message }

// Problem is one reason a file cannot be made.
type Problem struct {
	// Index is the transfer's index in the request, or -1 for the request as a
	// whole.
	Index   int    `json:"index"`
	Field   string `json:"field"`
	Message string `json:"message"`
}

// ValidationError lists every problem of a request. Nothing is written.
type ValidationError struct {
	Problems []Problem
}

func (e *ValidationError) Error() string {
	parts := make([]string, len(e.Problems))
	for i, p := range e.Problems {
		parts[i] = fmt.Sprintf("transfer %d %s: %s", p.Index, p.Field, p.Message)
	}
	return "invalid transfers: " + strings.Join(parts, "; ")
}

// ChangedInvoice is an invoice that vmedis no longer shows as it was chosen.
type ChangedInvoice struct {
	VmedisID      int    `json:"vmedisId"`
	InvoiceNumber string `json:"invoiceNumber,omitempty"`
	// Reason is "gone" (paid off or deleted), "outstanding_changed" or
	// "supplier_changed".
	Reason string `json:"reason"`
	// Expected is the outstanding amount the request was made with.
	Expected *decimal.Decimal `json:"expected,omitempty"`
	// Current is the outstanding amount in vmedis now.
	Current *decimal.Decimal `json:"current,omitempty"`
}

// ConflictError is returned when invoices changed in vmedis since they were
// chosen.
type ConflictError struct {
	ChangedInvoices []ChangedInvoice
}

func (e *ConflictError) Error() string {
	return fmt.Sprintf("%d faktur berubah di Vmedis sejak dipilih", len(e.ChangedInvoices))
}

// Reasons of ChangedInvoice.
const (
	ChangeGone               = "gone"
	ChangeOutstandingChanged = "outstanding_changed"
	ChangeSupplierChanged    = "supplier_changed"
)

// BankParticipant is a bank that can receive BI-FAST transfers from OCBC.
type BankParticipant struct {
	BIC  string `json:"bic"`
	Name string `json:"name"`
}

// BankAccount is an account money is sent to.
type BankAccount struct {
	BankBIC       string `json:"bankBIC"`
	BankName      string `json:"bankName"`
	AccountNumber string `json:"accountNumber"`
	AccountName   string `json:"accountName"`
}

// BankAccountInput is an account typed by the operator.
type BankAccountInput struct {
	BankBIC       string `json:"bankBIC"`
	AccountNumber string `json:"accountNumber"`
	AccountName   string `json:"accountName"`
}

// SupplierRef names a supplier.
type SupplierRef struct {
	VmedisID int    `json:"vmedisId"`
	Name     string `json:"name"`
}

// EarlierFile is a file an invoice was already paid in.
type EarlierFile struct {
	FileID    uint      `json:"fileId"`
	Filename  string    `json:"filename"`
	CreatedAt time.Time `json:"createdAt"`
}

// Debt is an unpaid supplier invoice.
type Debt struct {
	// VmedisID is the debt's ID in vmedis (hutoid).
	VmedisID      int             `json:"vmedisId"`
	InvoiceNumber string          `json:"invoiceNumber"`
	PONumber      string          `json:"poNumber"`
	InvoiceDate   time.Time       `json:"invoiceDate"`
	Supplier      SupplierRef     `json:"supplier"`
	DebtTotal     decimal.Decimal `json:"debtTotal"`
	PaidTotal     decimal.Decimal `json:"paidTotal"`
	ReturnTotal   decimal.Decimal `json:"returnTotal"`
	Outstanding   decimal.Decimal `json:"outstanding"`
	// InEarlierFiles are the files that already paid this invoice, oldest
	// first. Vmedis is updated by hand, so it may still show it unpaid.
	InEarlierFiles []EarlierFile `json:"inEarlierFiles"`
}

// DebtSupplier is a supplier with unpaid invoices.
type DebtSupplier struct {
	VmedisID int    `json:"vmedisId"`
	Name     string `json:"name"`
	// BankAccount is the saved account, or nil.
	BankAccount *BankAccount `json:"bankAccount"`
	// VmedisAccountHint is the free-text account number vmedis has.
	VmedisAccountHint string `json:"vmedisAccountHint"`
	// AccountChangedSinceLastFile is set when the saved account differs from
	// the saved account the supplier was last paid to.
	AccountChangedSinceLastFile bool `json:"accountChangedSinceLastFile"`
}

// DebtsResponse is every unpaid invoice, fetched from vmedis just now.
type DebtsResponse struct {
	FetchedAt    time.Time      `json:"fetchedAt"`
	Debts        []Debt         `json:"debts"`
	Suppliers    []DebtSupplier `json:"suppliers"`
	RemarkMaxLen int            `json:"remarkMaxLen"`
	// Configured is false while the OCBC settings are not set; files cannot
	// be made then.
	Configured bool `json:"configured"`
	// DebitAccountNo is the OCBC account the transfers are paid from, empty
	// while not configured.
	DebitAccountNo string `json:"debitAccountNo"`
}

// PreviewRequest asks for the transfers paying the invoices.
type PreviewRequest struct {
	InvoiceIDs []int `json:"invoiceIds"`
}

// PreviewTransfer is the default transfer paying one supplier's invoices.
type PreviewTransfer struct {
	Supplier SupplierRef `json:"supplier"`
	// Invoices are ordered by invoice date.
	Invoices         []Debt          `json:"invoices"`
	OutstandingTotal decimal.Decimal `json:"outstandingTotal"`
	// Amount is OutstandingTotal rounded up to a whole rupiah.
	Amount decimal.Decimal `json:"amount"`
	// DefaultRemark is as it will be written to the file.
	DefaultRemark               string       `json:"defaultRemark"`
	BankAccount                 *BankAccount `json:"bankAccount"`
	VmedisAccountHint           string       `json:"vmedisAccountHint"`
	AccountChangedSinceLastFile bool         `json:"accountChangedSinceLastFile"`
}

// PreviewResponse is one transfer per supplier, ordered by supplier name.
type PreviewResponse struct {
	FetchedAt    time.Time         `json:"fetchedAt"`
	Transfers    []PreviewTransfer `json:"transfers"`
	RemarkMaxLen int               `json:"remarkMaxLen"`
}

// InvoiceInput is an invoice to pay, with the outstanding amount the
// operator saw.
type InvoiceInput struct {
	VmedisID    int             `json:"vmedisId"`
	Outstanding decimal.Decimal `json:"outstanding"`
}

// TransferInput is one transfer of a file to make.
type TransferInput struct {
	// SupplierVmedisID is required unless Manual is set.
	SupplierVmedisID *int `json:"supplierVmedisId"`
	// Manual is a transfer not paying vmedis invoices. Its payee is the
	// supplier, the saved payee PayeeID, or else PayeeName with BankAccount.
	Manual bool `json:"manual"`
	// PayeeID is a saved payee, paid to its saved account unless
	// BankAccount is set. Only for a manual transfer with no supplier.
	PayeeID   *uint  `json:"payeeId"`
	PayeeName string `json:"payeeName"`
	// Invoices are paid by the transfer; empty for a manual one.
	Invoices []InvoiceInput `json:"invoices"`
	// Amount is a whole number of rupiah.
	Amount decimal.Decimal `json:"amount"`
	Remark string          `json:"remark"`
	// BankAccount, when set, replaces the supplier's or saved payee's
	// account for this transfer only, or the supplier's permanently when
	// SaveBankAccount is set.
	BankAccount     *BankAccountInput `json:"bankAccount"`
	SaveBankAccount bool              `json:"saveBankAccount"`
}

// CreateFileRequest asks for an OCBC upload file.
type CreateFileRequest struct {
	// RequestID is chosen once per attempt: a retry with the same ID returns
	// the same file.
	RequestID string `json:"requestId"`
	// ValueDate is the transfer date, e.g. 2026-12-10; empty for today.
	ValueDate string          `json:"valueDate"`
	Transfers []TransferInput `json:"transfers"`
}

// FileContent is a file to download.
type FileContent struct {
	ID       uint
	Filename string
	Content  []byte
	// Replayed is set when a request with the same ID already made it.
	Replayed bool
}

// ListFilter filters the list of files.
type ListFilter struct {
	// From and Until bound the creation time, when not zero.
	From  time.Time
	Until time.Time
	// CreatedBy is a login e-mail.
	CreatedBy string
	// Query matches the filename, a payee or an invoice number.
	Query    string
	Page     int
	PageSize int
}

// FileSummary is a file in the list.
type FileSummary struct {
	ID             uint            `json:"id"`
	Filename       string          `json:"filename"`
	CreatedAt      time.Time       `json:"createdAt"`
	CreatedByEmail string          `json:"createdByEmail"`
	ValueDate      string          `json:"valueDate"`
	TransferCount  int             `json:"transferCount"`
	InvoiceCount   int             `json:"invoiceCount"`
	Total          decimal.Decimal `json:"total"`
	Payees         []string        `json:"payees"`
}

// ListResponse is a page of files, newest first.
type ListResponse struct {
	Files    []FileSummary `json:"files"`
	Total    int64         `json:"total"`
	Page     int           `json:"page"`
	PageSize int           `json:"pageSize"`
}

// FileInvoice is an invoice paid by a file, as it was then.
type FileInvoice struct {
	VmedisID      int             `json:"vmedisId"`
	InvoiceNumber string          `json:"invoiceNumber"`
	InvoiceDate   time.Time       `json:"invoiceDate"`
	DebtTotal     decimal.Decimal `json:"debtTotal"`
	Outstanding   decimal.Decimal `json:"outstanding"`
}

// FileTransfer is a line of a file.
type FileTransfer struct {
	Position    int          `json:"position"`
	CustomerRef string       `json:"customerRef"`
	Supplier    *SupplierRef `json:"supplier"`
	// PayeeID is the saved payee of a manual transfer, or nil.
	PayeeID     *uint       `json:"payeeId"`
	Manual      bool        `json:"manual"`
	PayeeName   string      `json:"payeeName"`
	BankAccount BankAccount `json:"bankAccount"`
	// AccountSource is "saved", "one_time" or "manual".
	AccountSource    string          `json:"accountSource"`
	Amount           decimal.Decimal `json:"amount"`
	OutstandingTotal decimal.Decimal `json:"outstandingTotal"`
	Remark           string          `json:"remark"`
	AmountEdited     bool            `json:"amountEdited"`
	RemarkEdited     bool            `json:"remarkEdited"`
	Invoices         []FileInvoice   `json:"invoices"`
}

// FileDetail is a file with its transfers.
type FileDetail struct {
	FileSummary
	SHA256    string         `json:"sha256"`
	Transfers []FileTransfer `json:"transfers"`
}

// BankAccountChange is a logged change of a supplier's saved account.
type BankAccountChange struct {
	ChangedAt      time.Time    `json:"changedAt"`
	ChangedByEmail string       `json:"changedByEmail"`
	Old            *BankAccount `json:"old"`
	New            BankAccount  `json:"new"`
	// FileID is the file whose creation saved it, or nil.
	FileID *uint `json:"fileId"`
}

// SupplierBankAccountResponse is a supplier's saved account and its log.
type SupplierBankAccountResponse struct {
	Supplier          SupplierRef         `json:"supplier"`
	BankAccount       *BankAccount        `json:"bankAccount"`
	VmedisAccountHint string              `json:"vmedisAccountHint"`
	Changes           []BankAccountChange `json:"changes"`
}

// SavedBankAccount is a supplier's saved account, as listed for every supplier.
type SavedBankAccount struct {
	SupplierVmedisID int         `json:"supplierVmedisId"`
	BankAccount      BankAccount `json:"bankAccount"`
	UpdatedByEmail   string      `json:"updatedByEmail"`
	UpdatedAt        time.Time   `json:"updatedAt"`
}

// Payee is a saved payee of manual transfers who is not a supplier.
type Payee struct {
	ID             uint        `json:"id"`
	Name           string      `json:"name"`
	BankAccount    BankAccount `json:"bankAccount"`
	CreatedAt      time.Time   `json:"createdAt"`
	UpdatedAt      time.Time   `json:"updatedAt"`
	UpdatedByEmail string      `json:"updatedByEmail"`
}

// PayeeState is a saved payee as it was at some point.
type PayeeState struct {
	Name        string      `json:"name"`
	BankAccount BankAccount `json:"bankAccount"`
}

// PayeeChange is a logged creation, change or deletion of a saved payee.
type PayeeChange struct {
	ChangedAt      time.Time `json:"changedAt"`
	ChangedByEmail string    `json:"changedByEmail"`
	// Old is nil when the payee was created.
	Old *PayeeState `json:"old"`
	// New is nil when the payee was deleted.
	New *PayeeState `json:"new"`
}

// PayeeInput saves a payee.
type PayeeInput struct {
	Name        string           `json:"name"`
	BankAccount BankAccountInput `json:"bankAccount"`
}
