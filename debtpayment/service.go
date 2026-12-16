// Package debtpayment makes OCBC BI-FAST upload files paying supplier debts
// (pembayaran hutang): it lists the unpaid supplier invoices live from
// vmedis, keeps each supplier's bank account, groups the chosen invoices into
// one transfer per supplier, and stores every file it makes so it can be
// downloaded again byte for byte.
package debtpayment

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/shopspring/decimal"
	bifast "github.com/turfaa/ocbc-bifast-generator"
	"gorm.io/datatypes"

	"github.com/turfaa/vmedis-proxy-api/database/models"
	vmedisv2 "github.com/turfaa/vmedis-proxy-api/vmedis/v2"
)

// DebtFetcher fetches the unpaid supplier invoices from vmedis.
type DebtFetcher interface {
	GetAllUnpaidDebts(ctx context.Context) ([]vmedisv2.Debt, error)
}

type Service struct {
	db     *Database
	config Config
	debts  DebtFetcher
	now    func() time.Time
}

func NewService(db *Database, config Config, debts DebtFetcher) *Service {
	return &Service{db: db, config: config, debts: debts, now: time.Now}
}

const (
	defaultPageSize = 20
	maxPageSize     = 100
)

// BankParticipants returns the banks a supplier can be paid to: OCBC's
// BI-FAST participants and OCBC itself, whose accounts are paid by Internal
// Fund Transfer.
func (s *Service) BankParticipants() []BankParticipant {
	var banks []BankParticipant
	for _, p := range bifast.Participants() {
		banks = append(banks, BankParticipant{BIC: p.BIC, Name: p.Name})
	}
	return banks
}

// fetchDebts gets the unpaid invoices from vmedis, by ID.
func (s *Service) fetchDebts(ctx context.Context) ([]vmedisv2.Debt, map[int]vmedisv2.Debt, error) {
	debts, err := s.debts.GetAllUnpaidDebts(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", ErrVmedis, err)
	}

	byID := make(map[int]vmedisv2.Debt, len(debts))
	for _, d := range debts {
		byID[d.ID] = d
	}

	return debts, byID, nil
}

// supplierInfo is what is known of suppliers beyond vmedis' debts.
type supplierInfo struct {
	suppliers map[int]models.Supplier
	accounts  map[int]models.SupplierBankAccount
	lastSaved map[int]models.DebtPaymentTransfer
}

func (s *Service) loadSupplierInfo(ctx context.Context, supplierIDs []int) (supplierInfo, error) {
	suppliers, err := s.db.GetSuppliers(ctx, supplierIDs)
	if err != nil {
		return supplierInfo{}, err
	}

	accounts, err := s.db.GetBankAccounts(ctx, supplierIDs)
	if err != nil {
		return supplierInfo{}, err
	}

	lastSaved, err := s.db.GetLastSavedAccountTransfers(ctx, supplierIDs)
	if err != nil {
		return supplierInfo{}, err
	}

	return supplierInfo{suppliers: suppliers, accounts: accounts, lastSaved: lastSaved}, nil
}

func (i supplierInfo) bankAccount(supplierID int) *BankAccount {
	account, ok := i.accounts[supplierID]
	if !ok {
		return nil
	}

	return bankAccountOf(snapshotOf(account))
}

func (i supplierInfo) hint(supplierID int) string {
	return strings.TrimSpace(i.suppliers[supplierID].BankAccountNumber)
}

// accountChanged reports whether the saved account differs from the saved
// account the supplier was last paid to. A supplier never paid has no change.
func (i supplierInfo) accountChanged(supplierID int) bool {
	account, ok := i.accounts[supplierID]
	if !ok {
		return false
	}

	last, ok := i.lastSaved[supplierID]
	if !ok {
		return false
	}

	return last.BankBIC != account.BankBIC || last.AccountNumber != account.AccountNumber || last.AccountName != account.AccountName
}

// ListDebts returns every unpaid supplier invoice, fetched from vmedis now,
// with the files that already paid each and what is known of the suppliers.
func (s *Service) ListDebts(ctx context.Context) (DebtsResponse, error) {
	fetchedAt := s.now()

	debts, _, err := s.fetchDebts(ctx)
	if err != nil {
		return DebtsResponse{}, err
	}

	slices.SortStableFunc(debts, compareDebts)

	ids := make([]int, len(debts))
	for i, d := range debts {
		ids[i] = d.ID
	}

	earlier, err := s.db.GetEarlierFiles(ctx, ids)
	if err != nil {
		return DebtsResponse{}, err
	}

	supplierIDs, supplierNames := suppliersOf(debts)
	info, err := s.loadSupplierInfo(ctx, supplierIDs)
	if err != nil {
		return DebtsResponse{}, err
	}

	res := DebtsResponse{
		FetchedAt:    fetchedAt,
		Debts:        make([]Debt, len(debts)),
		Suppliers:    make([]DebtSupplier, len(supplierIDs)),
		RemarkMaxLen: s.config.RemarkMaxLen,
		Configured:   s.config.BankTransfer.Configured(),
	}
	if res.Configured {
		res.DebitAccountNo = s.config.BankTransfer.DebitAccountNo
	}

	for i, d := range debts {
		res.Debts[i] = debtOf(d, earlier[d.ID])
	}

	for i, id := range supplierIDs {
		res.Suppliers[i] = DebtSupplier{
			VmedisID:                    id,
			Name:                        supplierNames[id],
			BankAccount:                 info.bankAccount(id),
			VmedisAccountHint:           info.hint(id),
			AccountChangedSinceLastFile: info.accountChanged(id),
		}
	}

	slices.SortFunc(res.Suppliers, func(a, b DebtSupplier) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.VmedisID, b.VmedisID))
	})

	return res, nil
}

// Preview returns the default transfers paying the invoices: one per
// supplier, ordered by supplier name.
func (s *Service) Preview(ctx context.Context, req PreviewRequest) (PreviewResponse, error) {
	if len(req.InvoiceIDs) == 0 {
		return PreviewResponse{}, &BadRequestError{Message: "pilih minimal satu faktur"}
	}

	fetchedAt := s.now()
	_, byID, err := s.fetchDebts(ctx)
	if err != nil {
		return PreviewResponse{}, err
	}

	var (
		chosen  []vmedisv2.Debt
		changed []ChangedInvoice
		seen    = make(map[int]bool, len(req.InvoiceIDs))
	)
	for _, id := range req.InvoiceIDs {
		if seen[id] {
			continue
		}
		seen[id] = true

		debt, ok := byID[id]
		if !ok {
			changed = append(changed, ChangedInvoice{VmedisID: id, Reason: ChangeGone})
			continue
		}
		chosen = append(chosen, debt)
	}

	if len(changed) > 0 {
		return PreviewResponse{}, &ConflictError{ChangedInvoices: changed}
	}

	earlier, err := s.db.GetEarlierFiles(ctx, req.InvoiceIDs)
	if err != nil {
		return PreviewResponse{}, err
	}

	supplierIDs, supplierNames := suppliersOf(chosen)
	info, err := s.loadSupplierInfo(ctx, supplierIDs)
	if err != nil {
		return PreviewResponse{}, err
	}

	groups := groupBySupplier(chosen)

	res := PreviewResponse{FetchedAt: fetchedAt, RemarkMaxLen: s.config.RemarkMaxLen}
	for _, id := range supplierIDs {
		invoices := groups[id]
		outstanding := sumOutstanding(invoices)

		transfer := PreviewTransfer{
			Supplier:                    SupplierRef{VmedisID: id, Name: supplierNames[id]},
			Invoices:                    make([]Debt, len(invoices)),
			OutstandingTotal:            outstanding,
			Amount:                      defaultAmount(outstanding),
			DefaultRemark:               defaultRemark(invoices, s.config.RemarkMaxLen),
			BankAccount:                 info.bankAccount(id),
			VmedisAccountHint:           info.hint(id),
			AccountChangedSinceLastFile: info.accountChanged(id),
		}
		for i, d := range invoices {
			transfer.Invoices[i] = debtOf(d, earlier[d.ID])
		}

		res.Transfers = append(res.Transfers, transfer)
	}

	slices.SortStableFunc(res.Transfers, func(a, b PreviewTransfer) int {
		return cmp.Compare(a.Supplier.Name, b.Supplier.Name)
	})

	return res, nil
}

// line is a validated transfer, ready to be numbered and written.
type line struct {
	transfer models.DebtPaymentTransfer
	bifast   bifast.Transfer
}

// CreateFile checks the request against vmedis as it is now, then stores and
// returns the upload file. A request ID that already made a file returns that
// file.
func (s *Service) CreateFile(ctx context.Context, req CreateFileRequest, email string) (FileContent, error) {
	req.RequestID = strings.TrimSpace(req.RequestID)
	if req.RequestID == "" || len(req.RequestID) > 100 {
		return FileContent{}, &BadRequestError{Message: "requestId wajib diisi, maksimal 100 karakter"}
	}

	if existing, err := s.replay(ctx, req.RequestID); err == nil || !errors.Is(err, ErrNotFound) {
		return existing, err
	}

	if !s.config.BankTransfer.Configured() {
		return FileContent{}, ErrNotConfigured
	}

	if len(req.Transfers) == 0 {
		return FileContent{}, &BadRequestError{Message: "minimal satu transfer"}
	}

	now := s.now().In(bifast.Jakarta)
	valueDate, valueDateProblem := s.parseValueDate(req.ValueDate, now)

	_, byID, err := s.fetchDebts(ctx)
	if err != nil {
		return FileContent{}, err
	}

	if changed := checkInvoices(req.Transfers, byID); len(changed) > 0 {
		return FileContent{}, &ConflictError{ChangedInvoices: changed}
	}

	var supplierIDs []int
	for _, t := range req.Transfers {
		if t.SupplierVmedisID != nil && !slices.Contains(supplierIDs, *t.SupplierVmedisID) {
			supplierIDs = append(supplierIDs, *t.SupplierVmedisID)
		}
	}

	info, err := s.loadSupplierInfo(ctx, supplierIDs)
	if err != nil {
		return FileContent{}, err
	}

	var payeeIDs []uint
	for _, t := range req.Transfers {
		if t.PayeeID != nil && !slices.Contains(payeeIDs, *t.PayeeID) {
			payeeIDs = append(payeeIDs, *t.PayeeID)
		}
	}

	payees, err := s.db.GetPayees(ctx, payeeIDs)
	if err != nil {
		return FileContent{}, err
	}

	var problems []Problem
	if valueDateProblem != nil {
		problems = append(problems, *valueDateProblem)
	}

	paidBy := make(map[int]int)
	for i, t := range req.Transfers {
		for _, inv := range t.Invoices {
			if first, ok := paidBy[inv.VmedisID]; ok && first != i {
				problems = append(problems, Problem{Index: i, Field: "invoices", Message: fmt.Sprintf("faktur %d juga dibayar oleh transfer %d", inv.VmedisID, first+1)})
			}
			paidBy[inv.VmedisID] = i
		}
	}

	lines := make([]line, 0, len(req.Transfers))
	var saves []accountSave
	for i, t := range req.Transfers {
		l, save, transferProblems := s.validateTransfer(i, t, byID, info, payees)
		problems = append(problems, transferProblems...)
		lines = append(lines, l)
		if save != nil {
			saves = append(saves, *save)
		}
	}

	if len(problems) > 0 {
		return FileContent{}, &ValidationError{Problems: problems}
	}

	file := models.DebtPaymentFile{
		CreatedAt:      now,
		Year:           now.Year(),
		Month:          int(now.Month()),
		ValueDate:      valueDate.Format(time.DateOnly),
		TransferCount:  len(lines),
		CreatedByEmail: email,
		RequestID:      req.RequestID,
		Total:          decimal.Zero,
	}
	for _, l := range lines {
		file.InvoiceCount += len(l.transfer.Invoices)
		file.Total = file.Total.Add(l.transfer.Amount)
	}

	err = s.db.CreateFile(ctx, &file, saves, func(file *models.DebtPaymentFile) error {
		file.Filename = filename(now, file.Sequence)
		file.Transfers = make([]models.DebtPaymentTransfer, len(lines))

		transfers := make([]bifast.Transfer, len(lines))
		for i, l := range lines {
			ref := customerRef(now, file.Sequence, i+1)

			l.transfer.Position = i + 1
			l.transfer.CustomerRef = ref
			l.bifast.CustomerRef = ref

			file.Transfers[i] = l.transfer
			transfers[i] = l.bifast
		}

		content, err := bifast.File(s.config.BankTransfer, valueDate, transfers)
		if err != nil {
			return &ValidationError{Problems: []Problem{{Index: -1, Field: "file", Message: err.Error()}}}
		}

		sum := sha256.Sum256(content)
		file.Content = content
		file.SHA256 = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		// A concurrent request with the same ID may have won.
		if existing, replayErr := s.replay(ctx, req.RequestID); replayErr == nil {
			return existing, nil
		}
		return FileContent{}, err
	}

	slog.InfoContext(ctx, "debt payment file created",
		"file_id", file.ID, "filename", file.Filename, "transfers", file.TransferCount,
		"invoices", file.InvoiceCount, "total", file.Total.String(), "email", email,
		"saved_bank_accounts", len(saves),
	)

	return FileContent{ID: file.ID, Filename: file.Filename, Content: file.Content}, nil
}

// replay returns the file made by the request ID, or ErrNotFound.
func (s *Service) replay(ctx context.Context, requestID string) (FileContent, error) {
	file, err := s.db.GetFileByRequestID(ctx, requestID)
	if err != nil {
		return FileContent{}, err
	}

	if err := checkHash(file); err != nil {
		return FileContent{}, err
	}

	return FileContent{ID: file.ID, Filename: file.Filename, Content: file.Content, Replayed: true}, nil
}

func (s *Service) parseValueDate(value string, now time.Time) (time.Time, *Problem) {
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, bifast.Jakarta)
	if strings.TrimSpace(value) == "" {
		return today, nil
	}

	date, err := time.ParseInLocation(time.DateOnly, strings.TrimSpace(value), bifast.Jakarta)
	if err != nil {
		return today, &Problem{Index: -1, Field: "valueDate", Message: "tanggal transfer tidak valid, gunakan format YYYY-MM-DD"}
	}

	if date.Before(today) {
		return today, &Problem{Index: -1, Field: "valueDate", Message: "tanggal transfer tidak boleh sebelum hari ini"}
	}

	if date.After(today.AddDate(0, 0, maxValueDateDays)) {
		return today, &Problem{Index: -1, Field: "valueDate", Message: fmt.Sprintf("tanggal transfer paling lambat %d hari dari hari ini", maxValueDateDays)}
	}

	return date, nil
}

// maxValueDateDays is how far ahead a transfer can be dated, to catch typos.
const maxValueDateDays = 60

// checkInvoices compares the invoices of the request with vmedis now.
func checkInvoices(transfers []TransferInput, byID map[int]vmedisv2.Debt) []ChangedInvoice {
	var changed []ChangedInvoice
	for _, t := range transfers {
		for _, inv := range t.Invoices {
			debt, ok := byID[inv.VmedisID]
			if !ok {
				expected := inv.Outstanding
				changed = append(changed, ChangedInvoice{VmedisID: inv.VmedisID, Reason: ChangeGone, Expected: &expected})
				continue
			}

			if t.SupplierVmedisID != nil && debt.SupplierID != *t.SupplierVmedisID {
				changed = append(changed, ChangedInvoice{VmedisID: debt.ID, InvoiceNumber: debt.InvoiceNumber, Reason: ChangeSupplierChanged})
				continue
			}

			if !debt.Outstanding.Equal(inv.Outstanding) {
				expected, current := inv.Outstanding, debt.Outstanding
				changed = append(changed, ChangedInvoice{
					VmedisID:      debt.ID,
					InvoiceNumber: debt.InvoiceNumber,
					Reason:        ChangeOutstandingChanged,
					Expected:      &expected,
					Current:       &current,
				})
			}
		}
	}

	return changed
}

// validateTransfer checks one transfer and builds its line, and the account
// to save with the file, if any. The line is only usable when there are no
// problems.
func (s *Service) validateTransfer(index int, t TransferInput, byID map[int]vmedisv2.Debt, info supplierInfo, payees map[uint]models.DebtPaymentPayee) (line, *accountSave, []Problem) {
	var problems []Problem
	problem := func(field, message string) {
		problems = append(problems, Problem{Index: index, Field: field, Message: message})
	}

	var (
		l    line
		save *accountSave
		tr   = &l.transfer
	)

	// The invoices, in invoice date order, as vmedis has them now.
	seen := make(map[int]bool, len(t.Invoices))
	var invoices []vmedisv2.Debt
	for _, inv := range t.Invoices {
		if seen[inv.VmedisID] {
			problem("invoices", fmt.Sprintf("faktur %d dipilih dua kali", inv.VmedisID))
			continue
		}
		seen[inv.VmedisID] = true
		invoices = append(invoices, byID[inv.VmedisID])
	}
	slices.SortStableFunc(invoices, compareDebts)

	switch {
	case t.Manual && len(t.Invoices) > 0:
		problem("invoices", "transfer manual tidak membayar faktur Vmedis")
	case !t.Manual && len(t.Invoices) == 0:
		problem("invoices", "pilih minimal satu faktur")
	case !t.Manual && t.SupplierVmedisID == nil:
		problem("supplierVmedisId", "supplier wajib diisi")
	case t.PayeeID != nil && (!t.Manual || t.SupplierVmedisID != nil):
		problem("payeeId", "penerima tersimpan hanya untuk transfer manual tanpa supplier")
	}

	tr.Manual = t.Manual
	tr.SupplierVmedisID = t.SupplierVmedisID
	tr.OutstandingTotal = sumOutstanding(invoices)

	// The saved payee, if any.
	var (
		payee      models.DebtPaymentPayee
		savedPayee = t.PayeeID != nil && t.SupplierVmedisID == nil
	)
	if savedPayee {
		var ok bool
		if payee, ok = payees[*t.PayeeID]; !ok {
			problem("payeeId", fmt.Sprintf("penerima tersimpan %d tidak ditemukan", *t.PayeeID))
		}
		tr.PayeeID = t.PayeeID
	}

	// The payee.
	switch {
	case savedPayee:
		tr.PayeeName = payee.Name

	case t.SupplierVmedisID != nil:
		name := supplierName(*t.SupplierVmedisID, invoices, info)
		if name == "" {
			problem("supplierVmedisId", fmt.Sprintf("supplier %d tidak dikenal", *t.SupplierVmedisID))
		}
		tr.PayeeName = name
	default:
		tr.PayeeName = strings.TrimSpace(t.PayeeName)
		if tr.PayeeName == "" {
			problem("payeeName", "nama penerima wajib diisi")
		} else if len(tr.PayeeName) > 100 {
			problem("payeeName", "nama penerima maksimal 100 karakter")
		}
	}

	// The account.
	var account models.BankAccountSnapshot
	switch {
	case t.BankAccount != nil:
		var accountProblems []Problem
		account, accountProblems = validateBankAccount(index, *t.BankAccount)
		problems = append(problems, accountProblems...)

		switch {
		case t.SupplierVmedisID == nil:
			tr.AccountSource = models.DebtPaymentAccountManual
			if savedPayee {
				tr.AccountSource = models.DebtPaymentAccountOneTime
			}
			if t.SaveBankAccount {
				problem("saveBankAccount", "rekening hanya bisa disimpan untuk supplier")
			}
		case t.SaveBankAccount:
			tr.AccountSource = models.DebtPaymentAccountSaved
			save = &accountSave{supplierID: *t.SupplierVmedisID, account: account}
		default:
			tr.AccountSource = models.DebtPaymentAccountOneTime
		}

	case t.SupplierVmedisID != nil:
		saved, ok := info.accounts[*t.SupplierVmedisID]
		if !ok {
			problem("bankAccount", "rekening supplier ini belum pernah diisi")
		}
		account = snapshotOf(saved)
		tr.AccountSource = models.DebtPaymentAccountSaved

	case savedPayee:
		account = payeeSnapshotOf(payee)
		tr.AccountSource = models.DebtPaymentAccountSaved

	default:
		problem("bankAccount", "rekening penerima wajib diisi")
	}

	tr.BankBIC = account.BankBIC
	tr.BankName, _ = bifast.BankName(account.BankBIC)
	tr.AccountNumber = account.AccountNumber
	tr.AccountName = account.AccountName

	// The amount.
	tr.Amount = t.Amount
	switch {
	case !t.Amount.IsPositive():
		problem("amount", "nominal harus lebih dari 0")
	case !t.Amount.Equal(t.Amount.Truncate(0)):
		problem("amount", "nominal harus rupiah bulat, tanpa sen")
	case !bifast.IsInHouse(account.BankBIC) && t.Amount.GreaterThan(bifast.MaxAmount):
		problem("amount", "nominal melebihi batas BI-FAST Rp 250.000.000; bayar manual di OCBC")
	}
	tr.AmountEdited = !t.Manual && !t.Amount.Equal(defaultAmount(tr.OutstandingTotal))

	// The remark.
	tr.Remark = strings.TrimSpace(bifast.SanitizeText(t.Remark))
	switch {
	case tr.Remark == "":
		problem("remark", "keterangan wajib diisi (huruf, angka, spasi, atau , . / - ')")
	case len(tr.Remark) > s.config.RemarkMaxLen:
		problem("remark", fmt.Sprintf("keterangan maksimal %d karakter", s.config.RemarkMaxLen))
	}
	tr.RemarkEdited = !t.Manual && tr.Remark != defaultRemark(invoices, s.config.RemarkMaxLen)

	for _, d := range invoices {
		inv := models.DebtPaymentTransferInvoice{
			VmedisDebtID:  d.ID,
			InvoiceNumber: d.InvoiceNumber,
			InvoiceDate:   d.InvoiceDate,
			DebtTotal:     d.Total,
			Outstanding:   d.Outstanding,
		}
		tr.Invoices = append(tr.Invoices, inv)
	}

	l.bifast = bifast.Transfer{
		BankBIC:       tr.BankBIC,
		AccountNumber: tr.AccountNumber,
		AccountName:   tr.AccountName,
		Amount:        tr.Amount,
		Remarks:       tr.Remark,
	}

	return l, save, problems
}

func supplierName(supplierID int, invoices []vmedisv2.Debt, info supplierInfo) string {
	for _, d := range invoices {
		if d.SupplierID == supplierID && d.SupplierName != "" {
			return d.SupplierName
		}
	}

	return strings.TrimSpace(info.suppliers[supplierID].Name)
}

var (
	accountNumberRe = regexp.MustCompile(`^[0-9]{1,19}$`)
	accountNameRe   = regexp.MustCompile(`^[A-Z0-9 .,/\-']+$`)
)

// validateBankAccount checks a typed account and returns it normalised.
func validateBankAccount(index int, in BankAccountInput) (models.BankAccountSnapshot, []Problem) {
	var problems []Problem
	problem := func(field, message string) {
		problems = append(problems, Problem{Index: index, Field: field, Message: message})
	}

	account := models.BankAccountSnapshot{
		BankBIC:       strings.ToUpper(strings.TrimSpace(in.BankBIC)),
		AccountNumber: strings.TrimSpace(in.AccountNumber),
		AccountName:   strings.Join(strings.Fields(strings.ToUpper(in.AccountName)), " "),
	}

	switch _, ok := bifast.BankName(account.BankBIC); {
	case account.BankBIC == "":
		problem("bankAccount.bankBIC", "bank wajib dipilih")
	case !ok:
		problem("bankAccount.bankBIC", "bank tidak ada di daftar peserta BI-FAST OCBC")
	}

	if !accountNumberRe.MatchString(account.AccountNumber) {
		problem("bankAccount.accountNumber", "nomor rekening harus 1-19 angka")
	}

	switch {
	case account.AccountName == "":
		problem("bankAccount.accountName", "nama pemilik rekening wajib diisi")
	case len(account.AccountName) > 100:
		problem("bankAccount.accountName", "nama pemilik rekening maksimal 100 karakter")
	case !accountNameRe.MatchString(account.AccountName):
		problem("bankAccount.accountName", "nama pemilik rekening hanya boleh huruf, angka, spasi, dan , . / - '")
	}

	return account, problems
}

// GetBankAccount returns a supplier's saved account and its change log.
func (s *Service) GetBankAccount(ctx context.Context, supplierID int) (SupplierBankAccountResponse, error) {
	info, err := s.loadSupplierInfo(ctx, []int{supplierID})
	if err != nil {
		return SupplierBankAccountResponse{}, err
	}

	changes, err := s.db.GetBankAccountChanges(ctx, supplierID)
	if err != nil {
		return SupplierBankAccountResponse{}, err
	}

	res := SupplierBankAccountResponse{
		Supplier:          SupplierRef{VmedisID: supplierID, Name: strings.TrimSpace(info.suppliers[supplierID].Name)},
		BankAccount:       info.bankAccount(supplierID),
		VmedisAccountHint: info.hint(supplierID),
		Changes:           make([]BankAccountChange, len(changes)),
	}

	for i, c := range changes {
		res.Changes[i] = BankAccountChange{
			ChangedAt:      c.CreatedAt,
			ChangedByEmail: c.ChangedByEmail,
			New:            *bankAccountOf(c.New.Data()),
			FileID:         c.DebtPaymentFileID,
		}
		if old := c.Old.Data(); old != nil {
			res.Changes[i].Old = bankAccountOf(*old)
		}
	}

	return res, nil
}

// ListBankAccounts returns every supplier's saved account, by supplier ID.
func (s *Service) ListBankAccounts(ctx context.Context) ([]SavedBankAccount, error) {
	rows, err := s.db.ListBankAccounts(ctx)
	if err != nil {
		return nil, err
	}

	accounts := make([]SavedBankAccount, len(rows))
	for i, a := range rows {
		accounts[i] = SavedBankAccount{
			SupplierVmedisID: a.SupplierVmedisID,
			BankAccount:      *bankAccountOf(snapshotOf(a)),
			UpdatedByEmail:   a.UpdatedByEmail,
			UpdatedAt:        a.UpdatedAt,
		}
	}

	return accounts, nil
}

// PutBankAccount saves a supplier's account permanently, outside of a file.
func (s *Service) PutBankAccount(ctx context.Context, supplierID int, in BankAccountInput, email string) (SupplierBankAccountResponse, error) {
	account, problems := validateBankAccount(-1, in)
	if len(problems) > 0 {
		return SupplierBankAccountResponse{}, &ValidationError{Problems: problems}
	}

	if err := s.db.SaveBankAccount(ctx, supplierID, account, email); err != nil {
		return SupplierBankAccountResponse{}, err
	}

	slog.InfoContext(ctx, "supplier bank account saved", "supplier_vmedis_id", supplierID, "email", email)

	return s.GetBankAccount(ctx, supplierID)
}

// ListPayees returns the saved payees, ordered by name.
func (s *Service) ListPayees(ctx context.Context) ([]Payee, error) {
	rows, err := s.db.ListPayees(ctx)
	if err != nil {
		return nil, err
	}

	payees := make([]Payee, len(rows))
	for i, p := range rows {
		payees[i] = payeeOf(p)
	}

	return payees, nil
}

// CreatePayee saves a new payee.
func (s *Service) CreatePayee(ctx context.Context, in PayeeInput, email string) (Payee, error) {
	return s.savePayee(ctx, 0, in, email)
}

// UpdatePayee changes a saved payee's name or account.
func (s *Service) UpdatePayee(ctx context.Context, id uint, in PayeeInput, email string) (Payee, error) {
	return s.savePayee(ctx, id, in, email)
}

func (s *Service) savePayee(ctx context.Context, id uint, in PayeeInput, email string) (Payee, error) {
	name := strings.Join(strings.Fields(in.Name), " ")
	account, problems := validateBankAccount(-1, in.BankAccount)
	switch {
	case name == "":
		problems = append(problems, Problem{Index: -1, Field: "name", Message: "nama penerima wajib diisi"})
	case len(name) > 100:
		problems = append(problems, Problem{Index: -1, Field: "name", Message: "nama penerima maksimal 100 karakter"})
	}
	if len(problems) > 0 {
		return Payee{}, &ValidationError{Problems: problems}
	}

	payee := models.DebtPaymentPayee{
		ID:             id,
		Name:           name,
		NameKey:        strings.ToLower(name),
		BankBIC:        account.BankBIC,
		AccountNumber:  account.AccountNumber,
		AccountName:    account.AccountName,
		CreatedByEmail: email,
		UpdatedByEmail: email,
	}

	if err := s.db.SavePayee(ctx, &payee); err != nil {
		if errors.Is(err, errPayeeNameTaken) {
			return Payee{}, &ValidationError{Problems: []Problem{{
				Index:   -1,
				Field:   "name",
				Message: fmt.Sprintf("penerima bernama %q sudah tersimpan; pilih dari penerima tersimpan", name),
			}}}
		}
		return Payee{}, err
	}

	slog.InfoContext(ctx, "debt payment payee saved", "payee_id", payee.ID, "created", id == 0, "email", email)

	return payeeOf(payee), nil
}

// DeletePayee removes a saved payee. Files already made keep what they were
// made with, and the payee's change log stays.
func (s *Service) DeletePayee(ctx context.Context, id uint, email string) error {
	if _, err := s.db.DeletePayee(ctx, id, email); err != nil {
		return err
	}

	slog.InfoContext(ctx, "debt payment payee deleted", "payee_id", id, "email", email)
	return nil
}

// GetPayeeChanges returns the logged changes of a payee, deleted or not,
// newest first. A payee never saved returns ErrPayeeNotFound.
func (s *Service) GetPayeeChanges(ctx context.Context, id uint) ([]PayeeChange, error) {
	rows, err := s.db.GetPayeeChanges(ctx, id)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("payee %d: %w", id, ErrPayeeNotFound)
	}

	changes := make([]PayeeChange, len(rows))
	for i, c := range rows {
		changes[i] = PayeeChange{
			ChangedAt:      c.CreatedAt,
			ChangedByEmail: c.ChangedByEmail,
			Old:            payeeStateOf(c.Old.Data()),
			New:            payeeStateOf(c.New.Data()),
		}
	}

	return changes, nil
}

func payeeStateOf(p *models.PayeeSnapshot) *PayeeState {
	if p == nil {
		return nil
	}

	account := bankAccountOf(models.BankAccountSnapshot{BankBIC: p.BankBIC, AccountNumber: p.AccountNumber, AccountName: p.AccountName})
	return &PayeeState{Name: p.Name, BankAccount: *account}
}

// ListFiles returns a page of the files.
func (s *Service) ListFiles(ctx context.Context, filter ListFilter) (ListResponse, error) {
	if filter.Page < 1 {
		filter.Page = 1
	}
	if filter.PageSize < 1 {
		filter.PageSize = defaultPageSize
	}
	filter.PageSize = min(filter.PageSize, maxPageSize)

	files, payees, total, err := s.db.ListFiles(ctx, filter)
	if err != nil {
		return ListResponse{}, err
	}

	res := ListResponse{Files: make([]FileSummary, len(files)), Total: total, Page: filter.Page, PageSize: filter.PageSize}
	for i, f := range files {
		res.Files[i] = summaryOf(f, payees[f.ID])
	}

	return res, nil
}

// ListCreators returns the e-mails that have made files.
func (s *Service) ListCreators(ctx context.Context) ([]string, error) {
	return s.db.ListCreators(ctx)
}

// GetFile returns a file with its transfers.
func (s *Service) GetFile(ctx context.Context, id uint) (FileDetail, error) {
	file, err := s.db.GetFile(ctx, id, false)
	if err != nil {
		return FileDetail{}, err
	}

	var payees []string
	for _, t := range file.Transfers {
		payees = append(payees, t.PayeeName)
	}

	res := FileDetail{FileSummary: summaryOf(file, payees), SHA256: file.SHA256, Transfers: make([]FileTransfer, len(file.Transfers))}
	for i, t := range file.Transfers {
		ft := FileTransfer{
			Position:    t.Position,
			CustomerRef: t.CustomerRef,
			PayeeID:     t.PayeeID,
			Manual:      t.Manual,
			PayeeName:   t.PayeeName,
			BankAccount: BankAccount{
				BankBIC:       t.BankBIC,
				BankName:      t.BankName,
				AccountNumber: t.AccountNumber,
				AccountName:   t.AccountName,
			},
			AccountSource:    t.AccountSource,
			Amount:           t.Amount,
			OutstandingTotal: t.OutstandingTotal,
			Remark:           t.Remark,
			AmountEdited:     t.AmountEdited,
			RemarkEdited:     t.RemarkEdited,
			Invoices:         make([]FileInvoice, len(t.Invoices)),
		}
		if t.SupplierVmedisID != nil {
			ft.Supplier = &SupplierRef{VmedisID: *t.SupplierVmedisID, Name: t.PayeeName}
		}
		for j, inv := range t.Invoices {
			ft.Invoices[j] = FileInvoice{
				VmedisID:      inv.VmedisDebtID,
				InvoiceNumber: inv.InvoiceNumber,
				InvoiceDate:   inv.InvoiceDate,
				DebtTotal:     inv.DebtTotal,
				Outstanding:   inv.Outstanding,
			}
		}
		res.Transfers[i] = ft
	}

	return res, nil
}

// DownloadFile returns the stored bytes of a file, after checking them
// against their hash.
func (s *Service) DownloadFile(ctx context.Context, id uint, email string) (FileContent, error) {
	file, err := s.db.GetFile(ctx, id, true)
	if err != nil {
		return FileContent{}, err
	}

	if err := checkHash(file); err != nil {
		return FileContent{}, err
	}

	slog.InfoContext(ctx, "debt payment file downloaded", "file_id", file.ID, "filename", file.Filename, "email", email)

	return FileContent{ID: file.ID, Filename: file.Filename, Content: file.Content}, nil
}

func checkHash(file models.DebtPaymentFile) error {
	sum := sha256.Sum256(file.Content)
	if hex.EncodeToString(sum[:]) != file.SHA256 {
		return fmt.Errorf("file %d: %w", file.ID, ErrCorrupt)
	}
	return nil
}

func summaryOf(f models.DebtPaymentFile, payees []string) FileSummary {
	if payees == nil {
		payees = []string{}
	}

	return FileSummary{
		ID:             f.ID,
		Filename:       f.Filename,
		CreatedAt:      f.CreatedAt,
		CreatedByEmail: f.CreatedByEmail,
		ValueDate:      f.ValueDate,
		TransferCount:  f.TransferCount,
		InvoiceCount:   f.InvoiceCount,
		Total:          f.Total,
		Payees:         payees,
	}
}

// customerRef returns the ref of the n-th line of a month's seq-th file, e.g.
// "HT2612-3-1": at most 17 characters, and never the same twice.
func customerRef(created time.Time, sequence, n int) string {
	return fmt.Sprintf("HT%02d%02d-%d-%d", created.Year()%100, int(created.Month()), sequence, n)
}

// filename returns the name of a month's seq-th file, made on created, e.g.
// "OCBC_BIFAST_HUTANG_20261210_003.txt".
func filename(created time.Time, sequence int) string {
	return fmt.Sprintf("OCBC_BIFAST_HUTANG_%s_%03d.txt", created.Format("20060102"), sequence)
}

// defaultAmount is the outstanding total rounded up to a whole rupiah, so the
// invoices are paid off.
func defaultAmount(outstanding decimal.Decimal) decimal.Decimal {
	return outstanding.Ceil()
}

// defaultRemark is the invoice numbers, in invoice date order, when they fit,
// else "PEMBAYARAN <n> FAKTUR", as written to the file.
func defaultRemark(invoices []vmedisv2.Debt, maxLen int) string {
	numbers := make([]string, 0, len(invoices))
	for _, d := range invoices {
		numbers = append(numbers, d.InvoiceNumber)
	}

	if remark := strings.TrimSpace(bifast.SanitizeText(strings.Join(numbers, ", "))); remark != "" && len(remark) <= maxLen {
		return remark
	}

	return bifast.SanitizeText(fmt.Sprintf("Pembayaran %d faktur", len(invoices)))
}

func sumOutstanding(debts []vmedisv2.Debt) decimal.Decimal {
	total := decimal.Zero
	for _, d := range debts {
		total = total.Add(d.Outstanding)
	}
	return total
}

// compareDebts orders debts by invoice date, then number, then ID.
func compareDebts(a, b vmedisv2.Debt) int {
	return cmp.Or(a.InvoiceDate.Compare(b.InvoiceDate), cmp.Compare(a.InvoiceNumber, b.InvoiceNumber), cmp.Compare(a.ID, b.ID))
}

// suppliersOf returns the debts' suppliers in order of first appearance, and
// their names.
func suppliersOf(debts []vmedisv2.Debt) ([]int, map[int]string) {
	var ids []int
	names := make(map[int]string)
	for _, d := range debts {
		if _, ok := names[d.SupplierID]; !ok {
			ids = append(ids, d.SupplierID)
			names[d.SupplierID] = d.SupplierName
		}
	}
	return ids, names
}

// groupBySupplier returns each supplier's debts in invoice date order.
func groupBySupplier(debts []vmedisv2.Debt) map[int][]vmedisv2.Debt {
	groups := make(map[int][]vmedisv2.Debt)
	for _, d := range debts {
		groups[d.SupplierID] = append(groups[d.SupplierID], d)
	}
	for _, g := range groups {
		slices.SortStableFunc(g, compareDebts)
	}
	return groups
}

func debtOf(d vmedisv2.Debt, earlier []EarlierFile) Debt {
	if earlier == nil {
		earlier = []EarlierFile{}
	}

	return Debt{
		VmedisID:       d.ID,
		InvoiceNumber:  d.InvoiceNumber,
		PONumber:       d.PONumber,
		InvoiceDate:    d.InvoiceDate,
		Supplier:       SupplierRef{VmedisID: d.SupplierID, Name: d.SupplierName},
		DebtTotal:      d.Total,
		PaidTotal:      d.Paid,
		ReturnTotal:    d.Returned,
		Outstanding:    d.Outstanding,
		InEarlierFiles: earlier,
	}
}

func snapshotOf(a models.SupplierBankAccount) models.BankAccountSnapshot {
	return models.BankAccountSnapshot{BankBIC: a.BankBIC, AccountNumber: a.AccountNumber, AccountName: a.AccountName}
}

func payeeSnapshotOf(p models.DebtPaymentPayee) models.BankAccountSnapshot {
	return models.BankAccountSnapshot{BankBIC: p.BankBIC, AccountNumber: p.AccountNumber, AccountName: p.AccountName}
}

func payeeOf(p models.DebtPaymentPayee) Payee {
	return Payee{
		ID:             p.ID,
		Name:           p.Name,
		BankAccount:    *bankAccountOf(payeeSnapshotOf(p)),
		CreatedAt:      p.CreatedAt,
		UpdatedAt:      p.UpdatedAt,
		UpdatedByEmail: p.UpdatedByEmail,
	}
}

func bankAccountOf(a models.BankAccountSnapshot) *BankAccount {
	name, _ := bifast.BankName(a.BankBIC)
	return &BankAccount{BankBIC: a.BankBIC, BankName: name, AccountNumber: a.AccountNumber, AccountName: a.AccountName}
}

func jsonOf[T any](v T) datatypes.JSONType[T] {
	return datatypes.NewJSONType(v)
}
