package database

import (
	"fmt"
	"log/slog"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/turfaa/vmedis-proxy-api/database/models"
)

// gormConfig logs through slog, so statements logged while serving a request
// or running a job carry its trace ID. Only failed and slow statements are
// logged, never with their arguments.
func gormConfig() *gorm.Config {
	return &gorm.Config{
		Logger: logger.NewSlogLogger(slog.Default(), logger.Config{
			SlowThreshold:             time.Second,
			LogLevel:                  logger.Warn,
			IgnoreRecordNotFoundError: true,
			ParameterizedQueries:      true,
		}),
	}
}

// SqliteDB returns the sqlite database.
func SqliteDB(path string) (*gorm.DB, error) {
	db, err := gorm.Open(sqlite.Open(path), gormConfig())
	if err != nil {
		return nil, fmt.Errorf("open sqlite database: %w", err)
	}

	if err := AutoMigrate(db); err != nil {
		return nil, fmt.Errorf("auto migrate: %w", err)
	}

	return db, nil
}

// PostgresDB returns the postgres database.
func PostgresDB(dsn string) (*gorm.DB, error) {
	db, err := gorm.Open(postgres.Open(dsn), gormConfig())
	if err != nil {
		return nil, fmt.Errorf("open postgres database: %w", err)
	}

	if err := db.Exec(`
	DO $$ BEGIN
		CREATE TYPE token_state AS ENUM ('UNCHECKED', 'ACTIVE', 'EXPIRED');
	EXCEPTION
		WHEN duplicate_object THEN null;
	END $$;`).
		Error; err != nil {
		return nil, fmt.Errorf("create token_state enum: %w", err)
	}

	if err := AutoMigrate(db); err != nil {
		return nil, fmt.Errorf("auto migrate: %w", err)
	}

	createTrigramIndexes(db)

	return db, nil
}

// createTrigramIndexes adds the trigram indexes that let a drug search by part
// of the name or code ("contains", LOWER(column) LIKE '%...%') use an index.
// pg_trgm is a trusted extension, so the database's owner may create it. A
// failure only slows the search down, so it is logged, not returned.
func createTrigramIndexes(db *gorm.DB) {
	for _, statement := range []string{
		`CREATE EXTENSION IF NOT EXISTS pg_trgm`,
		`CREATE INDEX IF NOT EXISTS idx_drugs_name_trgm ON drugs USING gin (LOWER(name) gin_trgm_ops)`,
		`CREATE INDEX IF NOT EXISTS idx_drugs_vmedis_code_trgm ON drugs USING gin (LOWER(vmedis_code) gin_trgm_ops)`,
	} {
		if err := db.Exec(statement).Error; err != nil {
			slog.Warn("Failed to create the drug search's trigram indexes; drug search works without them, more slowly", "error", err)
			return
		}
	}
}

// AutoMigrate auto migrates available models.
func AutoMigrate(db *gorm.DB) error {
	availableModels := []interface{}{
		models.SaleStatistics{},
		models.Drug{},
		models.DrugUnit{},
		models.DrugStock{},
		models.Sale{},
		models.SaleUnit{},
		models.SaleReturn{},
		models.SaleReturnUnit{},
		models.StockOpname{},
		models.User{},
		models.InvoiceCalculator{},
		models.InvoiceComponent{},
		models.Procurement{},
		models.ProcurementUnit{},
		models.VmedisToken{},
		models.Shift{},
		models.RejectedDrug{},
		models.Supplier{},
		models.PurchaseOrder{},
		models.PurchaseOrderItem{},
		models.PurchaseOrderSequence{},
		models.JournalEntryRequest{},
		models.DrugRefreshJob{},
		models.SupplierBankAccount{},
		models.SupplierBankAccountChange{},
		models.DebtPaymentPayee{},
		models.DebtPaymentPayeeChange{},
		models.DebtPaymentFile{},
		models.DebtPaymentSequence{},
		models.DebtPaymentTransfer{},
		models.DebtPaymentTransferInvoice{},
		models.VmedisExplorerCall{},
	}

	for _, model := range availableModels {
		if err := db.AutoMigrate(model); err != nil {
			return fmt.Errorf("auto migrate %T: %w", model, err)
		}
	}

	if err := PrepopulateInvoiceCalculators(db); err != nil {
		return fmt.Errorf("prepopulate invoice calculators: %w", err)
	}

	return nil
}
