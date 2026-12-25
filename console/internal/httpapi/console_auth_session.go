package httpapi

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

func (a *ConsoleAuth) createSession(account SessionAccount) (string, time.Time, error) {
	sessionID, err := randomHex(32)
	if err != nil {
		return "", time.Time{}, err
	}
	now := time.Now()
	if a != nil && a.nowFn != nil {
		now = a.nowFn()
	}
	expiresAt := now.Add(dashboardSessionTTL)

	a.sessionMu.Lock()
	defer a.sessionMu.Unlock()
	a.sessions[sessionID] = accountSessionState{
		Account:   account,
		ExpiresAt: expiresAt,
	}

	return sessionID, expiresAt, nil
}

func (a *ConsoleAuth) sessionState(sessionID string) (accountSessionState, bool) {
	now := time.Now()
	if a != nil && a.nowFn != nil {
		now = a.nowFn()
	}

	a.sessionMu.Lock()
	defer a.sessionMu.Unlock()

	state, ok := a.sessions[sessionID]
	if !ok {
		return accountSessionState{}, false
	}
	if !state.ExpiresAt.After(now) {
		delete(a.sessions, sessionID)
		return accountSessionState{}, false
	}
	return state, true
}

func (a *ConsoleAuth) deleteSession(sessionID string) {
	a.sessionMu.Lock()
	defer a.sessionMu.Unlock()
	delete(a.sessions, sessionID)
}

func (a *ConsoleAuth) deleteSessionsByAccountID(accountID string) {
	normalizedAccountID := strings.TrimSpace(accountID)
	if normalizedAccountID == "" {
		return
	}

	a.sessionMu.Lock()
	defer a.sessionMu.Unlock()

	for sessionID, sessionState := range a.sessions {
		if strings.TrimSpace(sessionState.Account.AccountID) == normalizedAccountID {
			delete(a.sessions, sessionID)
		}
	}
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
	if c.Request != nil {
		ctx := context.WithValue(c.Request.Context(), accountContextKey{}, normalized)
		c.Request = c.Request.WithContext(ctx)
	}
	return true
}

func requestSessionAccountFromContext(ctx context.Context) (SessionAccount, bool) {
	if ctx == nil {
		return SessionAccount{}, false
	}
	account, ok := ctx.Value(accountContextKey{}).(SessionAccount)
	if !ok {
		return SessionAccount{}, false
	}
	return normalizeSessionAccount(account)
}

func requestSessionAccountFromGin(c *gin.Context) (SessionAccount, bool) {
	if c == nil {
		return SessionAccount{}, false
	}
	if value, ok := c.Get(requestAccountGinKey); ok {
		if account, ok := value.(SessionAccount); ok {
			if normalized, valid := normalizeSessionAccount(account); valid {
				return normalized, true
			}
		}
	}
	if c.Request != nil {
		return requestSessionAccountFromContext(c.Request.Context())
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

	forwardedProto := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))
	if forwardedProto == "" {
		return false
	}

	parts := strings.Split(forwardedProto, ",")
	if len(parts) == 0 {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(parts[0]), "https")
}
