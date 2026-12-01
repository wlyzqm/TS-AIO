package toolpath

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// Find lets release bundles carry their tools without changing the host PATH.
func Find(name string) string {
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if exe, err := os.Executable(); err == nil {
		path := filepath.Join(filepath.Dir(exe), "tools", name)
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			return path
		}
	}
	path, _ := exec.LookPath(name)
	return path
}
