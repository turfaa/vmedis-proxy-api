package models

import (
	"time"

	"gorm.io/gorm"
)

// SaleReturn is a returned sale (retur penjualan) copied from Vmedis: drugs a
// buyer brought back and the money given back. The original sale keeps its
// full total; a return counts on the day it was made.
type SaleReturn struct {
	ID        uint           `gorm:"primarykey"`
	CreatedAt time.Time      `gorm:"index"`
	UpdatedAt time.Time      `gorm:"index"`
	DeletedAt gorm.DeletedAt `gorm:"index"`

	// VmedisID is the return's id in Vmedis (retpjoid). It stays unique
	// across soft-deleted returns, so a return that reappears is revived.
	VmedisID int `gorm:"unique"`
	// Number is the return's own number in Vmedis (retpjno).
	Number string
	// SaleVmedisID is the returned sale's id in Vmedis (pjid), the same as
	// Sale.VmedisID. It links the return to the sale even when our copy of
	// the sale has a "-2"-suffixed invoice number.
	SaleVmedisID int `gorm:"index"`
	// InvoiceNumber is the returned sale's number as Vmedis shows it.
	InvoiceNumber      string    `gorm:"index"`
	ReturnedAt         time.Time `gorm:"index"`
	Shift              string    `gorm:"index"`
	Cashier            string    `gorm:"index"`
	PrescriptionNumber string
	PatientName        string
	Doctor             string
	// SalePayment is how the sale was paid, RefundPayment how the money was
	// given back (e.g. "TUNAI").
	SalePayment   string
	RefundPayment string `gorm:"index"`
	Discount      float64
	Tax           float64
	Total         float64

	Units []SaleReturnUnit `gorm:"foreignKey:SaleReturnVmedisID;references:VmedisID"`
}

// SaleReturnUnit is one returned line of a SaleReturn.
type SaleReturnUnit struct {
	ID        uint `gorm:"primarykey"`
	CreatedAt time.Time
	UpdatedAt time.Time
	DeletedAt gorm.DeletedAt `gorm:"index"`

	// VmedisID is the line's id in Vmedis (retdpjoid).
	VmedisID           int `gorm:"unique"`
	SaleReturnVmedisID int `gorm:"index"`
	// SaleUnitVmedisID is the returned sale line's id in Vmedis (pjdid).
	SaleUnitVmedisID int
	// SaleIDInSale is the matched line of our copy of the sale
	// (SaleUnit.IDInSale): the only line of the sale with the same drug code,
	// unit, batch and price. Nil when none or several match.
	SaleIDInSale  *int
	DrugCode      string `gorm:"index"`
	DrugName      string
	Batch         string
	ExpiresAt     *time.Time
	Amount        float64
	Unit          string
	UnitPrice     float64
	PriceCategory string
	Discount      float64
	// Tuslah and Embalase are as vmedis' return report has them, which can
	// differ from the sale line's; Total is vmedis' own.
	Tuslah   float64
	Embalase float64
	Total    float64
}
