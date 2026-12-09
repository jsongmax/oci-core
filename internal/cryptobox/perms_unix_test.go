//go:build !windows

package cryptobox

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTightenPermissionsUnixMode(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := TightenDirPermissions(dir); err != nil {
		t.Fatalf("TightenDirPermissions: %v", err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o700 {
		t.Errorf("dir perm = %04o, want 0700", got)
	}

	dbPath := filepath.Join(dir, "oci-tools.db")
	for _, p := range []string{dbPath, dbPath + "-wal"} {
		if err := os.WriteFile(p, []byte("sqlite"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := TightenSQLitePermissions(dbPath); err != nil {
		t.Fatalf("TightenSQLitePermissions: %v", err)
	}
	for _, p := range []string{dbPath, dbPath + "-wal"} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if got := fi.Mode().Perm(); got != 0o600 {
			t.Errorf("%s perm = %04o, want 0600", p, got)
		}
	}
}
