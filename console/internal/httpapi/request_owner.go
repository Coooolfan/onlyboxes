package httpapi

import (
	"context"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

type requestOwnerIDContextKey struct{}

func setRequestOwnerID(c *gin.Context, ownerID string) {
	if c == nil || c.Request == nil {
		return
	}
	trimmedOwnerID := strings.TrimSpace(ownerID)
	if trimmedOwnerID == "" {
		return
	}
	ctx := context.WithValue(c.Request.Context(), requestOwnerIDContextKey{}, trimmedOwnerID)
	c.Request = c.Request.WithContext(ctx)
}

func requestOwnerIDFromGin(c *gin.Context) string {
	if c == nil || c.Request == nil {
		return ""
	}
	return requestOwnerIDFromContext(c.Request.Context())
}

func requestOwnerIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	ownerID, _ := ctx.Value(requestOwnerIDContextKey{}).(string)
	return strings.TrimSpace(ownerID)
}

func requireRequestOwnerID(c *gin.Context) (string, bool) {
	ownerID := requestOwnerIDFromGin(c)
	if ownerID == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid or missing token"})
		c.Abort()
		return "", false
	}
	return ownerID, true
}
