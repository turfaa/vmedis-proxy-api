package debtpayment

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	bifast "github.com/turfaa/ocbc-bifast-generator"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"github.com/turfaa/vmedis-proxy-api/database"
	"github.com/turfaa/vmedis-proxy-api/database/models"
	vmedisv2 "github.com/turfaa/vmedis-proxy-api/vmedis/v2"
)

var jakarta = mustLoadLocation("Asia/Jakarta")

func mustLoadLocation(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return loc
}

// TestMain runs the tests in Asia/Jakarta, as main does for the server.
func TestMain(m *testing.M) {
	time.Local = jakarta
	m.Run()
}

// Every value below is made up.
func testConfig() Config {
	return Config{
		BankTransfer: bifast.Config{
			OrgID:          "ORGID",
			DebitAccountNo: "123456789012",
			SenderName:     "Apotek Contoh",
			PurposeCode:    "03",
		},
		RemarkMaxLen: 100,
	}
}

type fakeDebts struct {
	debts []vmedisv2.Debt
	err   error
	calls int
}

func (f *fakeDebts) GetAllUnpaidDebts(context.Context) ([]vmedisv2.Debt, error) {
	f.calls++
	return f.debts, f.err
}

type testEnv struct {
	db      *gorm.DB
	debts   *fakeDebts
	service *Service
	now     time.Time
}

func d(s string) decimal.Decimal { return decimal.RequireFromString(s) }

func date(y int, m time.Month, day int) time.Time { return time.Date(y, m, day, 0, 0, 0, 0, jakarta) }

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()

	db := openTestDB(t)

	if err := db.Create(&[]models.Supplier{
		{VmedisID: 1, Name: "PT Satu Farma", BankAccountNumber: "BCA 123 a.n. Satu", Active: true},
		{VmedisID: 2, Name: "CV Dua", Active: true},
		{VmedisID: 3, Name: "PT Tiga Tanpa Hutang", Active: true},
	}).Error; err != nil {
		t.Fatal(err)
	}

	env := &testEnv{
		db: db,
		debts: &fakeDebts{debts: []vmedisv2.Debt{
			{ID: 11, InvoiceDate: date(2026, 11, 20), InvoiceNumber: "FAK-B", SupplierID: 1, SupplierName: "PT Satu Farma", Total: d("1000000"), Outstanding: d("1000000")},
			{ID: 12, InvoiceDate: date(2026, 11, 2), InvoiceNumber: "FAK-A", SupplierID: 1, SupplierName: "PT Satu Farma", Total: d("500000.40"), Paid: d("100000"), Outstanding: d("400000.40")},
			{ID: 21, InvoiceDate: date(2026, 11, 5), InvoiceNumber: "DUA/001", SupplierID: 2, SupplierName: "CV Dua", Total: d("300000"), Outstanding: d("300000")},
		}},
		now: time.Date(2026, 12, 10, 9, 0, 0, 0, jakarta),
	}
	env.service = NewService(NewDatabase(db), testConfig(), env.debts)
	env.service.now = func() time.Time { return env.now }

	return env
}

// openTestDB opens a fresh database: SQLite, or a new schema in the postgres
// database of DEBT_PAYMENT_TEST_POSTGRES_DSN when it is set.
func openTestDB(t *testing.T) *gorm.DB {
	t.Helper()

	dsn := os.Getenv("DEBT_PAYMENT_TEST_POSTGRES_DSN")
	if dsn == "" {
		db, err := database.SqliteDB(t.TempDir() + "/test.db?_pragma=busy_timeout(10000)")
		if err != nil {
			t.Fatalf("open sqlite database: %v", err)
		}
		return db
	}

	schema := fmt.Sprintf("test_%d", time.Now().UnixNano())
	admin, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("open postgres: %v", err)
	}
	if err := admin.Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatalf("create schema: %v", err)
	}
	t.Cleanup(func() { admin.Exec("DROP SCHEMA " + schema + " CASCADE") })

	db, err := database.PostgresDB(dsn + " search_path=" + schema)
	if err != nil {
		t.Fatalf("open postgres database: %v", err)
	}
	return db
}

func (e *testEnv) saveAccount(t *testing.T, supplierID int, bic, number, name string) {
	t.Helper()
	if _, err := e.service.PutBankAccount(context.Background(), supplierID, BankAccountInput{BankBIC: bic, AccountNumber: number, AccountName: name}, "admin@example.com"); err != nil {
		t.Fatalf("PutBankAccount: %v", err)
	}
}

func supplierPtr(id int) *int { return &id }

// supplierOneTransfer pays both of supplier 1's invoices with defaults.
func supplierOneTransfer() TransferInput {
	return TransferInput{
		SupplierVmedisID: supplierPtr(1),
		Invoices:         []InvoiceInput{{VmedisID: 12, Outstanding: d("400000.40")}, {VmedisID: 11, Outstanding: d("1000000")}},
		Amount:           d("1400001"),
		Remark:           "FAK-A, FAK-B",
	}
}

func TestPreviewGroupsBySupplier(t *testing.T) {
	env := newTestEnv(t)
	env.saveAccount(t, 1, "CENAIDJA", "1234567890", "PT Satu Farma")

	res, err := env.service.Preview(context.Background(), PreviewRequest{InvoiceIDs: []int{11, 21, 12}})
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}

	if len(res.Transfers) != 2 {
		t.Fatalf("got %d transfers, want 2", len(res.Transfers))
	}

	// Ordered by supplier name: CV Dua, then PT Satu Farma.
	dua, satu := res.Transfers[0], res.Transfers[1]
	if dua.Supplier.VmedisID != 2 || dua.BankAccount != nil || dua.DefaultRemark != "DUA/001" {
		t.Errorf("CV Dua transfer = %+v", dua)
	}

	if satu.Supplier.VmedisID != 1 || len(satu.Invoices) != 2 || satu.Invoices[0].InvoiceNumber != "FAK-A" {
		t.Errorf("PT Satu transfer = %+v", satu)
	}
	if !satu.OutstandingTotal.Equal(d("1400000.40")) || !satu.Amount.Equal(d("1400001")) {
		t.Errorf("outstanding %s, amount %s; want 1400000.40 rounded up to 1400001", satu.OutstandingTotal, satu.Amount)
	}
	if satu.DefaultRemark != "FAK-A, FAK-B" {
		t.Errorf("remark = %q, want invoice-date order", satu.DefaultRemark)
	}
	if satu.BankAccount == nil || satu.BankAccount.BankName != "BANK CENTRAL ASIA" || satu.VmedisAccountHint != "BCA 123 a.n. Satu" {
		t.Errorf("account = %+v, hint %q", satu.BankAccount, satu.VmedisAccountHint)
	}
}

func TestPreviewRefusesGoneInvoice(t *testing.T) {
	env := newTestEnv(t)

	_, err := env.service.Preview(context.Background(), PreviewRequest{InvoiceIDs: []int{11, 99}})

	var conflict *ConflictError
	if !errors.As(err, &conflict) || len(conflict.ChangedInvoices) != 1 || conflict.ChangedInvoices[0].VmedisID != 99 {
		t.Fatalf("err = %v, want a conflict on invoice 99", err)
	}
}

func TestDefaultRemarkFallsBackWhenTooLong(t *testing.T) {
	invoices := []vmedisv2.Debt{{InvoiceNumber: strings.Repeat("A", 60)}, {InvoiceNumber: strings.Repeat("B", 60)}}
	if got := defaultRemark(invoices, 100); got != "PEMBAYARAN 2 FAKTUR" {
		t.Errorf("defaultRemark = %q", got)
	}
	if got := defaultRemark(invoices[:1], 100); got != strings.Repeat("A", 60) {
		t.Errorf("defaultRemark = %q", got)
	}
	// Characters OCBC drops are dropped before measuring.
	if got := defaultRemark([]vmedisv2.Debt{{InvoiceNumber: "inv#1"}}, 4); got != "INV1" {
		t.Errorf("defaultRemark = %q", got)
	}
}

func TestCreateFile(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	env.saveAccount(t, 1, "CENAIDJA", "1234567890", "PT Satu Farma")

	req := CreateFileRequest{
		RequestID: "req-1",
		ValueDate: "2026-12-11",
		Transfers: []TransferInput{
			supplierOneTransfer(),
			{
				SupplierVmedisID: supplierPtr(2),
				Invoices:         []InvoiceInput{{VmedisID: 21, Outstanding: d("300000")}},
				Amount:           d("250000"),
				Remark:           "Cicilan dua/001",
				BankAccount:      &BankAccountInput{BankBIC: "BMRIIDJA", AccountNumber: "9876543210", AccountName: "cv dua"},
			},
			{
				Manual:      true,
				PayeeName:   "Tukang Servis AC",
				Amount:      d("150000"),
				Remark:      "Servis AC Desember",
				BankAccount: &BankAccountInput{BankBIC: "BRINIDJA", AccountNumber: "5555", AccountName: "Budi"},
			},
		},
	}

	file, err := env.service.CreateFile(ctx, req, "staff@example.com")
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}

	if file.Filename != "OCBC_BIFAST_HUTANG_20261210_001.txt" || file.Replayed {
		t.Errorf("file = %s, replayed %v", file.Filename, file.Replayed)
	}

	lines := strings.Split(strings.TrimSuffix(string(file.Content), "\r\n"), "\r\n")
	if len(lines) != 3 {
		t.Fatalf("got %d lines, want 3", len(lines))
	}
	field := func(l string, pos, length int) string { return strings.TrimRight(l[pos-1:pos-1+length], " ") }
	for i, want := range []struct{ ref, account, amount, remark, name string }{
		{"HT2612-1-1", "1234567890", "000000001400001.00", "FAK-A, FAK-B", "PT SATU FARMA"},
		{"HT2612-1-2", "9876543210", "000000000250000.00", "CICILAN DUA/001", "CV DUA"},
		{"HT2612-1-3", "5555", "000000000150000.00", "SERVIS AC DESEMBER", "BUDI"},
	} {
		l := lines[i]
		if len(l) != bifast.LineLength {
			t.Errorf("line %d is %d characters", i+1, len(l))
		}
		got := []string{field(l, 35, 20), field(l, 88, 19), field(l, 110, 18), field(l, 128, 100), field(l, 695, 100), field(l, 55, 8)}
		wantFields := []string{want.ref, want.account, want.amount, want.remark, want.name, "20261211"}
		for j := range got {
			if got[j] != wantFields[j] {
				t.Errorf("line %d field %d = %q, want %q", i+1, j, got[j], wantFields[j])
			}
		}
	}

	detail, err := env.service.GetFile(ctx, file.ID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.TransferCount != 3 || detail.InvoiceCount != 3 || !detail.Total.Equal(d("1800001")) || detail.CreatedByEmail != "staff@example.com" || detail.ValueDate != "2026-12-11" {
		t.Errorf("detail = %+v", detail.FileSummary)
	}
	sources := []string{detail.Transfers[0].AccountSource, detail.Transfers[1].AccountSource, detail.Transfers[2].AccountSource}
	if sources[0] != "saved" || sources[1] != "one_time" || sources[2] != "manual" {
		t.Errorf("account sources = %v", sources)
	}
	if detail.Transfers[0].AmountEdited || detail.Transfers[0].RemarkEdited {
		t.Error("the default amount and remark are not edits")
	}
	if !detail.Transfers[1].AmountEdited || !detail.Transfers[1].RemarkEdited {
		t.Error("a changed amount and remark are edits")
	}
	if inv := detail.Transfers[0].Invoices; len(inv) != 2 || inv[0].InvoiceNumber != "FAK-A" {
		t.Errorf("invoices = %+v", inv)
	}

	// The one-time account was not saved.
	acc, err := env.service.GetBankAccount(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if acc.BankAccount != nil || len(acc.Changes) != 0 {
		t.Errorf("CV Dua account = %+v, changes %d; a one-time account is not saved", acc.BankAccount, len(acc.Changes))
	}

	// Downloading again returns the same bytes.
	again, err := env.service.DownloadFile(ctx, file.ID, "admin@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(again.Content, file.Content) || again.Filename != file.Filename {
		t.Error("re-download differs")
	}

	// The same request ID returns the same file, even after vmedis changed.
	env.debts.debts = nil
	replay, err := env.service.CreateFile(ctx, req, "staff@example.com")
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if !replay.Replayed || replay.ID != file.ID || !bytes.Equal(replay.Content, file.Content) {
		t.Errorf("replay = %d %v", replay.ID, replay.Replayed)
	}
}

func TestCreateFileFlagsEarlierFilesAndNumbersSequentially(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	env.saveAccount(t, 1, "CENAIDJA", "1234567890", "PT Satu Farma")

	for i, id := range []string{"a", "b"} {
		file, err := env.service.CreateFile(ctx, CreateFileRequest{RequestID: id, Transfers: []TransferInput{supplierOneTransfer()}}, "staff@example.com")
		if err != nil {
			t.Fatalf("CreateFile %s: %v", id, err)
		}
		if want := []string{"OCBC_BIFAST_HUTANG_20261210_001.txt", "OCBC_BIFAST_HUTANG_20261210_002.txt"}[i]; file.Filename != want {
			t.Errorf("file %d = %s, want %s", i, file.Filename, want)
		}
	}

	res, err := env.service.ListDebts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, debt := range res.Debts {
		want := 0
		if debt.Supplier.VmedisID == 1 {
			want = 2
		}
		if len(debt.InEarlierFiles) != want {
			t.Errorf("debt %s in %d earlier files, want %d", debt.InvoiceNumber, len(debt.InEarlierFiles), want)
		}
	}
	if res.Debts[0].InvoiceNumber != "FAK-A" {
		t.Errorf("debts are not in invoice date order: first is %s", res.Debts[0].InvoiceNumber)
	}

	list, err := env.service.ListFiles(ctx, ListFilter{Query: "fak-b"})
	if err != nil {
		t.Fatal(err)
	}
	if list.Total != 2 || list.Files[0].Filename != "OCBC_BIFAST_HUTANG_20261210_002.txt" || list.Files[0].Payees[0] != "PT Satu Farma" {
		t.Errorf("list = %+v", list)
	}
	if list, _ := env.service.ListFiles(ctx, ListFilter{Query: "nothing"}); list.Total != 0 {
		t.Errorf("unmatched query listed %d files", list.Total)
	}
}

func TestPermanentAccountChangeIsLoggedAndFlagged(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	env.saveAccount(t, 1, "CENAIDJA", "1234567890", "PT Satu Farma")

	if _, err := env.service.CreateFile(ctx, CreateFileRequest{RequestID: "a", Transfers: []TransferInput{supplierOneTransfer()}}, "staff@example.com"); err != nil {
		t.Fatal(err)
	}

	res, _ := env.service.ListDebts(ctx)
	if supplierState(res, 1).AccountChangedSinceLastFile {
		t.Error("account unchanged since the last file is flagged")
	}

	// Change it permanently while making a file.
	transfer := supplierOneTransfer()
	transfer.BankAccount = &BankAccountInput{BankBIC: "BMRIIDJA", AccountNumber: "111", AccountName: "PT Satu Farma"}
	transfer.SaveBankAccount = true
	file, err := env.service.CreateFile(ctx, CreateFileRequest{RequestID: "b", Transfers: []TransferInput{transfer}}, "staff@example.com")
	if err != nil {
		t.Fatal(err)
	}

	acc, _ := env.service.GetBankAccount(ctx, 1)
	if acc.BankAccount == nil || acc.BankAccount.AccountNumber != "111" || len(acc.Changes) != 2 {
		t.Fatalf("account = %+v, %d changes", acc.BankAccount, len(acc.Changes))
	}
	latest := acc.Changes[0]
	if latest.Old == nil || latest.Old.AccountNumber != "1234567890" || latest.New.AccountNumber != "111" || latest.FileID == nil || *latest.FileID != file.ID || latest.ChangedByEmail != "staff@example.com" {
		t.Errorf("latest change = %+v", latest)
	}
	if acc.Changes[1].Old != nil {
		t.Error("the first save has no old account")
	}

	res, _ = env.service.ListDebts(ctx)
	if supplierState(res, 1).AccountChangedSinceLastFile {
		t.Error("the file that changed the account paid to it, so it is the last paid account")
	}

	// A change outside of a file is flagged until the next file.
	env.saveAccount(t, 1, "BMRIIDJA", "222", "PT Satu Farma")
	res, _ = env.service.ListDebts(ctx)
	if !supplierState(res, 1).AccountChangedSinceLastFile {
		t.Error("an account changed since the last file is not flagged")
	}
}

func supplierState(res DebtsResponse, id int) DebtSupplier {
	for _, s := range res.Suppliers {
		if s.VmedisID == id {
			return s
		}
	}
	return DebtSupplier{}
}

func TestCreateFileRefusesChangedInvoices(t *testing.T) {
	env := newTestEnv(t)
	env.saveAccount(t, 1, "CENAIDJA", "1234567890", "PT Satu Farma")

	transfer := supplierOneTransfer()
	transfer.Invoices[1].Outstanding = d("900000")
	transfer.Invoices = append(transfer.Invoices, InvoiceInput{VmedisID: 99, Outstanding: d("1")})

	_, err := env.service.CreateFile(context.Background(), CreateFileRequest{RequestID: "x", Transfers: []TransferInput{transfer}}, "staff@example.com")

	var conflict *ConflictError
	if !errors.As(err, &conflict) || len(conflict.ChangedInvoices) != 2 {
		t.Fatalf("err = %v, want 2 changed invoices", err)
	}
	if c := conflict.ChangedInvoices[0]; c.VmedisID != 11 || c.Reason != ChangeOutstandingChanged || !c.Current.Equal(d("1000000")) {
		t.Errorf("changed = %+v", c)
	}
	if c := conflict.ChangedInvoices[1]; c.VmedisID != 99 || c.Reason != ChangeGone {
		t.Errorf("changed = %+v", c)
	}

	assertNoFiles(t, env)
}

// OCBC accounts (OCBC and OCBC UUS) are paid by Internal Fund Transfer, which
// has no BI-FAST cap.
func TestCreateFileOCBCAccountIsInternalTransfer(t *testing.T) {
	for _, bic := range []string{bifast.OCBCBIC, bifast.OCBCSyariahBIC} {
		t.Run(bic, func(t *testing.T) {
			env := newTestEnv(t)
			env.saveAccount(t, 1, bic, "1234567890", "PT Satu Farma")

			transfer := supplierOneTransfer()
			transfer.Amount = d("300000000")
			file, err := env.service.CreateFile(context.Background(), CreateFileRequest{RequestID: "x", Transfers: []TransferInput{transfer}}, "staff@example.com")
			if err != nil {
				t.Fatalf("CreateFile: %v", err)
			}

			line := strings.TrimSuffix(string(file.Content), "\r\n")
			if got := line[30:34]; got != "IFT " {
				t.Errorf("product type = %q, want IFT", got)
			}
			if got := line[109:127]; got != "000000300000000.00" {
				t.Errorf("amount = %q", got)
			}
		})
	}

	// The participant list offers OCBC.
	env := newTestEnv(t)
	found := false
	for _, b := range env.service.BankParticipants() {
		found = found || b.BIC == bifast.OCBCBIC
	}
	if !found {
		t.Error("BankParticipants has no OCBC")
	}
}

func TestCreateFileValidation(t *testing.T) {
	cases := map[string]struct {
		mutate func(*CreateFileRequest)
		field  string
	}{
		"no saved account": {func(r *CreateFileRequest) {
			r.Transfers[0] = TransferInput{SupplierVmedisID: supplierPtr(2), Invoices: []InvoiceInput{{VmedisID: 21, Outstanding: d("300000")}}, Amount: d("300000"), Remark: "x"}
		}, "bankAccount"},
		"unknown bank": {func(r *CreateFileRequest) {
			r.Transfers[0].BankAccount = &BankAccountInput{BankBIC: "XXXXIDJA", AccountNumber: "1", AccountName: "A"}
		}, "bankAccount.bankBIC"},
		"bad account number": {func(r *CreateFileRequest) {
			r.Transfers[0].BankAccount = &BankAccountInput{BankBIC: "CENAIDJA", AccountNumber: "12-34", AccountName: "A"}
		}, "bankAccount.accountNumber"},
		"bad account name": {func(r *CreateFileRequest) {
			r.Transfers[0].BankAccount = &BankAccountInput{BankBIC: "CENAIDJA", AccountNumber: "1", AccountName: "PT A & B"}
		}, "bankAccount.accountName"},
		"over BI-FAST cap":  {func(r *CreateFileRequest) { r.Transfers[0].Amount = d("250000001") }, "amount"},
		"fractional amount": {func(r *CreateFileRequest) { r.Transfers[0].Amount = d("1400000.40") }, "amount"},
		"zero amount":       {func(r *CreateFileRequest) { r.Transfers[0].Amount = decimal.Zero }, "amount"},
		"empty remark":      {func(r *CreateFileRequest) { r.Transfers[0].Remark = "###" }, "remark"},
		"long remark":       {func(r *CreateFileRequest) { r.Transfers[0].Remark = strings.Repeat("A", 101) }, "remark"},
		"past value date":   {func(r *CreateFileRequest) { r.ValueDate = "2026-12-09" }, "valueDate"},
		"bad value date":    {func(r *CreateFileRequest) { r.ValueDate = "10/12/2026" }, "valueDate"},
		"manual without payee": {func(r *CreateFileRequest) {
			r.Transfers = append(r.Transfers, TransferInput{Manual: true, Amount: d("1"), Remark: "x", BankAccount: &BankAccountInput{BankBIC: "CENAIDJA", AccountNumber: "1", AccountName: "A"}})
		}, "payeeName"},
		"manual with invoices": {func(r *CreateFileRequest) {
			r.Transfers = append(r.Transfers, TransferInput{Manual: true, SupplierVmedisID: supplierPtr(2), Invoices: []InvoiceInput{{VmedisID: 21, Outstanding: d("300000")}}, Amount: d("1"), Remark: "x"})
		}, "invoices"},
		"invoice paid twice": {func(r *CreateFileRequest) {
			r.Transfers = append(r.Transfers, supplierOneTransfer())
		}, "invoices"},
		"supplier transfer without invoices": {func(r *CreateFileRequest) { r.Transfers[0].Invoices = nil }, "invoices"},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			env := newTestEnv(t)
			env.saveAccount(t, 1, "CENAIDJA", "1234567890", "PT Satu Farma")

			req := CreateFileRequest{RequestID: "x", Transfers: []TransferInput{supplierOneTransfer()}}
			c.mutate(&req)

			_, err := env.service.CreateFile(context.Background(), req, "staff@example.com")

			var validation *ValidationError
			if !errors.As(err, &validation) {
				t.Fatalf("err = %v, want a validation error", err)
			}
			found := false
			for _, p := range validation.Problems {
				found = found || p.Field == c.field
			}
			if !found {
				t.Errorf("problems = %+v, want one on %s", validation.Problems, c.field)
			}

			assertNoFiles(t, env)
		})
	}
}

func TestCreateFileValidationSavesNoAccount(t *testing.T) {
	env := newTestEnv(t)
	env.saveAccount(t, 1, "CENAIDJA", "1234567890", "PT Satu Farma")

	transfer := supplierOneTransfer()
	transfer.BankAccount = &BankAccountInput{BankBIC: "BMRIIDJA", AccountNumber: "111", AccountName: "PT Satu Farma"}
	transfer.SaveBankAccount = true
	transfer.Amount = d("0")

	if _, err := env.service.CreateFile(context.Background(), CreateFileRequest{RequestID: "x", Transfers: []TransferInput{transfer}}, "staff@example.com"); err == nil {
		t.Fatal("want an error")
	}

	acc, _ := env.service.GetBankAccount(context.Background(), 1)
	if acc.BankAccount.AccountNumber != "1234567890" {
		t.Errorf("account = %+v; a refused file saves no account", acc.BankAccount)
	}
}

func TestCreateFileNotConfigured(t *testing.T) {
	env := newTestEnv(t)
	env.service.config.BankTransfer = bifast.Config{PurposeCode: "03"}

	_, err := env.service.CreateFile(context.Background(), CreateFileRequest{RequestID: "x", Transfers: []TransferInput{supplierOneTransfer()}}, "staff@example.com")
	if !errors.Is(err, ErrNotConfigured) {
		t.Errorf("err = %v, want ErrNotConfigured", err)
	}
}

func TestVmedisErrorIsSurfaced(t *testing.T) {
	env := newTestEnv(t)
	env.debts.err = errors.New("timeout")

	if _, err := env.service.ListDebts(context.Background()); !errors.Is(err, ErrVmedis) {
		t.Errorf("err = %v, want ErrVmedis", err)
	}
}

func TestDownloadRefusesCorruptFile(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	env.saveAccount(t, 1, "CENAIDJA", "1234567890", "PT Satu Farma")

	file, err := env.service.CreateFile(ctx, CreateFileRequest{RequestID: "x", Transfers: []TransferInput{supplierOneTransfer()}}, "staff@example.com")
	if err != nil {
		t.Fatal(err)
	}

	if err := env.db.Model(&models.DebtPaymentFile{}).Where("id = ?", file.ID).Update("content", []byte("tampered")).Error; err != nil {
		t.Fatal(err)
	}

	if _, err := env.service.DownloadFile(ctx, file.ID, "admin@example.com"); !errors.Is(err, ErrCorrupt) {
		t.Errorf("err = %v, want ErrCorrupt", err)
	}
}

func TestPutBankAccountNormalisesAndSkipsUnchanged(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	env.saveAccount(t, 2, " cenaidja ", "0123", "  cv   dua ")
	env.saveAccount(t, 2, "CENAIDJA", "0123", "CV DUA")

	acc, err := env.service.GetBankAccount(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if acc.Supplier.Name != "CV Dua" || acc.BankAccount.BankBIC != "CENAIDJA" || acc.BankAccount.AccountName != "CV DUA" || len(acc.Changes) != 1 {
		t.Errorf("account = %+v, %d changes", acc, len(acc.Changes))
	}
}

func assertNoFiles(t *testing.T, env *testEnv) {
	t.Helper()
	var count int64
	if err := env.db.Model(&models.DebtPaymentFile{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Errorf("%d files were stored", count)
	}
}

func TestSavedPayees(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	payee, err := env.service.CreatePayee(ctx, PayeeInput{
		Name:        "  Tukang   Servis AC ",
		BankAccount: BankAccountInput{BankBIC: "BRINIDJA", AccountNumber: "5555", AccountName: "budi"},
	}, "staff@example.com")
	if err != nil {
		t.Fatalf("CreatePayee: %v", err)
	}
	if payee.ID == 0 || payee.Name != "Tukang Servis AC" || payee.BankAccount.AccountName != "BUDI" || payee.BankAccount.BankName == "" {
		t.Errorf("payee = %+v", payee)
	}

	// The name is unique, ignoring case.
	_, err = env.service.CreatePayee(ctx, PayeeInput{
		Name:        "tukang servis ac",
		BankAccount: BankAccountInput{BankBIC: "CENAIDJA", AccountNumber: "1", AccountName: "X"},
	}, "staff@example.com")
	var validation *ValidationError
	if !errors.As(err, &validation) || validation.Problems[0].Field != "name" {
		t.Errorf("duplicate name: err = %v", err)
	}

	// An invalid account is refused.
	if _, err := env.service.CreatePayee(ctx, PayeeInput{Name: "Lain", BankAccount: BankAccountInput{BankBIC: "CENAIDJA", AccountNumber: "12a"}}, "staff@example.com"); !errors.As(err, &validation) {
		t.Errorf("invalid account: err = %v", err)
	}

	other, err := env.service.CreatePayee(ctx, PayeeInput{Name: "Air Galon", BankAccount: BankAccountInput{BankBIC: "CENAIDJA", AccountNumber: "777", AccountName: "Sari"}}, "staff@example.com")
	if err != nil {
		t.Fatal(err)
	}

	// Renaming to another payee's name is refused; changing the account is not.
	if _, err := env.service.UpdatePayee(ctx, other.ID, PayeeInput{Name: "TUKANG SERVIS AC", BankAccount: BankAccountInput{BankBIC: "CENAIDJA", AccountNumber: "777", AccountName: "Sari"}}, "admin@example.com"); !errors.As(err, &validation) {
		t.Errorf("rename to a taken name: err = %v", err)
	}
	updated, err := env.service.UpdatePayee(ctx, payee.ID, PayeeInput{Name: "Tukang Servis AC", BankAccount: BankAccountInput{BankBIC: "BRINIDJA", AccountNumber: "6666", AccountName: "Budi"}}, "admin@example.com")
	if err != nil {
		t.Fatalf("UpdatePayee: %v", err)
	}
	if updated.ID != payee.ID || updated.BankAccount.AccountNumber != "6666" || updated.UpdatedByEmail != "admin@example.com" {
		t.Errorf("updated = %+v", updated)
	}
	if _, err := env.service.UpdatePayee(ctx, 999, PayeeInput{Name: "X", BankAccount: BankAccountInput{BankBIC: "CENAIDJA", AccountNumber: "1", AccountName: "X"}}, "admin@example.com"); !errors.Is(err, ErrPayeeNotFound) {
		t.Errorf("unknown payee: err = %v", err)
	}

	list, err := env.service.ListPayees(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].Name != "Air Galon" || list[1].Name != "Tukang Servis AC" {
		t.Errorf("payees = %+v", list)
	}

	// A saved payee is paid to its saved account, or to one for this transfer
	// only; its name comes from the saved payee.
	file, err := env.service.CreateFile(ctx, CreateFileRequest{
		RequestID: "req-payees",
		Transfers: []TransferInput{
			{Manual: true, PayeeID: &payee.ID, PayeeName: "ignored", Amount: d("150000"), Remark: "Servis AC"},
			{Manual: true, PayeeID: &other.ID, Amount: d("20000"), Remark: "Galon", BankAccount: &BankAccountInput{BankBIC: "BMRIIDJA", AccountNumber: "888", AccountName: "Sari"}},
		},
	}, "staff@example.com")
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}

	detail, err := env.service.GetFile(ctx, file.ID)
	if err != nil {
		t.Fatal(err)
	}
	first, second := detail.Transfers[0], detail.Transfers[1]
	if first.PayeeName != "Tukang Servis AC" || first.AccountSource != "saved" || first.BankAccount.AccountNumber != "6666" || first.PayeeID == nil || *first.PayeeID != payee.ID {
		t.Errorf("saved payee transfer = %+v", first)
	}
	if second.PayeeName != "Air Galon" || second.AccountSource != "one_time" || second.BankAccount.AccountNumber != "888" {
		t.Errorf("one-time account transfer = %+v", second)
	}

	// The one-time account did not change the saved payee.
	list, _ = env.service.ListPayees(ctx)
	if list[0].BankAccount.AccountNumber != "777" {
		t.Errorf("saved account changed to %s", list[0].BankAccount.AccountNumber)
	}

	// An unknown payee, or a saved payee on a supplier transfer, is refused.
	unknown := uint(999)
	_, err = env.service.CreateFile(ctx, CreateFileRequest{
		RequestID: "req-unknown-payee",
		Transfers: []TransferInput{
			{Manual: true, PayeeID: &unknown, Amount: d("1"), Remark: "x"},
			{Manual: true, PayeeID: &payee.ID, SupplierVmedisID: supplierPtr(1), Amount: d("1"), Remark: "x"},
		},
	}, "staff@example.com")
	if !errors.As(err, &validation) {
		t.Fatalf("unknown payee: err = %v", err)
	}
	fields := map[string]bool{}
	for _, p := range validation.Problems {
		fields[fmt.Sprintf("%d %s", p.Index, p.Field)] = true
	}
	if !fields["0 payeeId"] || !fields["1 payeeId"] {
		t.Errorf("problems = %+v", validation.Problems)
	}
}

func TestPayeeChangesAreLoggedAndDeleteKeepsFiles(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	account := BankAccountInput{BankBIC: "BRINIDJA", AccountNumber: "5555", AccountName: "Budi"}

	payee, err := env.service.CreatePayee(ctx, PayeeInput{Name: "Tukang Servis AC", BankAccount: account}, "staff@example.com")
	if err != nil {
		t.Fatal(err)
	}

	// Saving the same payee again logs nothing.
	if _, err := env.service.UpdatePayee(ctx, payee.ID, PayeeInput{Name: "Tukang Servis AC", BankAccount: account}, "admin@example.com"); err != nil {
		t.Fatal(err)
	}

	account.AccountNumber = "6666"
	if _, err := env.service.UpdatePayee(ctx, payee.ID, PayeeInput{Name: "Servis AC Budi", BankAccount: account}, "admin@example.com"); err != nil {
		t.Fatal(err)
	}

	file, err := env.service.CreateFile(ctx, CreateFileRequest{
		RequestID: "req-before-delete",
		Transfers: []TransferInput{{Manual: true, PayeeID: &payee.ID, Amount: d("150000"), Remark: "Servis AC"}},
	}, "staff@example.com")
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}

	if err := env.service.DeletePayee(ctx, payee.ID, "owner@example.com"); err != nil {
		t.Fatalf("DeletePayee: %v", err)
	}
	if err := env.service.DeletePayee(ctx, payee.ID, "owner@example.com"); !errors.Is(err, ErrPayeeNotFound) {
		t.Errorf("deleting twice: err = %v", err)
	}

	changes, err := env.service.GetPayeeChanges(ctx, payee.ID)
	if err != nil {
		t.Fatalf("GetPayeeChanges: %v", err)
	}
	if len(changes) != 3 {
		t.Fatalf("got %d changes, want 3 (create, change, delete): %+v", len(changes), changes)
	}
	deleted, changed, created := changes[0], changes[1], changes[2]
	if deleted.New != nil || deleted.Old == nil || deleted.Old.Name != "Servis AC Budi" || deleted.ChangedByEmail != "owner@example.com" {
		t.Errorf("delete = %+v", deleted)
	}
	if changed.Old == nil || changed.New == nil || changed.Old.BankAccount.AccountNumber != "5555" || changed.New.BankAccount.AccountNumber != "6666" ||
		changed.Old.Name != "Tukang Servis AC" || changed.New.Name != "Servis AC Budi" || changed.ChangedByEmail != "admin@example.com" {
		t.Errorf("change = %+v / %+v", changed.Old, changed.New)
	}
	if created.Old != nil || created.New == nil || created.New.BankAccount.BankName == "" || created.ChangedByEmail != "staff@example.com" {
		t.Errorf("create = %+v", created)
	}

	if list, _ := env.service.ListPayees(ctx); len(list) != 0 {
		t.Errorf("payees after delete = %+v", list)
	}

	// The file still shows what it paid.
	detail, err := env.service.GetFile(ctx, file.ID)
	if err != nil {
		t.Fatal(err)
	}
	if tr := detail.Transfers[0]; tr.PayeeName != "Servis AC Budi" || tr.BankAccount.AccountNumber != "6666" {
		t.Errorf("transfer after delete = %+v", tr)
	}

	// The name can be saved again, and the deleted payee cannot be paid.
	if _, err := env.service.CreatePayee(ctx, PayeeInput{Name: "Servis AC Budi", BankAccount: account}, "staff@example.com"); err != nil {
		t.Errorf("re-create after delete: %v", err)
	}
	_, err = env.service.CreateFile(ctx, CreateFileRequest{
		RequestID: "req-after-delete",
		Transfers: []TransferInput{{Manual: true, PayeeID: &payee.ID, Amount: d("1"), Remark: "x"}},
	}, "staff@example.com")
	var validation *ValidationError
	if !errors.As(err, &validation) || validation.Problems[0].Field != "payeeId" {
		t.Errorf("paying a deleted payee: err = %v", err)
	}

	if _, err := env.service.GetPayeeChanges(ctx, 999); !errors.Is(err, ErrPayeeNotFound) {
		t.Errorf("changes of an unknown payee: err = %v", err)
	}
}

func TestListBankAccounts(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	accounts, err := env.service.ListBankAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if accounts == nil || len(accounts) != 0 {
		t.Fatalf("accounts = %#v, want an empty list", accounts)
	}

	env.saveAccount(t, 2, "BMRIIDJA", "222", "CV Dua")
	env.saveAccount(t, 1, "CENAIDJA", "1234567890", "PT Satu Farma")
	env.saveAccount(t, 1, "CENAIDJA", "999", "PT Satu Farma")

	accounts, err = env.service.ListBankAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(accounts) != 2 {
		t.Fatalf("%d accounts, want 2", len(accounts))
	}

	first := accounts[0]
	if first.SupplierVmedisID != 1 || first.BankAccount.BankBIC != "CENAIDJA" || first.BankAccount.BankName == "" ||
		first.BankAccount.AccountNumber != "999" || first.BankAccount.AccountName != "PT SATU FARMA" ||
		first.UpdatedByEmail != "admin@example.com" || first.UpdatedAt.IsZero() {
		t.Errorf("first = %+v", first)
	}
	if accounts[1].SupplierVmedisID != 2 || accounts[1].BankAccount.AccountNumber != "222" {
		t.Errorf("second = %+v", accounts[1])
	}
}
