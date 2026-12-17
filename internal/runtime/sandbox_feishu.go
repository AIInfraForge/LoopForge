package runtime

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"agentflow/internal/credcrypt"
)

// Root encryption keys and Feishu credentials stay out of tasks. The CLI
// accepts both raw tokens and indirections such as CONFIG_DIR and AUTH_PROXY.
// Compare names only, including in the final sandbox/command overlays.
func serverCredentialEnvironmentEntry(entry string) bool {
	key, _, _ := strings.Cut(entry, "=")
	key = strings.ToUpper(strings.TrimSpace(key))
	return key == credcrypt.EnvKeys || key == "AGENTFLOW_PROJECT_CREDENTIAL_KEY" ||
		strings.HasPrefix(key, "LARKSUITE_") || strings.HasPrefix(key, "LARK_") ||
		strings.HasPrefix(key, "LOOPFORGE_LARK_") || strings.HasPrefix(key, "FEISHU_") || strings.HasPrefix(key, "LOOPFORGE_OAUTH_FEISHU_") ||
		strings.HasPrefix(key, "LOOPFORGE_FEISHU_") || strings.HasPrefix(key, "AGENTFLOW_FEISHU_")
}

// FilterTaskEnvironment returns an explicit child environment. Even an
// empty result must be non-nil or os/exec would inherit the parent environment.
func FilterTaskEnvironment(env []string) []string {
	out := make([]string, 0, len(env))
	for _, entry := range env {
		if !serverCredentialEnvironmentEntry(entry) {
			out = append(out, entry)
		}
	}
	return out
}

func sandboxEnvironment(base []string, overlays ...map[string]string) []string {
	return FilterTaskEnvironment(appendEnvironment(base, overlays...))
}

// Resolve the runner's directories before any sandbox HOME override. On
// macOS the Keychain holds a wrapping key, while lark-cli keeps the encrypted
// credentials and optional fallback key under Application Support. Denying
// that directory avoids disabling the system Keychain for unrelated tools.
func hostLarkPaths() []string {
	var paths []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		paths = append(paths, filepath.Join(home, ".lark-cli"),
			filepath.Join(home, "Library", "Application Support", "lark-cli"),
			filepath.Join(home, ".local", "share", "lark-cli"))
	}
	if dir := os.Getenv("LARKSUITE_CLI_CONFIG_DIR"); dir != "" {
		paths = append(paths, dir)
	}
	if dir := os.Getenv("LARKSUITE_CLI_DATA_DIR"); dir != "" {
		paths = append(paths, filepath.Join(dir, "lark-cli"))
	}
	// The optional Runner mTLS key is a host credential as well.
	if key := os.Getenv("LOOPFORGE_FEISHU_RUNNER_KEY"); filepath.IsAbs(key) {
		paths = append(paths, key)
	}
	return paths
}

// Docker bind mounts include the entire source tree. Check ancestors as
// well as children, including symlinked CLI state and custom config paths.
func checkDockerLarkMounts(sources ...string) error {
	contains := func(parent, child string) bool {
		rel, err := filepath.Rel(parent, child)
		return err == nil && filepath.IsLocal(rel)
	}
	var protected []string
	for _, path := range hostLarkPaths() {
		protected = append(protected, seatbeltPathVariants(path)...)
	}
	for _, source := range sources {
		if source == "" {
			continue
		}
		for _, src := range seatbeltPathVariants(source) {
			for _, path := range protected {
				if contains(src, path) || contains(path, src) {
					return errors.New("Docker mount would expose host lark-cli credentials")
				}
			}
		}
	}
	return nil
}
