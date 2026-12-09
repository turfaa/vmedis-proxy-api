package gin2

import "github.com/gin-gonic/gin"

// RespondError responds with {"error": err.Error()} and attaches err to the
// request, so the request's log line and span carry it
// (telemetry.GinMiddleware). Use it instead of c.JSON for error responses:
// the body alone is not logged.
func RespondError(c *gin.Context, status int, err error) {
	_ = c.Error(err)
	c.JSON(status, gin.H{"error": err.Error()})
}
