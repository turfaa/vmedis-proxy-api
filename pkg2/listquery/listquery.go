// Package listquery parses the query parameters shared by the paginated,
// searchable list endpoints, and builds the SQL pieces they need.
package listquery

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
)

const (
	DefaultPageSize = 50
	MaxPageSize     = 200
)

// Query is a parsed list request.
type Query struct {
	// Search is the trimmed free-text search, empty for none.
	Search   string
	Page     int
	PageSize int
}

// Offset is the number of rows before the page.
func (q Query) Offset() int {
	return (q.Page - 1) * q.PageSize
}

// Parse reads the q, page and pageSize query parameters. A missing page is
// the first page, a missing page size is DefaultPageSize.
func Parse(c *gin.Context) (Query, error) {
	query := Query{
		Search:   strings.TrimSpace(c.Query("q")),
		Page:     1,
		PageSize: DefaultPageSize,
	}

	if raw := c.Query("page"); raw != "" {
		page, err := strconv.Atoi(raw)
		if err != nil || page < 1 {
			return Query{}, fmt.Errorf("page must be a positive integer, got %q", raw)
		}
		query.Page = page
	}

	if raw := c.Query("pageSize"); raw != "" {
		pageSize, err := strconv.Atoi(raw)
		if err != nil || pageSize < 1 || pageSize > MaxPageSize {
			return Query{}, fmt.Errorf("pageSize must be between 1 and %d, got %q", MaxPageSize, raw)
		}
		query.PageSize = pageSize
	}

	return query, nil
}

// Values returns the non-empty values of a repeated query parameter, e.g.
// ["TUNAI", "QRIS"] for ?payment=TUNAI&payment=QRIS.
func Values(c *gin.Context, key string) []string {
	var values []string
	for _, value := range c.QueryArray(key) {
		if value = strings.TrimSpace(value); value != "" {
			values = append(values, value)
		}
	}

	return values
}

// ContainsPattern returns a LIKE pattern matching text that contains s, case
// insensitively when compared against LOWER(column), with LIKE's wildcards
// in s escaped by a backslash. Use it with "LOWER(column) LIKE ? ESCAPE '\'".
func ContainsPattern(s string) string {
	escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(strings.ToLower(s))
	return "%" + escaped + "%"
}
