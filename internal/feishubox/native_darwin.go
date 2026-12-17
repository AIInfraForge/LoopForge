package feishubox

import (
	"context"
	"os"
	"strconv"
)

// Only the managed image and Apple's runtime libraries may be read or
// mapped. No Mach service, Keychain service, network or writable file is
// allowed. An incompatible OS must fail its real probe.
func nativeRun(ctx context.Context, binary string, input []byte) ([]byte, error) {
	const launcher = "/usr/bin/sandbox-exec"
	if os.Geteuid() == 0 || trustedUnixPath(launcher, false) != nil {
		return nil, errNative
	}
	if trustedUnixPath(binary, false) != nil {
		return nil, errBinary
	}
	f, err := os.Open(binary)
	if err != nil {
		return nil, errBinary
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil || stat.Mode().Perm()&0222 != 0 || verifyCLIHash(f) != nil {
		return nil, errBinary
	}
	profile := `(version 1)
(deny default)
(allow process-exec (literal ` + strconv.Quote(binary) + `))
(allow file-read* file-map-executable
  (literal ` + strconv.Quote(binary) + `)
  (subpath "/usr/lib")
  (subpath "/System/Library")
  (subpath "/System/Volumes/Preboot/Cryptexes/OS/usr/lib")
  (subpath "/System/Volumes/Preboot/Cryptexes/OS/System/Library"))
(allow file-read* (literal "/dev/null" "/dev/urandom" "/dev/random"))
(allow sysctl-read (sysctl-name "hw.ncpu") (sysctl-name "hw.pagesize") (sysctl-name "kern.osrelease"))
(deny network*)
(deny mach-lookup)
`
	args := append([]string{"-p", profile, binary}, cliArgs()...)
	return runCommand(ctx, launcher, args, []string{"HOME=/nonexistent", "GOMAXPROCS=2"}, input)
}
