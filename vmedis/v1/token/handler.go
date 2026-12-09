package token

import (
	"context"
	"fmt"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/turfaa/vmedis-proxy-api/cui"
	"github.com/turfaa/vmedis-proxy-api/database/models"
	"github.com/turfaa/vmedis-proxy-api/pkg2/gin2"
	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
	"github.com/turfaa/vmedis-proxy-api/pkg2/time2"
)

type Handler struct {
	service *Service
}

func NewHandler(service *Service) *Handler {
	return &Handler{service: service}
}

func (h *Handler) GetTokens(c *gin.Context) {
	tokens, err := h.service.GetTokens(c.Request.Context())
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to get tokens: %w", err))
		return
	}

	c.JSON(200, h.transformTokensToTable(tokens))
}

func (h *Handler) transformTokensToTable(tokens []models.VmedisToken) cui.Table {
	header := []string{
		"No",
		"Diinput",
		"Terakhir Diperbarui",
		"Token",
		"Status",
		"Versi",
	}

	rows := make([]cui.Row, len(tokens))
	for i, token := range tokens {
		rows[i] = cui.Row{
			ID: strconv.FormatUint(uint64(token.ID), 10),
			Columns: []string{
				strconv.Itoa(i + 1),
				time2.FormatDateTime(token.CreatedAt),
				time2.FormatDateTime(token.UpdatedAt),
				token.Token,
				token.State.String(),
				formatVersion(token.Version),
			},
		}
	}

	return cui.Table{
		Header: header,
		Rows:   rows,
	}
}

// formatVersion formats a token version for display. The version is unknown
// until the token is refreshed.
func formatVersion(version models.TokenVersion) string {
	if version == models.TokenVersionUnknown {
		return "-"
	}

	return version.String()
}

func (h *Handler) InsertToken(c *gin.Context) {
	var request InsertTokenRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(400, gin.H{
			"error": fmt.Sprintf("failed to parse request: %s", err),
		})
		return
	}

	if err := h.service.InsertToken(c.Request.Context(), request.Token); err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to insert token: %w", err))
		return
	}

	c.JSON(200, gin.H{
		"message": "Token inserted successfully",
	})
}

func (h *Handler) DeleteToken(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(400, gin.H{
			"error": fmt.Sprintf("failed to parse id: %s", err),
		})
		return
	}

	if err := h.service.DeleteToken(c.Request.Context(), uint(id)); err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to delete token: %w", err))
		return
	}

	c.JSON(200, gin.H{
		"message": "Token deleted successfully",
	})
}

func (h *Handler) DeleteExpiredTokens(c *gin.Context) {
	deleted, err := h.service.DeleteExpiredTokens(c.Request.Context())
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to delete expired tokens: %w", err))
		return
	}

	c.JSON(200, gin.H{
		"message": fmt.Sprintf("%d expired tokens deleted successfully", deleted),
		"deleted": deleted,
	})
}

func (h *Handler) RefreshTokens(c *gin.Context) {
	// The dump outlives the request: keep its trace, not its cancellation.
	ctx := context.WithoutCancel(c.Request.Context())
	go func() {
		if err := h.service.RefreshTokens(ctx); err != nil {
			telemetry.Printf(ctx, "Failed to refresh tokens: %s", err)
		}
	}()

	c.JSON(200, gin.H{
		"message": "refreshing tokens",
	})
}

func (h *Handler) GetRefreshStatus(c *gin.Context) {
	status, err := h.service.GetRefreshStatus(c.Request.Context())
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to get token refresh status: %w", err))
		return
	}

	c.JSON(200, RefreshStatusResponse{Status: status})
}
