package procurement

import (
	"fmt"
	"time"

	"github.com/turfaa/vmedis-proxy-api/database/models"
	"github.com/turfaa/vmedis-proxy-api/drug"
)

type DumpProcurementsRequest struct {
	StartDate string `json:"startDate"`
	EndDate   string `json:"endDate"`
}

func (r DumpProcurementsRequest) ExtractDates() (time.Time, time.Time, error) {
	if r.StartDate == "" || r.EndDate == "" {
		return time.Now().AddDate(0, 0, -14), time.Now(), nil
	}

	startDate, err := time.ParseInLocation(time.DateOnly, r.StartDate, time.Local)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("parse start date '%s': %w", r.StartDate, err)
	}

	endDate, err := time.ParseInLocation(time.DateOnly, r.EndDate, time.Local)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("parse end date '%s': %w", r.EndDate, err)
	}

	return startDate, endDate, nil
}

type RecommendationsResponse struct {
	Recommendations []Recommendation `json:"recommendations"`
	ComputedAt      time.Time        `json:"computedAt"`
}

// RecommendationStatus represents the state of procurement recommendation generation.
type RecommendationStatus string

const (
	// RecommendationStatusIdle means no procurement recommendation generation is in progress.
	RecommendationStatusIdle RecommendationStatus = "IDLE"
	// RecommendationStatusGenerating means procurement recommendations are currently being generated.
	RecommendationStatusGenerating RecommendationStatus = "GENERATING"
)

// RecommendationStatusResponse is the response schema for the procurement recommendation status API.
type RecommendationStatusResponse struct {
	Status RecommendationStatus `json:"status"`
}

type Recommendation struct {
	DrugStock    drug.WithStock `json:",embed"`
	FromSupplier string         `json:"fromSupplier,omitempty"`
	Procurement  drug.Stock     `json:"procurement"`
	Alternatives []drug.Stock   `json:"alternatives,omitempty"`
}

// InvoiceCalculatorsResponse is the response schema for the invoice calculators API.
type InvoiceCalculatorsResponse struct {
	Calculators []InvoiceCalculator `json:"calculators"`
}

// InvoiceCalculator represents an invoice calculator for a supplier.
type InvoiceCalculator struct {
	Supplier    string             `json:"supplier"`
	ShouldRound bool               `json:"shouldRound"`
	Components  []InvoiceComponent `json:"components"`
}

// FromDBInvoiceCalculator converts models.InvoiceCalculator to InvoiceCalculator.
func FromDBInvoiceCalculator(calculator models.InvoiceCalculator) InvoiceCalculator {
	components := make([]InvoiceComponent, len(calculator.Components))
	for i, component := range calculator.Components {
		components[i] = FromDBInvoiceComponent(component)
	}

	return InvoiceCalculator{
		Supplier:    calculator.Supplier,
		ShouldRound: calculator.ShouldRound,
		Components:  components,
	}
}

// InvoiceComponent represents an invoice component.
type InvoiceComponent struct {
	Name       string  `json:"name"`
	Multiplier float64 `json:"multiplier"`
}

// FromDBInvoiceComponent converts models.InvoiceComponent to InvoiceComponent.
func FromDBInvoiceComponent(component models.InvoiceComponent) InvoiceComponent {
	return InvoiceComponent{
		Name:       component.Name,
		Multiplier: component.Multiplier,
	}
}

type AggregatedProcurement struct {
	DrugName string  `json:"drugName"`
	Quantity float64 `json:"quantity"`
	Unit     string  `json:"unit"`
}

type LastDrugProcurementsRequest struct {
	DrugCode string `json:"drugCode" uri:"drug_code"`
	Limit    int    `json:"limit" form:"limit"`
}

// SupplierProcurementRecap is the recap of all procurements from one supplier
// within a time range.
type SupplierProcurementRecap struct {
	Supplier     string  `json:"supplier"`
	InvoiceCount int64   `json:"invoiceCount"`
	Total        float64 `json:"total"`
}

type DrugProcurement struct {
	CreatedAt      time.Time `json:"createdAt"`
	DrugCode       string    `json:"drugCode"`
	DrugName       string    `json:"drugName"`
	Amount         float64   `json:"amount"`
	Unit           string    `json:"unit"`
	TotalUnitPrice float64   `json:"totalUnitPrice"`

	InvoiceNumber string    `json:"invoiceNumber"`
	InvoiceDate   time.Time `json:"invoiceDate"`
	Supplier      string    `json:"supplier"`
}
