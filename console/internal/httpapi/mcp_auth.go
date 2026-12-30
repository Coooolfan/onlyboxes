package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/gin-gonic/gin"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence/sqlc"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

const (
	trustedTokenHeader = "Authorization"
	bearerTokenScheme  = "Bearer"
	defaultTokenQuery  = "token"

	credentialKindMCPToken = "mcp_token"
	credentialKindAPIKey   = "api_key"
	trustedTokenLabel      = "token"
)

const (
	maxTrustedTokenLength    = 256
	generatedTokenPrefix     = "obx_"
	generatedTokenByteLength = 32
	tokenIDPrefix            = "tok_"
	tokenIDByteLength        = 16
)

var (
	errCredentialNameRequired      = errors.New("name is required")
	errCredentialNameTooLong       = errors.New("name length must be <= 64")
	errCredentialNameConflict      = errors.New("name already exists")
	errCredentialValueConflict     = errors.New("already exists")
	errCredentialNotFound          = errors.New("not found")
	errCredentialGenerateFailed    = errors.New("failed to generate")
	errTrustedTokenValueRequired   = errors.New("token is required")
	errTrustedTokenValueTooLong    = errors.New("token length must be <= 256")
	errTrustedTokenValueWhitespace = errors.New("token must not contain whitespace")
	ErrMCPPersistenceDBRequired    = errors.New("mcp auth requires non-nil persistence db")
)

type trustedTokenItem struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	TokenMasked string    `json:"token_masked"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type createTrustedTokenRequest struct {
	Name  string  `json:"name"`
	Token *string `json:"token,omitempty"`
}

type createTrustedTokenResponse struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Token       string    `json:"token"`
	TokenMasked string    `json:"token_masked"`
	Generated   bool      `json:"generated"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type MCPAuth struct {
	db          *persistence.DB
	queries     *sqlc.Queries
	hasher      *persistence.Hasher
	jitVerifier *jitTokenVerifier
	tokenQuery  string
	nowFn       func() time.Time
}

func NewMCPAuthWithPersistence(db *persistence.DB) (*MCPAuth, error) {
	if db == nil {
		return nil, ErrMCPPersistenceDBRequired
	}
	return &MCPAuth{
		db:         db,
		queries:    db.Queries,
		hasher:     db.Hasher,
		tokenQuery: defaultTokenQuery,
		nowFn:      time.Now,
	}, nil
}

func (a *MCPAuth) SetTokenQueryParam(name string) {
	if a == nil {
		return
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = defaultTokenQuery
	}
	a.tokenQuery = name
}

func (a *MCPAuth) RequireToken() gin.HandlerFunc {
	return a.requireToken(false)
}

func (a *MCPAuth) RequireTokenWithQueryFallback() gin.HandlerFunc {
	return a.requireToken(true)
}

func (a *MCPAuth) requireToken(allowQueryFallback bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		token, ok := parseBearerToken(c.GetHeader(trustedTokenHeader))
		if !ok && allowQueryFallback {
			token = strings.TrimSpace(c.Query(a.tokenQueryParam()))
			ok = token != ""
		}
		if !ok || a == nil || a.hasher == nil {
			abortUnauthorized(c, "invalid or missing token")
			return
		}

		// JIT tokens are a parallel bearer-auth path for execution/MCP APIs.
		// They authenticate by signature and derive account ownership directly,
		// without requiring an access_credentials lookup.
		if isJITToken(token) {
			identity, ok := a.verifyAndEnsureJITAccount(c.Request.Context(), token)
			if !ok {
				abortUnauthorized(c, "invalid or missing token")
				return
			}
			setRequestOwnerID(c, identity.AccountID)
			c.Next()
			return
		}

		record, ok := lookupAccessCredentialByHash(c.Request.Context(), a.queries, a.hasher, credentialKindMCPToken, token)
		if !ok {
			abortUnauthorized(c, "invalid or missing token")
			return
		}
		setRequestOwnerID(c, strings.TrimSpace(record.AccountID))
		c.Next()
	}
}

func (a *MCPAuth) tokenQueryParam() string {
	if a == nil || strings.TrimSpace(a.tokenQuery) == "" {
		return defaultTokenQuery
	}
	return strings.TrimSpace(a.tokenQuery)
}

func parseBearerToken(value string) (string, bool) {
	parts := strings.Fields(value)
	if len(parts) != 2 || !strings.EqualFold(parts[0], bearerTokenScheme) {
		return "", false
	}
	return parts[1], true
}

func (a *MCPAuth) ListTokens(c *gin.Context) {
	var queries *sqlc.Queries
	if a != nil {
		queries = a.queries
	}
	listAccessCredentials(c, queries, credentialKindMCPToken, trustedTokenLabel, func(record sqlc.AccessCredential) trustedTokenItem {
		return trustedTokenItem{
			ID:          record.CredentialID,
			Name:        record.Name,
			TokenMasked: record.SecretMasked,
			CreatedAt:   time.UnixMilli(record.CreatedAtUnixMs),
			UpdatedAt:   time.UnixMilli(record.UpdatedAtUnixMs),
		}
	})
}

func (a *MCPAuth) CreateToken(c *gin.Context) {
	account, ok := requireSessionAccount(c)
	if !ok {
		return
	}
	if a == nil || a.queries == nil || a.hasher == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "token store is unavailable"})
		return
	}

	req := createTrustedTokenRequest{}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}

	record, err := a.createToken(c.Request.Context(), account.AccountID, req.Name, req.Token)
	if err != nil {
		switch {
		case errors.Is(err, errCredentialNameRequired),
			errors.Is(err, errCredentialNameTooLong),
			errors.Is(err, errTrustedTokenValueRequired),
			errors.Is(err, errTrustedTokenValueTooLong),
			errors.Is(err, errTrustedTokenValueWhitespace):
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		case errors.Is(err, errCredentialNameConflict),
			errors.Is(err, errCredentialValueConflict):
			c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		default:
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create token"})
		}
		return
	}

	c.JSON(http.StatusCreated, createTrustedTokenResponse{
		ID:          record.id,
		Name:        record.name,
		Token:       record.secret,
		TokenMasked: record.secretMasked,
		Generated:   record.generated,
		CreatedAt:   record.createdAt,
		UpdatedAt:   record.updatedAt,
	})
}

func (a *MCPAuth) DeleteToken(c *gin.Context) {
	var queries *sqlc.Queries
	if a != nil {
		queries = a.queries
	}
	deleteAccessCredentialHandler(c, queries, credentialKindMCPToken, "token_id", trustedTokenLabel)
}

func (a *MCPAuth) GetTokenValue(c *gin.Context) {
	tokenID := strings.TrimSpace(c.Param("token_id"))
	if tokenID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "token_id is required"})
		return
	}
	c.JSON(http.StatusGone, gin.H{
		"error": "token value is only returned at creation time; delete and recreate the token to obtain a new value",
	})
}

func listAccessCredentials[Item any](
	c *gin.Context,
	queries *sqlc.Queries,
	kind string,
	label string,
	mapItem func(sqlc.AccessCredential) Item,
) {
	account, ok := requireSessionAccount(c)
	if !ok {
		return
	}
	if queries == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": label + " store is unavailable"})
		return
	}

	records, err := queries.ListAccessCredentialsByAccountAndKind(c.Request.Context(), sqlc.ListAccessCredentialsByAccountAndKindParams{
		AccountID: account.AccountID,
		Kind:      kind,
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to list " + label + "s"})
		return
	}

	items := make([]Item, 0, len(records))
	for _, record := range records {
		items = append(items, mapItem(record))
	}

	c.JSON(http.StatusOK, struct {
		Items []Item `json:"items"`
		Total int    `json:"total"`
	}{
		Items: items,
		Total: len(items),
	})
}

func deleteAccessCredentialHandler(
	c *gin.Context,
	queries *sqlc.Queries,
	kind string,
	paramName string,
	label string,
) {
	account, ok := requireSessionAccount(c)
	if !ok {
		return
	}
	if queries == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": label + " store is unavailable"})
		return
	}

	credentialID := strings.TrimSpace(c.Param(paramName))
	if credentialID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": paramName + " is required"})
		return
	}

	err := deleteAccessCredential(c.Request.Context(), queries, kind, credentialID, account.AccountID)
	if err != nil {
		if errors.Is(err, errCredentialNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": label + " not found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to delete " + label})
		return
	}
	c.Status(http.StatusNoContent)
}

type accessCredentialSpec struct {
	kind            string
	label           string
	accountID       string
	name            string
	secretOverride  *string
	normalizeSecret func(string) (string, error)
	idPrefix        string
	idByteLength    int
	secretPrefix    string
	secretByteLen   int
}

type createdAccessCredential struct {
	id           string
	accountID    string
	name         string
	nameKey      string
	secret       string
	secretHash   string
	secretMasked string
	generated    bool
	createdAt    time.Time
	updatedAt    time.Time
}

func createAccessCredential(
	ctx context.Context,
	queries *sqlc.Queries,
	hasher *persistence.Hasher,
	nowFn func() time.Time,
	spec accessCredentialSpec,
) (createdAccessCredential, error) {
	normalizedAccountID := strings.TrimSpace(spec.accountID)
	if normalizedAccountID == "" {
		return createdAccessCredential{}, errors.New("account_id is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	normalizedName, nameKey, err := normalizeNamedEntity(spec.name, errCredentialNameRequired, errCredentialNameTooLong)
	if err != nil {
		return createdAccessCredential{}, err
	}

	generated := spec.secretOverride == nil
	secretValue := ""
	if !generated {
		secretValue = *spec.secretOverride
		if spec.normalizeSecret != nil {
			secretValue, err = spec.normalizeSecret(secretValue)
			if err != nil {
				return createdAccessCredential{}, err
			}
		}
	}

	for i := 0; i < 8; i++ {
		if generated {
			generatedSecret, genErr := generatePrefixedHex(spec.secretPrefix, spec.secretByteLen)
			if genErr != nil {
				return createdAccessCredential{}, fmt.Errorf("%w %s", errCredentialGenerateFailed, spec.label)
			}
			secretValue = generatedSecret
		}

		credentialID, idErr := generatePrefixedHex(spec.idPrefix, spec.idByteLength)
		if idErr != nil {
			return createdAccessCredential{}, fmt.Errorf("%w %s id", errCredentialGenerateFailed, spec.label)
		}
		now := nowFrom(nowFn)

		secretHash := hasher.Hash(secretValue)
		record := createdAccessCredential{
			id:           credentialID,
			accountID:    normalizedAccountID,
			name:         normalizedName,
			nameKey:      nameKey,
			secret:       secretValue,
			secretHash:   secretHash,
			secretMasked: maskToken(secretValue),
			generated:    generated,
			createdAt:    now,
			updatedAt:    now,
		}

		err = queries.InsertAccessCredential(ctx, sqlc.InsertAccessCredentialParams{
			CredentialID:    record.id,
			Kind:            spec.kind,
			AccountID:       record.accountID,
			Name:            record.name,
			NameKey:         record.nameKey,
			SecretHash:      record.secretHash,
			SecretMasked:    record.secretMasked,
			Generated:       boolToInt64(record.generated),
			CreatedAtUnixMs: record.createdAt.UnixMilli(),
			UpdatedAtUnixMs: record.updatedAt.UnixMilli(),
		})
		if err == nil {
			return record, nil
		}

		if isSQLiteErrorCode(err, sqlite3.SQLITE_CONSTRAINT, sqlite3.SQLITE_CONSTRAINT_UNIQUE, sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY) {
			retry, conflictErr := resolveAccessCredentialInsertConflict(ctx, queries, spec, record, err)
			if retry {
				continue
			}
			return createdAccessCredential{}, conflictErr
		}
		return createdAccessCredential{}, err
	}

	if generated {
		return createdAccessCredential{}, fmt.Errorf("%w %s", errCredentialGenerateFailed, spec.label)
	}
	return createdAccessCredential{}, fmt.Errorf("%s %w", spec.label, errCredentialValueConflict)
}

func (a *MCPAuth) createToken(ctx context.Context, accountID string, name string, tokenInput *string) (createdAccessCredential, error) {
	return createAccessCredential(ctx, a.queries, a.hasher, a.nowFn, accessCredentialSpec{
		kind:            credentialKindMCPToken,
		label:           trustedTokenLabel,
		accountID:       accountID,
		name:            name,
		secretOverride:  tokenInput,
		normalizeSecret: normalizeTokenValue,
		idPrefix:        tokenIDPrefix,
		idByteLength:    tokenIDByteLength,
		secretPrefix:    generatedTokenPrefix,
		secretByteLen:   generatedTokenByteLength,
	})
}

func lookupAccessCredentialByHash(
	ctx context.Context,
	queries *sqlc.Queries,
	hasher *persistence.Hasher,
	kind string,
	secret string,
) (sqlc.AccessCredential, bool) {
	if queries == nil || hasher == nil {
		return sqlc.AccessCredential{}, false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	secretHash := hasher.Hash(strings.TrimSpace(secret))
	record, err := queries.GetAccessCredentialByKindAndHash(ctx, sqlc.GetAccessCredentialByKindAndHashParams{
		Kind:       kind,
		SecretHash: secretHash,
	})
	if err != nil {
		return sqlc.AccessCredential{}, false
	}
	if strings.TrimSpace(record.AccountID) == "" {
		return sqlc.AccessCredential{}, false
	}
	return record, true
}

func deleteAccessCredential(
	ctx context.Context,
	queries *sqlc.Queries,
	kind string,
	credentialID string,
	accountID string,
) error {
	if queries == nil {
		return errors.New("credential store is unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rows, err := queries.DeleteAccessCredentialByIDKindAndAccount(ctx, sqlc.DeleteAccessCredentialByIDKindAndAccountParams{
		CredentialID: credentialID,
		Kind:         kind,
		AccountID:    strings.TrimSpace(accountID),
	})
	if err != nil {
		return err
	}
	if rows == 0 {
		return errCredentialNotFound
	}
	return nil
}

func normalizeTokenValue(value string) (string, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return "", errTrustedTokenValueRequired
	}
	if len(trimmed) > maxTrustedTokenLength {
		return "", errTrustedTokenValueTooLong
	}
	if strings.IndexFunc(trimmed, unicode.IsSpace) >= 0 {
		return "", errTrustedTokenValueWhitespace
	}
	return trimmed, nil
}

func maskToken(token string) string {
	trimmed := strings.TrimSpace(token)
	if trimmed == "" {
		return ""
	}
	if len(trimmed) <= 8 {
		return strings.Repeat("*", len(trimmed))
	}
	return trimmed[:4] + strings.Repeat("*", max(len(trimmed)-8, 6)) + trimmed[len(trimmed)-4:]
}

func boolToInt64(value bool) int64 {
	if value {
		return 1
	}
	return 0
}

func isSQLiteErrorCode(err error, codes ...int) bool {
	if err == nil {
		return false
	}
	var sqliteErr *sqlite.Error
	if !errors.As(err, &sqliteErr) {
		return false
	}
	return slices.Contains(codes, sqliteErr.Code())
}

func resolveAccessCredentialInsertConflict(
	ctx context.Context,
	queries *sqlc.Queries,
	spec accessCredentialSpec,
	record createdAccessCredential,
	insertErr error,
) (bool, error) {
	if queries == nil {
		return false, insertErr
	}

	_, err := queries.GetAccessCredentialByAccountKindAndNameKey(ctx, sqlc.GetAccessCredentialByAccountKindAndNameKeyParams{
		AccountID: record.accountID,
		Kind:      spec.kind,
		NameKey:   record.nameKey,
	})
	if exists, checkErr := rowExists(err); checkErr != nil {
		return false, checkErr
	} else if exists {
		return false, fmt.Errorf("%s %w", spec.label, errCredentialNameConflict)
	}

	_, err = queries.GetAccessCredentialByKindAndHash(ctx, sqlc.GetAccessCredentialByKindAndHashParams{
		Kind:       spec.kind,
		SecretHash: record.secretHash,
	})
	if exists, checkErr := rowExists(err); checkErr != nil {
		return false, checkErr
	} else if exists {
		if record.generated {
			return true, nil
		}
		return false, fmt.Errorf("%s %w", spec.label, errCredentialValueConflict)
	}

	_, err = queries.GetAccessCredentialByID(ctx, record.id)
	if exists, checkErr := rowExists(err); checkErr != nil {
		return false, checkErr
	} else if exists {
		return true, nil
	}

	return false, insertErr
}
