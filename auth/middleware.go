package auth

import (
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/turfaa/vmedis-proxy-api/pkg2/gin2"
)

const (
	emailHeader = "X-Email"
	userCtxKey  = "apotek-api-user"
)

var (
	guestUser = User{
		Email: "guest@auliafarma.com",
		Role:  RoleGuest,
	}
)

func GinMiddleware(service *Service) gin.HandlerFunc {
	return func(c *gin.Context) {
		email := c.GetHeader(emailHeader)
		if email == "" {
			SetGinContext(c, guestUser)
			c.Next()
			return
		}

		user, err := service.GetOrCreateUser(c.Request.Context(), email)
		if err != nil {
			gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to get or create user: %w", err))
			c.Abort()
			return
		}

		SetGinContext(c, user)
		c.Next()
	}
}

func FromGinContext(ctx *gin.Context) User {
	userAny, ok := ctx.Get(userCtxKey)
	if !ok {
		return guestUser
	}

	user, ok := userAny.(User)
	if !ok {
		return guestUser
	}

	return user
}

func SetGinContext(ctx *gin.Context, user User) {
	ctx.Set(userCtxKey, user)
}
