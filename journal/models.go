// Package journal creates and looks up journal entries (jurnal keuangan) in
// vmedis, e.g. the salary entries HRIS posts from salary snapshots.
package journal

import "time"

// CreateRequest is a journal entry to create: Amount moves from the credit
// account to the debit account.
type CreateRequest struct {
	// Date is YYYY-MM-DD.
	Date        string `json:"date"`
	Description string `json:"description"`
	// CreditAccountCode and DebitAccountCode are account codes (akkode),
	// e.g. 111004.
	CreditAccountCode string `json:"creditAccountCode"`
	DebitAccountCode  string `json:"debitAccountCode"`
	// Amount is a decimal string in whole Rupiah, e.g. "2500000" or
	// "2500000.00".
	Amount string `json:"amount"`
}

// CreateResponse identifies the created journal entry.
type CreateResponse struct {
	// VoucherNo is the vmedis No. Bukti, e.g. JRLM2610310001.
	VoucherNo string `json:"voucherNo"`
	VmedisID  int    `json:"vmedisId"`
	// Replayed is true when the idempotency key was used before, and the
	// entry is the one created then.
	Replayed bool `json:"replayed"`
}

// Entry is a journal entry in vmedis.
type Entry struct {
	VmedisID    int       `json:"vmedisId"`
	VoucherNo   string    `json:"voucherNo"`
	Time        time.Time `json:"time"`
	Description string    `json:"description"`
	// Amount is a decimal string.
	Amount   string `json:"amount"`
	Username string `json:"username"`
}

// FindResponse is the journal entries found.
type FindResponse struct {
	Entries []Entry `json:"entries"`
}

// SearchRequest is a period search of the journal entries in vmedis, with
// the filters of its Data Jurnal Keuangan page.
type SearchRequest struct {
	// From and Until are the first and last dates, YYYY-MM-DD, at most
	// MaxSearchDays apart.
	From  string
	Until string
	// Query is part of the keterangan, ignoring case.
	Query string
	// VoucherNo is part of the No. Bukti, ignoring case.
	VoucherNo string
	// Username is the petugas' vmedis username, ignoring case.
	Username string
	// Status is active (the default), inactive or all.
	Status   string
	Page     int
	PageSize int
}

// SearchEntry is a journal entry found by a search.
type SearchEntry struct {
	Entry
	// Status is active or inactive.
	Status string `json:"status"`
}

// SearchResponse is one page of a journal search, newest first: the entries
// recorded last come first.
type SearchResponse struct {
	Entries []SearchEntry `json:"entries"`
	// Total is the number of entries found, on every page.
	Total    int `json:"total"`
	Page     int `json:"page"`
	PageSize int `json:"pageSize"`
	// From and Until are the period searched, YYYY-MM-DD.
	From  string `json:"from"`
	Until string `json:"until"`
}

// Account is an account (akun) of a journal entry.
type Account struct {
	// Code is the account code (akkode), e.g. 111004.
	Code string `json:"code"`
	Name string `json:"name"`
}

// Line is one account's side of a journal entry.
type Line struct {
	Account Account `json:"account"`
	// Debit and Credit are decimal strings.
	Debit  string `json:"debit"`
	Credit string `json:"credit"`
}

// EntryDetail is one journal entry with its accounts: Amount moves from
// CreditAccount to DebitAccount.
type EntryDetail struct {
	SearchEntry
	DebitAccount  Account `json:"debitAccount"`
	CreditAccount Account `json:"creditAccount"`
	// Lines are the entry's debit and credit lines, one per account.
	Lines []Line `json:"lines"`
}

// LedgerRequest lists the journal entries of one account.
type LedgerRequest struct {
	// AccountCode is the exact account code (akkode), e.g. 171001.
	AccountCode string
	// From and Until are the first and last dates, YYYY-MM-DD, at most
	// MaxSearchDays apart.
	From  string
	Until string
}

// LedgerEntry is a journal entry's side on one account.
type LedgerEntry struct {
	// VoucherNo is the vmedis No. Bukti.
	VoucherNo   string    `json:"voucherNo"`
	Time        time.Time `json:"time"`
	Description string    `json:"description"`
	Username    string    `json:"username"`
	// Debit and Credit are decimal strings.
	Debit  string `json:"debit"`
	Credit string `json:"credit"`
}

// LedgerResponse is every active entry of the account in the period, oldest
// first.
type LedgerResponse struct {
	Entries []LedgerEntry `json:"entries"`
}
