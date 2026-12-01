// Package musicnet manages a shared, local OpenSSH SOCKS tunnel. It never installs
// software or changes SSH configuration on either machine.
package musicnet

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	Enabled      bool   `json:"enabled"`
	Mode         string `json:"mode"`
	Host         string `json:"host"`
	User         string `json:"user"`
	Port         int    `json:"port"`
	IdentityFile string `json:"identity_file"`
}

func DefaultConfig() Config { return Config{Mode: "manual", Port: 22} }

func (c Config) Validate() error {
	if c.Mode != "manual" && c.Mode != "ssh_config" {
		return errors.New("请选择系统 SSH 配置或手动 SSH 连接")
	}
	if c.Host == "" && !c.Enabled {
		return nil
	}
	if c.Host == "" || len(c.Host) > 253 || strings.HasPrefix(c.Host, "-") || strings.ContainsAny(c.Host, " \t\r\n\x00/@\\") {
		return errors.New("请输入有效 SSH 主机名、地址或配置别名")
	}
	if c.Mode == "manual" {
		if c.Port < 1 || c.Port > 65535 {
			return errors.New("SSH 端口须为 1–65535")
		}
		if len(c.User) > 128 || strings.HasPrefix(c.User, "-") || strings.ContainsAny(c.User, " \t\r\n\x00/@\\") {
			return errors.New("SSH 用户名无效")
		}
		if len(c.IdentityFile) > 4096 || strings.ContainsAny(c.IdentityFile, "\r\n\x00") {
			return errors.New("SSH 私钥文件路径无效")
		}
	}
	return nil
}

type Host struct {
	Name         string `json:"name"`
	Hostname     string `json:"hostname"`
	User         string `json:"user"`
	Port         int    `json:"port"`
	IdentityFile string `json:"identity_file"`
}

type commandFactory func(context.Context, ...string) *exec.Cmd

func sshCommand(ctx context.Context, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, "ssh", args...)
}

func configPath() string {
	return filepath.Join(sshHome(), ".ssh", "config")
}

func sshHome() string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return home
	}
	// Service managers may omit HOME even though OpenSSH can locate the user's
	// home through the operating system account database.
	if account, err := user.Current(); err == nil {
		return account.HomeDir
	}
	return ""
}

func expandHome(path string) string {
	if path == "~" || strings.HasPrefix(path, "~/") {
		return filepath.Join(sshHome(), strings.TrimPrefix(strings.TrimPrefix(path, "~"), "/"))
	}
	return path
}

func targetArgs(c Config, path string) []string {
	if c.Mode == "ssh_config" {
		return []string{"-F", path}
	}
	args := []string{"-F", "none", "-p", strconv.Itoa(c.Port)}
	if c.User != "" {
		args = append(args, "-l", c.User)
	}
	if c.IdentityFile != "" {
		args = append(args, "-i", expandHome(c.IdentityFile), "-o", "IdentitiesOnly=yes")
	}
	return args
}

func resolveHost(ctx context.Context, c Config, path string, command commandFactory) (Host, error) {
	if err := c.Validate(); err != nil {
		return Host{}, err
	}
	if c.Host == "" {
		return Host{}, errors.New("请输入 SSH 主机")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	args := append([]string{"-G", "-o", "BatchMode=yes", "-o", "PermitLocalCommand=no"}, targetArgs(c, path)...)
	args = append(args, "--", c.Host)
	cmd := command(ctx, args...)
	var output, diagnostic boundedOutput
	output.limit = 128 << 10
	diagnostic.limit = 4096
	cmd.Stdout, cmd.Stderr = &output, &diagnostic
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return Host{}, errors.New("读取 SSH 有效配置超时")
		}
		return Host{}, sshError(diagnostic.String(), err)
	}
	host := Host{Name: c.Host, Port: 22}
	scanner := bufio.NewScanner(bytes.NewReader(output.Bytes()))
	for scanner.Scan() {
		key, value, found := strings.Cut(scanner.Text(), " ")
		if !found {
			continue
		}
		value = strings.TrimSpace(value)
		switch key {
		case "hostname":
			host.Hostname = value
		case "user":
			host.User = value
		case "port":
			host.Port, _ = strconv.Atoi(value)
		case "identityfile":
			if host.IdentityFile == "" && value != "none" {
				host.IdentityFile = value
			}
		}
	}
	if err := scanner.Err(); err != nil || host.Hostname == "" || host.Port < 1 || host.Port > 65535 {
		return Host{}, errors.New("OpenSSH 未返回有效的主机配置")
	}
	return host, nil
}

// Hosts enumerates literal aliases only; OpenSSH evaluates their actual options.
// Wildcard Host patterns are defaults, not selectable connection destinations.
func Hosts(ctx context.Context) ([]Host, error) {
	return readHosts(ctx, configPath(), sshCommand)
}

func readHosts(ctx context.Context, path string, command commandFactory) ([]Host, error) {
	names := map[string]bool{}
	seen := map[string]bool{}
	base := filepath.Dir(path)
	var read func(string) error
	read = func(path string) error {
		path = filepath.Clean(expandHome(path))
		if seen[path] {
			return nil
		}
		seen[path] = true
		f, err := os.Open(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("无法读取 SSH 配置：%w", err)
		}
		defer f.Close()
		scanner := bufio.NewScanner(f)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			separator := strings.IndexAny(line, " \t=")
			if separator < 0 {
				continue
			}
			fields := append([]string{line[:separator]}, configFields(strings.TrimLeft(line[separator:], " \t="))...)
			if len(fields) < 2 {
				continue
			}
			switch strings.ToLower(fields[0]) {
			case "host":
				for _, name := range fields[1:] {
					if !strings.ContainsAny(name, "*?!") {
						names[name] = true
					}
				}
			case "include":
				for _, pattern := range fields[1:] {
					pattern = expandHome(pattern)
					if !filepath.IsAbs(pattern) {
						pattern = filepath.Join(base, pattern)
					}
					matches, err := filepath.Glob(pattern)
					if err != nil {
						return errors.New("SSH Include 路径格式无效")
					}
					for _, match := range matches {
						if err = read(match); err != nil {
							return err
						}
					}
				}
			}
		}
		return scanner.Err()
	}
	if err := read(path); err != nil {
		return nil, err
	}
	aliases := make([]string, 0, len(names))
	for name := range names {
		aliases = append(aliases, name)
	}
	sort.Strings(aliases)
	hosts := make([]Host, 0, len(aliases))
	for _, alias := range aliases {
		host, err := resolveHost(ctx, Config{Enabled: true, Mode: "ssh_config", Host: alias}, path, command)
		if err != nil {
			return nil, err
		}
		hosts = append(hosts, host)
	}
	return hosts, nil
}

// Tokenize just the Host/Include directives we enumerate, not SSH semantics.
func configFields(line string) []string {
	var fields []string
	var field strings.Builder
	var quote rune
	escaped := false
	flush := func() {
		if field.Len() > 0 {
			fields = append(fields, field.String())
			field.Reset()
		}
	}
	for _, c := range line {
		if escaped {
			field.WriteRune(c)
			escaped = false
			continue
		}
		if c == '\\' {
			escaped = true
			continue
		}
		if quote != 0 {
			if c == quote {
				quote = 0
			} else {
				field.WriteRune(c)
			}
			continue
		}
		if c == '#' {
			break
		}
		if c == '\'' || c == '"' {
			quote = c
		} else if c == ' ' || c == '\t' {
			flush()
		} else {
			field.WriteRune(c)
		}
	}
	flush()
	return fields
}
