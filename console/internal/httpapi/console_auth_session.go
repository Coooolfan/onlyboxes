package httpapi

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence/sqlc"
)

func (a *ConsoleAuth) hashSessionID(rawSessionID string) (string, error) {
	trimmed := strings.TrimSpace(rawSessionID)
	if trimmed == "" {
		return "", nil
	}
	if a == nil || a.db == nil || a.db.Hasher == nil {
		return "", ErrConsoleQueriesRequired
	}
	hashed := a.db.Hasher.Hash(trimmed)
	if hashed == "" {
		return "", ErrConsoleQueriesRequired
	}
	return hashed, nil
}

func (a *ConsoleAuth) newSessionToken(now time.Time) (string, string, time.Time, error) {
	sessionID, err := randomHex(32)
	if err != nil {
		return "", "", time.Time{}, err
	}
	hashedSessionID, err := a.hashSessionID(sessionID)
	if err != nil {
		return "", "", time.Time{}, err
	}
	return sessionID, hashedSessionID, now.Add(dashboardSessionTTL), nil
}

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
	now := nowFrom(a.nowFn)
	sessionID, hashedSessionID, expiresAt, err := a.newSessionToken(now)
	if err != nil {
		return "", time.Time{}, err
	}

	_, _ = a.queries.DeleteExpiredDashboardSessions(ctx, now.UnixMilli())
	if err := a.queries.InsertDashboardSession(ctx, sqlc.InsertDashboardSessionParams{
		SessionID:       hashedSessionID,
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
	hashedSessionID, err := a.hashSessionID(trimmedSessionID)
	if err != nil || hashedSessionID == "" {
		return SessionAccount{}, false
	}
	now := nowFrom(a.nowFn)

	row, err := a.queries.GetDashboardSessionAccount(ctx, hashedSessionID)
	if err != nil {
		return SessionAccount{}, false
	}
	if !time.UnixMilli(row.ExpiresAtUnixMs).After(now) {
		_ = a.queries.DeleteDashboardSessionByID(ctx, hashedSessionID)
		return SessionAccount{}, false
	}
	return normalizeSessionAccount(SessionAccount{
		AccountID: row.AccountID,
		Username:  row.Username,
		IsAdmin:   row.IsAdmin == 1,
	})
}

func (a *ConsoleAuth) deleteSession(ctx context.Context, sessionID string) error {
	if a == nil || a.queries == nil {
		return ErrConsoleQueriesRequired
	}
	trimmedSessionID := strings.TrimSpace(sessionID)
	if trimmedSessionID == "" {
		return nil
	}
	hashedSessionID, err := a.hashSessionID(trimmedSessionID)
	if err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return a.queries.DeleteDashboardSessionByID(ctx, hashedSessionID)
}

func (a *ConsoleAuth) deleteSessionsByAccountID(ctx context.Context, accountID string) error {
	if a == nil || a.queries == nil {
		return ErrConsoleQueriesRequired
	}
	normalizedAccountID := strings.TrimSpace(accountID)
	if normalizedAccountID == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return a.queries.DeleteDashboardSessionsByAccountID(ctx, normalizedAccountID)
}

func (a *ConsoleAuth) PruneExpiredDashboardSessions(ctx context.Context, now time.Time) (int, error) {
	if a == nil || a.queries == nil {
		return 0, ErrConsoleQueriesRequired
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if now.IsZero() {
		now = nowFrom(a.nowFn)
	}
	removed, err := a.queries.DeleteExpiredDashboardSessions(ctx, now.UnixMilli())
	if err != nil {
		return 0, err
	}
	return int(removed), nil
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
