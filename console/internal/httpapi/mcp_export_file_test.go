package httpapi

import "testing"

func stubExportObjectID(t testing.TB, id string) {
	t.Helper()
	original := newExportObjectID
	newExportObjectID = func() string { return id }
	t.Cleanup(func() {
		newExportObjectID = original
	})
}

func TestBuildExportObjectKey(t *testing.T) {
	stubExportObjectID(t, "fixed-id")

	got := buildExportObjectKey(" /exports/ ", "session/\x00name", "/tmp/report\\v1.png")
	want := "exports/session__name/fixed-id-report_v1.png"
	if got != want {
		t.Fatalf("expected object key %q, got %q", want, got)
	}
}
