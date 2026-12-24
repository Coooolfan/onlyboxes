package uuidv4

import "testing"

func TestNewAndValid(t *testing.T) {
	seen := map[string]struct{}{}
	for i := 0; i < 16; i++ {
		id, err := New()
		if err != nil {
			t.Fatalf("New failed: %v", err)
		}
		if !Valid(id) {
			t.Fatalf("expected valid UUID, got %q", id)
		}
		if id[14] != '4' {
			t.Fatalf("expected version 4 nibble, got %q", id)
		}
		switch id[19] {
		case '8', '9', 'a', 'b':
		default:
			t.Fatalf("expected RFC 4122 variant nibble, got %q", id)
		}
		if _, dup := seen[id]; dup {
			t.Fatalf("duplicate UUID %q", id)
		}
		seen[id] = struct{}{}
	}
	if !Valid(NewString()) {
		t.Fatal("NewString returned invalid UUID")
	}
	for _, invalid := range []string{"", "not-a-uuid", "12345678-1234-1234-1234-12345678901g", "12345678123412341234123456789012"} {
		if Valid(invalid) {
			t.Fatalf("expected %q to be invalid", invalid)
		}
	}
}
