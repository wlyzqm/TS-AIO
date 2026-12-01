package musicnet

import (
	"context"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
)

func TestSSHConfigWithoutHOME(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows home uses USERPROFILE")
	}
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", "")
	if got, want := configPath(), filepath.Join(account.HomeDir, ".ssh", "config"); got != want {
		t.Fatalf("service SSH config path: %q, want %q", got, want)
	}
	if got, want := expandHome("~/.ssh/id_ed25519"), filepath.Join(account.HomeDir, ".ssh", "id_ed25519"); got != want {
		t.Fatalf("service key path: %q, want %q", got, want)
	}
}

func TestSSHConfigIncludesAndEffectiveDefaults(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("OpenSSH unavailable")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	directory := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(filepath.Join(directory, "conf.d"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "config")
	if err := os.WriteFile(path, []byte("Include conf.d/*.conf\nHost *\n  User fallback\n  Port 12121\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "conf.d", "edge.conf"), []byte("Host edge edge-alt\n  HostName 192.0.2.7\n  IdentityFile ~/.ssh/edge_key\nHost !skip *-pattern\n  Compression no\n"), 0600); err != nil {
		t.Fatal(err)
	}
	hosts, err := readHosts(context.Background(), path, sshCommand)
	if err != nil {
		t.Fatal(err)
	}
	if len(hosts) != 2 {
		t.Fatalf("literal Host aliases not enumerated: %+v", hosts)
	}
	for _, host := range hosts {
		if host.Hostname != "192.0.2.7" || host.Port != 12121 || host.User != "fallback" || host.IdentityFile != "~/.ssh/edge_key" {
			t.Fatalf("ssh -G effective defaults lost: %+v", host)
		}
	}
}

func TestConfigDefaultsAndValidation(t *testing.T) {
	config := DefaultConfig()
	if config.Enabled || config.Host != "" || config.IdentityFile != "" || config.Validate() != nil {
		t.Fatal("installation-specific SSH target in defaults", config)
	}
	for _, config := range []Config{
		{Enabled: true, Mode: "manual", Host: "-oProxyCommand=bad", Port: 22},
		{Enabled: true, Mode: "manual", Host: "host\nother", Port: 22},
		{Enabled: true, Mode: "manual", Host: "host", Port: 0},
		{Enabled: true, Mode: "ssh_config"},
	} {
		if config.Validate() == nil {
			t.Fatalf("invalid SSH configuration accepted: %+v", config)
		}
	}
	if fields := configFields(`Include "conf.d/my hosts" other.conf # comment`); !reflect.DeepEqual(fields, []string{"Include", "conf.d/my hosts", "other.conf"}) {
		t.Fatal(fields)
	}
}
