package panel

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/crypto/bcrypt"
	_ "modernc.org/sqlite"
)

type Store struct {
	DB   *sql.DB
	seal cipher.AEAD
}
type User struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	Disabled bool   `json:"disabled"`
}
type Role struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Capabilities []string `json:"capabilities"`
}
type Binding struct {
	ID        string `json:"id"`
	UserID    string `json:"user_id"`
	RoleID    string `json:"role_id"`
	ServerID  string `json:"server_id"`
	ChannelID int64  `json:"channel_id"`
}
type Grant struct {
	RoleID       string   `json:"role_id"`
	Name         string   `json:"name"`
	ServerID     string   `json:"server_id"`
	ChannelID    int64    `json:"channel_id"`
	Capabilities []string `json:"capabilities"`
}
type Server struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	QueryAddress string `json:"query_address"`
	VoiceAddress string `json:"voice_address"`
	ServerID     int    `json:"virtual_server_id"`
	Username     string `json:"query_username"`
	Password     string `json:"query_password,omitempty"`
	HasPassword  bool   `json:"has_password"`
}

var Capabilities = []string{"servers.read", "servers.manage", "channels.read", "channels.manage", "clients.read", "clients.manage", "permissions.read", "permissions.manage", "access.read", "access.manage", "files.read", "files.manage", "backups.read", "backups.manage", "logs.read", "messages.send", "messages.read", "messages.manage", "music.read", "music.request", "music.control", "music.manage", "accounts.manage", "connections.manage", "audit.read"}

func OpenStore(c Config) (*Store, error) {
	if err := os.MkdirAll(c.DataDir, 0700); err != nil {
		return nil, err
	}
	keyPath := filepath.Join(c.DataDir, "key")
	key, err := os.ReadFile(keyPath)
	if errors.Is(err, os.ErrNotExist) {
		if _, e := os.Stat(filepath.Join(c.DataDir, "ts-aio.db")); e == nil {
			return nil, errors.New("data/key 丢失，请从备份恢复密钥；不会覆盖现有数据库")
		}
		key = make([]byte, 32)
		if _, err = rand.Read(key); err != nil {
			return nil, err
		}
		f, e := os.OpenFile(keyPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if e != nil {
			return nil, e
		}
		_, e = f.Write(key)
		ce := f.Close()
		if e != nil {
			return nil, e
		}
		if ce != nil {
			return nil, ce
		}
	} else if err != nil {
		return nil, err
	}
	if len(key) != 32 {
		return nil, errors.New("data/key 必须是原始的 32 字节密钥")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	seal, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(c.DataDir, "ts-aio.db")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	_ = f.Close()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{DB: db, seal: seal}
	_, err = db.Exec(`PRAGMA foreign_keys=ON; PRAGMA journal_mode=WAL; PRAGMA busy_timeout=5000;
CREATE TABLE IF NOT EXISTS music_accounts(provider TEXT PRIMARY KEY,session TEXT NOT NULL,updated_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS music_network(id INTEGER PRIMARY KEY CHECK(id=1),proxy TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS music_domestic_network(id INTEGER PRIMARY KEY CHECK(id=1),config TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS music_source_policy(id INTEGER PRIMARY KEY CHECK(id=1),policy TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS workspace_migrations(name TEXT PRIMARY KEY);
CREATE TABLE IF NOT EXISTS users(id TEXT PRIMARY KEY,username TEXT NOT NULL UNIQUE COLLATE NOCASE,password_hash TEXT NOT NULL DEFAULT '',disabled INTEGER NOT NULL DEFAULT 0,created_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS user_preferences(user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,appearance TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS roles(id TEXT PRIMARY KEY,name TEXT NOT NULL UNIQUE,capabilities TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS bindings(id TEXT PRIMARY KEY,user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,role_id TEXT NOT NULL REFERENCES roles(id) ON DELETE CASCADE,server_id TEXT NOT NULL DEFAULT '',channel_id INTEGER NOT NULL DEFAULT 0,UNIQUE(user_id,role_id,server_id,channel_id));
CREATE TABLE IF NOT EXISTS sessions(token_hash TEXT PRIMARY KEY,user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,csrf TEXT NOT NULL,expires INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS servers(id TEXT PRIMARY KEY,name TEXT NOT NULL,query_address TEXT NOT NULL,voice_address TEXT NOT NULL,virtual_server_id INTEGER NOT NULL,query_username TEXT NOT NULL,query_password TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS ts_login_servers(server_id TEXT PRIMARY KEY REFERENCES servers(id) ON DELETE CASCADE);
CREATE TABLE IF NOT EXISTS ts_login_challenges(id TEXT PRIMARY KEY,cookie_hash TEXT NOT NULL,server_id TEXT NOT NULL REFERENCES servers(id) ON DELETE CASCADE,uid TEXT NOT NULL,nickname TEXT NOT NULL,client_id TEXT NOT NULL,connection_proof TEXT NOT NULL,code_hash TEXT NOT NULL,attempts INTEGER NOT NULL DEFAULT 0,expires INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS identities(kind TEXT NOT NULL,issuer TEXT NOT NULL,subject TEXT NOT NULL,user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,PRIMARY KEY(kind,issuer,subject));
CREATE TABLE IF NOT EXISTS auth_flows(state_hash TEXT PRIMARY KEY,cookie_hash TEXT NOT NULL,provider TEXT NOT NULL,verifier TEXT NOT NULL,nonce TEXT NOT NULL,expires INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS bots(id TEXT PRIMARY KEY,server_id TEXT NOT NULL REFERENCES servers(id) ON DELETE RESTRICT,name TEXT NOT NULL,channel_id INTEGER NOT NULL,auto_start INTEGER NOT NULL DEFAULT 0,identity TEXT NOT NULL,server_password TEXT NOT NULL,channel_password TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS bot_chat_policies(bot_id TEXT PRIMARY KEY REFERENCES bots(id) ON DELETE CASCADE,policy TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS bot_playback_settings(bot_id TEXT PRIMARY KEY REFERENCES bots(id) ON DELETE CASCADE,settings TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS music_library(user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,provider TEXT NOT NULL,track_id TEXT NOT NULL,track TEXT NOT NULL,added_at INTEGER NOT NULL,PRIMARY KEY(user_id,provider,track_id));
CREATE TABLE IF NOT EXISTS music_playlists(id TEXT PRIMARY KEY,user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,name TEXT NOT NULL,description TEXT NOT NULL DEFAULT '',source_url TEXT NOT NULL DEFAULT '',revision INTEGER NOT NULL DEFAULT 1,updated_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS music_playlist_tracks(id TEXT PRIMARY KEY,playlist_id TEXT NOT NULL REFERENCES music_playlists(id) ON DELETE CASCADE,position INTEGER NOT NULL,track TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS playlist_track_order ON music_playlist_tracks(playlist_id,position);
CREATE TABLE IF NOT EXISTS audit(id INTEGER PRIMARY KEY AUTOINCREMENT,at INTEGER NOT NULL,actor TEXT NOT NULL,action TEXT NOT NULL,target TEXT NOT NULL,outcome TEXT NOT NULL);
`)
	if err != nil {
		db.Close()
		return nil, err
	}
	var hasAddedAt int
	err = db.QueryRow(`SELECT count(*) FROM pragma_table_info('music_playlist_tracks') WHERE name='added_at'`).Scan(&hasAddedAt)
	if err == nil && hasAddedAt == 0 {
		// Historical timestamps are unknown; rowid retains insertion order for ties.
		_, err = db.Exec(`ALTER TABLE music_playlist_tracks ADD COLUMN added_at INTEGER NOT NULL DEFAULT 0`)
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	if err = s.removeRetiredMusicSource(); err != nil {
		db.Close()
		return nil, err
	}
	if err = s.bootstrap(c); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func hashPassword(p string) (string, error) {
	digest := sha256.Sum256([]byte(p))
	b, e := bcrypt.GenerateFromPassword([]byte(hex.EncodeToString(digest[:])), 12)
	return string(b), e
}
func checkPassword(hash, password string) bool {
	digest := sha256.Sum256([]byte(password))
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(hex.EncodeToString(digest[:]))) == nil
}
func tokenHash(token string) string {
	d := sha256.Sum256([]byte(token))
	return hex.EncodeToString(d[:])
}

func (s *Store) bootstrap(c Config) error {
	var existing string
	err := s.DB.QueryRow("SELECT password_hash FROM users WHERE id='owner'").Scan(&existing)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if !checkPassword(existing, c.Admin.Password) {
		h, e := hashPassword(c.Admin.Password)
		if e != nil {
			return e
		}
		tx, e := s.DB.Begin()
		if e != nil {
			return e
		}
		defer tx.Rollback()
		if _, e = tx.Exec("INSERT INTO users(id,username,password_hash,created_at) VALUES('owner',?,?,?) ON CONFLICT(id) DO UPDATE SET username=excluded.username,password_hash=excluded.password_hash,disabled=0", c.Admin.Username, h, time.Now().Unix()); e != nil {
			return e
		}
		if _, e = tx.Exec("DELETE FROM sessions WHERE user_id='owner'"); e != nil {
			return e
		}
		if e = tx.Commit(); e != nil {
			return e
		}
	} else if _, err = s.DB.Exec("UPDATE users SET username=?,disabled=0 WHERE id='owner'", c.Admin.Username); err != nil {
		return err
	}
	roles := []Role{{"owner", "所有者", []string{"*"}}, {"admin", "管理员", Capabilities}, {"channel-admin", "频道管理员", []string{"channels.read", "channels.manage", "clients.read", "clients.manage", "music.read", "music.request", "music.control", "music.manage"}}, {"dj", "DJ", []string{"music.read", "music.request", "music.control"}}, {"member", "成员", []string{"music.read", "music.request"}}, {"viewer", "只读", []string{"servers.read", "channels.read", "clients.read", "music.read"}}}
	var roleCount int
	if err = s.DB.QueryRow("SELECT COUNT(*) FROM roles").Scan(&roleCount); err != nil {
		return err
	}
	for _, role := range roles {
		if roleCount > 0 && role.ID != "owner" {
			continue
		}
		b, _ := json.Marshal(role.Capabilities)
		if _, err = s.DB.Exec("INSERT OR IGNORE INTO roles VALUES(?,?,?)", role.ID, role.Name, string(b)); err != nil {
			return err
		}
	}
	_, err = s.DB.Exec("INSERT OR IGNORE INTO bindings VALUES('owner','owner','owner','',0)")
	return err
}

func (s *Store) Encrypt(plain string) string {
	if plain == "" {
		return ""
	}
	nonce := make([]byte, s.seal.NonceSize())
	_, _ = rand.Read(nonce)
	return base64.RawStdEncoding.EncodeToString(s.seal.Seal(nonce, nonce, []byte(plain), []byte("TS-AIO credentials v1")))
}
func (s *Store) Decrypt(value string) (string, error) {
	if value == "" {
		return "", nil
	}
	b, e := base64.RawStdEncoding.DecodeString(value)
	if e != nil || len(b) < s.seal.NonceSize() {
		return "", errors.New("凭据损坏")
	}
	p, e := s.seal.Open(nil, b[:s.seal.NonceSize()], b[s.seal.NonceSize():], []byte("TS-AIO credentials v1"))
	if e != nil {
		return "", errors.New("无法解密凭据，请检查 data/key")
	}
	return string(p), nil
}

func (s *Store) Grants(ctx context.Context, userID string) ([]Grant, error) {
	rows, e := s.DB.QueryContext(ctx, `SELECT r.id,r.name,b.server_id,b.channel_id,r.capabilities FROM bindings b JOIN roles r ON r.id=b.role_id WHERE b.user_id=?`, userID)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []Grant{}
	for rows.Next() {
		var g Grant
		var caps string
		if e = rows.Scan(&g.RoleID, &g.Name, &g.ServerID, &g.ChannelID, &caps); e != nil {
			return nil, e
		}
		if e = json.Unmarshal([]byte(caps), &g.Capabilities); e != nil {
			return nil, e
		}
		out = append(out, g)
	}
	return out, rows.Err()
}
func allowed(grants []Grant, capability, server string, channel int64) bool {
	for _, g := range grants {
		if g.ServerID != "" && g.ServerID != server {
			continue
		}
		if g.ChannelID != 0 && g.ChannelID != channel {
			continue
		}
		for _, cap := range g.Capabilities {
			if cap == "*" || cap == capability {
				return true
			}
		}
	}
	return false
}
func (s *Store) Server(ctx context.Context, id string) (Server, error) {
	var v Server
	var encrypted string
	err := s.DB.QueryRowContext(ctx, "SELECT id,name,query_address,voice_address,virtual_server_id,query_username,query_password FROM servers WHERE id=?", id).Scan(&v.ID, &v.Name, &v.QueryAddress, &v.VoiceAddress, &v.ServerID, &v.Username, &encrypted)
	if err != nil {
		return v, err
	}
	v.Password, err = s.Decrypt(encrypted)
	v.HasPassword = v.Password != ""
	return v, err
}
func (s *Store) Audit(ctx context.Context, actor, action, target, outcome string) error {
	_, e := s.DB.ExecContext(ctx, "INSERT INTO audit(at,actor,action,target,outcome) VALUES(?,?,?,?,?)", time.Now().Unix(), actor, action, target, outcome)
	return e
}
func dbError(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("保存失败，请检查名称是否重复或关联项是否存在: %w", err)
}
