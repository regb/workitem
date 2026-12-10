package apitransport

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/regb/workitem/internal/dataroot"
)

// SocketPath is where the daemon of a data root serves the API. Clients work
// it out from their own runtime directory and data root.
func SocketPath(runtimeDir, dataRoot string) (string, error) {
	if strings.TrimSpace(runtimeDir) == "" || strings.TrimSpace(dataRoot) == "" {
		return "", errors.New("runtime directory and data root are required")
	}
	key, err := dataroot.Key(dataRoot)
	if err != nil {
		return "", err
	}
	name := key + ".sock"
	return PortableSocketPath(filepath.Join(runtimeDir, "wi", name), "wi", name), nil
}

// PortableSocketPath keeps a socket address within Darwin's 104-byte limit:
// its default temporary directory often consumes most of that budget.
func PortableSocketPath(candidate string, parts ...string) string {
	if runtime.GOOS == "darwin" && len(candidate) >= 100 {
		base := filepath.Join("/tmp", fmt.Sprintf("wi-%d", os.Getuid()))
		return filepath.Join(append([]string{base}, parts...)...)
	}
	return candidate
}
