package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base32"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/onlyboxes/onlyboxes/api/proxytoken"
	"github.com/onlyboxes/onlyboxes/console/internal/grpcserver"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence/sqlc"
	"github.com/onlyboxes/onlyboxes/console/internal/registry"
)

const (
	proxyInternalAuthHeader         = "X-Onlyboxes-Internal-Token"
	proxyOriginalHostHeader         = "X-Original-Host"
	proxyUpstreamHeader             = "X-Onlyboxes-Upstream"
	proxyUpstreamHostHeader         = "X-Onlyboxes-Upstream-Host"
	proxyUpstreamTrafficTokenHeader = "X-Onlyboxes-Upstream-Traffic-Token"
	proxyRouteKeyBytes              = 16
	proxyRouteKeyMinLength          = 8
	proxyRouteKeyMaxLength          = 26
	proxyBaseDomainMaxBytes         = 253 - 1 - proxyRouteKeyMaxLength
	proxyRouteCreateAttempts        = 8
	proxyRouteMaxTTL                = 7 * 24 * time.Hour
	defaultProxyRoutePageSize       = 20
)

type ProxyRouteResolver interface {
	ResolveProxySession(ownerID string, externalSessionID string, now time.Time) (grpcserver.ProxySessionTarget, error)
	AuthorizeProxyRoute(ctx context.Context, workerID string, scopedSessionID string, port int, routeExpiresAt time.Time, now time.Time) (grpcserver.ProxyAuthorization, error)
}

type ProxyRouteHandler struct {
	resolver       ProxyRouteResolver
	store          *registry.Store
	baseDomain     string
	publicScheme   string
	internalToken  string
	routeTTL       time.Duration
	routeKeyLength int
	maxPerAccount  int
	maxPerSession  int
	nowFn          func() time.Time
	randomReader   io.Reader
}

type createProxyRouteRequest struct {
	SessionID string `json:"session_id"`
	Port      int    `json:"port"`
}

type proxyRouteResponse struct {
	RouteKey  string    `json:"route_key"`
	AccountID string    `json:"account_id"`
	SessionID string    `json:"session_id"`
	Port      int       `json:"port"`
	URL       string    `json:"url"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

func NewProxyRouteHandler(
	resolver ProxyRouteResolver,
	store *registry.Store,
	baseDomain string,
	publicScheme string,
	internalToken string,
	routeTTL time.Duration,
	routeKeyLength int,
	maxPerAccount int,
	maxPerSession int,
) (*ProxyRouteHandler, error) {
	if resolver == nil {
		return nil, errors.New("proxy route resolver is required")
	}
	if store == nil {
		return nil, errors.New("proxy route store is required")
	}
	normalizedDomain, err := normalizeProxyBaseDomain(baseDomain)
	if err != nil {
		return nil, err
	}
	normalizedScheme, err := normalizeProxyPublicScheme(publicScheme)
	if err != nil {
		return nil, err
	}
	internalToken = strings.TrimSpace(internalToken)
	if internalToken == "" {
		return nil, errors.New("proxy internal auth token is required")
	}
	if routeTTL <= 0 || routeTTL > proxyRouteMaxTTL {
		return nil, errors.New("proxy route TTL must be between 1 second and 7 days")
	}
	if routeKeyLength < proxyRouteKeyMinLength || routeKeyLength > proxyRouteKeyMaxLength {
		return nil, fmt.Errorf("proxy route key length must be between %d and %d", proxyRouteKeyMinLength, proxyRouteKeyMaxLength)
	}
	if maxPerAccount <= 0 {
		return nil, errors.New("proxy route max per account must be positive")
	}
	if maxPerSession <= 0 {
		return nil, errors.New("proxy route max per session must be positive")
	}
	return &ProxyRouteHandler{
		resolver:       resolver,
		store:          store,
		baseDomain:     normalizedDomain,
		publicScheme:   normalizedScheme,
		internalToken:  internalToken,
		routeTTL:       routeTTL,
		routeKeyLength: routeKeyLength,
		maxPerAccount:  maxPerAccount,
		maxPerSession:  maxPerSession,
		nowFn:          time.Now,
		randomReader:   rand.Reader,
	}, nil
}

func (h *ProxyRouteHandler) PruneExpired(ctx context.Context, now time.Time) (int, error) {
	if h == nil || h.store == nil || h.store.Persistence() == nil {
		return 0, errors.New("proxy route store is required")
	}
	if now.IsZero() {
		now = nowFrom(h.nowFn)
	}
	removed, err := h.store.Persistence().Queries.DeleteExpiredProxyRoutes(ctx, now.UnixMilli())
	if err != nil {
		return 0, fmt.Errorf("delete expired proxy routes: %w", err)
	}
	return int(removed), nil
}

func (h *ProxyRouteHandler) Create(c *gin.Context) {
	account, ok := requireSessionAccount(c)
	if !ok {
		return
	}
	ownerID := account.AccountID

	req := createProxyRouteRequest{}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}
	sessionID := strings.TrimSpace(req.SessionID)
	if sessionID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "session_id is required"})
		return
	}
	if len(sessionID) > 256 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "session_id is too long"})
		return
	}
	if req.Port < 1 || req.Port > 65535 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "port must be between 1 and 65535"})
		return
	}

	resolveNow := nowFrom(h.nowFn)
	target, err := h.resolver.ResolveProxySession(ownerID, sessionID, resolveNow)
	if err != nil {
		switch {
		case errors.Is(err, grpcserver.ErrProxySessionNotFound):
			c.JSON(http.StatusNotFound, gin.H{"error": "session not found"})
		case errors.Is(err, grpcserver.ErrProxyWorkerUnavailable):
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "session worker proxy is unavailable"})
		default:
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to resolve session"})
		}
		return
	}

	createNow := nowFrom(h.nowFn)
	if createNow.Before(resolveNow) {
		createNow = resolveNow
	}
	record, err := h.createRoute(c.Request.Context(), ownerID, sessionID, req.Port, target, createNow)
	if err != nil {
		switch {
		case errors.Is(err, grpcserver.ErrProxySessionNotFound), errors.Is(err, registry.ErrProxyRouteTerminalSessionNotFound):
			c.JSON(http.StatusNotFound, gin.H{"error": "session not found"})
		case errors.Is(err, registry.ErrProxyRouteAccountLimitReached):
			c.JSON(http.StatusTooManyRequests, gin.H{"error": "account proxy route limit reached"})
		case errors.Is(err, registry.ErrProxyRouteSessionLimitReached):
			c.JSON(http.StatusTooManyRequests, gin.H{"error": "session proxy route limit reached"})
		default:
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create proxy route"})
		}
		return
	}
	c.JSON(http.StatusCreated, h.routeResponse(record))
}

func (h *ProxyRouteHandler) List(c *gin.Context) {
	ownerID, ok := resolveScopedOwner(c, false, "proxy route not found")
	if !ok {
		return
	}

	page, pageSize, ok := parsePaginationQuery(c, defaultProxyRoutePageSize, false)
	if !ok {
		return
	}

	records, err := h.store.Persistence().Queries.ListActiveProxyRoutes(c.Request.Context(), sqlc.ListActiveProxyRoutesParams{
		OwnerID:         ownerID,
		ExpiresAtUnixMs: nowFrom(h.nowFn).UnixMilli(),
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to list proxy routes"})
		return
	}
	total := len(records)
	start, end := pageBounds(total, page, pageSize)
	items := make([]proxyRouteResponse, 0, end-start)
	for _, record := range records[start:end] {
		items = append(items, h.routeResponse(record))
	}
	c.JSON(http.StatusOK, pagedResponse[proxyRouteResponse]{
		Items:    items,
		Total:    total,
		Page:     page,
		PageSize: pageSize,
	})
}

func (h *ProxyRouteHandler) Delete(c *gin.Context) {
	account, ok := requireSessionAccount(c)
	if !ok {
		return
	}
	routeKey := strings.ToLower(strings.TrimSpace(c.Param("route_key")))
	if !validProxyRouteKey(routeKey) {
		c.JSON(http.StatusNotFound, gin.H{"error": "proxy route not found"})
		return
	}
	rows, err := h.store.Persistence().Queries.DeleteActiveProxyRouteByKeyAndOwner(c.Request.Context(), sqlc.DeleteActiveProxyRouteByKeyAndOwnerParams{
		RouteKey:        routeKey,
		OwnerID:         strings.TrimSpace(account.AccountID),
		ExpiresAtUnixMs: nowFrom(h.nowFn).UnixMilli(),
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to delete proxy route"})
		return
	}
	if rows == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "proxy route not found"})
		return
	}
	c.Status(http.StatusNoContent)
}

func (h *ProxyRouteHandler) Resolve(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if !secureStringEqual(c.GetHeader(proxyInternalAuthHeader), h.internalToken) {
		c.Status(http.StatusUnauthorized)
		return
	}
	routeKey, ok := h.routeKeyFromHost(c.GetHeader(proxyOriginalHostHeader))
	if !ok {
		c.Status(http.StatusForbidden)
		return
	}
	now := nowFrom(h.nowFn)
	record, err := h.store.Persistence().Queries.GetActiveProxyRouteByKey(c.Request.Context(), sqlc.GetActiveProxyRouteByKeyParams{
		RouteKey:        routeKey,
		ExpiresAtUnixMs: now.UnixMilli(),
	})
	if errors.Is(err, sql.ErrNoRows) {
		c.Status(http.StatusForbidden)
		return
	}
	if err != nil {
		c.Status(http.StatusInternalServerError)
		return
	}
	authorization, err := h.resolver.AuthorizeProxyRoute(
		c.Request.Context(),
		record.NodeID,
		"obx:"+record.OwnerID+":"+record.SessionID,
		int(record.Port),
		time.UnixMilli(record.ExpiresAtUnixMs),
		nowFrom(h.nowFn),
	)
	if err != nil {
		if errors.Is(err, grpcserver.ErrProxySessionNotFound) || errors.Is(err, grpcserver.ErrProxyWorkerUnavailable) {
			c.Status(http.StatusForbidden)
			return
		}
		c.Status(http.StatusInternalServerError)
		return
	}
	c.Header(proxyUpstreamHeader, authorization.Upstream)
	upstreamHost := strings.TrimSpace(authorization.UpstreamHost)
	if upstreamHost == "" {
		upstreamHost = strings.TrimSpace(c.GetHeader(proxyOriginalHostHeader))
	}
	c.Header(proxyUpstreamHostHeader, upstreamHost)
	if authorization.Token != "" {
		c.Header(proxytoken.HeaderName, authorization.Token)
	}
	if authorization.TrafficToken != "" {
		c.Header(proxyUpstreamTrafficTokenHeader, authorization.TrafficToken)
	}
	c.Status(http.StatusNoContent)
}

func (h *ProxyRouteHandler) createRoute(
	ctx context.Context,
	ownerID string,
	sessionID string,
	port int,
	target grpcserver.ProxySessionTarget,
	now time.Time,
) (sqlc.ProxyRoute, error) {
	for attempt := 0; attempt < proxyRouteCreateAttempts; attempt++ {
		routeKey, err := generateProxyRouteKey(h.randomReader, h.routeKeyLength)
		if err != nil {
			return sqlc.ProxyRoute{}, err
		}
		record := sqlc.ProxyRoute{
			RouteKey:        routeKey,
			OwnerID:         ownerID,
			SessionID:       sessionID,
			NodeID:          target.WorkerID,
			Port:            int64(port),
			CreatedAtUnixMs: now.UnixMilli(),
			ExpiresAtUnixMs: now.Add(h.routeTTL).UnixMilli(),
		}
		inserted, err := h.store.InsertProxyRoute(ctx, record, h.maxPerAccount, h.maxPerSession)
		if err != nil {
			return sqlc.ProxyRoute{}, err
		}
		if !inserted {
			continue
		}
		return record, nil
	}
	return sqlc.ProxyRoute{}, errors.New("failed to allocate unique proxy route key")
}

func (h *ProxyRouteHandler) routeResponse(record sqlc.ProxyRoute) proxyRouteResponse {
	return proxyRouteResponse{
		RouteKey:  record.RouteKey,
		AccountID: record.OwnerID,
		SessionID: record.SessionID,
		Port:      int(record.Port),
		URL:       h.publicScheme + "://" + record.RouteKey + "." + h.baseDomain,
		CreatedAt: time.UnixMilli(record.CreatedAtUnixMs),
		ExpiresAt: time.UnixMilli(record.ExpiresAtUnixMs),
	}
}

func (h *ProxyRouteHandler) routeKeyFromHost(rawHost string) (string, bool) {
	host := strings.ToLower(strings.TrimSpace(rawHost))
	if host == "" {
		return "", false
	}
	if parsedHost, _, err := net.SplitHostPort(host); err == nil {
		host = parsedHost
	}
	suffix := "." + h.baseDomain
	if !strings.HasSuffix(host, suffix) {
		return "", false
	}
	routeKey := strings.TrimSuffix(host, suffix)
	if !validProxyRouteKey(routeKey) {
		return "", false
	}
	return routeKey, true
}

func generateProxyRouteKey(reader io.Reader, length int) (string, error) {
	if reader == nil {
		return "", errors.New("route key random source is required")
	}
	if length < proxyRouteKeyMinLength || length > proxyRouteKeyMaxLength {
		return "", errors.New("route key length is invalid")
	}
	raw := make([]byte, proxyRouteKeyBytes)
	if _, err := io.ReadFull(reader, raw); err != nil {
		return "", err
	}
	encoded := strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw))
	return encoded[:length], nil
}

func validProxyRouteKey(value string) bool {
	if len(value) < proxyRouteKeyMinLength || len(value) > proxyRouteKeyMaxLength {
		return false
	}
	for _, r := range value {
		if (r < 'a' || r > 'z') && (r < '2' || r > '7') {
			return false
		}
	}
	return true
}

func normalizeProxyBaseDomain(value string) (string, error) {
	domain := strings.ToLower(strings.TrimSpace(value))
	if domain == "" {
		return "", errors.New("proxy public base domain is required")
	}
	if len(domain) > proxyBaseDomainMaxBytes || strings.ContainsAny(domain, "/:") || strings.HasPrefix(domain, ".") || strings.HasSuffix(domain, ".") {
		return "", errors.New("proxy public base domain is invalid")
	}
	labels := strings.Split(domain, ".")
	if len(labels) < 2 {
		return "", errors.New("proxy public base domain must contain at least two labels")
	}
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", errors.New("proxy public base domain is invalid")
		}
		for _, r := range label {
			if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
				return "", errors.New("proxy public base domain is invalid")
			}
		}
	}
	return domain, nil
}

func normalizeProxyPublicScheme(value string) (string, error) {
	scheme := strings.ToLower(strings.TrimSpace(value))
	if scheme != "http" && scheme != "https" {
		return "", errors.New("proxy public scheme must be http or https")
	}
	return scheme, nil
}

func secureStringEqual(provided string, expected string) bool {
	providedHash := sha256.Sum256([]byte(strings.TrimSpace(provided)))
	expectedHash := sha256.Sum256([]byte(expected))
	return subtle.ConstantTimeCompare(providedHash[:], expectedHash[:]) == 1
}
