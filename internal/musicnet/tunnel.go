package musicnet

import (
	"context"
	"errors"
	"io"
	"net"
	"net/url"
	"os/exec"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/proxy"
)

type Status struct {
	State       string    `json:"state"`
	Message     string    `json:"message"`
	ProxyURL    string    `json:"proxy_url,omitempty"`
	ConnectedAt time.Time `json:"connected_at,omitzero"`
}

type Tunnel struct {
	mu         sync.Mutex
	config     Config
	status     Status
	command    commandFactory
	configPath string
	process    *exec.Cmd
	cancel     context.CancelFunc
	done       chan struct{}
	retryAt    time.Time
	closed     bool
}

func NewTunnel() *Tunnel {
	return &Tunnel{config: DefaultConfig(), status: Status{State: "disabled", Message: "国内音源直接连接"}, command: sshCommand, configPath: configPath()}
}

func (t *Tunnel) Config() Config {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.config
}

func (t *Tunnel) Status() Status {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.status
}

// Configure starts enabled connections asynchronously, including startup restore.
// A failed tunnel remains configured and never implicitly becomes a direct route.
func (t *Tunnel) Configure(config Config) error {
	if err := config.Validate(); err != nil {
		return err
	}
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return errors.New("SSH 转发已关闭")
	}
	t.stopLocked()
	t.config = config
	t.retryAt = time.Time{}
	t.status = Status{State: "disabled", Message: "国内音源直接连接"}
	if config.Enabled {
		t.status = Status{State: "connecting", Message: "正在连接 SSH 国内出口"}
	}
	t.mu.Unlock()
	if config.Enabled {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_, _ = t.ProxyURL(ctx)
		}()
	}
	return nil
}

// ProxyURL reconnects on demand. An empty URL means the administrator explicitly
// disabled SSH routing; enabled routes return an error whenever unavailable.
func (t *Tunnel) ProxyURL(ctx context.Context) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return "", errors.New("SSH 转发已关闭")
	}
	if !t.config.Enabled {
		return "", nil
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if t.process != nil && t.status.State == "ready" {
		select {
		case <-t.done:
			t.process = nil
		default:
			return t.status.ProxyURL, nil
		}
	}
	if time.Now().Before(t.retryAt) {
		return "", errors.New(t.status.Message)
	}
	t.status = Status{State: "connecting", Message: "正在连接 SSH 国内出口"}
	if _, err := resolveHost(ctx, t.config, t.configPath, t.command); err != nil {
		return "", t.failedLocked(err)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", t.failedLocked(errors.New("无法为 SSH 转发分配本地端口"))
	}
	address := listener.Addr().String()
	_ = listener.Close()
	args := []string{"-nNT", "-D", address,
		"-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes", "-o", "ExitOnForwardFailure=yes",
		"-o", "ConnectTimeout=5", "-o", "ConnectionAttempts=1",
		"-o", "ServerAliveInterval=20", "-o", "ServerAliveCountMax=3",
		"-o", "Compression=no", "-o", "ControlMaster=no", "-o", "ControlPath=none",
		"-o", "ForwardAgent=no", "-o", "ForwardX11=no", "-o", "PermitLocalCommand=no", "-o", "RemoteCommand=none"}
	args = append(args, targetArgs(t.config, t.configPath)...)
	args = append(args, "--", t.config.Host)
	processCtx, cancel := context.WithCancel(context.Background())
	cmd := t.command(processCtx, args...)
	cmd.WaitDelay = time.Second
	diagnostic := &boundedOutput{limit: 4096}
	cmd.Stdout, cmd.Stderr = io.Discard, diagnostic
	if err = cmd.Start(); err != nil {
		cancel()
		return "", t.failedLocked(sshError("", err))
	}
	done := make(chan struct{})
	t.process, t.cancel, t.done = cmd, cancel, done
	go func() {
		waitErr := cmd.Wait()
		close(done)
		t.mu.Lock()
		defer t.mu.Unlock()
		if t.process == cmd {
			t.process = nil
			_ = t.failedLocked(sshError(diagnostic.String(), waitErr))
		}
	}()
	startup, stop := context.WithTimeout(ctx, 7*time.Second)
	defer stop()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err = socksHandshake(startup, address); err == nil {
			t.status = Status{State: "ready", Message: "SSH 国内出口已连接", ProxyURL: "socks5://" + address, ConnectedAt: time.Now().UTC()}
			t.retryAt = time.Time{}
			return t.status.ProxyURL, nil
		}
		select {
		case <-done:
			t.process = nil
			return "", t.failedLocked(sshError(diagnostic.String(), nil))
		case <-startup.Done():
			t.stopLocked()
			return "", t.failedLocked(errors.New("SSH 连接超时，请检查地址、网络和主机信任"))
		case <-ticker.C:
		}
	}
}

func (t *Tunnel) failedLocked(err error) error {
	t.status = Status{State: "error", Message: err.Error()}
	t.retryAt = time.Now().Add(3 * time.Second)
	return err
}

func (t *Tunnel) stopLocked() {
	if t.cancel != nil {
		t.cancel()
		t.cancel = nil
	}
	if t.done != nil {
		<-t.done
		t.done = nil
	}
	t.process = nil
}

func (t *Tunnel) Reconnect(ctx context.Context) (string, error) {
	t.mu.Lock()
	t.stopLocked()
	t.retryAt = time.Time{}
	t.mu.Unlock()
	return t.ProxyURL(ctx)
}

// Test additionally opens a TCP destination through SOCKS. A listening local
// socket or successful SOCKS greeting alone does not count as a successful test.
func (t *Tunnel) Test(ctx context.Context) error {
	raw, err := t.ProxyURL(ctx)
	if err != nil {
		return err
	}
	if raw == "" {
		return errors.New("SSH 国内出口尚未启用")
	}
	u, _ := url.Parse(raw)
	dialer, err := proxy.SOCKS5("tcp", u.Host, nil, &net.Dialer{Timeout: 5 * time.Second})
	if err != nil {
		return err
	}
	conn, err := dialer.(proxy.ContextDialer).DialContext(ctx, "tcp", "mobi.kuwo.cn:80")
	if err != nil {
		return errors.New("SSH 已连接，但无法经远端连接国内音源，请检查远端直出网络")
	}
	return conn.Close()
}

func (t *Tunnel) Close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closed = true
	t.stopLocked()
	t.status = Status{State: "disabled", Message: "SSH 转发已关闭"}
}

func socksHandshake(ctx context.Context, address string) error {
	dialer := net.Dialer{Timeout: 150 * time.Millisecond}
	conn, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(250 * time.Millisecond))
	if _, err = conn.Write([]byte{5, 1, 0}); err != nil {
		return err
	}
	var reply [2]byte
	if _, err = io.ReadFull(conn, reply[:]); err != nil {
		return err
	}
	if reply != [2]byte{5, 0} {
		return errors.New("本地 SSH 转发未提供 SOCKS5 服务")
	}
	return nil
}

func sshError(detail string, err error) error {
	if errors.Is(err, exec.ErrNotFound) {
		return errors.New("服务器未安装 OpenSSH 客户端，请安装 ssh 后重试")
	}
	detail = strings.ToLower(detail)
	switch {
	case strings.Contains(detail, "host key verification failed"), strings.Contains(detail, "remote host identification has changed"):
		return errors.New("SSH 主机公钥未受信任或已改变，请管理员在主机核验 known_hosts 后重试")
	case strings.Contains(detail, "permission denied"), strings.Contains(detail, "sign_and_send_pubkey"), strings.Contains(detail, "load key"), strings.Contains(detail, "no such identity"):
		return errors.New("SSH 密钥认证失败，请检查用户、私钥路径或已解锁的 SSH agent；不支持交互输入密码")
	case strings.Contains(detail, "connection refused"):
		return errors.New("SSH 连接被拒绝，请检查主机和端口")
	case strings.Contains(detail, "could not resolve hostname"):
		return errors.New("SSH 主机名无法解析")
	case strings.Contains(detail, "administratively prohibited"):
		return errors.New("SSH 服务端禁止 TCP 转发，请检查该连接的转发权限")
	default:
		return errors.New("SSH 转发连接失败，请检查地址、密钥和主机信任后重试")
	}
}

// Never expose raw SSH diagnostics: system ProxyCommand output may contain secrets.
type boundedOutput struct {
	mu    sync.Mutex
	data  []byte
	limit int
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	if len(p) >= b.limit {
		b.data = append(b.data[:0], p[len(p)-b.limit:]...)
	} else {
		if extra := len(b.data) + len(p) - b.limit; extra > 0 {
			b.data = append(b.data[:0], b.data[extra:]...)
		}
		b.data = append(b.data, p...)
	}
	return n, nil
}

func (b *boundedOutput) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]byte(nil), b.data...)
}

func (b *boundedOutput) String() string { return string(b.Bytes()) }
