package debtpayment

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/turfaa/vmedis-proxy-api/database/models"
)

type Database struct {
	db *gorm.DB
}

func NewDatabase(db *gorm.DB) *Database {
	return &Database{db: db}
}

func (d *Database) dbCtx(ctx context.Context) *gorm.DB {
	return d.db.WithContext(ctx)
}

// GetSuppliers returns the dumped suppliers with the vmedis IDs, by ID.
func (d *Database) GetSuppliers(ctx context.Context, vmedisIDs []int) (map[int]models.Supplier, error) {
	suppliers := make(map[int]models.Supplier, len(vmedisIDs))
	if len(vmedisIDs) == 0 {
		return suppliers, nil
	}

	var rows []models.Supplier
	if err := d.dbCtx(ctx).Where("vmedis_id IN ?", vmedisIDs).Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("get suppliers: %w", err)
	}

	for _, s := range rows {
		suppliers[s.VmedisID] = s
	}

	return suppliers, nil
}

// GetBankAccounts returns the saved accounts of the suppliers, by supplier.
func (d *Database) GetBankAccounts(ctx context.Context, supplierIDs []int) (map[int]models.SupplierBankAccount, error) {
	accounts := make(map[int]models.SupplierBankAccount, len(supplierIDs))
	if len(supplierIDs) == 0 {
		return accounts, nil
	}

	var rows []models.SupplierBankAccount
	if err := d.dbCtx(ctx).Where("supplier_vmedis_id IN ?", supplierIDs).Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("get supplier bank accounts: %w", err)
	}

	for _, a := range rows {
		accounts[a.SupplierVmedisID] = a
	}

	return accounts, nil
}

// ListBankAccounts returns every saved supplier account, by supplier ID.
func (d *Database) ListBankAccounts(ctx context.Context) ([]models.SupplierBankAccount, error) {
	var rows []models.SupplierBankAccount
	if err := d.dbCtx(ctx).Order("supplier_vmedis_id").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("list supplier bank accounts: %w", err)
	}

	return rows, nil
}

// GetLastSavedAccountTransfers returns, per supplier, its latest transfer
// that was paid to its saved account.
func (d *Database) GetLastSavedAccountTransfers(ctx context.Context, supplierIDs []int) (map[int]models.DebtPaymentTransfer, error) {
	transfers := make(map[int]models.DebtPaymentTransfer, len(supplierIDs))
	if len(supplierIDs) == 0 {
		return transfers, nil
	}

	var rows []models.DebtPaymentTransfer
	if err := d.dbCtx(ctx).
		Where("id IN (?)", d.dbCtx(ctx).
			Model(&models.DebtPaymentTransfer{}).
			Select("MAX(id)").
			Where("supplier_vmedis_id IN ? AND account_source = ?", supplierIDs, models.DebtPaymentAccountSaved).
			Group("supplier_vmedis_id"),
		).
		Find(&rows).
		Error; err != nil {
		return nil, fmt.Errorf("get last transfers to saved accounts: %w", err)
	}

	for _, t := range rows {
		if t.SupplierVmedisID != nil {
			transfers[*t.SupplierVmedisID] = t
		}
	}

	return transfers, nil
}

// GetEarlierFiles returns, per vmedis debt, the files that paid it, oldest
// first.
func (d *Database) GetEarlierFiles(ctx context.Context, debtIDs []int) (map[int][]EarlierFile, error) {
	files := make(map[int][]EarlierFile, len(debtIDs))
	if len(debtIDs) == 0 {
		return files, nil
	}

	var rows []struct {
		VmedisDebtID int
		FileID       uint
		Filename     string
		CreatedAt    time.Time
	}
	if err := d.dbCtx(ctx).
		Table("debt_payment_transfer_invoices AS i").
		Select("i.vmedis_debt_id, f.id AS file_id, f.filename, f.created_at").
		Joins("JOIN debt_payment_transfers AS t ON t.id = i.transfer_id").
		Joins("JOIN debt_payment_files AS f ON f.id = t.file_id").
		Where("i.vmedis_debt_id IN ?", debtIDs).
		Order("f.id").
		Scan(&rows).
		Error; err != nil {
		return nil, fmt.Errorf("get earlier files of debts: %w", err)
	}

	for _, r := range rows {
		files[r.VmedisDebtID] = append(files[r.VmedisDebtID], EarlierFile{FileID: r.FileID, Filename: r.Filename, CreatedAt: r.CreatedAt})
	}

	return files, nil
}

// GetBankAccountChanges returns the logged changes of a supplier's account,
// newest first.
func (d *Database) GetBankAccountChanges(ctx context.Context, supplierID int) ([]models.SupplierBankAccountChange, error) {
	var rows []models.SupplierBankAccountChange
	if err := d.dbCtx(ctx).
		Where("supplier_vmedis_id = ?", supplierID).
		Order("id DESC").
		Find(&rows).
		Error; err != nil {
		return nil, fmt.Errorf("get bank account changes of supplier %d: %w", supplierID, err)
	}

	return rows, nil
}

// SaveBankAccount creates or replaces a supplier's account and logs the
// change, in tx. Saving the same account again changes and logs nothing.
func saveBankAccount(tx *gorm.DB, supplierID int, account models.BankAccountSnapshot, email string, fileID *uint) error {
	var existing models.SupplierBankAccount
	err := tx.Where("supplier_vmedis_id = ?", supplierID).Take(&existing).Error
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		if err := tx.Create(&models.SupplierBankAccount{
			SupplierVmedisID: supplierID,
			BankBIC:          account.BankBIC,
			AccountNumber:    account.AccountNumber,
			AccountName:      account.AccountName,
			UpdatedByEmail:   email,
		}).Error; err != nil {
			return fmt.Errorf("create bank account of supplier %d: %w", supplierID, err)
		}

		return logBankAccountChange(tx, supplierID, nil, account, email, fileID)

	case err != nil:
		return fmt.Errorf("get bank account of supplier %d: %w", supplierID, err)
	}

	old := snapshotOf(existing)
	if old == account {
		return nil
	}

	if err := tx.Model(&existing).Updates(map[string]any{
		"bank_bic":         account.BankBIC,
		"account_number":   account.AccountNumber,
		"account_name":     account.AccountName,
		"updated_by_email": email,
	}).Error; err != nil {
		return fmt.Errorf("update bank account of supplier %d: %w", supplierID, err)
	}

	return logBankAccountChange(tx, supplierID, &old, account, email, fileID)
}

func logBankAccountChange(tx *gorm.DB, supplierID int, old *models.BankAccountSnapshot, account models.BankAccountSnapshot, email string, fileID *uint) error {
	change := models.SupplierBankAccountChange{
		SupplierVmedisID:  supplierID,
		New:               jsonOf(account),
		ChangedByEmail:    email,
		DebtPaymentFileID: fileID,
	}
	change.Old = jsonOf(old)

	if err := tx.Create(&change).Error; err != nil {
		return fmt.Errorf("log bank account change of supplier %d: %w", supplierID, err)
	}

	return nil
}

// SaveBankAccount creates or replaces a supplier's account outside of a file.
func (d *Database) SaveBankAccount(ctx context.Context, supplierID int, account models.BankAccountSnapshot, email string) error {
	return d.dbCtx(ctx).Transaction(func(tx *gorm.DB) error {
		return saveBankAccount(tx, supplierID, account, email, nil)
	})
}

// accountSave is a supplier account to save permanently with a file.
type accountSave struct {
	supplierID int
	account    models.BankAccountSnapshot
}

// CreateFile takes the next sequence of the file's month, lets build fill in
// the numbered file (its transfers' refs and its content), inserts it, and
// saves the accounts, all in one transaction. A failure uses up no number and
// saves no account.
func (d *Database) CreateFile(ctx context.Context, file *models.DebtPaymentFile, saves []accountSave, build func(file *models.DebtPaymentFile) error) error {
	return d.dbCtx(ctx).Transaction(func(tx *gorm.DB) error {
		var sequence int
		if err := tx.Raw(
			`INSERT INTO debt_payment_sequences (year, month, last_sequence)
			VALUES (?, ?, 1)
			ON CONFLICT (year, month)
			DO UPDATE SET last_sequence = debt_payment_sequences.last_sequence + 1
			RETURNING last_sequence`,
			file.Year, file.Month,
		).Scan(&sequence).Error; err != nil {
			return fmt.Errorf("take next sequence: %w", err)
		}

		if sequence == 0 {
			return errors.New("take next sequence: no sequence returned")
		}

		file.Sequence = sequence
		if err := build(file); err != nil {
			return err
		}

		if err := tx.Create(file).Error; err != nil {
			return fmt.Errorf("insert debt payment file: %w", err)
		}

		for _, s := range saves {
			if err := saveBankAccount(tx, s.supplierID, s.account, file.CreatedByEmail, &file.ID); err != nil {
				return err
			}
		}

		return nil
	})
}

// GetFileByRequestID returns the file made by the request, without its
// transfers.
func (d *Database) GetFileByRequestID(ctx context.Context, requestID string) (models.DebtPaymentFile, error) {
	var file models.DebtPaymentFile
	if err := d.dbCtx(ctx).Where("request_id = ?", requestID).Take(&file).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return models.DebtPaymentFile{}, fmt.Errorf("file of request %q: %w", requestID, ErrNotFound)
		}
		return models.DebtPaymentFile{}, fmt.Errorf("get file by request ID: %w", err)
	}

	return file, nil
}

// GetFile returns the file with its transfers and their invoices, in order.
// The content is loaded only when withContent is set.
func (d *Database) GetFile(ctx context.Context, id uint, withContent bool) (models.DebtPaymentFile, error) {
	query := d.dbCtx(ctx)
	if !withContent {
		query = query.Omit("content")
	}

	var file models.DebtPaymentFile
	if err := query.
		Preload("Transfers", func(db *gorm.DB) *gorm.DB { return db.Order("position") }).
		Preload("Transfers.Invoices", func(db *gorm.DB) *gorm.DB { return db.Order("invoice_date").Order("id") }).
		Take(&file, id).
		Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return models.DebtPaymentFile{}, fmt.Errorf("file %d: %w", id, ErrNotFound)
		}
		return models.DebtPaymentFile{}, fmt.Errorf("get file %d: %w", id, err)
	}

	return file, nil
}

// ListFiles returns a page of files matching the filter, newest first,
// without their content, with their payee names, and the number matching.
func (d *Database) ListFiles(ctx context.Context, filter ListFilter) (files []models.DebtPaymentFile, payees map[uint][]string, total int64, err error) {
	scope := func(query *gorm.DB) *gorm.DB {
		if q := strings.TrimSpace(filter.Query); q != "" {
			pattern := "%" + escapeLike(strings.ToLower(q)) + "%"
			query = query.Where(
				`(LOWER(filename) LIKE ? ESCAPE '\' OR id IN (
					SELECT t.file_id FROM debt_payment_transfers AS t
					WHERE LOWER(t.payee_name) LIKE ? ESCAPE '\'
					OR t.id IN (SELECT i.transfer_id FROM debt_payment_transfer_invoices AS i WHERE LOWER(i.invoice_number) LIKE ? ESCAPE '\')
				))`,
				pattern, pattern, pattern,
			)
		}
		if !filter.From.IsZero() {
			query = query.Where("created_at >= ?", filter.From)
		}
		if !filter.Until.IsZero() {
			query = query.Where("created_at <= ?", filter.Until)
		}
		if filter.CreatedBy != "" {
			query = query.Where("created_by_email = ?", filter.CreatedBy)
		}
		return query
	}

	if err := d.dbCtx(ctx).Model(&models.DebtPaymentFile{}).Scopes(scope).Count(&total).Error; err != nil {
		return nil, nil, 0, fmt.Errorf("count debt payment files: %w", err)
	}

	if err := d.dbCtx(ctx).
		Omit("content").
		Scopes(scope).
		Order("created_at DESC").
		Order("id DESC").
		Offset((filter.Page - 1) * filter.PageSize).
		Limit(filter.PageSize).
		Find(&files).
		Error; err != nil {
		return nil, nil, 0, fmt.Errorf("list debt payment files: %w", err)
	}

	payees = make(map[uint][]string, len(files))
	if len(files) == 0 {
		return files, payees, total, nil
	}

	ids := make([]uint, len(files))
	for i, f := range files {
		ids[i] = f.ID
	}

	var rows []struct {
		FileID    uint
		PayeeName string
	}
	if err := d.dbCtx(ctx).
		Model(&models.DebtPaymentTransfer{}).
		Select("file_id, payee_name").
		Where("file_id IN ?", ids).
		Order("file_id").
		Order("position").
		Scan(&rows).
		Error; err != nil {
		return nil, nil, 0, fmt.Errorf("list payees of debt payment files: %w", err)
	}

	for _, r := range rows {
		payees[r.FileID] = append(payees[r.FileID], r.PayeeName)
	}

	return files, payees, total, nil
}

// ListCreators returns the e-mails that have made files, ordered.
func (d *Database) ListCreators(ctx context.Context) ([]string, error) {
	var emails []string
	if err := d.dbCtx(ctx).
		Model(&models.DebtPaymentFile{}).
		Distinct("created_by_email").
		Order("created_by_email").
		Pluck("created_by_email", &emails).
		Error; err != nil {
		return nil, fmt.Errorf("list debt payment file creators: %w", err)
	}

	return emails, nil
}

// escapeLike escapes the LIKE wildcards in s, for use with ESCAPE '\'.
func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// ListPayees returns the saved payees, ordered by name.
func (d *Database) ListPayees(ctx context.Context) ([]models.DebtPaymentPayee, error) {
	var rows []models.DebtPaymentPayee
	if err := d.dbCtx(ctx).Order("name_key").Order("id").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("list debt payment payees: %w", err)
	}

	return rows, nil
}

// GetPayees returns the saved payees with the IDs, by ID.
func (d *Database) GetPayees(ctx context.Context, ids []uint) (map[uint]models.DebtPaymentPayee, error) {
	payees := make(map[uint]models.DebtPaymentPayee, len(ids))
	if len(ids) == 0 {
		return payees, nil
	}

	var rows []models.DebtPaymentPayee
	if err := d.dbCtx(ctx).Where("id IN ?", ids).Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("get debt payment payees: %w", err)
	}

	for _, p := range rows {
		payees[p.ID] = p
	}

	return payees, nil
}

// errPayeeNameTaken is returned when another payee already has the name.
var errPayeeNameTaken = errors.New("payee name taken")

// SavePayee creates the payee, or updates it when its ID is set, and logs
// the change. Saving the same payee again changes and logs nothing. A name
// another payee has, ignoring case, returns errPayeeNameTaken; an unknown ID
// returns ErrPayeeNotFound.
func (d *Database) SavePayee(ctx context.Context, payee *models.DebtPaymentPayee) error {
	return d.dbCtx(ctx).Transaction(func(tx *gorm.DB) error {
		var taken int64
		if err := tx.Model(&models.DebtPaymentPayee{}).
			Where("name_key = ? AND id <> ?", payee.NameKey, payee.ID).
			Count(&taken).
			Error; err != nil {
			return fmt.Errorf("check debt payment payee name: %w", err)
		}
		if taken > 0 {
			return errPayeeNameTaken
		}

		if payee.ID == 0 {
			if err := tx.Create(payee).Error; err != nil {
				return fmt.Errorf("create debt payment payee: %w", err)
			}
			return logPayeeChange(tx, payee.ID, nil, payeeSnapshot(*payee), payee.UpdatedByEmail)
		}

		existing, err := takePayee(tx, payee.ID)
		if err != nil {
			return err
		}

		old, updated := payeeSnapshot(existing), payeeSnapshot(*payee)
		if *old == *updated {
			*payee = existing
			return nil
		}

		if err := tx.Model(&existing).Updates(map[string]any{
			"name":             payee.Name,
			"name_key":         payee.NameKey,
			"bank_bic":         payee.BankBIC,
			"account_number":   payee.AccountNumber,
			"account_name":     payee.AccountName,
			"updated_by_email": payee.UpdatedByEmail,
		}).Error; err != nil {
			return fmt.Errorf("update debt payment payee %d: %w", payee.ID, err)
		}

		if err := logPayeeChange(tx, payee.ID, old, updated, payee.UpdatedByEmail); err != nil {
			return err
		}

		if err := tx.Take(payee, payee.ID).Error; err != nil {
			return fmt.Errorf("reload debt payment payee %d: %w", payee.ID, err)
		}
		return nil
	})
}

// DeletePayee removes the payee and logs it. Its transfers keep their
// snapshots and its change log stays. An unknown ID returns
// ErrPayeeNotFound.
func (d *Database) DeletePayee(ctx context.Context, id uint, email string) (models.DebtPaymentPayee, error) {
	var payee models.DebtPaymentPayee
	err := d.dbCtx(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		if payee, err = takePayee(tx, id); err != nil {
			return err
		}

		if err := tx.Delete(&payee).Error; err != nil {
			return fmt.Errorf("delete debt payment payee %d: %w", id, err)
		}

		return logPayeeChange(tx, id, payeeSnapshot(payee), nil, email)
	})

	return payee, err
}

// GetPayeeChanges returns the logged changes of a payee, deleted or not,
// newest first.
func (d *Database) GetPayeeChanges(ctx context.Context, id uint) ([]models.DebtPaymentPayeeChange, error) {
	var rows []models.DebtPaymentPayeeChange
	if err := d.dbCtx(ctx).Where("payee_id = ?", id).Order("id DESC").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("get changes of debt payment payee %d: %w", id, err)
	}

	return rows, nil
}

func takePayee(tx *gorm.DB, id uint) (models.DebtPaymentPayee, error) {
	var payee models.DebtPaymentPayee
	if err := tx.Take(&payee, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return models.DebtPaymentPayee{}, fmt.Errorf("payee %d: %w", id, ErrPayeeNotFound)
		}
		return models.DebtPaymentPayee{}, fmt.Errorf("get debt payment payee %d: %w", id, err)
	}

	return payee, nil
}

func payeeSnapshot(p models.DebtPaymentPayee) *models.PayeeSnapshot {
	return &models.PayeeSnapshot{Name: p.Name, BankBIC: p.BankBIC, AccountNumber: p.AccountNumber, AccountName: p.AccountName}
}

func logPayeeChange(tx *gorm.DB, id uint, old, updated *models.PayeeSnapshot, email string) error {
	change := models.DebtPaymentPayeeChange{
		PayeeID:        id,
		Old:            jsonOf(old),
		New:            jsonOf(updated),
		ChangedByEmail: email,
	}

	if err := tx.Create(&change).Error; err != nil {
		return fmt.Errorf("log change of debt payment payee %d: %w", id, err)
	}

	return nil
}
