package vmedisv2

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
)

// The calls below are the ones the vmedis "Data Jurnal Keuangan" page
// (/jurnal-v2) makes. They need the user ID (see WithUserID), since vmedis
// records the entries under that user.

// ErrJournalRejected wraps the errors of jurnal/* calls that vmedis answered
// with success: false. Such a call wrote nothing, unlike one that failed in
// transit, whose outcome is unknown.
var ErrJournalRejected = errors.New("vmedis rejected the request")

// JournalAccount is an account (akun) journal entries are debited or credited
// to, e.g. 111004 / Bank OCBC.
type JournalAccount struct {
	// ID is the internal vmedis ID that journal entries refer to the account by.
	ID   int
	Code string
	Name string
}

// ListJournalAccounts gets every account journal entries can use.
func (c *Client) ListJournalAccounts(ctx context.Context) ([]JournalAccount, error) {
	var res struct {
		journalResponse
		Data []struct {
			ID   number `json:"id"`
			Code string `json:"akkode"`
			Name string `json:"aknama"`
		} `json:"data"`
	}
	if err := c.callJournal(ctx, "jurnal/akun-options", nil, &res, false); err != nil {
		return nil, err
	}
	if err := res.err(); err != nil {
		return nil, fmt.Errorf("list journal accounts: %w", err)
	}

	accounts := make([]JournalAccount, len(res.Data))
	for i, row := range res.Data {
		accounts[i] = JournalAccount{
			ID:   int(row.ID),
			Code: strings.TrimSpace(row.Code),
			Name: strings.TrimSpace(row.Name),
		}
	}

	return accounts, nil
}

// ReserveJournalVoucherNo gets the next No. Bukti (e.g. JRLM2610310001) for a
// journal entry dated date. It does not save anything: the number is used by
// the next CreateJournalEntry for that date, so callers must not let two
// reserve/create pairs interleave.
func (c *Client) ReserveJournalVoucherNo(ctx context.Context, date time.Time) (string, error) {
	isoDate := date.Format(time.DateOnly)

	var res struct {
		journalResponse
		VoucherNo string `json:"jrlno"`
	}
	if err := c.callJournal(ctx, "jurnal/get-kode", map[string]any{
		"tanggal":    isoDate,
		"jrltanggal": isoDate,
	}, &res, false); err != nil {
		return "", err
	}
	if err := res.err(); err != nil {
		return "", fmt.Errorf("reserve journal voucher number: %w", err)
	}

	voucherNo := strings.TrimSpace(res.VoucherNo)
	if voucherNo == "" {
		return "", fmt.Errorf("reserve journal voucher number: vmedis returned no number")
	}

	return voucherNo, nil
}

// NewJournalEntry is a journal entry to create: Amount moves from the credit
// account to the debit account.
type NewJournalEntry struct {
	Date time.Time
	// VoucherNo is the No. Bukti from ReserveJournalVoucherNo.
	VoucherNo       string
	Description     string
	DebitAccountID  int
	CreditAccountID int
	// Amount is in whole Rupiah.
	Amount int64
}

// CreatedJournalEntry identifies a journal entry created in vmedis.
type CreatedJournalEntry struct {
	// ID is vmedis' internal ID (jrlid).
	ID int
	// VoucherNo is the No. Bukti (jrlno).
	VoucherNo string
}

// CreateJournalEntry saves a journal entry. It is sent once, without retries:
// when it fails, the entry may or may not have been saved, which callers can
// check with FindJournalEntries.
func (c *Client) CreateJournalEntry(ctx context.Context, entry NewJournalEntry) (CreatedJournalEntry, error) {
	if entry.Amount <= 0 {
		return CreatedJournalEntry{}, fmt.Errorf("create journal entry: amount must be positive, got %d", entry.Amount)
	}

	var res struct {
		journalResponse
		ID        number `json:"jrlid"`
		VoucherNo string `json:"jrlno"`
	}
	if err := c.callJournal(ctx, "jurnal/create", map[string]any{
		"jrltanggal":    entry.Date.Format(time.DateOnly),
		"jrlno":         entry.VoucherNo,
		"jrlketerangan": entry.Description,
		// No Jurnal Singkat preset: the accounts are set directly.
		"jsid":          0,
		"jrlkodedebit":  entry.DebitAccountID,
		"jrlkodekredit": entry.CreditAccountID,
		"djdebit":       entry.DebitAccountID,
		"djkredit":      entry.CreditAccountID,
		"jrlnominal":    entry.Amount,
		// The page sends the current time; the date above is what counts.
		"time": time.Now().Format(time.TimeOnly),
	}, &res, true); err != nil {
		return CreatedJournalEntry{}, err
	}
	if err := res.err(); err != nil {
		return CreatedJournalEntry{}, fmt.Errorf("create journal entry: %w", err)
	}

	created := CreatedJournalEntry{ID: int(res.ID), VoucherNo: strings.TrimSpace(res.VoucherNo)}
	if created.ID == 0 {
		return CreatedJournalEntry{}, fmt.Errorf("create journal entry: vmedis returned no jrlid")
	}
	if created.VoucherNo == "" {
		created.VoucherNo = entry.VoucherNo
	}

	return created, nil
}

// JournalEntry is a journal entry as listed by vmedis. The listing has no
// account fields: see GetJournalEntry.
type JournalEntry struct {
	ID          int
	VoucherNo   string
	Time        time.Time
	Description string
	Amount      float64
	Username    string
	Active      bool
}

// JournalEntryFilter filters FindJournalEntries.
type JournalEntryFilter struct {
	// From and Until are the first and last dates listed, inclusive.
	From, Until time.Time
	// Description, when set, is passed to vmedis' keterangan filter.
	Description string
}

// JournalStatus is the status filter of a journal search (jrlaktif).
type JournalStatus string

const (
	JournalStatusActive   JournalStatus = "1"
	JournalStatusInactive JournalStatus = "0"
	JournalStatusAll      JournalStatus = ""
)

// JournalSearch filters CountJournalEntries and ListJournalEntries, like
// the filters of the vmedis Data Jurnal Keuangan page. Vmedis matches
// VoucherNo and Description as parts of the No. Bukti and keterangan,
// ignoring case (checked 2026-12-28), and accepts periods of more than a
// year.
type JournalSearch struct {
	// From and Until are the first and last dates, inclusive.
	From, Until time.Time
	// VoucherNo is part of the No. Bukti.
	VoucherNo string
	// Description is part of the keterangan.
	Description string
	// UserID is the vmedis ID of the petugas (see ListJournalUsers), 0 for
	// anyone. Vmedis filters by the ID, not the name.
	UserID int
	Status JournalStatus
}

func (f JournalSearch) params() map[string]any {
	username := ""
	if f.UserID != 0 {
		username = strconv.Itoa(f.UserID)
	}

	return map[string]any{
		// 4 is the page's "Berdasarkan Tanggal" period: tanggalawal to
		// tanggalakhir.
		"cari":          4,
		"tanggalawal":   formatJournalListDate(f.From),
		"tanggalakhir":  formatJournalListDate(f.Until),
		"bulan":         f.From.Format("Jan 2006"),
		"tahun":         f.From.Format("2006"),
		"jrlno":         f.VoucherNo,
		"jrlketerangan": f.Description,
		"username":      username,
		"jrlaktif":      string(f.Status),
	}
}

// journalEntriesPageSize is the number of journal entries fetched per page.
const journalEntriesPageSize = 100

// FindJournalEntries lists the active journal entries in the filter's date
// range.
func (c *Client) FindJournalEntries(ctx context.Context, filter JournalEntryFilter) ([]JournalEntry, error) {
	search := JournalSearch{From: filter.From, Until: filter.Until, Description: filter.Description, Status: JournalStatusActive}

	var entries []JournalEntry
	for offset := 0; ; offset += journalEntriesPageSize {
		page, err := c.ListJournalEntries(ctx, search, offset, journalEntriesPageSize)
		if err != nil {
			return nil, err
		}
		entries = append(entries, page...)

		if len(page) < journalEntriesPageSize {
			break
		}
	}

	return entries, nil
}

// CountJournalEntries counts the journal entries that match search.
func (c *Client) CountJournalEntries(ctx context.Context, search JournalSearch) (int, error) {
	var res struct {
		journalResponse
		Total number `json:"total"`
	}
	if err := c.callJournal(ctx, "jurnal/list-count", search.params(), &res, false); err != nil {
		return 0, err
	}
	if err := res.err(); err != nil {
		return 0, fmt.Errorf("count journal entries: %w", err)
	}

	return int(res.Total), nil
}

// ListJournalEntries lists limit of the journal entries that match search,
// skipping the first offset. Vmedis lists them in the order they were
// recorded (by jrlid), oldest first, which is not always the order of their
// dates. Vmedis returns up to 200 per call (checked 2026-12-28).
func (c *Client) ListJournalEntries(ctx context.Context, search JournalSearch, offset, limit int) ([]JournalEntry, error) {
	var res struct {
		journalResponse
		Data []struct {
			ID          number `json:"jrlid"`
			Date        string `json:"jrltanggal"`
			VoucherNo   string `json:"jrlno"`
			Description string `json:"jrlketerangan"`
			Username    string `json:"username"`
			Amount      number `json:"nominal"`
			Active      number `json:"jrlaktif"`
		} `json:"data"`
	}
	params := search.params()
	params["limit"] = limit
	params["offset"] = offset
	if err := c.callJournal(ctx, "jurnal/list", params, &res, false); err != nil {
		return nil, err
	}
	if err := res.err(); err != nil {
		return nil, fmt.Errorf("list journal entries: %w", err)
	}

	entries := make([]JournalEntry, 0, len(res.Data))
	for _, row := range res.Data {
		entries = append(entries, JournalEntry{
			ID:          int(row.ID),
			VoucherNo:   strings.TrimSpace(row.VoucherNo),
			Time:        parseJournalTime(ctx, int(row.ID), row.Date),
			Description: row.Description,
			Amount:      float64(row.Amount),
			Username:    strings.TrimSpace(row.Username),
			Active:      journalActive(row.Active),
		})
	}

	return entries, nil
}

// JournalUser is a vmedis user journal entries can be searched by.
type JournalUser struct {
	ID   int
	Name string
}

// ListJournalUsers gets the users the Petugas filter of the journal page
// offers.
func (c *Client) ListJournalUsers(ctx context.Context) ([]JournalUser, error) {
	var res struct {
		journalResponse
		Data []struct {
			ID   number `json:"id"`
			Name string `json:"name"`
		} `json:"data"`
	}
	if err := c.callJournal(ctx, "jurnal/username-options", nil, &res, false); err != nil {
		return nil, err
	}
	if err := res.err(); err != nil {
		return nil, fmt.Errorf("list journal users: %w", err)
	}

	users := make([]JournalUser, len(res.Data))
	for i, row := range res.Data {
		users[i] = JournalUser{ID: int(row.ID), Name: strings.TrimSpace(row.Name)}
	}

	return users, nil
}

// ErrJournalEntryNotFound is returned by GetJournalEntry for an ID vmedis has
// no entry with.
var ErrJournalEntryNotFound = errors.New("journal entry not found")

// JournalEntryDetail is a journal entry with its accounts, as the detail
// page of the vmedis journal page shows it.
type JournalEntryDetail struct {
	JournalEntry
	// DebitAccount and CreditAccount have no ID.
	DebitAccount  JournalAccount
	CreditAccount JournalAccount
	// Lines are the entry's debit and credit lines, one per account.
	Lines []JournalLine
}

// JournalLine is one account's side of a journal entry.
type JournalLine struct {
	Account JournalAccount
	// Debit and Credit are decimal strings, e.g. "150000.00".
	Debit  string
	Credit string
}

// GetJournalEntry gets the journal entry with vmedis ID id, with its
// accounts, from the call the page's detail view (jurnal-v2/view) makes.
func (c *Client) GetJournalEntry(ctx context.Context, id int) (JournalEntryDetail, error) {
	var res struct {
		journalResponse
		Data *struct {
			ID            number `json:"jrlid"`
			Date          string `json:"jrltanggal"`
			VoucherNo     string `json:"jrlno"`
			Description   string `json:"jrlketerangan"`
			Username      string `json:"username"`
			Amount        number `json:"jrlnominal"`
			Active        number `json:"jrlaktif"`
			DebitID       number `json:"akkodedebit"`
			CreditID      number `json:"akkodekredit"`
			DebitAccount  string `json:"aknamadebit"`
			CreditAccount string `json:"aknamakredit"`
			Details       []struct {
				AccountID number `json:"akid"`
				Account   string `json:"akkode"`
				Debit     string `json:"djdebit"`
				Credit    string `json:"djkredit"`
			} `json:"details"`
		} `json:"data"`
	}
	if err := c.callJournal(ctx, "jurnal/view", map[string]any{"jrlid": id}, &res, false); err != nil {
		return JournalEntryDetail{}, err
	}
	if !res.Success && res.Data == nil && strings.Contains(strings.ToLower(string(res.Message)), "tidak ditemukan") {
		return JournalEntryDetail{}, fmt.Errorf("get journal entry %d: %w", id, ErrJournalEntryNotFound)
	}
	if err := res.err(); err != nil {
		return JournalEntryDetail{}, fmt.Errorf("get journal entry %d: %w", id, err)
	}
	if res.Data == nil {
		return JournalEntryDetail{}, fmt.Errorf("get journal entry %d: %w", id, ErrJournalEntryNotFound)
	}

	d := res.Data
	detail := JournalEntryDetail{
		JournalEntry: JournalEntry{
			ID:          int(d.ID),
			VoucherNo:   strings.TrimSpace(d.VoucherNo),
			Time:        parseJournalTime(ctx, int(d.ID), d.Date),
			Description: d.Description,
			Amount:      float64(d.Amount),
			Username:    strings.TrimSpace(d.Username),
			Active:      journalActive(d.Active),
		},
		DebitAccount:  parseJournalAccount(int(d.DebitID), d.DebitAccount),
		CreditAccount: parseJournalAccount(int(d.CreditID), d.CreditAccount),
	}
	for _, line := range d.Details {
		detail.Lines = append(detail.Lines, JournalLine{
			Account: parseJournalAccount(int(line.AccountID), line.Account),
			Debit:   strings.TrimSpace(line.Debit),
			Credit:  strings.TrimSpace(line.Credit),
		})
	}

	return detail, nil
}

// parseJournalAccount parses an account as the detail view names it, e.g.
// "210006 / Utang Turfa".
func parseJournalAccount(id int, s string) JournalAccount {
	code, name, found := strings.Cut(strings.TrimSpace(s), " / ")
	if !found {
		return JournalAccount{ID: id, Name: strings.TrimSpace(s)}
	}
	return JournalAccount{ID: id, Code: strings.TrimSpace(code), Name: strings.TrimSpace(name)}
}

func parseJournalTime(ctx context.Context, id int, s string) time.Time {
	t, err := time.ParseInLocation(time.DateTime, strings.TrimSpace(s), time.Local)
	if err != nil {
		telemetry.Printf(ctx, "Journal entry %d has an unparseable date %q: %s", id, s, err)
	}
	return t
}

// DeleteJournalEntry deletes the journal entry with vmedis ID id.
func (c *Client) DeleteJournalEntry(ctx context.Context, id int) error {
	var res journalResponse
	if err := c.callJournal(ctx, "jurnal/delete", map[string]any{"jrlid": id}, &res, true); err != nil {
		return err
	}
	if err := res.err(); err != nil {
		return fmt.Errorf("delete journal entry %d: %w", id, err)
	}

	return nil
}

// formatJournalListDate formats a date the way jurnal/list takes it, e.g.
// "31 Oct 2026". The month is always the English abbreviation.
func formatJournalListDate(t time.Time) string {
	return t.Format("2 Jan 2006")
}

// journalActive reads an entry's jrlaktif. Besides 1, Vmedis marks some
// entries 3: it labels both "Aktif", and its active filter returns both.
func journalActive(status number) bool {
	return status == 1 || status == 3
}

// callJournal calls a jurnal/* endpoint, adding the parameters every one of
// them takes.
func (c *Client) callJournal(ctx context.Context, targetUrl string, payload map[string]any, responseTarget any, once bool) error {
	if c.userID == 0 {
		return fmt.Errorf("vmedis v2 user id must be configured to call %s", targetUrl)
	}

	params := make(map[string]any, len(payload)+3)
	for k, v := range payload {
		params[k] = v
	}
	params["mn_jenis"] = 1
	params["app_jenis"] = 1
	params["uid"] = c.userID

	if once {
		return c.callReportOnce(ctx, targetUrl, params, responseTarget)
	}
	return c.callReport(ctx, targetUrl, params, responseTarget)
}

// journalResponse is the envelope of the jurnal/* responses.
type journalResponse struct {
	Success bool `json:"success"`
	// Message is set on writes, e.g. "Data tersimpan", and on failures.
	Message json.RawMessage `json:"message"`
}

func (r journalResponse) err() error {
	if r.Success {
		return nil
	}

	var message string
	if err := json.Unmarshal(r.Message, &message); err != nil {
		message = string(r.Message)
	}
	if message == "" {
		message = "no message"
	}

	return fmt.Errorf("%w: %s", ErrJournalRejected, message)
}
