package toolpath

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestPortableToolPrecedesPATH(t *testing.T) {
	name := "ts-aio-toolpath-test"
	filename := name
	if runtime.GOOS == "windows" {
		filename += ".exe"
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	toolDir := filepath.Join(filepath.Dir(exe), "tools")
	if err := os.MkdirAll(toolDir, 0755); err != nil {
		t.Fatal(err)
	}
	bundled := filepath.Join(toolDir, filename)
	fallback := filepath.Join(t.TempDir(), filename)
	t.Setenv("PATH", filepath.Dir(fallback))
	if runtime.GOOS == "windows" {
		t.Setenv("PATHEXT", ".EXE")
	}
	t.Cleanup(func() { os.Remove(bundled); os.Remove(toolDir) })
	for _, path := range []string{bundled, fallback} {
		if err := os.WriteFile(path, []byte("test executable"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if got := Find(name); got != bundled {
		t.Fatalf("bundled tool: got %q, want %q", got, bundled)
	}
	if err := os.Remove(bundled); err != nil {
		t.Fatal(err)
	}
	if got := Find(name); got != fallback {
		t.Fatalf("PATH fallback: got %q, want %q", got, fallback)
	}
	if err := os.Remove(fallback); err != nil {
		t.Fatal(err)
	}
	if got := Find(name); got != "" {
		t.Fatalf("missing tool returned %q", got)
	}
}
