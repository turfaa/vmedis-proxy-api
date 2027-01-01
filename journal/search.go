package journal

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"github.com/turfaa/vmedis-proxy-api/pkg2/listquery"
	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
	vmedisv2 "github.com/turfaa/vmedis-proxy-api/vmedis/v2"
)

// MaxSearchDays is the longest period a search may cover, in days, both
// ends included.
const MaxSearchDays = 366

const (
	StatusActive   = "active"
	StatusInactive = "inactive"
	StatusAll      = "all"
)

var vmedisStatuses = map[string]vmedisv2.JournalStatus{
	"":             vmedisv2.JournalStatusActive,
	StatusActive:   vmedisv2.JournalStatusActive,
	StatusInactive: vmedisv2.JournalStatusInactive,
	StatusAll:      vmedisv2.JournalStatusAll,
}

// Search returns one page of the journal entries in vmedis that match req,
// newest first, read live from vmedis: the filters are vmedis' own, and the
// total comes from its count. Vmedis lists entries in the order they were
// recorded, oldest first, so the newest are read from the end of its list.
// An entry recorded between the count and the list can shift a page by one.
func (s *Service) Search(ctx context.Context, req SearchRequest) (res SearchResponse, err error) {
	ctx, span := telemetry.StartSpan(ctx, "journal.Service.Search")
	defer telemetry.EndSpan(span, &err)

	search, err := s.parseSearch(ctx, req)
	if err != nil {
		return SearchResponse{}, err
	}
	span.SetAttributes(telemetry.DateRange(search.From.Format(time.DateOnly), search.Until.Format(time.DateOnly))...)
	span.SetAttributes(attribute.Int("apotek.page", req.Page), attribute.Int("apotek.page_size", req.PageSize))

	res = SearchResponse{
		Entries:  []SearchEntry{},
		Page:     req.Page,
		PageSize: req.PageSize,
		From:     search.From.Format(time.DateOnly),
		Until:    search.Until.Format(time.DateOnly),
	}

	if err := s.wait(ctx); err != nil {
		return SearchResponse{}, err
	}
	res.Total, err = s.vmedis.CountJournalEntries(ctx, search)
	if err != nil {
		return SearchResponse{}, fmt.Errorf("%w: %s", ErrVmedis, err)
	}
	span.SetAttributes(attribute.Int("apotek.total", res.Total))

	// The page's entries, counted from the newest: [skip, skip+PageSize).
	// In vmedis' oldest-first list they are [Total-skip-PageSize, Total-skip).
	skip := (req.Page - 1) * req.PageSize
	end := res.Total - skip
	if end <= 0 {
		return res, nil
	}
	offset := max(0, end-req.PageSize)

	if err := s.wait(ctx); err != nil {
		return SearchResponse{}, err
	}
	entries, err := s.vmedis.ListJournalEntries(ctx, search, offset, end-offset)
	if err != nil {
		return SearchResponse{}, fmt.Errorf("%w: %s", ErrVmedis, err)
	}

	slices.Reverse(entries)
	for _, e := range entries {
		res.Entries = append(res.Entries, searchEntryOf(e))
	}

	return res, nil
}

// Get returns the journal entry with vmedis ID id, with its accounts, read
// live from vmedis.
func (s *Service) Get(ctx context.Context, id int) (res EntryDetail, err error) {
	ctx, span := telemetry.StartSpan(ctx, "journal.Service.Get", attribute.Int("vmedis.journal_id", id))
	defer telemetry.EndSpan(span, &err)

	if err := s.wait(ctx); err != nil {
		return EntryDetail{}, err
	}

	detail, err := s.vmedis.GetJournalEntry(ctx, id)
	if errors.Is(err, vmedisv2.ErrJournalEntryNotFound) {
		return EntryDetail{}, fmt.Errorf("jurnal %d %w", id, ErrNotFound)
	}
	if err != nil {
		return EntryDetail{}, fmt.Errorf("%w: %s", ErrVmedis, err)
	}

	res = EntryDetail{
		SearchEntry:   searchEntryOf(detail.JournalEntry),
		DebitAccount:  Account{Code: detail.DebitAccount.Code, Name: detail.DebitAccount.Name},
		CreditAccount: Account{Code: detail.CreditAccount.Code, Name: detail.CreditAccount.Name},
		Lines:         make([]Line, 0, len(detail.Lines)),
	}
	for _, l := range detail.Lines {
		res.Lines = append(res.Lines, Line{
			Account: Account{Code: l.Account.Code, Name: l.Account.Name},
			Debit:   l.Debit,
			Credit:  l.Credit,
		})
	}

	return res, nil
}

func (s *Service) parseSearch(ctx context.Context, req SearchRequest) (vmedisv2.JournalSearch, error) {
	from, until, err := parsePeriod(req.From, req.Until)
	if err != nil {
		return vmedisv2.JournalSearch{}, err
	}

	status, ok := vmedisStatuses[strings.ToLower(strings.TrimSpace(req.Status))]
	if !ok {
		return vmedisv2.JournalSearch{}, &ValidationError{Message: fmt.Sprintf("status %q tidak valid, harus %s, %s atau %s", req.Status, StatusActive, StatusInactive, StatusAll)}
	}

	search := vmedisv2.JournalSearch{
		From:        from,
		Until:       until,
		VoucherNo:   strings.TrimSpace(req.VoucherNo),
		Description: strings.TrimSpace(req.Query),
		Status:      status,
	}

	if username := strings.TrimSpace(req.Username); username != "" {
		search.UserID, err = s.journalUserID(ctx, username)
		if err != nil {
			return vmedisv2.JournalSearch{}, err
		}
	}

	return search, nil
}

// journalUserID returns the vmedis ID of the user named username, ignoring
// case: vmedis filters by the ID.
func (s *Service) journalUserID(ctx context.Context, username string) (int, error) {
	if err := s.wait(ctx); err != nil {
		return 0, err
	}

	users, err := s.vmedis.ListJournalUsers(ctx)
	if err != nil {
		return 0, fmt.Errorf("%w: %s", ErrVmedis, err)
	}

	for _, u := range users {
		if strings.EqualFold(u.Name, username) {
			return u.ID, nil
		}
	}

	return 0, &ValidationError{Message: fmt.Sprintf("petugas %q tidak ada di vmedis", username)}
}

// parsePeriod parses a period's first and last dates, at most MaxSearchDays
// apart.
func parsePeriod(fromStr, untilStr string) (from, until time.Time, err error) {
	from, err = parseSearchDate("from", fromStr)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	until, err = parseSearchDate("until", untilStr)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	if until.Before(from) {
		return time.Time{}, time.Time{}, &ValidationError{Message: "until tidak boleh sebelum from"}
	}
	if days := int(until.Sub(from).Hours()/24+0.5) + 1; days > MaxSearchDays {
		return time.Time{}, time.Time{}, &ValidationError{Message: fmt.Sprintf("periode paling lama %d hari, diminta %d hari", MaxSearchDays, days)}
	}
	return from, until, nil
}

func parseSearchDate(name, s string) (time.Time, error) {
	t, err := time.ParseInLocation(time.DateOnly, strings.TrimSpace(s), time.Local)
	if err != nil {
		return time.Time{}, &ValidationError{Message: fmt.Sprintf("%s %q tidak valid, harus YYYY-MM-DD", name, s)}
	}
	return t, nil
}

func searchEntryOf(e vmedisv2.JournalEntry) SearchEntry {
	status := StatusInactive
	if e.Active {
		status = StatusActive
	}

	return SearchEntry{
		Entry: Entry{
			VmedisID:    e.ID,
			VoucherNo:   e.VoucherNo,
			Time:        e.Time,
			Description: e.Description,
			Amount:      strconv.FormatFloat(e.Amount, 'f', -1, 64),
			Username:    e.Username,
		},
		Status: status,
	}
}

// parseSearchQuery reads a SearchRequest from the query parameters q,
// voucherNo, username, status, page and pageSize, and the period from and
// until (or date, for both).
func parseSearchQuery(get func(string) string, list listquery.Query) SearchRequest {
	from, until := get("from"), get("until")
	if date := get("date"); date != "" {
		if from == "" {
			from = date
		}
		if until == "" {
			until = date
		}
	}

	return SearchRequest{
		From:      from,
		Until:     until,
		Query:     list.Search,
		VoucherNo: get("voucherNo"),
		Username:  get("username"),
		Status:    get("status"),
		Page:      list.Page,
		PageSize:  list.PageSize,
	}
}
