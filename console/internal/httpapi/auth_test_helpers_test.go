package httpapi

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/onlyboxes/onlyboxes/console/internal/grpcserver"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence/sqlc"
	"github.com/onlyboxes/onlyboxes/console/internal/registry"
)

const (
	testDashboardUsername = "admin-test"
	testDashboardPassword = "password-test"
	testMCPToken          = "mcp-token-test"
	testMCPTokenB         = "mcp-token-test-b"
	testJITSigningKey     = "test-jit-signing-key"
	testDashboardJITKey   = "test-dashboard-jit-signing-key"
)

const testDashboardAccountID = "acc-test-dashboard"

type testCredentialListResponse[T any] struct {
	Items []T `json:"items"`
	Total int `json:"total"`
}

type testAuthBundle struct {
	DB          *persistence.DB
	ConsoleAuth *ConsoleAuth
	MCPAuth     *MCPAuth
	APIKeyAuth  *APIKeyAuth
}

type fakeDispatcher struct {
	dispatchEcho func(ctx context.Context, message string, timeout time.Duration) (string, error)
	submitTask   func(ctx context.Context, req grpcserver.SubmitTaskRequest) (grpcserver.SubmitTaskResult, error)
	getTask      func(taskID string, ownerID string) (grpcserver.TaskSnapshot, bool)
	cancelTask   func(taskID string, ownerID string) (grpcserver.TaskSnapshot, error)
}

func (f *fakeDispatcher) DispatchEcho(ctx context.Context, message string, timeout time.Duration) (string, error) {
	if f.dispatchEcho != nil {
		return f.dispatchEcho(ctx, message, timeout)
	}
	return message, nil
}

func (f *fakeDispatcher) SubmitTask(ctx context.Context, req grpcserver.SubmitTaskRequest) (grpcserver.SubmitTaskResult, error) {
	if f.submitTask != nil {
		return f.submitTask(ctx, req)
	}
	return grpcserver.SubmitTaskResult{}, grpcserver.ErrNoCapabilityWorker
}

func (f *fakeDispatcher) GetTask(taskID string, ownerID string) (grpcserver.TaskSnapshot, bool) {
	if f.getTask != nil {
		return f.getTask(taskID, ownerID)
	}
	return grpcserver.TaskSnapshot{}, false
}

func (f *fakeDispatcher) CancelTask(taskID string, ownerID string) (grpcserver.TaskSnapshot, error) {
	if f.cancelTask != nil {
		return f.cancelTask(taskID, ownerID)
	}
	return grpcserver.TaskSnapshot{}, grpcserver.ErrTaskNotFound
}

func newWorkerHandlerWithDispatcher(store *registry.Store, offlineTTL time.Duration, dispatcher CommandDispatcher) *WorkerHandler {
	h := NewWorkerHandler(store, offlineTTL, nil)
	h.dispatcher = dispatcher
	return h
}

var testAuthDBSeq atomic.Uint64

func openTestAuthDB(t testing.TB) *persistence.DB {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	path := fmt.Sprintf("file:onlyboxes-auth-test-%d-%d?mode=memory&cache=shared", time.Now().UnixNano(), testAuthDBSeq.Add(1))
	db, err := persistence.Open(ctx, persistence.Options{
		Path:             path,
		BusyTimeoutMS:    5000,
		HashKey:          "test-hash-key",
		TaskRetentionDay: 30,
	})
	if err != nil {
		t.Fatalf("open test auth db: %v", err)
	}
	t.Cleanup(func() {
		_ = db.Close()
	})
	return db
}

func newTestConsoleAuth(t *testing.T) *ConsoleAuth {
	return newTestConsoleAuthWithRegistration(t, false)
}

func newTestConsoleAuthWithRegistration(t *testing.T, registrationEnabled bool) *ConsoleAuth {
	t.Helper()

	db := openTestAuthDB(t)
	seedTestAccount(t, db.Queries, testDashboardAccountID, testDashboardUsername, testDashboardPassword, true)
	auth, err := NewConsoleAuth(db, registrationEnabled)
	if err != nil {
		t.Fatalf("new console auth: %v", err)
	}
	return auth
}

func newTestMCPAuth(t testing.TB) *MCPAuth {
	t.Helper()

	auth := newBareTestMCPAuth(t)
	tokenA := testMCPToken
	tokenB := testMCPTokenB
	if _, err := auth.createToken(context.Background(), testDashboardAccountID, "token-a", &tokenA); err != nil {
		t.Fatalf("seed token-a: %v", err)
	}
	if _, err := auth.createToken(context.Background(), testDashboardAccountID, "token-b", &tokenB); err != nil {
		t.Fatalf("seed token-b: %v", err)
	}
	return auth
}

func newBareTestMCPAuth(t testing.TB) *MCPAuth {
	t.Helper()

	db := openTestAuthDB(t)
	seedTestAccount(t, db.Queries, testDashboardAccountID, testDashboardUsername, testDashboardPassword, true)
	auth, err := NewMCPAuthWithPersistence(db)
	if err != nil {
		t.Fatalf("new mcp auth: %v", err)
	}
	auth.SetJITSigningKey(testJITSigningKey)
	return auth
}

func newTestAuthBundle(t testing.TB, registrationEnabled bool) *testAuthBundle {
	t.Helper()

	db := openTestAuthDB(t)
	seedTestAccount(t, db.Queries, testDashboardAccountID, testDashboardUsername, testDashboardPassword, true)

	consoleAuth, err := NewConsoleAuth(db, registrationEnabled)
	if err != nil {
		t.Fatalf("new console auth bundle: %v", err)
	}
	consoleAuth.SetDashboardJITSigningKey(testDashboardJITKey)
	mcpAuth, err := NewMCPAuthWithPersistence(db)
	if err != nil {
		t.Fatalf("new mcp auth bundle: %v", err)
	}
	mcpAuth.SetJITSigningKey(testJITSigningKey)
	apiKeyAuth, err := NewAPIKeyAuth(db)
	if err != nil {
		t.Fatalf("new api key auth bundle: %v", err)
	}

	return &testAuthBundle{
		DB:          db,
		ConsoleAuth: consoleAuth,
		MCPAuth:     mcpAuth,
		APIKeyAuth:  apiKeyAuth,
	}
}

func mustNewRouter(t *testing.T, workerHandler *WorkerHandler, consoleAuth *ConsoleAuth, mcpAuth *MCPAuth, apiKeyAuth *APIKeyAuth, hiddenTools ...map[string]bool) *gin.Engine {
	t.Helper()

	var ht map[string]bool
	if len(hiddenTools) > 0 {
		ht = hiddenTools[0]
	}
	router, err := NewRouter(workerHandler, consoleAuth, mcpAuth, apiKeyAuth, ht, nil)
	if err != nil {
		t.Fatalf("new router: %v", err)
	}
	return router
}

func setMCPTokenHeader(req *http.Request) {
	if req == nil {
		return
	}
	req.Header.Set(trustedTokenHeader, "Bearer "+testMCPToken)
}

var testPasswordHashCache sync.Map

func seedTestAccount(t testing.TB, queries *sqlc.Queries, accountID string, username string, password string, isAdmin bool) {
	t.Helper()

	if queries == nil {
		t.Fatalf("seed test account requires non-nil queries")
	}
	var passwordHash string
	if cached, ok := testPasswordHashCache.Load(password); ok {
		passwordHash = cached.(string)
	} else {
		var err error
		passwordHash, err = hashDashboardPassword(password)
		if err != nil {
			t.Fatalf("hash dashboard password: %v", err)
		}
		testPasswordHashCache.Store(password, passwordHash)
	}
	nowMS := time.Now().UnixMilli()
	if err := queries.InsertAccount(context.Background(), sqlc.InsertAccountParams{
		AccountID:       strings.TrimSpace(accountID),
		Username:        strings.TrimSpace(username),
		UsernameKey:     strings.ToLower(strings.TrimSpace(username)),
		PasswordHash:    passwordHash,
		HashAlgo:        dashboardPasswordHashAlgo,
		IsAdmin:         boolToInt64(isAdmin),
		CreatedAtUnixMs: nowMS,
		UpdatedAtUnixMs: nowMS,
	}); err != nil {
		t.Fatalf("insert test account: %v", err)
	}
}

func makeTestJITToken(t testing.TB, issuer string, subject string) string {
	t.Helper()

	return makeTestJITTokenWithClaims(t, jitTokenClaims{
		Issuer:  issuer,
		Subject: subject,
	})
}

func makeTestJITTokenWithClaims(t testing.TB, claims jitTokenClaims) string {
	t.Helper()

	return makeTestJITTokenWithPrefixAndKey(t, jitTokenPrefix, testJITSigningKey, claims)
}

func makeTestDashboardJITToken(t testing.TB, issuer string, subject string) string {
	t.Helper()

	return makeTestJITTokenWithPrefixAndKey(t, dashboardJitTokenPrefix, testDashboardJITKey, jitTokenClaims{
		Issuer:          issuer,
		Subject:         subject,
		Scope:           dashboardJitScope,
		ExpiresAtUnixMs: time.Now().Add(time.Hour).UnixMilli(),
	})
}

func makeTestJITTokenWithPrefixAndKey(t testing.TB, prefix string, key string, claims jitTokenClaims) string {
	t.Helper()

	payloadJSON, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal jit token payload: %v", err)
	}
	payloadEncoded := base64.RawURLEncoding.EncodeToString(payloadJSON)
	mac := hmac.New(sha256.New, []byte(key))
	_, _ = mac.Write([]byte(prefix + payloadEncoded))
	signatureEncoded := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return prefix + payloadEncoded + "." + signatureEncoded
}

func loginSessionCookie(t *testing.T, router http.Handler) *http.Cookie {
	t.Helper()
	return loginSessionCookieFor(t, router, testDashboardUsername, testDashboardPassword)
}

func loginSessionCookieFor(t *testing.T, router http.Handler, username string, password string) *http.Cookie {
	t.Helper()

	body, err := json.Marshal(loginRequest{
		Username: username,
		Password: password,
	})
	if err != nil {
		t.Fatalf("failed to marshal login request: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected login success for %q, got %d body=%s", username, rec.Code, rec.Body.String())
	}

	resp := rec.Result()
	defer resp.Body.Close()
	for _, cookie := range resp.Cookies() {
		if cookie.Name == dashboardSessionCookieName {
			return cookie
		}
	}
	t.Fatalf("expected %s cookie in login response", dashboardSessionCookieName)
	return nil
}
