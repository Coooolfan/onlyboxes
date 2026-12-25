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
	normalizedAccountID := strings.TrimSpace(accountID)
	if normalizedAccountID == "" {
		return apiKeyRecord{}, errors.New("account_id is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	normalizedName, nameKey, err := normalizeNamedEntity(name, errAPIKeyNameRequired, errAPIKeyNameTooLong)
	if err != nil {
		return apiKeyRecord{}, err
	}

	generated := keyOverride == ""
	for i := 0; i < 8; i++ {
		var keyValue string
		if !generated {
			keyValue = keyOverride
		} else {
			var genErr error
			keyValue, genErr = generatePrefixedHex(apiKeyPrefix, apiKeyByteLength)
			if genErr != nil {
				return apiKeyRecord{}, errAPIKeyGenerateFailed
			}
		}

		keyID, idErr := generatePrefixedHex(apiKeyIDPrefix, apiKeyIDByteLength)
		if idErr != nil {
			return apiKeyRecord{}, errAPIKeyIDGenerateFailed
		}

		now := time.Now()
		if a.nowFn != nil {
			now = a.nowFn()
		}

		record := apiKeyRecord{
			ID:        keyID,
			AccountID: normalizedAccountID,
			Name:      normalizedName,
			NameKey:   nameKey,
			Key:       keyValue,
			KeyHash:   a.hasher.Hash(keyValue),
			KeyMasked: maskToken(keyValue),
			CreatedAt: now,
			UpdatedAt: now,
		}

		err = a.queries.InsertAccessCredential(ctx, sqlc.InsertAccessCredentialParams{
			CredentialID:    record.ID,
			Kind:            credentialKindAPIKey,
			AccountID:       record.AccountID,
			Name:            record.Name,
			NameKey:         record.NameKey,
			SecretHash:      record.KeyHash,
			SecretMasked:    record.KeyMasked,
			Generated:       boolToInt64(generated),
			CreatedAtUnixMs: record.CreatedAt.UnixMilli(),
			UpdatedAtUnixMs: record.UpdatedAt.UnixMilli(),
		})
		if err == nil {
			return record, nil
		}

		if isSQLiteConstraintError(err) {
			conflict, classifyErr := classifyAccessCredentialInsertConflict(
				ctx,
				a.queries,
				credentialKindAPIKey,
				record.AccountID,
				record.NameKey,
				record.KeyHash,
				record.ID,
			)
			if classifyErr != nil {
				return apiKeyRecord{}, classifyErr
			}
			switch conflict {
			case accessCredentialInsertConflictName:
				return apiKeyRecord{}, errAPIKeyNameConflict
			case accessCredentialInsertConflictSecretHash:
				if generated {
					continue
				}
				return apiKeyRecord{}, errAPIKeyValueConflict
			case accessCredentialInsertConflictID:
				continue
			default:
				return apiKeyRecord{}, err
			}
		}
		return apiKeyRecord{}, err
	}

	if generated {
		return apiKeyRecord{}, errAPIKeyGenerateFailed
	}
	return apiKeyRecord{}, errAPIKeyValueConflict
}
