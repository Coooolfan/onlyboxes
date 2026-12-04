package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/console/internal/grpcserver"
	"github.com/onlyboxes/onlyboxes/console/internal/registry"
)

func TestVolumeAPIUsesExecutionTokenAndAccountScope(t *testing.T) {
	auth := newTestAuthBundle(t, false)
	t.Cleanup(func() { _ = auth.DB.Close() })
	seedTestAccount(t, auth.DB.Queries, "acc-other", "other", "other-password", false)
	tokenA, tokenB := "te:test-volume-a", "te:test-volume-b"
	for owner, token := range map[string]string{testDashboardAccountID: tokenA, "acc-other": tokenB} {
		if _, _, err := auth.MCPAuth.createToken(context.Background(), owner, "volume-test", &token); err != nil {
			t.Fatal(err)
		}
	}
	store, err := registry.NewStoreWithPersistence(auth.DB)
	if err != nil {
		t.Fatal(err)
	}
	svc := grpcserver.NewRegistryService(store, nil, 5, 15, time.Minute)
	handler := NewWorkerHandler(store, 15*time.Second, svc, svc, svc, "")
	handler.SetRegistryService(svc)
	router := mustNewRouter(t, handler, auth.ConsoleAuth, auth.MCPAuth, auth.APIKeyAuth)

	request := func(method, path, token, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, rec.Code, want, rec.Body)
		}
		return rec
	}

	const path = "/api/v1/volumes"
	const item = path + "/project"
	request(http.MethodGet, path, "", "", http.StatusUnauthorized)
	request(http.MethodPost, path, tokenA, `{"volume_id":"project","size_bytes":123}`, http.StatusBadRequest)
	unavailable := request(http.MethodPost, path, tokenA, `{"volume_id":"project"}`, http.StatusServiceUnavailable)
	var failure struct{ Code string }
	if err := json.Unmarshal(unavailable.Body.Bytes(), &failure); err != nil || failure.Code != "volume_unavailable" {
		t.Fatalf("storage unavailable = %s", unavailable.Body)
	}
	svc.SetPersistentVolumeConfig(&registryv1.PersistentVolumeConfig{})
	created := request(http.MethodPost, path, tokenA, `{"volume_id":"project"}`, http.StatusAccepted)
	if got := created.Header().Get("Location"); got != item {
		t.Fatalf("Location = %q, want %q", got, item)
	}
	repeated := request(http.MethodPost, path, tokenA, `{"volume_id":"project"}`, http.StatusAccepted)
	if repeated.Body.String() != created.Body.String() {
		t.Fatalf("duplicate create returned a different volume: %s", repeated.Body)
	}
	request(http.MethodGet, item, tokenB, "", http.StatusNotFound)
	request(http.MethodDelete, item, tokenB, "", http.StatusNotFound)
	request(http.MethodDelete, item, tokenA, "", http.StatusConflict)
	request(http.MethodPost, "/api/v1/tasks", tokenA, `{"capability":"volumeLifecycle","input":{"operation":"delete"}}`, http.StatusForbidden)

	list := request(http.MethodGet, path+"?page_size=1", tokenA, "", http.StatusOK)
	var body struct {
		Items []volumeItem
		Total int
	}
	if err := json.Unmarshal(list.Body.Bytes(), &body); err != nil || body.Total != 1 || len(body.Items) != 1 || body.Items[0].VolumeID != "project" {
		t.Fatalf("list = %s, %v", list.Body, err)
	}
}
