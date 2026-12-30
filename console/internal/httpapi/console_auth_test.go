package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/onlyboxes/onlyboxes/console/internal/buildinfo"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence/sqlc"
	"github.com/onlyboxes/onlyboxes/console/internal/registry"
	"github.com/onlyboxes/onlyboxes/console/internal/testutil/registrytest"
)

func TestResolveDashboardCredentials(t *testing.T) {
	tests := []struct {
		name             string
		username         string
		password         string
		expectUsername   string
		expectPassword   string
		expectRandomUser bool
		expectRandomPass bool
	}{
		{
			name:             "both-random",
			expectRandomUser: true,
			expectRandomPass: true,
		},
		{
			name:             "only-username-configured",
			username:         "admin-fixed",
			expectUsername:   "admin-fixed",
			expectRandomPass: true,
		},
		{
			name:             "only-password-configured",
			password:         "secret-fixed",
			expectPassword:   "secret-fixed",
			expectRandomUser: true,
		},
		{
			name:           "both-configured",
			username:       "admin-fixed",
			password:       "secret-fixed",
			expectUsername: "admin-fixed",
			expectPassword: "secret-fixed",
		},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			credentials, err := ResolveDashboardCredentials(tc.username, tc.password)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if tc.expectRandomUser {
				if !strings.HasPrefix(credentials.Username, dashboardUsernamePrefix) {
					t.Fatalf("expected username prefix %q, got %q", dashboardUsernamePrefix, credentials.Username)
				}
				if len(credentials.Username) <= len(dashboardUsernamePrefix) {
					t.Fatalf("expected random username suffix, got %q", credentials.Username)
				}
			} else if credentials.Username != tc.expectUsername {
				t.Fatalf("expected username %q, got %q", tc.expectUsername, credentials.Username)
			}

			if tc.expectRandomPass {
				if strings.TrimSpace(credentials.Password) == "" {
					t.Fatalf("expected random password, got empty")
				}
			} else if credentials.Password != tc.expectPassword {
				t.Fatalf("expected password %q, got %q", tc.expectPassword, credentials.Password)
			}
		})
	}
}

func TestNewConsoleAuthNilQueriesReturnsError(t *testing.T) {
	auth, err := NewConsoleAuth(nil, false)
	if !errors.Is(err, ErrConsoleQueriesRequired) {
		t.Fatalf("expected ErrConsoleQueriesRequired, got %v", err)
	}
	if auth != nil {
		t.Fatalf("expected nil auth when queries are nil")
	}
}

func TestInitializeAdminAccountPersistsOnFirstRun(t *testing.T) {
	ctx := context.Background()
	db := openTestAuthDB(t)
	defer func() {
		_ = db.Close()
	}()

	result, err := InitializeAdminAccount(ctx, db, "", "", "")
	if err != nil {
		t.Fatalf("initialize admin account: %v", err)
	}
	if !result.InitializedNow {
		t.Fatalf("expected initialized now")
	}
	if result.EnvIgnored {
		t.Fatalf("expected env ignored=false")
	}
	if !strings.HasPrefix(result.Username, dashboardUsernamePrefix) {
		t.Fatalf("expected generated username prefix %q, got %q", dashboardUsernamePrefix, result.Username)
	}
	if strings.TrimSpace(result.PasswordPlaintext) == "" {
		t.Fatalf("expected plaintext password in first init result")
	}
	if strings.TrimSpace(result.AccountID) == "" {
		t.Fatalf("expected account_id in init result")
	}
	if result.APIKeyInitialized {
		t.Fatalf("expected initial admin api key to remain disabled")
	}
	if result.APIKeyName != "" || result.APIKeyPlaintext != "" {
		t.Fatalf("expected no initial admin api key result, got %#v", result)
	}

	stored, err := db.Queries.GetAccountByID(ctx, result.AccountID)
	if err != nil {
		t.Fatalf("load persisted account: %v", err)
	}
	if stored.Username != result.Username {
		t.Fatalf("unexpected username: %q", stored.Username)
	}
	if stored.IsAdmin != 1 {
		t.Fatalf("expected is_admin=1, got %d", stored.IsAdmin)
	}
	if !strings.EqualFold(stored.HashAlgo, dashboardPasswordHashAlgo) {
		t.Fatalf("unexpected hash algo: %q", stored.HashAlgo)
	}
	if !compareDashboardPassword(stored.PasswordHash, result.PasswordPlaintext) {
		t.Fatalf("expected stored hash to match initialized password")
	}
	keys, err := db.Queries.ListAccessCredentialsByAccountAndKind(ctx, sqlc.ListAccessCredentialsByAccountAndKindParams{
		AccountID: result.AccountID,
		Kind:      credentialKindAPIKey,
	})
	if err != nil {
		t.Fatalf("list api keys: %v", err)
	}
	if len(keys) != 0 {
		t.Fatalf("expected no api keys on first init without bootstrap flag, got %d", len(keys))
	}
}

func TestInitializeAdminAccountCreatesInitialAPIKeyOnFirstRun(t *testing.T) {
	ctx := context.Background()
	db := openTestAuthDB(t)
	defer func() {
		_ = db.Close()
	}()

	testInitialKey := "obxk_test0000000000000000000000000000000000000000000000000000000000001234"
	result, err := InitializeAdminAccount(ctx, db, "", "", testInitialKey)
	if err != nil {
		t.Fatalf("initialize admin account with initial api key: %v", err)
	}
	if !result.InitializedNow {
		t.Fatalf("expected initialized now")
	}
	if !result.APIKeyInitialized {
		t.Fatalf("expected initial admin api key to be created")
	}
	if result.APIKeyName != initialAdminAPIKeyName {
		t.Fatalf("expected api key name %q, got %q", initialAdminAPIKeyName, result.APIKeyName)
	}
	if result.APIKeyPlaintext != testInitialKey {
		t.Fatalf("expected api key to be the provided value %q, got %q", testInitialKey, result.APIKeyPlaintext)
	}

	keys, err := db.Queries.ListAccessCredentialsByAccountAndKind(ctx, sqlc.ListAccessCredentialsByAccountAndKindParams{
		AccountID: result.AccountID,
		Kind:      credentialKindAPIKey,
	})
	if err != nil {
		t.Fatalf("list api keys: %v", err)
	}
	if len(keys) != 1 {
		t.Fatalf("expected 1 api key, got %d", len(keys))
	}
	if keys[0].Name != initialAdminAPIKeyName {
		t.Fatalf("expected stored api key name %q, got %q", initialAdminAPIKeyName, keys[0].Name)
	}
	if keys[0].SecretMasked == "" || keys[0].SecretMasked == result.APIKeyPlaintext {
		t.Fatalf("expected masked key distinct from plaintext, got %#v", keys[0])
	}

	handler := NewWorkerHandler(registrytest.NewStore(t), 15*time.Second, nil)
	consoleAuth, err := NewConsoleAuth(db, false)
	if err != nil {
		t.Fatalf("new console auth: %v", err)
	}
	mcpAuth, err := NewMCPAuthWithPersistence(db)
	if err != nil {
		t.Fatalf("new mcp auth: %v", err)
	}
	apiKeyAuth, err := NewAPIKeyAuth(db)
	if err != nil {
		t.Fatalf("new api key auth: %v", err)
	}
	router := mustNewRouter(t, handler, consoleAuth, mcpAuth, apiKeyAuth)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/session", nil)
	req.Header.Set(trustedTokenHeader, "Bearer "+result.APIKeyPlaintext)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected bearer api key session auth success, got %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestInitializeAdminAccountLoadsPersistedAndIgnoresEnv(t *testing.T) {
	ctx := context.Background()
	db := openTestAuthDB(t)
	defer func() {
		_ = db.Close()
	}()

	first, err := InitializeAdminAccount(ctx, db, "admin-first", "password-first", "")
	if err != nil {
		t.Fatalf("first initialize admin account: %v", err)
	}
	if !first.InitializedNow {
		t.Fatalf("expected first initialization")
	}

	second, err := InitializeAdminAccount(ctx, db, "admin-second", "password-second", "obxk_shouldbeignored")
	if err != nil {
		t.Fatalf("second initialize admin account: %v", err)
	}
	if second.InitializedNow {
		t.Fatalf("expected loading persisted admin account")
	}
	if !second.EnvIgnored {
		t.Fatalf("expected env ignored=true when admin account exists")
	}
	if second.AccountID != first.AccountID {
		t.Fatalf("expected persisted account_id %q, got %q", first.AccountID, second.AccountID)
	}
	if second.Username != first.Username {
		t.Fatalf("expected persisted username %q, got %q", first.Username, second.Username)
	}
	if second.PasswordPlaintext != "" {
		t.Fatalf("expected empty plaintext password for loaded account")
	}
	if second.APIKeyInitialized || second.APIKeyName != "" || second.APIKeyPlaintext != "" {
		t.Fatalf("expected no api key bootstrap data for loaded account, got %#v", second)
	}
	keys, err := db.Queries.ListAccessCredentialsByAccountAndKind(ctx, sqlc.ListAccessCredentialsByAccountAndKindParams{
		AccountID: first.AccountID,
		Kind:      credentialKindAPIKey,
	})
	if err != nil {
		t.Fatalf("list api keys: %v", err)
	}
	if len(keys) != 0 {
		t.Fatalf("expected no backfilled api key for persisted account, got %d", len(keys))
	}
}

func TestInitializeAdminAccountRetriesOnAccountIDConflict(t *testing.T) {
	ctx := context.Background()
	db := openTestAuthDB(t)
	defer func() {
		_ = db.Close()
	}()

	seedTestAccount(t, db.Queries, "acc-conflict", "seed-user", "seed-pass", false)

	previousGenerator := accountIDGenerator
	sequence := []string{"acc-conflict", "acc-retry-success"}
	generateIdx := 0
	accountIDGenerator = func() (string, error) {
		if generateIdx >= len(sequence) {
			return "", errors.New("account id sequence exhausted")
		}
		value := sequence[generateIdx]
		generateIdx++
		return value, nil
	}
	t.Cleanup(func() {
		accountIDGenerator = previousGenerator
	})

	result, err := InitializeAdminAccount(ctx, db, "admin-retry", "password-retry", "")
	if err != nil {
		t.Fatalf("initialize admin account with account_id conflict retry: %v", err)
	}
	if !result.InitializedNow {
		t.Fatalf("expected initialized now")
	}
	if result.AccountID != "acc-retry-success" {
		t.Fatalf("expected retried account_id acc-retry-success, got %q", result.AccountID)
	}
}

func TestInitializeAdminAccountReturnsConflictOnUsernameKeyCollision(t *testing.T) {
	ctx := context.Background()
	db := openTestAuthDB(t)
	defer func() {
		_ = db.Close()
	}()

	seedTestAccount(t, db.Queries, "acc-existing", "admin-dup", "seed-pass", false)

	_, err := InitializeAdminAccount(ctx, db, "ADMIN-dup", "password-new", "")
	if !errors.Is(err, errAccountRegistrationConflict) {
		t.Fatalf("expected errAccountRegistrationConflict, got %v", err)
	}
}

func TestConsoleAuthLoginLogoutLifecycle(t *testing.T) {
	handler := NewWorkerHandler(registrytest.NewStore(t), 15*time.Second, nil)
	auth := newTestConsoleAuth(t)
	router := mustNewRouter(t, handler, auth, newTestMCPAuth(t), nil)

	failedReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"username":"wrong","password":"wrong"}`))
	failedReq.Header.Set("Content-Type", "application/json")
	failedRec := httptest.NewRecorder()
	router.ServeHTTP(failedRec, failedReq)
	if failedRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for invalid login, got %d", failedRec.Code)
	}

	sessionCookie := loginSessionCookie(t, router)

	listReq := httptest.NewRequest(http.MethodGet, "/api/v1/workers", nil)
	listReq.AddCookie(sessionCookie)
	listRec := httptest.NewRecorder()
	router.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for authenticated admin list request, got %d body=%s", listRec.Code, listRec.Body.String())
	}

	logoutReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", nil)
	logoutReq.AddCookie(sessionCookie)
	logoutRec := httptest.NewRecorder()
	router.ServeHTTP(logoutRec, logoutReq)
	if logoutRec.Code != http.StatusNoContent {
		t.Fatalf("expected 204 for logout, got %d", logoutRec.Code)
	}

	listAfterLogoutReq := httptest.NewRequest(http.MethodGet, "/api/v1/workers", nil)
	listAfterLogoutReq.AddCookie(sessionCookie)
	listAfterLogoutRec := httptest.NewRecorder()
	router.ServeHTTP(listAfterLogoutRec, listAfterLogoutReq)
	if listAfterLogoutRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after logout, got %d body=%s", listAfterLogoutRec.Code, listAfterLogoutRec.Body.String())
	}
}

func TestLegacyConsoleRouteAliases(t *testing.T) {
	handler := NewWorkerHandler(registrytest.NewStore(t), 15*time.Second, nil)
	auth := newTestConsoleAuthWithRegistration(t, true)
	router := mustNewRouter(t, handler, auth, newTestMCPAuth(t), nil)

	loginReq := httptest.NewRequest(http.MethodPost, "/api/v1/console/login", strings.NewReader(`{"username":"admin-test","password":"password-test"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	router.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("expected legacy login 200, got %d body=%s", loginRec.Code, loginRec.Body.String())
	}

	loginResult := loginRec.Result()
	defer loginResult.Body.Close()
	var cookie *http.Cookie
	for _, candidate := range loginResult.Cookies() {
		if candidate.Name == dashboardSessionCookieName {
			cookie = candidate
			break
		}
	}
	if cookie == nil {
		t.Fatalf("expected legacy login to return %s cookie", dashboardSessionCookieName)
	}

	sessionReq := httptest.NewRequest(http.MethodGet, "/api/v1/console/session", nil)
	sessionReq.AddCookie(cookie)
	sessionRec := httptest.NewRecorder()
	router.ServeHTTP(sessionRec, sessionReq)
	if sessionRec.Code != http.StatusOK {
		t.Fatalf("expected legacy session 200, got %d body=%s", sessionRec.Code, sessionRec.Body.String())
	}

	protectedRoutes := []struct {
		method string
		path   string
	}{
		{method: http.MethodPost, path: "/api/v1/console/password"},
		{method: http.MethodGet, path: "/api/v1/console/api-keys"},
		{method: http.MethodPost, path: "/api/v1/console/api-keys"},
		{method: http.MethodDelete, path: "/api/v1/console/api-keys/apik_legacy"},
		{method: http.MethodGet, path: "/api/v1/console/tokens"},
		{method: http.MethodPost, path: "/api/v1/console/tokens"},
		{method: http.MethodDelete, path: "/api/v1/console/tokens/tok_legacy"},
		{method: http.MethodGet, path: "/api/v1/console/tokens/tok_legacy/value"},
		{method: http.MethodPost, path: "/api/v1/console/register"},
		{method: http.MethodGet, path: "/api/v1/console/accounts"},
		{method: http.MethodDelete, path: "/api/v1/console/accounts/acc_legacy"},
	}
	for _, route := range protectedRoutes {
		req := httptest.NewRequest(route.method, route.path, nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected unauthenticated legacy %s %s to return 401, got %d body=%s", route.method, route.path, rec.Code, rec.Body.String())
		}
	}

	logoutReq := httptest.NewRequest(http.MethodPost, "/api/v1/console/logout", nil)
	logoutReq.AddCookie(cookie)
	logoutRec := httptest.NewRecorder()
	router.ServeHTTP(logoutRec, logoutReq)
	if logoutRec.Code != http.StatusNoContent {
		t.Fatalf("expected legacy logout 204, got %d body=%s", logoutRec.Code, logoutRec.Body.String())
	}
}

func TestConsoleAuthSessionEndpoint(t *testing.T) {
	handler := NewWorkerHandler(registrytest.NewStore(t), 15*time.Second, nil)
	auth := newTestConsoleAuthWithRegistration(t, true)
	router := mustNewRouter(t, handler, auth, newTestMCPAuth(t), nil)
	cookie := loginSessionCookie(t, router)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/session", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
	}

	payload := accountSessionResponse{}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode session payload: %v", err)
	}
	if !payload.Authenticated {
		t.Fatalf("expected authenticated=true")
	}
	if payload.Account.AccountID == "" || payload.Account.Username != testDashboardUsername || !payload.Account.IsAdmin {
		t.Fatalf("unexpected session account payload: %#v", payload.Account)
	}
	if !payload.RegistrationEnabled {
		t.Fatalf("expected registration_enabled=true")
	}
	if payload.ConsoleVersion != consoleVersion() {
		t.Fatalf("expected console_version=%q, got %q", consoleVersion(), payload.ConsoleVersion)
	}
	if payload.ConsoleRepoURL != buildinfo.RepoURL {
		t.Fatalf("expected console_repo_url=%q, got %q", buildinfo.RepoURL, payload.ConsoleRepoURL)
	}
}

func TestConsoleAuthSessionExpires(t *testing.T) {
	handler := NewWorkerHandler(registrytest.NewStore(t), 15*time.Second, nil)
	auth := newTestConsoleAuth(t)
	now := time.Unix(1_700_000_000, 0)
	auth.nowFn = func() time.Time {
		return now
	}
	router := mustNewRouter(t, handler, auth, newTestMCPAuth(t), nil)
	sessionCookie := loginSessionCookie(t, router)

	now = now.Add(dashboardSessionTTL + time.Second)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/workers", nil)
	req.AddCookie(sessionCookie)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for expired session, got %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestConsoleAuthRegisterAndAdminGuard(t *testing.T) {
	handler := NewWorkerHandler(registrytest.NewStore(t), 15*time.Second, nil)
	auth := newTestConsoleAuthWithRegistration(t, true)
	router := mustNewRouter(t, handler, auth, newTestMCPAuth(t), nil)
	adminCookie := loginSessionCookie(t, router)

	registerBody := []byte(`{"username":"member-a","password":"member-a-pass"}`)
	registerReq := httptest.NewRequest(http.MethodPost, "/api/v1/accounts", bytes.NewReader(registerBody))
	registerReq.Header.Set("Content-Type", "application/json")
	registerReq.AddCookie(adminCookie)
	registerRec := httptest.NewRecorder()
	router.ServeHTTP(registerRec, registerReq)
	if registerRec.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d body=%s", registerRec.Code, registerRec.Body.String())
	}

	nonAdminCookie := loginSessionCookieFor(t, router, "member-a", "member-a-pass")

	workersReq := httptest.NewRequest(http.MethodGet, "/api/v1/workers", nil)
	workersReq.AddCookie(nonAdminCookie)
	workersRec := httptest.NewRecorder()
	router.ServeHTTP(workersRec, workersReq)
	if workersRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for non-admin workers access, got %d body=%s", workersRec.Code, workersRec.Body.String())
	}

	nonAdminRegisterReq := httptest.NewRequest(http.MethodPost, "/api/v1/accounts", bytes.NewReader(registerBody))
	nonAdminRegisterReq.Header.Set("Content-Type", "application/json")
	nonAdminRegisterReq.AddCookie(nonAdminCookie)
	nonAdminRegisterRec := httptest.NewRecorder()
	router.ServeHTTP(nonAdminRegisterRec, nonAdminRegisterReq)
	if nonAdminRegisterRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin register, got %d body=%s", nonAdminRegisterRec.Code, nonAdminRegisterRec.Body.String())
	}
}

func TestConsoleAuthRegisterDuplicateUsernameConflict(t *testing.T) {
	handler := NewWorkerHandler(registrytest.NewStore(t), 15*time.Second, nil)
	auth := newTestConsoleAuthWithRegistration(t, true)
	router := mustNewRouter(t, handler, auth, newTestMCPAuth(t), nil)
	adminCookie := loginSessionCookie(t, router)

	registerReqA := httptest.NewRequest(http.MethodPost, "/api/v1/accounts", strings.NewReader(`{"username":"member-dup","password":"member-pass"}`))
	registerReqA.Header.Set("Content-Type", "application/json")
	registerReqA.AddCookie(adminCookie)
	registerRecA := httptest.NewRecorder()
	router.ServeHTTP(registerRecA, registerReqA)
	if registerRecA.Code != http.StatusCreated {
		t.Fatalf("expected first register 201, got %d body=%s", registerRecA.Code, registerRecA.Body.String())
	}

	registerReqB := httptest.NewRequest(http.MethodPost, "/api/v1/accounts", strings.NewReader(`{"username":"MEMBER-dup","password":"member-pass-2"}`))
	registerReqB.Header.Set("Content-Type", "application/json")
	registerReqB.AddCookie(adminCookie)
	registerRecB := httptest.NewRecorder()
	router.ServeHTTP(registerRecB, registerReqB)
	if registerRecB.Code != http.StatusConflict {
		t.Fatalf("expected duplicate register 409, got %d body=%s", registerRecB.Code, registerRecB.Body.String())
	}
	if !strings.Contains(registerRecB.Body.String(), errAccountRegistrationConflict.Error()) {
		t.Fatalf("expected duplicate register error message %q, got %s", errAccountRegistrationConflict.Error(), registerRecB.Body.String())
	}
}

func TestConsoleAuthRegisterDisabled(t *testing.T) {
	handler := NewWorkerHandler(registrytest.NewStore(t), 15*time.Second, nil)
	auth := newTestConsoleAuthWithRegistration(t, false)
	router := mustNewRouter(t, handler, auth, newTestMCPAuth(t), nil)
	adminCookie := loginSessionCookie(t, router)

	registerReq := httptest.NewRequest(http.MethodPost, "/api/v1/accounts", strings.NewReader(`{"username":"member-x","password":"pass"}`))
	registerReq.Header.Set("Content-Type", "application/json")
	registerReq.AddCookie(adminCookie)
	registerRec := httptest.NewRecorder()
	router.ServeHTTP(registerRec, registerReq)
	if registerRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when registration is disabled, got %d body=%s", registerRec.Code, registerRec.Body.String())
	}
}

func TestConsoleAuthChangePasswordLifecycle(t *testing.T) {
	handler := NewWorkerHandler(registrytest.NewStore(t), 15*time.Second, nil)
	auth := newTestConsoleAuth(t)
	router := mustNewRouter(t, handler, auth, newTestMCPAuth(t), nil)
	originalCookie := loginSessionCookie(t, router)

	changeReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/password", strings.NewReader(`{"current_password":"password-test","new_password":"password-next"}`))
	changeReq.Header.Set("Content-Type", "application/json")
	changeReq.AddCookie(originalCookie)
	changeRec := httptest.NewRecorder()
	router.ServeHTTP(changeRec, changeReq)
	if changeRec.Code != http.StatusNoContent {
		t.Fatalf("expected 204 for password change, got %d body=%s", changeRec.Code, changeRec.Body.String())
	}

	var renewedCookie *http.Cookie
	for _, cookie := range changeRec.Result().Cookies() {
		if cookie.Name == dashboardSessionCookieName {
			renewedCookie = cookie
			break
		}
	}
	if renewedCookie == nil {
		t.Fatalf("expected renewed session cookie after password change")
	}
	if renewedCookie.Value == originalCookie.Value {
		t.Fatalf("expected renewed session id to differ from original")
	}

	oldSessionReq := httptest.NewRequest(http.MethodGet, "/api/v1/workers", nil)
	oldSessionReq.AddCookie(originalCookie)
	oldSessionRec := httptest.NewRecorder()
	router.ServeHTTP(oldSessionRec, oldSessionReq)
	if oldSessionRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected old session to be invalidated, got %d body=%s", oldSessionRec.Code, oldSessionRec.Body.String())
	}

	oldPasswordReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"username":"admin-test","password":"password-test"}`))
	oldPasswordReq.Header.Set("Content-Type", "application/json")
	oldPasswordRec := httptest.NewRecorder()
	router.ServeHTTP(oldPasswordRec, oldPasswordReq)
	if oldPasswordRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected old password login to fail, got %d body=%s", oldPasswordRec.Code, oldPasswordRec.Body.String())
	}

	newPasswordCookie := loginSessionCookieFor(t, router, "admin-test", "password-next")
	newSessionReq := httptest.NewRequest(http.MethodGet, "/api/v1/workers", nil)
	newSessionReq.AddCookie(newPasswordCookie)
	newSessionRec := httptest.NewRecorder()
	router.ServeHTTP(newSessionRec, newSessionReq)
	if newSessionRec.Code != http.StatusOK {
		t.Fatalf("expected new password session to work, got %d body=%s", newSessionRec.Code, newSessionRec.Body.String())
	}
}

func TestConsoleAuthChangePasswordValidationAndCurrentPassword(t *testing.T) {
	handler := NewWorkerHandler(registrytest.NewStore(t), 15*time.Second, nil)
	auth := newTestConsoleAuth(t)
	router := mustNewRouter(t, handler, auth, newTestMCPAuth(t), nil)
	cookie := loginSessionCookie(t, router)

	missingCurrentReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/password", strings.NewReader(`{"new_password":"password-next"}`))
	missingCurrentReq.Header.Set("Content-Type", "application/json")
	missingCurrentReq.AddCookie(cookie)
	missingCurrentRec := httptest.NewRecorder()
	router.ServeHTTP(missingCurrentRec, missingCurrentReq)
	if missingCurrentRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing current password, got %d body=%s", missingCurrentRec.Code, missingCurrentRec.Body.String())
	}
	if !strings.Contains(missingCurrentRec.Body.String(), errAccountCurrentPasswordRequired.Error()) {
		t.Fatalf("expected current password required message, got %s", missingCurrentRec.Body.String())
	}

	invalidCurrentReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/password", strings.NewReader(`{"current_password":"wrong-pass","new_password":"password-next"}`))
	invalidCurrentReq.Header.Set("Content-Type", "application/json")
	invalidCurrentReq.AddCookie(cookie)
	invalidCurrentRec := httptest.NewRecorder()
	router.ServeHTTP(invalidCurrentRec, invalidCurrentReq)
	if invalidCurrentRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for invalid current password, got %d body=%s", invalidCurrentRec.Code, invalidCurrentRec.Body.String())
	}
	if !strings.Contains(invalidCurrentRec.Body.String(), errAccountCurrentPasswordInvalid.Error()) {
		t.Fatalf("expected invalid current password message, got %s", invalidCurrentRec.Body.String())
	}
}

func TestConsoleAuthListAccountsAdminOnlyAndPagination(t *testing.T) {
	handler := NewWorkerHandler(registrytest.NewStore(t), 15*time.Second, nil)
	auth := newTestConsoleAuthWithRegistration(t, true)
	router := mustNewRouter(t, handler, auth, newTestMCPAuth(t), nil)
	adminCookie := loginSessionCookie(t, router)

	for _, username := range []string{"member-a", "member-b"} {
		registerReq := httptest.NewRequest(http.MethodPost, "/api/v1/accounts", strings.NewReader(`{"username":"`+username+`","password":"member-pass"}`))
		registerReq.Header.Set("Content-Type", "application/json")
		registerReq.AddCookie(adminCookie)
		registerRec := httptest.NewRecorder()
		router.ServeHTTP(registerRec, registerReq)
		if registerRec.Code != http.StatusCreated {
			t.Fatalf("expected register success for %q, got %d body=%s", username, registerRec.Code, registerRec.Body.String())
		}
	}

	listReq := httptest.NewRequest(http.MethodGet, "/api/v1/accounts?page=1&page_size=2", nil)
	listReq.AddCookie(adminCookie)
	listRec := httptest.NewRecorder()
	router.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for account list, got %d body=%s", listRec.Code, listRec.Body.String())
	}

	var payload pagedResponse[accountListItem]
	if err := json.Unmarshal(listRec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode account list payload: %v", err)
	}
	if payload.Total != 3 {
		t.Fatalf("expected total=3 accounts, got %d", payload.Total)
	}
	if payload.Page != 1 || payload.PageSize != 2 {
		t.Fatalf("unexpected pagination payload: page=%d page_size=%d", payload.Page, payload.PageSize)
	}
	if len(payload.Items) != 2 {
		t.Fatalf("expected 2 items on first page, got %d", len(payload.Items))
	}

	nonAdminCookie := loginSessionCookieFor(t, router, "member-a", "member-pass")
	nonAdminListReq := httptest.NewRequest(http.MethodGet, "/api/v1/accounts", nil)
	nonAdminListReq.AddCookie(nonAdminCookie)
	nonAdminListRec := httptest.NewRecorder()
	router.ServeHTTP(nonAdminListRec, nonAdminListReq)
	if nonAdminListRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin account list, got %d body=%s", nonAdminListRec.Code, nonAdminListRec.Body.String())
	}
}

func TestConsoleAuthDeleteAccountGuardsAndCascade(t *testing.T) {
	ctx := context.Background()
	db := openTestAuthDB(t)
	defer func() {
		_ = db.Close()
	}()
	seedTestAccount(t, db.Queries, testDashboardAccountID, testDashboardUsername, testDashboardPassword, true)
	seedTestAccount(t, db.Queries, "acc-admin-second", "admin-second", "admin-second-pass", true)

	store, err := registry.NewStoreWithPersistence(db)
	if err != nil {
		t.Fatalf("new registry store: %v", err)
	}
	handler := NewWorkerHandler(store, 15*time.Second, nil)
	auth, err := NewConsoleAuth(db, true)
	if err != nil {
		t.Fatalf("new console auth: %v", err)
	}
	now := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	proxyHandler := newProxyRouteHandlerWithStoreForTest(t, &proxyRouteResolverStub{}, store, now, time.Hour)
	handler.SetProxyRouteHandler(proxyHandler)
	mcpAuth, err := NewMCPAuthWithPersistence(db)
	if err != nil {
		t.Fatalf("new mcp auth: %v", err)
	}
	router := mustNewRouter(t, handler, auth, mcpAuth, nil)
	adminCookie := loginSessionCookie(t, router)

	registerReq := httptest.NewRequest(http.MethodPost, "/api/v1/accounts", strings.NewReader(`{"username":"member-to-delete","password":"member-pass"}`))
	registerReq.Header.Set("Content-Type", "application/json")
	registerReq.AddCookie(adminCookie)
	registerRec := httptest.NewRecorder()
	router.ServeHTTP(registerRec, registerReq)
	if registerRec.Code != http.StatusCreated {
		t.Fatalf("expected register success, got %d body=%s", registerRec.Code, registerRec.Body.String())
	}
	var registerPayload registerAccountResponse
	if err := json.Unmarshal(registerRec.Body.Bytes(), &registerPayload); err != nil {
		t.Fatalf("decode register payload: %v", err)
	}
	memberID := registerPayload.Account.AccountID
	if strings.TrimSpace(memberID) == "" {
		t.Fatalf("expected member account_id")
	}

	memberToken := "member-token-delete-case"
	if _, err := mcpAuth.createToken(ctx, memberID, "member-token", &memberToken); err != nil {
		t.Fatalf("seed member token failed: %v", err)
	}
	memberCookie := loginSessionCookieFor(t, router, "member-to-delete", "member-pass")
	memberRouteKey := "ceirceirceirceirceirceirce"
	adminRouteKey := "deirceirceirceirceirceirce"
	seedProxyRouteForAccount(t, store, proxyHandler, memberRouteKey, memberID, now)
	seedProxyRouteForAccount(t, store, proxyHandler, adminRouteKey, testDashboardAccountID, now)

	deleteSelfReq := httptest.NewRequest(http.MethodDelete, "/api/v1/accounts/"+testDashboardAccountID, nil)
	deleteSelfReq.AddCookie(adminCookie)
	deleteSelfRec := httptest.NewRecorder()
	router.ServeHTTP(deleteSelfRec, deleteSelfReq)
	if deleteSelfRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for deleting self, got %d body=%s", deleteSelfRec.Code, deleteSelfRec.Body.String())
	}
	if !hasActiveProxyRoute(t, store, adminRouteKey, now) {
		t.Fatalf("rejected self-deletion revoked account proxy route")
	}

	deleteAdminReq := httptest.NewRequest(http.MethodDelete, "/api/v1/accounts/acc-admin-second", nil)
	deleteAdminReq.AddCookie(adminCookie)
	deleteAdminRec := httptest.NewRecorder()
	router.ServeHTTP(deleteAdminRec, deleteAdminReq)
	if deleteAdminRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for deleting admin account, got %d body=%s", deleteAdminRec.Code, deleteAdminRec.Body.String())
	}

	deleteMissingReq := httptest.NewRequest(http.MethodDelete, "/api/v1/accounts/acc-missing", nil)
	deleteMissingReq.AddCookie(adminCookie)
	deleteMissingRec := httptest.NewRecorder()
	router.ServeHTTP(deleteMissingRec, deleteMissingReq)
	if deleteMissingRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for deleting missing account, got %d body=%s", deleteMissingRec.Code, deleteMissingRec.Body.String())
	}
	if !hasActiveProxyRoute(t, store, memberRouteKey, now) {
		t.Fatalf("rejected account deletion changed unrelated proxy route")
	}

	deleteMemberReq := httptest.NewRequest(http.MethodDelete, "/api/v1/accounts/"+memberID, nil)
	deleteMemberReq.AddCookie(adminCookie)
	deleteMemberRec := httptest.NewRecorder()
	router.ServeHTTP(deleteMemberRec, deleteMemberReq)
	if deleteMemberRec.Code != http.StatusNoContent {
		t.Fatalf("expected 204 for deleting member account, got %d body=%s", deleteMemberRec.Code, deleteMemberRec.Body.String())
	}
	if hasActiveProxyRoute(t, store, memberRouteKey, now) {
		t.Fatalf("deleted member proxy route remained in db")
	}
	if !hasActiveProxyRoute(t, store, adminRouteKey, now) {
		t.Fatalf("deleting member revoked another account's proxy route")
	}

	memberSessionReq := httptest.NewRequest(http.MethodGet, "/api/v1/tokens", nil)
	memberSessionReq.AddCookie(memberCookie)
	memberSessionRec := httptest.NewRecorder()
	router.ServeHTTP(memberSessionRec, memberSessionReq)
	if memberSessionRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected deleted member session to be invalidated, got %d body=%s", memberSessionRec.Code, memberSessionRec.Body.String())
	}

	memberLoginReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"username":"member-to-delete","password":"member-pass"}`))
	memberLoginReq.Header.Set("Content-Type", "application/json")
	memberLoginRec := httptest.NewRecorder()
	router.ServeHTTP(memberLoginRec, memberLoginReq)
	if memberLoginRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected deleted member login to fail, got %d body=%s", memberLoginRec.Code, memberLoginRec.Body.String())
	}

	remainingTokens, err := db.Queries.ListAccessCredentialsByAccountAndKind(ctx, sqlc.ListAccessCredentialsByAccountAndKindParams{
		AccountID: memberID,
		Kind:      credentialKindMCPToken,
	})
	if err != nil {
		t.Fatalf("list member tokens after delete: %v", err)
	}
	if len(remainingTokens) != 0 {
		t.Fatalf("expected member tokens to be deleted by cascade, got %d", len(remainingTokens))
	}
	persistedRoutes := listAllActiveProxyRoutes(t, store)
	if len(persistedRoutes) != 1 || persistedRoutes[0].RouteKey != adminRouteKey {
		t.Fatalf("unexpected proxy routes after account delete: %#v", persistedRoutes)
	}

	// Deleting an account that still owns a persistent volume must fail with 409 Conflict.
	seedTestAccount(t, db.Queries, "acc-vol-owner", "vol-owner", "vol-pass", false)
	if err := db.Queries.CreatePersistentVolume(ctx, sqlc.CreatePersistentVolumeParams{
		OwnerID:         "acc-vol-owner",
		VolumeID:        "vol-guard",
		CreatedAtUnixMs: now.UnixMilli(),
		UpdatedAtUnixMs: now.UnixMilli(),
	}); err != nil {
		t.Fatalf("seed persistent volume: %v", err)
	}
	deleteVolOwnerReq := httptest.NewRequest(http.MethodDelete, "/api/v1/accounts/acc-vol-owner", nil)
	deleteVolOwnerReq.AddCookie(adminCookie)
	deleteVolOwnerRec := httptest.NewRecorder()
	router.ServeHTTP(deleteVolOwnerRec, deleteVolOwnerReq)
	if deleteVolOwnerRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 for deleting account with persistent volumes, got %d body=%s", deleteVolOwnerRec.Code, deleteVolOwnerRec.Body.String())
	}
}

func seedProxyRouteForAccount(
	t *testing.T,
	store *registry.Store,
	_ *ProxyRouteHandler,
	routeKey string,
	ownerID string,
	now time.Time,
) {
	t.Helper()
	registrytest.SeedWorker(t, store, "worker-1")
	sessionID := "session-" + ownerID
	seedTerminalSessionForProxyTest(t, store, ownerID, sessionID, "worker-1", now)
	inserted, err := store.InsertProxyRoute(context.Background(), sqlc.ProxyRoute{
		RouteKey:        routeKey,
		OwnerID:         ownerID,
		SessionID:       sessionID,
		NodeID:          "worker-1",
		Port:            8080,
		CreatedAtUnixMs: now.UnixMilli(),
		ExpiresAtUnixMs: now.Add(time.Hour).UnixMilli(),
	}, testProxyRouteMaxPerAccount, testProxyRouteMaxPerSession)
	if err != nil {
		t.Fatalf("insert proxy route: %v", err)
	}
	if !inserted {
		t.Fatalf("proxy route %q was not inserted", routeKey)
	}
}

func TestDashboardSessionStoredHashedNotPlaintext(t *testing.T) {
	ctx := context.Background()
	bundle := newTestAuthBundle(t, false)
	seedTestAccount(t, bundle.DB.Queries, "acc-hash-test", "hash-user", "hash-pass", false)

	handler := NewWorkerHandler(registrytest.NewStore(t), 15*time.Second, nil)
	router := mustNewRouter(t, handler, bundle.ConsoleAuth, bundle.MCPAuth, bundle.APIKeyAuth)

	loginReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"username":"hash-user","password":"hash-pass"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	router.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login failed: status=%d body=%s", loginRec.Code, loginRec.Body.String())
	}

	var sessionCookie *http.Cookie
	for _, cookie := range loginRec.Result().Cookies() {
		if cookie.Name == dashboardSessionCookieName {
			sessionCookie = cookie
			break
		}
	}
	if sessionCookie == nil || strings.TrimSpace(sessionCookie.Value) == "" {
		t.Fatal("expected non-empty session cookie on login")
	}

	// Raw cookie value must NOT be stored plaintext in dashboard_sessions.
	var rawCount int
	if err := bundle.DB.SQL.QueryRowContext(ctx, `SELECT COUNT(*) FROM dashboard_sessions WHERE session_id = ?`, sessionCookie.Value).Scan(&rawCount); err != nil {
		t.Fatalf("query raw session_id: %v", err)
	}
	if rawCount != 0 {
		t.Fatal("raw session cookie value must not be stored plaintext in dashboard_sessions")
	}

	// Hashed value MUST be stored and usable for authenticated requests.
	expectedHash := bundle.DB.Hasher.Hash(sessionCookie.Value)
	var hashedCount int
	if err := bundle.DB.SQL.QueryRowContext(ctx, `SELECT COUNT(*) FROM dashboard_sessions WHERE session_id = ?`, expectedHash).Scan(&hashedCount); err != nil {
		t.Fatalf("query hashed session_id: %v", err)
	}
	if hashedCount != 1 {
		t.Fatalf("expected 1 hashed session row, got %d", hashedCount)
	}

	sessionReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/session", nil)
	sessionReq.AddCookie(sessionCookie)
	sessionRec := httptest.NewRecorder()
	router.ServeHTTP(sessionRec, sessionReq)
	if sessionRec.Code != http.StatusOK {
		t.Fatalf("authenticated session check failed: status=%d body=%s", sessionRec.Code, sessionRec.Body.String())
	}
}

func TestPruneExpiredDashboardSessionsDeletesOnlyExpired(t *testing.T) {
	ctx := context.Background()
	bundle := newTestAuthBundle(t, false)
	seedTestAccount(t, bundle.DB.Queries, "acc-prune-test", "prune-user", "prune-pass", false)

	base := time.Unix(1_700_960_000, 0)
	if err := bundle.DB.Queries.InsertDashboardSession(ctx, sqlc.InsertDashboardSessionParams{
		SessionID:       bundle.DB.Hasher.Hash("expired-token"),
		AccountID:       "acc-prune-test",
		ExpiresAtUnixMs: base.Add(-time.Minute).UnixMilli(),
		CreatedAtUnixMs: base.Add(-2 * time.Hour).UnixMilli(),
	}); err != nil {
		t.Fatalf("insert expired session: %v", err)
	}
	if err := bundle.DB.Queries.InsertDashboardSession(ctx, sqlc.InsertDashboardSessionParams{
		SessionID:       bundle.DB.Hasher.Hash("active-token"),
		AccountID:       "acc-prune-test",
		ExpiresAtUnixMs: base.Add(time.Hour).UnixMilli(),
		CreatedAtUnixMs: base.UnixMilli(),
	}); err != nil {
		t.Fatalf("insert active session: %v", err)
	}

	removed, err := bundle.ConsoleAuth.PruneExpiredDashboardSessions(ctx, base)
	if err != nil {
		t.Fatalf("PruneExpiredDashboardSessions: %v", err)
	}
	if removed != 1 {
		t.Fatalf("expected 1 expired session pruned, got %d", removed)
	}

	var remaining int
	if err := bundle.DB.SQL.QueryRowContext(ctx, `SELECT COUNT(*) FROM dashboard_sessions`).Scan(&remaining); err != nil {
		t.Fatalf("count remaining dashboard_sessions: %v", err)
	}
	if remaining != 1 {
		t.Fatalf("expected 1 active session remaining, got %d", remaining)
	}
}

func TestLogoutReturns500OnSessionDeleteDBError(t *testing.T) {
	ctx := context.Background()
	bundle := newTestAuthBundle(t, false)
	seedTestAccount(t, bundle.DB.Queries, "acc-logout-err", "logout-user", "logout-pass", false)

	handler := NewWorkerHandler(registrytest.NewStore(t), 15*time.Second, nil)
	router := mustNewRouter(t, handler, bundle.ConsoleAuth, bundle.MCPAuth, bundle.APIKeyAuth)

	loginReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"username":"logout-user","password":"logout-pass"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	router.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login failed: %d", loginRec.Code)
	}
	sessionCookie := loginRec.Result().Cookies()[0]

	if _, err := bundle.DB.SQL.ExecContext(ctx, `
		CREATE TRIGGER fail_delete_dashboard_session
		BEFORE DELETE ON dashboard_sessions
		BEGIN SELECT RAISE(FAIL, 'delete failed'); END
	`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	logoutReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", nil)
	logoutReq.AddCookie(sessionCookie)
	logoutRec := httptest.NewRecorder()
	router.ServeHTTP(logoutRec, logoutReq)
	if logoutRec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 when logout session deletion fails, got %d body=%s", logoutRec.Code, logoutRec.Body.String())
	}
	if len(logoutRec.Result().Cookies()) != 0 {
		t.Fatalf("logout must not clear cookie when session deletion fails: %#v", logoutRec.Result().Cookies())
	}
}

func TestChangePasswordRollsBackOnSessionRefreshDBError(t *testing.T) {
	ctx := context.Background()
	bundle := newTestAuthBundle(t, false)
	seedTestAccount(t, bundle.DB.Queries, "acc-pw-tx", "pw-user", "old-pass", false)

	handler := NewWorkerHandler(registrytest.NewStore(t), 15*time.Second, nil)
	router := mustNewRouter(t, handler, bundle.ConsoleAuth, bundle.MCPAuth, bundle.APIKeyAuth)

	loginReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"username":"pw-user","password":"old-pass"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	router.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login failed: %d", loginRec.Code)
	}
	oldCookie := loginRec.Result().Cookies()[0]

	beforeAccount, err := bundle.DB.Queries.GetAccountByID(ctx, "acc-pw-tx")
	if err != nil {
		t.Fatalf("get account before change: %v", err)
	}

	// Inject failure when inserting the replacement session inside the transaction.
	if _, err := bundle.DB.SQL.ExecContext(ctx, `
		CREATE TRIGGER fail_insert_dashboard_session
		BEFORE INSERT ON dashboard_sessions
		BEGIN SELECT RAISE(FAIL, 'insert session failed'); END
	`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	changeReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/password", strings.NewReader(`{"current_password":"old-pass","new_password":"new-pass"}`))
	changeReq.Header.Set("Content-Type", "application/json")
	changeReq.AddCookie(oldCookie)
	changeRec := httptest.NewRecorder()
	router.ServeHTTP(changeRec, changeReq)
	if changeRec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 when session refresh fails inside ChangePassword tx, got %d body=%s", changeRec.Code, changeRec.Body.String())
	}
	if len(changeRec.Result().Cookies()) != 0 {
		t.Fatalf("ChangePassword must not set cookie when transaction rolls back: %#v", changeRec.Result().Cookies())
	}

	// Password hash must remain rolled back to old password.
	afterAccount, err := bundle.DB.Queries.GetAccountByID(ctx, "acc-pw-tx")
	if err != nil {
		t.Fatalf("get account after rollback: %v", err)
	}
	if afterAccount.PasswordHash != beforeAccount.PasswordHash {
		t.Fatal("password hash must be rolled back when session refresh fails")
	}

	// Old session must still be active because DeleteDashboardSessionsByAccountID rolled back too.
	sessionReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/session", nil)
	sessionReq.AddCookie(oldCookie)
	sessionRec := httptest.NewRecorder()
	router.ServeHTTP(sessionRec, sessionReq)
	if sessionRec.Code != http.StatusOK {
		t.Fatalf("old session must remain valid after ChangePassword tx rollback, got %d body=%s", sessionRec.Code, sessionRec.Body.String())
	}
}
