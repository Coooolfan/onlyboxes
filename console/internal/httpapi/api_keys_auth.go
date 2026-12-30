package httpapi

import (
	"context"
	"errors"
	"net/http"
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
	apiKeyLabel        = "api key"
)

var ErrAPIKeyPersistenceDBRequired = errors.New("api key auth requires non-nil persistence db")

type apiKeyItem struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	KeyMasked string    `json:"key_masked"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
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
	var queries *sqlc.Queries
	if a != nil {
		queries = a.queries
	}
	listAccessCredentials(c, queries, credentialKindAPIKey, apiKeyLabel, func(record sqlc.AccessCredential) apiKeyItem {
		return apiKeyItem{
			ID:        record.CredentialID,
			Name:      record.Name,
			KeyMasked: record.SecretMasked,
			CreatedAt: time.UnixMilli(record.CreatedAtUnixMs),
			UpdatedAt: time.UnixMilli(record.UpdatedAtUnixMs),
		}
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
		case errors.Is(err, errCredentialNameRequired), errors.Is(err, errCredentialNameTooLong):
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		case errors.Is(err, errCredentialNameConflict):
			c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		default:
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create api key"})
		}
		return
	}

	c.JSON(http.StatusCreated, createAPIKeyResponse{
		ID:        record.id,
		Name:      record.name,
		Key:       record.secret,
		KeyMasked: record.secretMasked,
		CreatedAt: record.createdAt,
		UpdatedAt: record.updatedAt,
	})
}

func (a *APIKeyAuth) DeleteAPIKey(c *gin.Context) {
	var queries *sqlc.Queries
	if a != nil {
		queries = a.queries
	}
	deleteAccessCredentialHandler(c, queries, credentialKindAPIKey, "api_key_id", apiKeyLabel)
}

func (a *APIKeyAuth) lookupAPIKey(ctx context.Context, token string) (sqlc.AccessCredential, bool) {
	if a == nil {
		return sqlc.AccessCredential{}, false
	}
	return lookupAccessCredentialByHash(ctx, a.queries, a.hasher, credentialKindAPIKey, token)
}

func (a *APIKeyAuth) createAPIKey(ctx context.Context, accountID string, name string, keyOverride string) (createdAccessCredential, error) {
	var secretOverride *string
	if keyOverride != "" {
		secretOverride = &keyOverride
	}
	return createAccessCredential(ctx, a.queries, a.hasher, a.nowFn, accessCredentialSpec{
		kind:           credentialKindAPIKey,
		label:          apiKeyLabel,
		accountID:      accountID,
		name:           name,
		secretOverride: secretOverride,
		idPrefix:       apiKeyIDPrefix,
		idByteLength:   apiKeyIDByteLength,
		secretPrefix:   apiKeyPrefix,
		secretByteLen:  apiKeyByteLength,
	})
}
