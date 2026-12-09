//go:build windows

package cryptobox

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"unsafe"
)

var (
	procGetNamedSecurityInfo = modAdvapi32.NewProc("GetNamedSecurityInfoW")
	procConvertSDToStringSD  = modAdvapi32.NewProc("ConvertSecurityDescriptorToStringSecurityDescriptorW")
)

func readDACLSDDL(t *testing.T, path string) string {
	t.Helper()
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	p, err := syscall.UTF16PtrFromString(abs)
	if err != nil {
		t.Fatal(err)
	}
	var sd uintptr
	r1, _, _ := procGetNamedSecurityInfo.Call(
		uintptr(unsafe.Pointer(p)),
		seFileObject,
		daclSecurityInformation,
		0, 0, 0, 0,
		uintptr(unsafe.Pointer(&sd)),
	)
	if r1 != 0 {
		t.Fatalf("GetNamedSecurityInfoW(%s): %v", abs, syscall.Errno(r1))
	}
	defer procLocalFree.Call(sd)

	var strPtr *uint16
	r1, _, callErr := procConvertSDToStringSD.Call(
		sd,
		sddlRevision1,
		daclSecurityInformation,
		uintptr(unsafe.Pointer(&strPtr)),
		0,
	)
	if r1 == 0 {
		t.Fatalf("ConvertSecurityDescriptorToStringSecurityDescriptorW: %v", callErr)
	}
	defer procLocalFree.Call(uintptr(unsafe.Pointer(strPtr)))

	return syscall.UTF16ToString((*[1 << 15]uint16)(unsafe.Pointer(strPtr))[:])
}

func TestTightenPermissionsWindowsDACL(t *testing.T) {
	sid, err := currentProcessUserSID()
	if err != nil {
		t.Fatalf("currentProcessUserSID: %v", err)
	}

	dir := filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := TightenDirPermissions(dir); err != nil {
		t.Fatalf("TightenDirPermissions: %v", err)
	}

	dbPath := filepath.Join(dir, "oci-tools.db")
	for _, p := range []string{dbPath, dbPath + "-wal"} {
		if err := os.WriteFile(p, []byte("sqlite"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := TightenSQLitePermissions(dbPath); err != nil {
		t.Fatalf("TightenSQLitePermissions: %v", err)
	}

	keyPath := filepath.Join(dir, "master.key")
	if _, err := LoadOrCreateMasterKey(keyPath); err != nil {
		t.Fatalf("LoadOrCreateMasterKey: %v", err)
	}

	for _, target := range []string{dir, dbPath, dbPath + "-wal", keyPath} {
		sddl := readDACLSDDL(t, target)
		if !strings.HasPrefix(sddl, "D:P") {
			t.Errorf("%s DACL not protected: %s", target, sddl)
		}
		if !strings.Contains(sddl, sid) {
			t.Errorf("%s DACL missing current user SID %s: %s", target, sid, sddl)
		}
		for _, broad := range []string{";;;BU)", ";;;AU)", ";;;WD)"} {
			if strings.Contains(sddl, broad) {
				t.Errorf("%s DACL still grants broad principal %s: %s", target, broad, sddl)
			}
		}
	}
}
