package drug

import (
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/turfaa/vmedis-proxy-api/auth"
	"github.com/turfaa/vmedis-proxy-api/cui"
	"github.com/turfaa/vmedis-proxy-api/money"
	"github.com/turfaa/vmedis-proxy-api/pkg2/gin2"

	"github.com/gin-gonic/gin"
)

// FormatColumns is the value of the `format` query parameter that makes
// GetDrugsV2 answer with price columns instead of sections.
const FormatColumns = "columns"

var (
	everyone      = []auth.Role{auth.RoleAdmin, auth.RoleStaff, auth.RoleReseller, auth.RoleGuest}
	adminAndStaff = []auth.Role{auth.RoleAdmin, auth.RoleStaff}
)

// priceColumn is one price a role may see. Both response formats are built
// from this list, so they always follow the same role rules.
type priceColumn struct {
	title string
	roles []auth.Role
	price func(Unit) float64
}

var priceColumns = []priceColumn{
	{"Harga Normal", everyone, func(u Unit) float64 { return u.PriceOne }},
	{"Harga Diskon", []auth.Role{auth.RoleAdmin, auth.RoleStaff, auth.RoleReseller}, func(u Unit) float64 { return u.PriceTwo }},
	{"Harga Resep", adminAndStaff, func(u Unit) float64 { return u.PriceThree }},
}

// GetDrugsV2 handles the display-ready get drugs request. By default each
// drug is a list of sections; with ?format=columns it is a row of price
// columns, stock and details instead.
func (h *ApiHandler) GetDrugsV2(c *gin.Context) {
	user := auth.FromGinContext(c)

	drugs, err := h.service.GetDrugs(c.Request.Context())
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to get drugs: %w", err))
		return
	}

	if c.Query("format") == FormatColumns {
		c.JSON(200, drugColumnsV2(user, drugs))
		return
	}

	c.JSON(200, DrugsResponseV2{Drugs: drugSectionsV2(user, drugs)})
}

func drugSectionsV2(user auth.User, drugs []Drug) []DrugsResponseV2_Drug {
	transformedDrugs := make([]DrugsResponseV2_Drug, len(drugs))
	for i, drug := range drugs {
		transformedDrugs[i] = drugSectionV2(user, drug)
	}

	return transformedDrugs
}

func drugSectionV2(user auth.User, drug Drug) DrugsResponseV2_Drug {
	sections := make([]Section, 0, 6)
	addSection := func(allowedRoles []auth.Role, title string, rows []string) {
		if slices.Contains(allowedRoles, user.Role) {
			sections = append(sections, Section{Title: title, Rows: rows})
		}
	}

	units := filterUnits(drug.Units)

	for _, column := range priceColumns {
		rows := make([]string, len(units))
		for i, unit := range units {
			rows[i] = fmt.Sprintf("%s / %s", money.FormatRupiah(column.price(unit)), unit.Unit)
			if unit.ConversionToParentUnit > 0 {
				rows[i] += fmt.Sprintf(" (%0.0f %s)", unit.ConversionToParentUnit, unit.ParentUnit)
			}
		}
		addSection(column.roles, column.title, rows)
	}

	addSection(everyone, "Sisa Stok", []string{stockText(drug)})

	for _, detail := range drugDetails(user, drug) {
		addSection(adminAndStaff, detail.Label, []string{detail.Value})
	}

	return DrugsResponseV2_Drug{
		VmedisCode: drug.VmedisCode,
		Name:       drug.Name,
		Sections:   sections,
	}
}

func drugColumnsV2(user auth.User, drugs []Drug) DrugsColumnsResponseV2 {
	visible := make([]priceColumn, 0, len(priceColumns))
	for _, column := range priceColumns {
		if slices.Contains(column.roles, user.Role) {
			visible = append(visible, column)
		}
	}

	titles := make([]string, len(visible))
	for i, column := range visible {
		titles[i] = column.title
	}

	rows := make([]DrugsColumnsResponseV2_Drug, len(drugs))
	for i, drug := range drugs {
		units := filterUnits(drug.Units)
		prices := make([]UnitPrices, len(units))
		for j, unit := range units {
			values := make([]string, len(visible))
			for k, column := range visible {
				values[k] = money.FormatRupiah(column.price(unit))
			}

			var detail string
			if unit.ConversionToParentUnit > 0 {
				detail = fmt.Sprintf("isi %0.0f %s", unit.ConversionToParentUnit, unit.ParentUnit)
			}

			prices[j] = UnitPrices{Unit: unit.Unit, UnitDetail: detail, Values: values}
		}

		tone := StockToneNormal
		if len(drug.Stocks) == 0 {
			tone = StockToneDanger
		}

		rows[i] = DrugsColumnsResponseV2_Drug{
			VmedisCode: drug.VmedisCode,
			Name:       drug.Name,
			Prices:     prices,
			Stock:      DrugStock{Text: stockText(drug), Tone: tone},
			Details:    drugDetails(user, drug),
		}
	}

	return DrugsColumnsResponseV2{PriceColumns: titles, Drugs: rows}
}

func stockText(drug Drug) string {
	if len(drug.Stocks) == 0 {
		return "Stok habis"
	}

	unitStrings := make([]string, len(drug.Stocks))
	for i, stock := range drug.Stocks {
		unitStrings[i] = stock.String()
	}

	return strings.Join(unitStrings, " ")
}

// drugDetails are the extra lines only ADMIN and STAFF see. Never nil, so
// other roles get an empty list in JSON rather than null.
func drugDetails(user auth.User, drug Drug) []cui.LabeledValue {
	if !slices.Contains(adminAndStaff, user.Role) {
		return []cui.LabeledValue{}
	}

	return []cui.LabeledValue{
		{Label: "Stok Minimum", Value: drug.MinimumStock.String()},
		{Label: "Kode Obat Vmedis", Value: drug.VmedisCode},
	}
}
