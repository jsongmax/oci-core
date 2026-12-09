//go:build windows

package cryptobox

import (
	"fmt"
	"path/filepath"
	"syscall"
	"unsafe"
)

var (
	modAdvapi32 = syscall.NewLazyDLL("advapi32.dll")
	modKernel32 = syscall.NewLazyDLL("kernel32.dll")

	procConvertStringSDToSD  = modAdvapi32.NewProc("ConvertStringSecurityDescriptorToSecurityDescriptorW")
	procGetSDDacl            = modAdvapi32.NewProc("GetSecurityDescriptorDacl")
	procSetNamedSecurityInfo = modAdvapi32.NewProc("SetNamedSecurityInfoW")
	procLocalFree            = modKernel32.NewProc("LocalFree")
)

const (
	sddlRevision1                    = 1
	seFileObject                     = 1
	daclSecurityInformation          = 0x00000004
	protectedDaclSecurityInformation = 0x80000000
)

func currentProcessUserSID() (string, error) {
	tok, err := syscall.OpenCurrentProcessToken()
	if err != nil {
		return "", fmt.Errorf("OpenCurrentProcessToken: %w", err)
	}
	defer tok.Close()

	tu, err := tok.GetTokenUser()
	if err != nil {
		return "", fmt.Errorf("GetTokenUser: %w", err)
	}
	sid, err := tu.User.Sid.String()
	if err != nil {
		return "", fmt.Errorf("SID.String: %w", err)
	}
	return sid, nil
}

// tightenPermissions 在 Windows NTFS 上设置受保护的（SE_DACL_PROTECTED）属主专属 DACL，
// 切断从父目录继承来的 Users / Authenticated Users / Everyone 读取权限，
// 仅保留 SYSTEM (SY)、Administrators (BA) 与当前进程用户完全控制。
func tightenPermissions(path string, isDir bool) error {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	sid, err := currentProcessUserSID()
	if err != nil {
		return err
	}

	var sddl string
	if isDir {
		sddl = fmt.Sprintf("D:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;%s)", sid)
	} else {
		sddl = fmt.Sprintf("D:PAI(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;%s)", sid)
	}
	sddlPtr, err := syscall.UTF16PtrFromString(sddl)
	if err != nil {
		return err
	}

	var sd uintptr
	r1, _, callErr := procConvertStringSDToSD.Call(
		uintptr(unsafe.Pointer(sddlPtr)),
		sddlRevision1,
		uintptr(unsafe.Pointer(&sd)),
		0,
	)
	if r1 == 0 {
		return fmt.Errorf("ConvertStringSecurityDescriptorToSecurityDescriptorW: %w", callErr)
	}
	defer procLocalFree.Call(sd)

	var present, defaulted int32
	var dacl uintptr
	r1, _, callErr = procGetSDDacl.Call(
		sd,
		uintptr(unsafe.Pointer(&present)),
		uintptr(unsafe.Pointer(&dacl)),
		uintptr(unsafe.Pointer(&defaulted)),
	)
	if r1 == 0 || present == 0 || dacl == 0 {
		return fmt.Errorf("GetSecurityDescriptorDacl: %w", callErr)
	}

	pathPtr, err := syscall.UTF16PtrFromString(absPath)
	if err != nil {
		return err
	}
	r1, _, _ = procSetNamedSecurityInfo.Call(
		uintptr(unsafe.Pointer(pathPtr)),
		seFileObject,
		daclSecurityInformation|protectedDaclSecurityInformation,
		0,
		0,
		dacl,
		0,
	)
	if r1 != 0 {
		return fmt.Errorf("SetNamedSecurityInfoW(%s): %w", absPath, syscall.Errno(r1))
	}
	return nil
}
