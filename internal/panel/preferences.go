package panel

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
)

type appearancePreferences struct {
	Mode       string `json:"mode"`
	Color      string `json:"color"`
	Background string `json:"background"`
}

type appearanceResponse struct {
	Appearance *appearancePreferences `json:"appearance"`
}

var appearanceColor = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

func (p appearancePreferences) validate() error {
	switch p.Mode {
	case "system", "light", "dark":
	default:
		return bad("显示模式只能是跟随系统、亮色或暗黑")
	}
	switch p.Background {
	case "neutral", "slate", "sand", "forest":
	default:
		return bad("请选择有效的背景色系")
	}
	if !appearanceColor.MatchString(p.Color) {
		return bad("强调色必须是六位十六进制颜色")
	}
	return nil
}

func (a *App) registerPreferences() {
	// Preferences always belong to the authenticated user, independent of roles.
	a.route("GET /api/me/appearance", "", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		var raw string
		err := a.Store.DB.QueryRowContext(r.Context(), "SELECT appearance FROM user_preferences WHERE user_id=?", p.User.ID).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			writeJSON(w, appearanceResponse{})
			return nil
		}
		if err != nil {
			return err
		}
		var appearance appearancePreferences
		if err = json.Unmarshal([]byte(raw), &appearance); err != nil {
			return err
		}
		writeJSON(w, appearanceResponse{&appearance})
		return nil
	})
	a.route("PUT /api/me/appearance", "", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		var appearance appearancePreferences
		if err := decode(w, r, &appearance); err != nil {
			return err
		}
		if err := appearance.validate(); err != nil {
			return err
		}
		appearance.Color = strings.ToLower(appearance.Color)
		raw, _ := json.Marshal(appearance)
		if _, err := a.Store.DB.ExecContext(r.Context(), `INSERT INTO user_preferences(user_id,appearance) VALUES(?,?) ON CONFLICT(user_id) DO UPDATE SET appearance=excluded.appearance`, p.User.ID, string(raw)); err != nil {
			return err
		}
		writeJSON(w, appearanceResponse{&appearance})
		return nil
	})
}
