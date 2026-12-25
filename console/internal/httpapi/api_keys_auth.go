package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence/sqlc"
)

const (
	apiKeyPrefix       = "obxk_"
	apiKeyIDPrefix     = "apik_"
	apiKeyByteLength   = 32
	apiKeyIDByteLength = 16
)

var (
	errAPIKeyNameRequired          = errors.New("name is required")
	errAPIKeyNameTooLong           = errors.New("name length must be <= 64")
	errAPIKeyNameConflict          = errors.New("api key name already exists")
	errAPIKeyValueConflict         = errors.New("api key already exists")
	errAPIKeyNotFound              = errors.New("api key not found")
	errAPIKeyGenerateFailed        = errors.New("failed to generate api key")
	errAPIKeyIDGenerateFailed      = errors.New("failed to generate api key id")
	ErrAPIKeyPersistenceDBRequired = errors.New("api key auth requires non-nil persistence db")
)

type apiKeyItem struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	KeyMasked string    `json:"key_masked"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type apiKeyListResponse struct {
	Items []apiKeyItem `json:"items"`
	Total int          `json:"total"`
}

type createAPIKeyRequest struct {
	Name string `json:"name"`
}

type createAPIKeyResponse struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Key       string    `json:"key"`
	KeyMasked string    `json:"key_masked"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type apiKeyRecord struct {
	ID        string
	AccountID string
	Name      string
	NameKey   string
	Key       string
	KeyHash   string
	KeyMasked string
	CreatedAt time.Time
	UpdatedAt time.Time
}

type APIKeyAuth struct {
	queries *sqlc.Queries
	hasher  *persistence.Hasher
	nowFn   func() time.Time
}

func NewAPIKeyAuth(db *persistence.DB) (*APIKeyAuth, error) {
	if db == nil {
		return nil, ErrAPIKeyPersistenceDBRequired
	}
	return &APIKeyAuth{
		queries: db.Queries,
		hasher:  db.Hasher,
		nowFn:   time.Now,
	}, nil
}

func (a *APIKeyAuth) ListAPIKeys(c *gin.Context) {
	account, ok := requireSessionAccount(c)
	if !ok {
		return
	}
	if a == nil || a.queries == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "api key store is unavailable"})
		return
	}

	records, err := a.queries.ListAccessCredentialsByAccountAndKind(c.Request.Context(), sqlc.ListAccessCredentialsByAccountAndKindParams{
		AccountID: account.AccountID,
		Kind:      credentialKindAPIKey,
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to list api keys"})
		return
	}

	items := make([]apiKeyItem, 0, len(records))
	for _, record := range records {
		items = append(items, apiKeyItem{
			ID:        record.CredentialID,
			Name:      record.Name,
			KeyMasked: record.SecretMasked,
			CreatedAt: time.UnixMilli(record.CreatedAtUnixMs),
			UpdatedAt: time.UnixMilli(record.UpdatedAtUnixMs),
		})
	}

	c.JSON(http.StatusOK, apiKeyListResponse{
		Items: items,
		Total: len(items),
	})
}

func (a *APIKeyAuth) CreateAPIKey(c *gin.Context) {
	account, ok := requireSessionAccount(c)
	if !ok {
		return
	}
	if a == nil || a.queries == nil || a.hasher == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "api key store is unavailable"})
		return
	}

	req := createAPIKeyRequest{}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}

	record, err := a.createAPIKey(c.Request.Context(), account.AccountID, req.Name, "")
	if err != nil {
		switch {
		case errors.Is(err, errAPIKeyNameRequired), errors.Is(err, errAPIKeyNameTooLong):
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		case errors.Is(err, errAPIKeyNameConflict):
			c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		default:
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create api key"})
		}
		return
	}

	c.JSON(http.StatusCreated, createAPIKeyResponse{
		ID:        record.ID,
		Name:      record.Name,
		Key:       record.Key,
		KeyMasked: record.KeyMasked,
		CreatedAt: record.CreatedAt,
		UpdatedAt: record.UpdatedAt,
	})
}

func (a *APIKeyAuth) DeleteAPIKey(c *gin.Context) {
	account, ok := requireSessionAccount(c)
	if !ok {
		return
	}
	if a == nil || a.queries == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "api key store is unavailable"})
		return
	}

	apiKeyID := strings.TrimSpace(c.Param("api_key_id"))
	if apiKeyID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "api_key_id is required"})
		return
	}

	err := deleteAccessCredential(c.Request.Context(), a.queries, credentialKindAPIKey, apiKeyID, account.AccountID, errAPIKeyNotFound)
	if err != nil {
		if errors.Is(err, errAPIKeyNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "api key not found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to delete api key"})
		return
	}
	c.Status(http.StatusNoContent)
}

func (a *APIKeyAuth) lookupAPIKey(ctx context.Context, token string) (sqlc.AccessCredential, bool) {
	if a == nil {
		return sqlc.AccessCredential{}, false
	}
	return lookupAccessCredentialByHash(ctx, a.queries, a.hasher, credentialKindAPIKey, token)
}

func (a *APIKeyAuth) createAPIKey(ctx context.Context, accountID string, name string, keyOverride string) (apiKeyRecord, error) {
	var secretOverride *string
	if keyOverride != "" {
		secretOverride = &keyOverride
	}
	created, err := createAccessCredential(ctx, a.queries, a.hasher, a.nowFn, accessCredentialSpec{
		kind:            credentialKindAPIKey,
		accountID:       accountID,
		name:            name,
		secretOverride:  secretOverride,
		idPrefix:        apiKeyIDPrefix,
		idByteLength:    apiKeyIDByteLength,
		secretPrefix:    apiKeyPrefix,
		secretByteLen:   apiKeyByteLength,
		errNameRequired: errAPIKeyNameRequired,
		errNameTooLong:  errAPIKeyNameTooLong,
		errNameConflict: errAPIKeyNameConflict,
		errValConflict:  errAPIKeyValueConflict,
		errGenFailed:    errAPIKeyGenerateFailed,
		errIDGenFailed:  errAPIKeyIDGenerateFailed,
	})
	if err != nil {
		return apiKeyRecord{}, err
	}
	return apiKeyRecord{
		ID:        created.id,
		AccountID: created.accountID,
		Name:      created.name,
		NameKey:   created.nameKey,
		Key:       created.secret,
		KeyHash:   created.secretHash,
		KeyMasked: created.secretMasked,
		CreatedAt: created.createdAt,
		UpdatedAt: created.updatedAt,
	}, nil
}
