package panel

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v3"
)

type OIDCConfig struct {
	ID           string `yaml:"id"`
	Label        string `yaml:"label"`
	Issuer       string `yaml:"issuer"`
	ClientID     string `yaml:"client_id"`
	ClientSecret string `yaml:"client_secret"`
}
type Config struct {
	MusicTools struct {
		YTDLP     string `yaml:"yt_dlp,omitempty"`
		JSRuntime string `yaml:"js_runtime,omitempty"`
		Proxy     string `yaml:"proxy,omitempty"`
	} `yaml:"music_tools,omitempty"`
	OIDC      []OIDCConfig `yaml:"oidc,omitempty"`
	Listen    string       `yaml:"listen"`
	DataDir   string       `yaml:"data_dir"`
	PublicURL string       `yaml:"public_url"`
	TLSCert   string       `yaml:"tls_cert"`
	TLSKey    string       `yaml:"tls_key"`
	Admin     struct {
		Username string `yaml:"username"`
		Password string `yaml:"password"`
	} `yaml:"admin"`
}

func ValidPassword(password string) bool {
	if len(password) < 32 {
		return false
	}
	for _, c := range password {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// LoadConfig creates a private configuration once. It never replaces an existing
// file or prints the generated password. Relative paths follow the config file.
func LoadConfig(path string) (Config, bool, error) {
	c := Config{Listen: "0.0.0.0:56000", DataDir: "data"}
	c.Admin.Username = "admin"
	created := false
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		c.Admin.Password = rand.Text() + rand.Text()
		data, e := yaml.Marshal(c)
		if e != nil {
			return c, false, e
		}
		w, e := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if e != nil {
			return c, false, e
		}
		_, e = w.Write(append([]byte("# TS-AIO · 修改配置后重启。密码至少 32 位，仅英文字母和数字。\n"), data...))
		closeErr := w.Close()
		if e != nil {
			return c, false, e
		}
		if closeErr != nil {
			return c, false, closeErr
		}
		created = true
		f, err = os.Open(path)
	}
	if err != nil {
		return c, false, err
	}
	defer f.Close()
	decoder := yaml.NewDecoder(io.LimitReader(f, 1<<20))
	decoder.KnownFields(true)
	if err := decoder.Decode(&c); err != nil {
		return c, created, fmt.Errorf("config.yaml: %w", err)
	}
	var extra any
	if e := decoder.Decode(&extra); e != io.EOF {
		return c, created, errors.New("config.yaml 只允许一个 YAML 文档")
	}
	if !ValidPassword(c.Admin.Password) {
		return c, created, errors.New("admin.password 必须至少 32 位，且只能包含 ASCII 英文字母和数字")
	}
	if strings.TrimSpace(c.Admin.Username) == "" {
		return c, created, errors.New("admin.username 不能为空")
	}
	if _, _, err := net.SplitHostPort(c.Listen); err != nil {
		return c, created, fmt.Errorf("listen: %w", err)
	}
	if c.DataDir == "" {
		return c, created, errors.New("data_dir 不能为空")
	}
	if (c.TLSCert == "") != (c.TLSKey == "") {
		return c, created, errors.New("tls_cert 与 tls_key 必须同时设置")
	}
	if c.PublicURL != "" {
		u, e := url.Parse(c.PublicURL)
		if e != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
			return c, created, errors.New("public_url 必须是 HTTP(S) 源地址，例如 https://ts.example.com")
		}
		c.PublicURL = strings.TrimRight(c.PublicURL, "/")
	}
	if e := validateOIDC(c); e != nil {
		return c, created, e
	}
	base, e := filepath.Abs(filepath.Dir(path))
	if e != nil {
		return c, created, e
	}
	for _, p := range []*string{&c.DataDir, &c.TLSCert, &c.TLSKey, &c.MusicTools.YTDLP} {
		if *p != "" && !filepath.IsAbs(*p) {
			*p = filepath.Join(base, *p)
		}
	}
	return c, created, nil
}
