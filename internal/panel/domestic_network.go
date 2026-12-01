package panel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"ts-aio/internal/musicnet"
)

// DomesticNetworkSchema stores connection coordinates and key paths, never key
// contents, passwords, platform cookies or raw OpenSSH diagnostics.
const DomesticNetworkSchema = `CREATE TABLE IF NOT EXISTS music_domestic_network(id INTEGER PRIMARY KEY CHECK(id=1),config TEXT NOT NULL);`

func (a *App) restoreDomesticNetwork(ctx context.Context) error {
	config := musicnet.DefaultConfig()
	var raw string
	err := a.Store.DB.QueryRowContext(ctx, "SELECT config FROM music_domestic_network WHERE id=1").Scan(&raw)
	if err == nil {
		if err = json.Unmarshal([]byte(raw), &config); err != nil {
			return err
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	a.DomesticNetwork = musicnet.NewTunnel()
	return a.DomesticNetwork.Configure(config)
}

func (a *App) domesticNetworkSettings() map[string]any {
	return map[string]any{"config": a.DomesticNetwork.Config(), "status": a.DomesticNetwork.Status()}
}

func (a *App) registerDomesticNetwork() {
	a.route("GET /api/music/domestic-network", "connections.manage", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		writeJSON(w, a.domesticNetworkSettings())
		return nil
	})
	a.route("GET /api/music/ssh-hosts", "connections.manage", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		hosts, err := musicnet.Hosts(ctx)
		if err != nil {
			return fail(502, err.Error())
		}
		writeJSON(w, hosts)
		return nil
	})
	a.route("PUT /api/music/domestic-network", "connections.manage", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		var config musicnet.Config
		if err := decode(w, r, &config); err != nil {
			return err
		}
		if err := config.Validate(); err != nil {
			return bad(err.Error())
		}
		a.musicNetworkMu.Lock()
		defer a.musicNetworkMu.Unlock()
		raw, err := json.Marshal(config)
		if err != nil {
			return err
		}
		_, err = a.Store.DB.ExecContext(r.Context(), "INSERT INTO music_domestic_network VALUES(1,?) ON CONFLICT(id) DO UPDATE SET config=excluded.config", string(raw))
		if err != nil {
			return err
		}
		if err = a.DomesticNetwork.Configure(config); err != nil {
			return fail(503, err.Error())
		}
		a.Media.Close()
		writeJSON(w, a.domesticNetworkSettings())
		return nil
	})
	a.route("POST /api/music/domestic-network/test", "connections.manage", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		var config musicnet.Config
		if err := decode(w, r, &config); err != nil {
			return err
		}
		config.Enabled = true
		if err := config.Validate(); err != nil {
			return bad(err.Error())
		}
		test := musicnet.NewTunnel()
		defer test.Close()
		if err := test.Configure(config); err != nil {
			return bad(err.Error())
		}
		ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		defer cancel()
		if err := test.Test(ctx); err != nil {
			return fail(502, err.Error())
		}
		writeJSON(w, map[string]any{"ok": true, "message": "SSH SOCKS 转发已验证，可经远端连接国内音源"})
		return nil
	})
	a.route("POST /api/music/domestic-network/reconnect", "connections.manage", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		if _, err := a.DomesticNetwork.Reconnect(ctx); err != nil {
			return fail(502, err.Error())
		}
		a.Media.Close()
		writeJSON(w, a.domesticNetworkSettings())
		return nil
	})
}
