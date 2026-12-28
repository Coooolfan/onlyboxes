package httpapi

import (
	"cmp"
	"errors"
	"strings"
	"time"

	"github.com/onlyboxes/onlyboxes/console/internal/buildinfo"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence/sqlc"
)

const (
	dashboardSessionCookieName      = "onlyboxes_console_session"
	dashboardSessionMaxAgeSec       = 12 * 60 * 60
	dashboardUsernamePrefix         = "admin-"
	dashboardUsernameRandomByteSize = 4
	dashboardPasswordRandomByteSize = 24
	dashboardPasswordHashAlgo       = "bcrypt"
	dashboardPasswordBCryptCost     = 12
	accountIDPrefix                 = "acc_"
	accountIDRandomByteSize         = 16
	maxAccountUsernameRunes         = 64
	initialAdminAPIKeyName          = "initial-admin"

	requestAccountGinKey          = "request_account"
	requestAuthMethodGinKey       = "request_auth_method"
	requestAuthMethodCookie       = "cookie"
	requestAuthMethodAPIKey       = "api_key"
	requestAuthMethodDashboardJIT = "dashboard_jit"
)

var (
	dashboardSessionTTL               = 12 * time.Hour
	errAccountUsernameRequired        = errors.New("username is required")
	errAccountUsernameTooLong         = errors.New("username length must be <= 64")
	errAccountPasswordRequired        = errors.New("password is required")
	errAccountCurrentPasswordRequired = errors.New("current_password is required")
	errAccountNewPasswordRequired     = errors.New("new_password is required")
	errAccountCurrentPasswordInvalid  = errors.New("invalid current password")
	errAccountRegistrationDisabled    = errors.New("registration is disabled")
	errAccountRegistrationConflict    = errors.New("username already exists")
	errAccountNotFound                = errors.New("account not found")
	errAccountDeleteSelfForbidden     = errors.New("cannot delete current account")
	errAccountDeleteAdminForbidden    = errors.New("cannot delete admin account")
	ErrConsoleQueriesRequired         = errors.New("console auth requires non-nil queries")
	accountIDGenerator                = generateAccountID
)

type DashboardCredentials struct {
	Username string
	Password string
}

type AdminAccountInitResult struct {
	AccountID         string
	Username          string
	PasswordPlaintext string
	InitializedNow    bool
	EnvIgnored        bool
	APIKeyInitialized bool
	APIKeyName        string
	APIKeyPlaintext   string
}

type SessionAccount struct {
	AccountID string `json:"account_id"`
	Username  string `json:"username"`
	IsAdmin   bool   `json:"is_admin"`
}

type ConsoleAuth struct {
	queries              *sqlc.Queries
	db                   *persistence.DB
	dashboardJITVerifier *jitTokenVerifier
	registrationEnabled  bool
	onAccountDeleted     func(string)
	nowFn                func() time.Time
}

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type changePasswordRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

type accountSessionResponse struct {
	Authenticated       bool           `json:"authenticated,omitempty"`
	Account             SessionAccount `json:"account"`
	RegistrationEnabled bool           `json:"registration_enabled"`
	ConsoleVersion      string         `json:"console_version"`
	ConsoleRepoURL      string         `json:"console_repo_url"`
}

type registerAccountResponse struct {
	Account   SessionAccount `json:"account"`
	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
}

type accountListItem struct {
	AccountID string    `json:"account_id"`
	Username  string    `json:"username"`
	IsAdmin   bool      `json:"is_admin"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type createAccountInput struct {
	Username string
	Password string
	IsAdmin  bool
	Now      time.Time
}

type createdAccount struct {
	AccountID string
	Username  string
	IsAdmin   bool
	CreatedAt time.Time
	UpdatedAt time.Time
}

func consoleVersion() string {
	return cmp.Or(strings.TrimSpace(buildinfo.Version), "dev")
}

func nowFrom(fn func() time.Time) time.Time {
	if fn != nil {
		return fn()
	}
	return time.Now()
}

func NewConsoleAuth(db *persistence.DB, registrationEnabled bool) (*ConsoleAuth, error) {
	if db == nil || db.Queries == nil || db.Hasher == nil {
		return nil, ErrConsoleQueriesRequired
	}
	return &ConsoleAuth{
		queries:             db.Queries,
		db:                  db,
		registrationEnabled: registrationEnabled,
		nowFn:               time.Now,
	}, nil
}

func (a *ConsoleAuth) SetAccountDeletedHook(fn func(string)) {
	if a == nil {
		return
	}
	a.onAccountDeleted = fn
}

// SetDashboardJITSigningKey enables dashboard JIT authentication.
// The key MUST differ from the MCP JIT signing key — the two channels share
// the (iss, sub) → account derivation, but each owns its own signing material
// so that a leak of one key never lets an attacker forge tokens on the other.
// Pass empty to disable.
func (a *ConsoleAuth) SetDashboardJITSigningKey(key string) {
	if a == nil {
		return
	}
	verifier := newJITTokenVerifier(key, dashboardJitTokenPrefix, dashboardJitScope)
	if verifier != nil {
		verifier.nowFn = a.nowFn
	}
	a.dashboardJITVerifier = verifier
}

func (a *ConsoleAuth) sessionResponse(account SessionAccount) accountSessionResponse {
	return accountSessionResponse{
		Authenticated:       true,
		Account:             account,
		RegistrationEnabled: a.registrationEnabled,
		ConsoleVersion:      consoleVersion(),
		ConsoleRepoURL:      buildinfo.RepoURL,
	}
}
