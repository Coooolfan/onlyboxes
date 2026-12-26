package httpapi

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence/sqlc"
)

func (a *ConsoleAuth) createSession(ctx context.Context, account SessionAccount) (string, time.Time, error) {
	if a == nil || a.queries == nil {
		return "", time.Time{}, ErrConsoleQueriesRequired
	}
	if ctx == nil {
		ctx = context.Background()
	}
	accountID := strings.TrimSpace(account.AccountID)
	if accountID == "" {
		return "", time.Time{}, errAccountNotFound
	}
	sessionID, err := randomHex(32)
	if err != nil {
		return "", time.Time{}, err
	}
	now := nowFrom(a.nowFn)
	expiresAt := now.Add(dashboardSessionTTL)

	_, _ = a.queries.DeleteExpiredDashboardSessions(ctx, now.UnixMilli())
	if err := a.queries.InsertDashboardSession(ctx, sqlc.InsertDashboardSessionParams{
		SessionID:       sessionID,
		AccountID:       accountID,
		ExpiresAtUnixMs: expiresAt.UnixMilli(),
		CreatedAtUnixMs: now.UnixMilli(),
	}); err != nil {
		return "", time.Time{}, err
	}

	return sessionID, expiresAt, nil
}

func (a *ConsoleAuth) sessionState(ctx context.Context, sessionID string) (SessionAccount, bool) {
	if a == nil || a.queries == nil {
		return SessionAccount{}, false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	trimmedSessionID := strings.TrimSpace(sessionID)
	if trimmedSessionID == "" {
		return SessionAccount{}, false
	}
	now := nowFrom(a.nowFn)

	row, err := a.queries.GetDashboardSessionAccount(ctx, trimmedSessionID)
	if err != nil {
		return SessionAccount{}, false
	}
	if !time.UnixMilli(row.ExpiresAtUnixMs).After(now) {
		_ = a.queries.DeleteDashboardSessionByID(ctx, trimmedSessionID)
		return SessionAccount{}, false
	}
	return normalizeSessionAccount(SessionAccount{
		AccountID: row.AccountID,
		Username:  row.Username,
		IsAdmin:   row.IsAdmin == 1,
	})
}

func (a *ConsoleAuth) deleteSession(ctx context.Context, sessionID string) {
	if a == nil || a.queries == nil {
		return
	}
	trimmedSessionID := strings.TrimSpace(sessionID)
	if trimmedSessionID == "" {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	_ = a.queries.DeleteDashboardSessionByID(ctx, trimmedSessionID)
}

func (a *ConsoleAuth) deleteSessionsByAccountID(ctx context.Context, accountID string) {
	if a == nil || a.queries == nil {
		return
	}
	normalizedAccountID := strings.TrimSpace(accountID)
	if normalizedAccountID == "" {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	_ = a.queries.DeleteDashboardSessionsByAccountID(ctx, normalizedAccountID)
}

func (a *ConsoleAuth) setSessionCookie(c *gin.Context, sessionID string, expiresAt time.Time) {
	writeSessionCookie(c, sessionID, dashboardSessionMaxAgeSec, expiresAt)
}

func (a *ConsoleAuth) clearSessionCookie(c *gin.Context) {
	writeSessionCookie(c, "", -1, time.Unix(0, 0))
}

func writeSessionCookie(c *gin.Context, value string, maxAge int, expires time.Time) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     dashboardSessionCookieName,
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
		Expires:  expires,
		Secure:   requestIsTLS(c.Request),
	})
}

func normalizeSessionAccount(account SessionAccount) (SessionAccount, bool) {
	account.AccountID = strings.TrimSpace(account.AccountID)
	account.Username = strings.TrimSpace(account.Username)
	if account.AccountID == "" || account.Username == "" {
		return SessionAccount{}, false
	}
	return account, true
}

func setRequestSessionAccount(c *gin.Context, account SessionAccount) bool {
	if c == nil {
		return false
	}
	normalized, ok := normalizeSessionAccount(account)
	if !ok {
		return false
	}
	c.Set(requestAccountGinKey, normalized)
	return true
}

func requestSessionAccountFromGin(c *gin.Context) (SessionAccount, bool) {
	if c == nil {
		return SessionAccount{}, false
	}
	if value, ok := c.Get(requestAccountGinKey); ok {
		if account, ok := value.(SessionAccount); ok {
			return normalizeSessionAccount(account)
		}
	}
	return SessionAccount{}, false
}

func abortUnauthorized(c *gin.Context, message string) {
	c.JSON(http.StatusUnauthorized, gin.H{"error": message})
	c.Abort()
}

func requireSessionAccount(c *gin.Context) (SessionAccount, bool) {
	account, ok := requestSessionAccountFromGin(c)
	if !ok {
		abortUnauthorized(c, "authentication required")
		return SessionAccount{}, false
	}
	return account, true
}

func requestIsTLS(r *http.Request) bool {
	if r == nil {
		return false
	}
	if r.TLS != nil {
		return true
	}
	first, _, _ := strings.Cut(r.Header.Get("X-Forwarded-Proto"), ",")
	return strings.EqualFold(strings.TrimSpace(first), "https")
}
