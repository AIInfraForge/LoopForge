package feishubox

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	managedCLIPath = "LoopForge\\bin\\lark-cli.exe"
	desktopCLIPath = "Docker\\Docker\\resources\\bin\\docker.exe"
)

var errWindowsBinary = fmt.Errorf("%w，Windows 需要受保护的安装位置和可信数字签名", errBinary)

func installedPath(relative string) (string, error) {
	root, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	if err != nil || !localWindowsPath(root) {
		return "", errWindowsBinary
	}
	return filepath.Join(root, relative), nil
}

func localWindowsPath(path string) bool {
	return len(path) > 3 && path[1] == ':' && path[2] == '\\' &&
		((path[0] >= 'A' && path[0] <= 'Z') || (path[0] >= 'a' && path[0] <= 'z')) &&
		!strings.ContainsAny(path[2:], ":/\x00") && filepath.Clean(path) == path
}

// Pin the installation path from the volume down. Directory handles deny
// rename/deletion. The executable handle also denies writers until launch.
func pinWindowsBinary(path, relative string) (func(), error) {
	expected, err := installedPath(relative)
	if err != nil || !localWindowsPath(path) || !strings.EqualFold(path, expected) {
		return nil, errWindowsBinary
	}
	drive, _ := windows.UTF16PtrFromString(path[:3])
	if windows.GetDriveType(drive) != windows.DRIVE_FIXED {
		return nil, errWindowsBinary
	}
	files := []*os.File{}
	release := func() {
		for _, f := range files {
			_ = f.Close()
		}
	}
	ok := false
	defer func() {
		if !ok {
			release()
		}
	}()
	current := path[:3]
	for _, part := range strings.Split(path[3:], "\\") {
		current = filepath.Join(current, part)
		leaf := current == path
		access, share := uint32(windows.FILE_READ_ATTRIBUTES|windows.READ_CONTROL), uint32(windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE)
		if leaf {
			access = windows.GENERIC_READ
			share = windows.FILE_SHARE_READ
		}
		name, err := windows.UTF16PtrFromString(current)
		if err != nil {
			return nil, errWindowsBinary
		}
		handle, err := windows.CreateFile(name, access, share, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
		if err != nil {
			return nil, errWindowsBinary
		}
		file := os.NewFile(uintptr(handle), current)
		files = append(files, file)
		var info windows.ByHandleFileInformation
		if windows.GetFileInformationByHandle(handle, &info) != nil ||
			info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 ||
			(info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0) == leaf ||
			!matchesFinalPath(handle, current) {
			return nil, errWindowsBinary
		}
		descriptor, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
		if err != nil || !protectedInstallation(descriptor) {
			return nil, errWindowsBinary
		}
		if !leaf {
			continue
		}
		var fs [32]uint16
		if info.NumberOfLinks != 1 || windows.GetVolumeInformationByHandle(handle, nil, 0, nil, nil, nil, &fs[0], uint32(len(fs))) != nil || windows.UTF16ToString(fs[:]) != "NTFS" {
			return nil, errWindowsBinary
		}
		if relative == managedCLIPath {
			if err := verifyCLIHash(file); err != nil {
				return nil, err
			}
			if _, err := file.Seek(0, 0); err != nil {
				return nil, errWindowsBinary
			}
		}
		if !trustedSignature(name, handle) {
			return nil, errWindowsBinary
		}
		ok = true
	}
	if !ok {
		return nil, errWindowsBinary
	}
	return release, nil
}

func matchesFinalPath(handle windows.Handle, path string) bool {
	buf := make([]uint16, 32768)
	n, err := windows.GetFinalPathNameByHandle(handle, &buf[0], uint32(len(buf)), 0)
	return err == nil && n > 0 && n < uint32(len(buf)) && strings.EqualFold(windows.UTF16ToString(buf[:n]), "\\\\?\\"+path)
}

func trustedSignature(name *uint16, handle windows.Handle) bool {
	file := windows.WinTrustFileInfo{Size: uint32(unsafe.Sizeof(windows.WinTrustFileInfo{})), FilePath: name, File: handle}
	data := windows.WinTrustData{
		Size:     uint32(unsafe.Sizeof(windows.WinTrustData{})),
		UIChoice: windows.WTD_UI_NONE, RevocationChecks: windows.WTD_REVOKE_WHOLECHAIN,
		UnionChoice: windows.WTD_CHOICE_FILE, StateAction: windows.WTD_STATEACTION_VERIFY,
		FileOrCatalogOrBlobOrSgnrOrCert: unsafe.Pointer(&file),
		ProvFlags:                       windows.WTD_CACHE_ONLY_URL_RETRIEVAL | windows.WTD_REVOCATION_CHECK_CHAIN_EXCLUDE_ROOT | windows.WTD_DISABLE_MD2_MD4,
	}
	err := windows.WinVerifyTrustEx(windows.InvalidHWND, &windows.WINTRUST_ACTION_GENERIC_VERIFY_V2, &data)
	data.StateAction = windows.WTD_STATEACTION_CLOSE
	closeErr := windows.WinVerifyTrustEx(windows.InvalidHWND, &windows.WINTRUST_ACTION_GENERIC_VERIFY_V2, &data)
	return err == nil && closeErr == nil
}

func dockerBinary() (string, error) {
	path, err := installedPath(desktopCLIPath)
	if err != nil {
		return "", err
	}
	release, err := pinWindowsBinary(path, desktopCLIPath)
	if err != nil {
		return "", err
	}
	release()
	return path, nil
}

// A signed image can still load neighboring DLLs. Check the actual owner
// and reject any non-administrator writer along the entire installation
// path, including grants to a service account or an application package.
func protectedInstallation(sd *windows.SECURITY_DESCRIPTOR) bool {
	if sd == nil {
		return false
	}
	owner, _, err := sd.Owner()
	if err != nil || !trustedInstaller(owner) {
		return false
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil {
		return false
	}
	const deleteChild = 0x40
	const modify = windows.GENERIC_WRITE | windows.GENERIC_ALL | windows.DELETE | windows.WRITE_DAC | windows.WRITE_OWNER |
		windows.FILE_WRITE_ATTRIBUTES | windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA | windows.FILE_WRITE_EA | deleteChild
	for i := uint32(0); i < uint32(acl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if windows.GetAce(acl, i, &ace) != nil || ace == nil {
			return false
		}
		if ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 || ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE {
			continue
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return false
		}
		if ace.Mask&modify != 0 && !trustedInstaller((*windows.SID)(unsafe.Pointer(&ace.SidStart))) {
			return false
		}
	}
	return true
}

func trustedInstaller(sid *windows.SID) bool {
	const windowsModulesInstaller = "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464"
	return sid != nil && sid.IsValid() && (sid.IsWellKnown(windows.WinBuiltinAdministratorsSid) || sid.IsWellKnown(windows.WinLocalSystemSid) || sid.String() == windowsModulesInstaller)
}
