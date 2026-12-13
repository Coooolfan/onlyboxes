package volume

import "testing"

func TestInspectFilesystemHeader(t *testing.T) {
	blank := make([]byte, 4096)
	sig, err := inspectFilesystemHeader(blank)
	if err != nil || sig != "" {
		t.Fatalf("blank header = (%q, %v), want empty", sig, err)
	}

	ext4 := make([]byte, 4096)
	ext4[1024+0x38] = 0x53
	ext4[1024+0x39] = 0xef
	sig, err = inspectFilesystemHeader(ext4)
	if err != nil || sig != "ext4" {
		t.Fatalf("ext4 header = (%q, %v), want ext4", sig, err)
	}

	unknown := make([]byte, 4096)
	unknown[0] = 'X'
	if _, err := inspectFilesystemHeader(unknown); err == nil {
		t.Fatal("accepted non-ext4 non-zero header")
	}
}
