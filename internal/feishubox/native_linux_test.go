package feishubox

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestLinuxRejectsReplaceableCLI(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "lark-cli")
	data := []byte("not an executable")
	if err := os.WriteFile(path, data, 0555); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LOOPFORGE_LARK_CLI_PATH", path)
	t.Setenv("LOOPFORGE_LARK_CLI_SHA256", fmt.Sprintf("%x", sha256.Sum256(data)))
	if err := trustedUnixPath(path, true); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LOOPFORGE_LARK_CLI_SHA256", fmt.Sprintf("%x", sha256.Sum256([]byte("other"))))
	if err := verifyCLIHash(bytes.NewReader(data)); err != errBinary {
		t.Fatal("digest mismatch accepted")
	}
	link := filepath.Join(root, "alias")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if err := trustedUnixPath(link, true); err == nil {
		t.Fatal("symlink accepted")
	}
	if err := os.Chmod(path, 0755); err != nil {
		t.Fatal(err)
	}
	if err := trustedUnixPath(path, true); err == nil {
		t.Fatal("writable CLI accepted")
	}
	if err := os.Chmod(path, 0555); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0777); err != nil {
		t.Fatal(err)
	}
	if err := trustedUnixPath(path, true); err == nil {
		t.Fatal("replaceable parent accepted")
	}
}
