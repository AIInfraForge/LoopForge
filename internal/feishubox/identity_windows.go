package feishubox

import (
	"crypto/rand"
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// TOKEN_INFORMATION_CLASS entries not yet exported by x/sys/windows.
const (
	tokenIsAppContainer               = 29
	tokenCapabilities                 = 30
	tokenAppContainerSID              = 31
	tokenIsLessPrivilegedAppContainer = 46
)

var (
	errService     = errors.New("Windows 飞书读取需要独立的非管理员服务账号，禁止使用桌面登录或系统账号")
	errProfile     = errors.New("无法建立或核验本次专用的 Windows AppContainer")
	errNetwork     = errors.New("无法确认 Windows AppContainer 的网络与回环隔离")
	errCleanup     = errors.New("Windows 飞书任务隔离资源清理失败")
	userEnv        = windows.NewLazySystemDLL("userenv.dll")
	createProfile  = userEnv.NewProc("CreateAppContainerProfile")
	deleteProfile  = userEnv.NewProc("DeleteAppContainerProfile")
	profilePath    = userEnv.NewProc("GetAppContainerFolderPath")
	loopbackConfig = windows.NewLazySystemDLL("FirewallAPI.dll").NewProc("NetworkIsolationGetAppContainerConfig")
	inJob          = windows.NewLazySystemDLL("kernel32.dll").NewProc("IsProcessInJob")
)

func tokenValueIs(token windows.Token, class, want uint32) bool {
	var value, n uint32
	return windows.GetTokenInformation(token, class, (*byte)(unsafe.Pointer(&value)), 4, &n) == nil && n == 4 && value == want
}

// A desktop user's registry and DPAPI context must never be the basis for
// a managed CLI. Require a dedicated, non-elevated service logon in session 0.
func checkService() error {
	if (runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64") || windows.RtlGetVersion().BuildNumber < 22000 {
		return errors.New("Windows 飞书隔离需要 Windows 11 x64 或 ARM64")
	}
	token := windows.GetCurrentProcessToken()
	if !tokenValueIs(token, windows.TokenSessionId, 0) || !tokenValueIs(token, windows.TokenElevation, 0) || !tokenValueIs(token, tokenIsAppContainer, 0) {
		return errService
	}
	user, err := token.GetTokenUser()
	if err != nil || user.User.Sid.IsWellKnown(windows.WinLocalSystemSid) || user.User.Sid.IsWellKnown(windows.WinLocalServiceSid) || user.User.Sid.IsWellKnown(windows.WinNetworkServiceSid) {
		return errService
	}
	groups, err := token.GetTokenGroups()
	if err != nil {
		return errService
	}
	host, err := windows.ComputerName()
	if err != nil {
		return errService
	}
	docker, _, _, err := windows.LookupSID("", host+"\\docker-users")
	if err != nil && !errors.Is(err, windows.ERROR_NONE_MAPPED) {
		return errService
	}
	excluded := []windows.WELL_KNOWN_SID_TYPE{
		windows.WinBuiltinAdministratorsSid, windows.WinBuiltinPowerUsersSid,
		windows.WinBuiltinSystemOperatorsSid, windows.WinBuiltinBackupOperatorsSid,
		windows.WinInteractiveSid, windows.WinRemoteLogonIdSid,
	}
	service := false
	for _, group := range groups.AllGroups() {
		if docker != nil && group.Sid.Equals(docker) {
			return errService
		}
		for _, blocked := range excluded {
			if group.Sid.IsWellKnown(blocked) {
				return errService
			}
		}
		if group.Sid.IsWellKnown(windows.WinServiceSid) && group.Attributes&windows.SE_GROUP_ENABLED != 0 {
			service = true
		}
	}
	if !service {
		return errService
	}
	for _, proc := range []*windows.LazyProc{createProfile, deleteProfile, profilePath, loopbackConfig, inJob} {
		if err := proc.Find(); err != nil {
			return errProfile
		}
	}
	return nil
}

type appProfile struct {
	name *uint16
	sid  *windows.SID
	dir  string
}

func newProfile() (*appProfile, error) {
	name := "LoopForge.Feishu." + strings.ToLower(rand.Text())
	namePtr, _ := windows.UTF16PtrFromString(name)
	p := &appProfile{name: namePtr}
	addr := uintptr(unsafe.Pointer(namePtr))
	hr, _, _ := createProfile.Call(addr, addr, addr, 0, 0, uintptr(unsafe.Pointer(&p.sid)))
	if hr != 0 {
		return nil, errProfile
	}
	if p.sid == nil || !p.sid.IsValid() || !p.resolveDirectory(name) {
		if err := p.remove(); err != nil {
			return nil, err
		}
		return nil, errProfile
	}
	return p, nil
}

func (p *appProfile) resolveDirectory(name string) bool {
	text, err := windows.UTF16PtrFromString(p.sid.String())
	if err != nil {
		return false
	}
	var dir *uint16
	hr, _, _ := profilePath.Call(uintptr(unsafe.Pointer(text)), uintptr(unsafe.Pointer(&dir)))
	if hr != 0 || dir == nil {
		return false
	}
	defer windows.CoTaskMemFree(unsafe.Pointer(dir))
	p.dir = windows.UTF16PtrToString(dir)
	base, err := windows.KnownFolderPath(windows.FOLDERID_LocalAppData, 0)
	if err != nil || !localWindowsPath(p.dir) {
		return false
	}
	rel, err := filepath.Rel(filepath.Join(base, "Packages", name), p.dir)
	if err != nil || !filepath.IsLocal(rel) {
		return false
	}
	handle, err := windows.CreateFile(dir, windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(handle)
	var info windows.ByHandleFileInformation
	return windows.GetFileInformationByHandle(handle, &info) == nil && info.FileAttributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT) == windows.FILE_ATTRIBUTE_DIRECTORY && matchesFinalPath(handle, p.dir)
}

func (p *appProfile) remove() error {
	if p.sid != nil {
		defer windows.FreeSid(p.sid)
	}
	hr, _, _ := deleteProfile.Call(uintptr(unsafe.Pointer(p.name)))
	if hr != 0 {
		return errCleanup
	}
	return nil
}

func checkLoopback(sid *windows.SID) error {
	var count uint32
	var list *windows.SIDAndAttributes
	status, _, _ := loopbackConfig.Call(uintptr(unsafe.Pointer(&count)), uintptr(unsafe.Pointer(&list)))
	if status != 0 {
		return errNetwork
	}
	if list != nil {
		defer windows.LocalFree(windows.Handle(unsafe.Pointer(list)))
	}
	if count > 0 && list == nil {
		return errNetwork
	}
	for _, entry := range unsafe.Slice(list, count) {
		if entry.Sid == nil || entry.Sid.Equals(sid) {
			return errNetwork
		}
	}
	return nil
}

// Verify actual kernel state before resuming the only application thread.
// Both an LPAC and a capability count of zero are mandatory.
func (p *appProfile) checkChild(process, job windows.Handle, binary string) error {
	var assigned uint32
	ok, _, _ := inJob.Call(uintptr(process), uintptr(job), uintptr(unsafe.Pointer(&assigned)))
	if ok == 0 || assigned == 0 {
		return errProfile
	}
	buf := make([]uint16, 32768)
	n := uint32(len(buf))
	if windows.QueryFullProcessImageName(process, 0, &buf[0], &n) != nil || !strings.EqualFold(windows.UTF16ToString(buf[:n]), binary) {
		return errWindowsBinary
	}
	var token windows.Token
	if err := windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token); err != nil {
		return errProfile
	}
	defer token.Close()
	if !tokenValueIs(token, tokenIsAppContainer, 1) || !tokenValueIs(token, tokenIsLessPrivilegedAppContainer, 1) ||
		!tokenValueIs(token, windows.TokenElevation, 0) || !tokenValueIs(token, windows.TokenSessionId, 0) || !tokenValueIs(token, windows.TokenUIAccess, 0) {
		return errProfile
	}
	parent, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return errProfile
	}
	user, err := token.GetTokenUser()
	if err != nil || !user.User.Sid.Equals(parent.User.Sid) {
		return errProfile
	}
	var info [256]uintptr
	raw := unsafe.Pointer(&info[0])
	get := func(class uint32) bool {
		return windows.GetTokenInformation(token, class, (*byte)(raw), uint32(unsafe.Sizeof(info)), &n) == nil
	}
	if !get(tokenAppContainerSID) || n < uint32(unsafe.Sizeof(p.sid)) {
		return errProfile
	}
	sid := *(**windows.SID)(raw)
	if sid == nil || !sid.Equals(p.sid) {
		return errProfile
	}
	if !get(windows.TokenIntegrityLevel) || n < uint32(unsafe.Sizeof(windows.Tokenmandatorylabel{})) {
		return errProfile
	}
	label := (*windows.Tokenmandatorylabel)(raw).Label.Sid
	if label == nil || !label.IsWellKnown(windows.WinLowLabelSid) {
		return errProfile
	}
	if !get(tokenCapabilities) || n < 4 || (*windows.Tokengroups)(raw).GroupCount != 0 {
		return errNetwork
	}
	return checkLoopback(p.sid)
}
