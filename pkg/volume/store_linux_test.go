//go:build linux && (amd64 || arm64)

package volume

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"unsafe"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/api/volumeproto"
)

func TestVolumeStoreUsesConfiguredObjectPrefix(t *testing.T) {
	key := strings.Repeat("a", 64)
	prefix := "sandbox/prod/" + key + "/"
	object := prefix + "0000000000000000"
	token := prefix + "s3backer-mounted"
	var deleted atomic.Bool

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Query().Has("delete") {
			var request struct {
				Keys []string `xml:"Object>Key"`
			}
			if err := xml.NewDecoder(r.Body).Decode(&request); err != nil || len(request.Keys) != 1 || request.Keys[0] != object {
				t.Errorf("deleted objects = %v, error = %v", request.Keys, err)
				http.Error(w, "invalid delete", http.StatusBadRequest)
				return
			}
			deleted.Store(true)
			fmt.Fprint(w, "<DeleteResult/>")
			return
		}
		listPrefix := r.URL.Query().Get("prefix")
		switch {
		case listPrefix == token:
			fmt.Fprintf(w, "<ListBucketResult><Contents><Key>%s</Key></Contents></ListBucketResult>", token)
		case listPrefix == prefix && !deleted.Load():
			fmt.Fprintf(w, "<ListBucketResult><Contents><Key>%s</Key></Contents></ListBucketResult>", object)
		case listPrefix == prefix:
			fmt.Fprint(w, "<ListBucketResult/>")
		default:
			t.Errorf("unexpected list prefix: %q", listPrefix)
			http.Error(w, "invalid prefix", http.StatusBadRequest)
		}
	}))
	defer server.Close()

	dir := t.TempDir()
	cfg := &registryv1.PersistentVolumeConfig{
		Endpoint: server.URL + "/", Bucket: "volumes", AccessKeyId: "test-id",
		SecretAccessKey: "test-secret", Size: "64M", Prefix: "onlyboxes",
	}
	writeConfig := func() {
		t.Helper()
		data, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "settings.json"), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeConfig()
	original, err := openVolumeStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Prefix = "sandbox/prod"
	writeConfig()
	if _, err := Manage(context.Background(), dir, volumeproto.LifecycleRequest{
		Operation: volumeproto.OpCheck, Key: key, Backend: original.id,
	}); err == nil {
		t.Fatal("custom prefix was accepted as the original backend")
	}
	store, err := openVolumeStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.checkIdle(context.Background(), key); err != ErrInUse {
		t.Fatalf("configured prefix mount marker was missed: %v", err)
	}
	if err := store.delete(context.Background(), key); err != nil || !deleted.Load() {
		t.Fatalf("configured prefix deletion failed: %v", err)
	}
}

func TestFITRIMRangeABI(t *testing.T) {
	if got := unsafe.Sizeof(fstrimRange{}); got != 24 {
		t.Fatalf("sizeof(fstrimRange) = %d, want 24", got)
	}
	wantIoctl := uintptr((3 << 30) | (24 << 16) | ('X' << 8) | 121)
	if ioctlFITRIM != wantIoctl {
		t.Fatalf("ioctlFITRIM = 0x%x, want 0x%x", ioctlFITRIM, wantIoctl)
	}
}
