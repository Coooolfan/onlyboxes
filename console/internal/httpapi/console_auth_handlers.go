package httpapi

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence/sqlc"
	sqlite3 "modernc.org/sqlite/lib"
)

func (a *ConsoleAuth) Login(c *gin.Context) {
	var req loginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}

	account, ok := a.lookupAccount(c.Request.Context(), req.Username)
	if !ok || !a.verifyPassword(account, req.Password) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid username or password"})
		return
	}

	sessionAccount := SessionAccount{
		AccountID: strings.TrimSpace(account.AccountID),
		Username:  strings.TrimSpace(account.Username),
		IsAdmin:   account.IsAdmin == 1,
	}
	sessionID, expiresAt, err := a.createSession(c.Request.Context(), sessionAccount)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create session"})
		return
	}

	a.setSessionCookie(c, sessionID, expiresAt)
	c.JSON(http.StatusOK, a.sessionResponse(sessionAccount))
}

func (a *ConsoleAuth) Session(c *gin.Context) {
	account, ok := requireSessionAccount(c)
	if !ok {
		return
	}
	c.JSON(http.StatusOK, a.sessionResponse(account))
}

func (a *ConsoleAuth) Register(c *gin.Context) {
	if !a.registrationEnabled {
		c.JSON(http.StatusForbidden, gin.H{"error": errAccountRegistrationDisabled.Error()})
		return
	}

	account, ok := requireSessionAccount(c)
	if !ok {
		return
	}
	if !account.IsAdmin {
		c.JSON(http.StatusForbidden, gin.H{"error": "admin access required"})
		return
	}

	var req loginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}

	created, err := createAccountWithRetry(c.Request.Context(), a.queries, createAccountInput{
		Username: req.Username,
		Password: req.Password,
		IsAdmin:  false,
		Now:      nowFrom(a.nowFn),
	})
	if err != nil {
		switch {
		case errors.Is(err, errAccountUsernameRequired),
			errors.Is(err, errAccountUsernameTooLong),
			errors.Is(err, errAccountPasswordRequired):
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		case errors.Is(err, errAccountRegistrationConflict):
			c.JSON(http.StatusConflict, gin.H{"error": errAccountRegistrationConflict.Error()})
		default:
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create account"})
		}
		return
	}

	c.JSON(http.StatusCreated, registerAccountResponse{
		Account: SessionAccount{
			AccountID: created.AccountID,
			Username:  created.Username,
			IsAdmin:   created.IsAdmin,
		},
		CreatedAt: created.CreatedAt,
		UpdatedAt: created.UpdatedAt,
	})
}

func (a *ConsoleAuth) ChangePassword(c *gin.Context) {
	sessionAccount, ok := requireSessionAccount(c)
	if !ok {
		return
	}

	var req changePasswordRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}

	currentPassword := strings.TrimSpace(req.CurrentPassword)
	if currentPassword == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": errAccountCurrentPasswordRequired.Error()})
		return
	}
	newPassword := strings.TrimSpace(req.NewPassword)
	if newPassword == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": errAccountNewPasswordRequired.Error()})
		return
	}

	accountID := strings.TrimSpace(sessionAccount.AccountID)
	accountRecord, err := a.queries.GetAccountByID(c.Request.Context(), accountID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			if delErr := a.deleteSessionsByAccountID(c.Request.Context(), accountID); delErr != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to update password"})
				return
			}
			a.clearSessionCookie(c)
			c.JSON(http.StatusUnauthorized, gin.H{"error": "authentication required"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to update password"})
		return
	}
	if !a.verifyPassword(accountRecord, currentPassword) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": errAccountCurrentPasswordInvalid.Error()})
		return
	}

	newPasswordHash, err := hashDashboardPassword(newPassword)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to update password"})
		return
	}

	if a.db == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to update password"})
		return
	}

	now := nowFrom(a.nowFn)
	sessionID, hashedSessionID, expiresAt, err := a.newSessionToken(now)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to refresh session"})
		return
	}

	renewedAccountID := strings.TrimSpace(accountRecord.AccountID)
	txErr := a.db.WithTx(c.Request.Context(), func(q *sqlc.Queries) error {
		updatedRows, err := q.UpdateAccountPasswordByID(c.Request.Context(), sqlc.UpdateAccountPasswordByIDParams{
			PasswordHash:    newPasswordHash,
			HashAlgo:        dashboardPasswordHashAlgo,
			UpdatedAtUnixMs: now.UnixMilli(),
			AccountID:       accountID,
		})
		if err != nil {
			return err
		}
		if updatedRows == 0 {
			return errAccountNotFound
		}
		if err := q.DeleteDashboardSessionsByAccountID(c.Request.Context(), renewedAccountID); err != nil {
			return err
		}
		return q.InsertDashboardSession(c.Request.Context(), sqlc.InsertDashboardSessionParams{
			SessionID:       hashedSessionID,
			AccountID:       renewedAccountID,
			ExpiresAtUnixMs: expiresAt.UnixMilli(),
			CreatedAtUnixMs: now.UnixMilli(),
		})
	})
	if txErr != nil {
		if errors.Is(txErr, errAccountNotFound) {
			if delErr := a.deleteSessionsByAccountID(c.Request.Context(), accountID); delErr != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to update password"})
				return
			}
			a.clearSessionCookie(c)
			c.JSON(http.StatusUnauthorized, gin.H{"error": "authentication required"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to update password"})
		return
	}

	a.setSessionCookie(c, sessionID, expiresAt)
	c.Status(http.StatusNoContent)
}

func (a *ConsoleAuth) ListAccounts(c *gin.Context) {
	page, pageSize, ok := parsePaginationQuery(c, 20, true)
	if !ok {
		return
	}

	total, err := a.queries.CountAccounts(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to list accounts"})
		return
	}

	offset := (page - 1) * pageSize
	records, err := a.queries.ListAccountsPage(c.Request.Context(), sqlc.ListAccountsPageParams{
		Limit:  int64(pageSize),
		Offset: int64(offset),
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to list accounts"})
		return
	}

	items := make([]accountListItem, 0, len(records))
	for _, record := range records {
		items = append(items, accountListItem{
			AccountID: strings.TrimSpace(record.AccountID),
			Username:  strings.TrimSpace(record.Username),
			IsAdmin:   record.IsAdmin == 1,
			CreatedAt: time.UnixMilli(record.CreatedAtUnixMs),
			UpdatedAt: time.UnixMilli(record.UpdatedAtUnixMs),
		})
	}

	c.JSON(http.StatusOK, pagedResponse[accountListItem]{
		Items:    items,
		Total:    int(total),
		Page:     page,
		PageSize: pageSize,
	})
}

func (a *ConsoleAuth) DeleteAccount(c *gin.Context) {
	currentAccount, ok := requireSessionAccount(c)
	if !ok {
		return
	}

	targetAccountID := strings.TrimSpace(c.Param("account_id"))
	if targetAccountID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "account_id is required"})
		return
	}
	if targetAccountID == strings.TrimSpace(currentAccount.AccountID) {
		c.JSON(http.StatusForbidden, gin.H{"error": errAccountDeleteSelfForbidden.Error()})
		return
	}

	deletedRows, err := a.queries.DeleteNonAdminAccountByID(c.Request.Context(), targetAccountID)
	if err != nil {
		if isSQLiteErrorCode(err, sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY, sqlite3.SQLITE_CONSTRAINT_TRIGGER) {
			c.JSON(http.StatusConflict, gin.H{"error": "account still owns persistent volumes"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to delete account"})
		return
	}
	if deletedRows == 0 {
		record, lookupErr := a.queries.GetAccountByID(c.Request.Context(), targetAccountID)
		if lookupErr != nil {
			if errors.Is(lookupErr, sql.ErrNoRows) {
				c.JSON(http.StatusNotFound, gin.H{"error": errAccountNotFound.Error()})
				return
			}
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to delete account"})
			return
		}
		if record.IsAdmin == 1 {
			c.JSON(http.StatusForbidden, gin.H{"error": errAccountDeleteAdminForbidden.Error()})
			return
		}
		c.JSON(http.StatusNotFound, gin.H{"error": errAccountNotFound.Error()})
		return
	}

	if a.onAccountDeleted != nil {
		a.onAccountDeleted(targetAccountID)
	}
	c.Status(http.StatusNoContent)
}

func (a *ConsoleAuth) Logout(c *gin.Context) {
	if sessionID, err := c.Cookie(dashboardSessionCookieName); err == nil {
		if err := a.deleteSession(c.Request.Context(), sessionID); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to delete session"})
			return
		}
	}

	a.clearSessionCookie(c)
	c.Status(http.StatusNoContent)
}

func (a *ConsoleAuth) RequireAuth(apiKeyAuth *APIKeyAuth) gin.HandlerFunc {
	return func(c *gin.Context) {
		token, hasBearer := parseBearerToken(c.GetHeader(trustedTokenHeader))
		if hasBearer {
			if isJITToken(token) {
				// MCP-channel JIT tokens are rejected on dashboard endpoints.
				abortUnauthorized(c, "invalid or missing api key")
				return
			}
			if isDashboardJITToken(token) {
				if a.dashboardJITVerifier == nil || a.db == nil {
					abortUnauthorized(c, "invalid or missing api key")
					return
				}
				identity, ok := a.dashboardJITVerifier.verify(token)
				if !ok {
					abortUnauthorized(c, "invalid or missing api key")
					return
				}
				account, ok := ensureJITAccount(c.Request.Context(), a.db, a.nowFn, identity)
				if !ok {
					abortUnauthorized(c, "invalid or missing api key")
					return
				}
				if !setRequestSessionAccount(c, SessionAccount{
					AccountID: strings.TrimSpace(account.AccountID),
					Username:  strings.TrimSpace(account.Username),
					IsAdmin:   false,
				}) {
					abortUnauthorized(c, "invalid or missing api key")
					return
				}
				c.Set(requestAuthMethodGinKey, requestAuthMethodDashboardJIT)
				c.Next()
				return
			}
			if apiKeyAuth == nil {
				abortUnauthorized(c, "invalid or missing api key")
				return
			}

			record, ok := apiKeyAuth.lookupAPIKey(c.Request.Context(), token)
			if !ok {
				abortUnauthorized(c, "invalid or missing api key")
				return
			}

			accountRecord, err := a.queries.GetAccountByID(c.Request.Context(), strings.TrimSpace(record.AccountID))
			if err != nil {
				abortUnauthorized(c, "invalid or missing api key")
				return
			}

			if !setRequestSessionAccount(c, SessionAccount{
				AccountID: strings.TrimSpace(accountRecord.AccountID),
				Username:  strings.TrimSpace(accountRecord.Username),
				IsAdmin:   accountRecord.IsAdmin == 1,
			}) {
				abortUnauthorized(c, "invalid or missing api key")
				return
			}
			c.Set(requestAuthMethodGinKey, requestAuthMethodAPIKey)
			c.Next()
			return
		}

		sessionID, err := c.Cookie(dashboardSessionCookieName)
		if err != nil || strings.TrimSpace(sessionID) == "" {
			abortUnauthorized(c, "authentication required")
			return
		}

		sessionAccount, ok := a.sessionState(c.Request.Context(), sessionID)
		if !ok {
			a.clearSessionCookie(c)
			abortUnauthorized(c, "authentication required")
			return
		}

		if !setRequestSessionAccount(c, sessionAccount) {
			a.clearSessionCookie(c)
			abortUnauthorized(c, "authentication required")
			return
		}
		c.Set(requestAuthMethodGinKey, requestAuthMethodCookie)
		c.Next()
	}
}

func (a *ConsoleAuth) RequireCookieSession() gin.HandlerFunc {
	return func(c *gin.Context) {
		switch strings.TrimSpace(c.GetString(requestAuthMethodGinKey)) {
		case requestAuthMethodCookie:
			c.Next()
		case requestAuthMethodAPIKey:
			c.JSON(http.StatusForbidden, gin.H{"error": "this endpoint requires cookie session authentication"})
			c.Abort()
		default:
			abortUnauthorized(c, "authentication required")
		}
	}
}

func (a *ConsoleAuth) RequireAdmin() gin.HandlerFunc {
	return func(c *gin.Context) {
		account, ok := requireSessionAccount(c)
		if !ok {
			return
		}
		if !account.IsAdmin {
			c.JSON(http.StatusForbidden, gin.H{"error": "admin access required"})
			c.Abort()
			return
		}
		c.Next()
	}
}
