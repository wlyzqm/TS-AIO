package panel

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"
)

func (a *App) list(ctx context.Context, query string, args ...any) ([]map[string]any, error) {
	rows, e := a.Store.DB.QueryContext(ctx, query, args...)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	columns, e := rows.Columns()
	if e != nil {
		return nil, e
	}
	out := []map[string]any{}
	for rows.Next() {
		values := make([]any, len(columns))
		ptrs := make([]any, len(columns))
		for i := range values {
			ptrs[i] = &values[i]
		}
		if e = rows.Scan(ptrs...); e != nil {
			return nil, e
		}
		item := map[string]any{}
		for i, col := range columns {
			item[col] = values[i]
		}
		out = append(out, item)
	}
	return out, rows.Err()
}
func (a *App) registerManagement() {
	a.route("GET /api/resources", "connections.manage", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		writeJSON(w, map[string]any{"at": time.Now().UTC(), "go_heap_bytes": m.HeapAlloc, "go_runtime_bytes": m.Sys - m.HeapReleased, "goroutines": runtime.NumGoroutine(), "gc_cycles": m.NumGC, "go_memory_limit_bytes": debug.SetMemoryLimit(-1)})
		return nil
	})
	a.route("GET /api/settings", "", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		methods := []string{"password"}
		if len(a.Config.OIDC) > 0 {
			methods = append(methods, "oidc")
		}
		writeJSON(w, map[string]any{"listen": a.Config.Listen, "public_url": a.Config.PublicURL, "https": a.Config.TLSCert != "", "capabilities": Capabilities, "login_methods": methods})
		return nil
	})
	a.route("GET /api/servers", "", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		rows, e := a.list(r.Context(), "SELECT id,name,query_address,voice_address,virtual_server_id,query_username,length(query_password)>0 AS has_password,EXISTS(SELECT 1 FROM ts_login_servers l WHERE l.server_id=servers.id) AS identity_login FROM servers ORDER BY name")
		if e != nil {
			return e
		}
		visible := []map[string]any{}
		for _, row := range rows {
			for _, g := range p.Grants {
				if g.ServerID == "" || g.ServerID == row["id"] {
					if !allowed(p.Grants, "connections.manage", "", 0) {
						delete(row, "query_address")
						delete(row, "query_username")
						delete(row, "has_password")
					}
					visible = append(visible, row)
					break
				}
			}
		}
		writeJSON(w, visible)
		return nil
	})
	saveServer := func(w http.ResponseWriter, r *http.Request, p Principal) error {
		var input struct {
			Server
			ClearPassword bool `json:"clear_password"`
			IdentityLogin bool `json:"identity_login"`
		}
		if e := decode(w, r, &input); e != nil {
			return e
		}
		v := input.Server
		if e := validateServer(v); e != nil {
			return e
		}
		tx, e := a.Store.DB.BeginTx(r.Context(), nil)
		if e != nil {
			return e
		}
		defer tx.Rollback()
		v.ID = r.PathValue("id")
		if v.ID == "" {
			v.ID = rand.Text()
			_, e := tx.ExecContext(r.Context(), "INSERT INTO servers VALUES(?,?,?,?,?,?,?)", v.ID, v.Name, v.QueryAddress, v.VoiceAddress, v.ServerID, v.Username, a.Store.Encrypt(v.Password))
			if e != nil {
				return dbError(e)
			}
		} else {
			result, e := tx.ExecContext(r.Context(), `UPDATE servers SET name=?,query_address=?,voice_address=?,virtual_server_id=?,query_username=?,query_password=CASE WHEN ? THEN ? ELSE query_password END WHERE id=?`, v.Name, v.QueryAddress, v.VoiceAddress, v.ServerID, v.Username, v.Password != "" || input.ClearPassword, a.Store.Encrypt(v.Password), v.ID)
			if e != nil {
				return dbError(e)
			}
			n, _ := result.RowsAffected()
			if n == 0 {
				return sql.ErrNoRows
			}
		}
		if input.IdentityLogin {
			_, e = tx.Exec("INSERT OR IGNORE INTO ts_login_servers VALUES(?)", v.ID)
		} else {
			_, e = tx.Exec("DELETE FROM ts_login_servers WHERE server_id=?", v.ID)
		}
		if e != nil {
			return e
		}
		if e = tx.Commit(); e != nil {
			return e
		}
		a.Query.Invalidate(v.ID)
		writeJSON(w, map[string]string{"id": v.ID})
		return nil
	}
	a.route("POST /api/servers", "connections.manage", saveServer)
	a.route("PUT /api/servers/{id}", "connections.manage", saveServer)
	a.route("DELETE /api/servers/{id}", "connections.manage", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		tx, e := a.Store.DB.BeginTx(r.Context(), nil)
		if e != nil {
			return e
		}
		defer tx.Rollback()
		if _, e = tx.Exec("DELETE FROM bindings WHERE server_id=?", r.PathValue("id")); e != nil {
			return e
		}
		if _, e = tx.Exec("DELETE FROM servers WHERE id=?", r.PathValue("id")); e != nil {
			return e
		}
		if e = tx.Commit(); e != nil {
			return e
		}
		a.Query.Invalidate(r.PathValue("id"))
		writeJSON(w, map[string]bool{"ok": true})
		return nil
	})
	a.route("POST /api/servers/{id}/test", "connections.manage", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		v, e := a.Store.Server(r.Context(), r.PathValue("id"))
		if e != nil {
			return e
		}
		rows, e := a.Query.Do(r.Context(), v, "version", nil, nil)
		if e != nil {
			return fail(502, e.Error())
		}
		writeJSON(w, map[string]any{"connected": true, "authenticated": v.Username != "", "version": rows})
		return nil
	})
	a.route("GET /api/servers/{id}/commands", "", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		out := []Command{}
		for _, c := range CommandCatalog {
			if canDiscover(p.Grants, c, r.PathValue("id")) {
				out = append(out, c)
			}
		}
		writeJSON(w, out)
		return nil
	})
	a.route("POST /api/servers/{id}/commands/{command}", "", a.runCommand)
	a.route("GET /api/users", "accounts.manage", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		rows, e := a.list(r.Context(), "SELECT id,username,disabled,created_at FROM users ORDER BY created_at")
		if e == nil {
			writeJSON(w, rows)
		}
		return e
	})
	a.route("POST /api/users", "accounts.manage", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		var v struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}
		if e := decode(w, r, &v); e != nil {
			return e
		}
		if strings.TrimSpace(v.Username) == "" || len(v.Username) > 100 {
			return bad("用户名不能为空或超过 100 字节")
		}
		if !ValidPassword(v.Password) {
			return bad("密码至少 32 位，仅英文字母和数字")
		}
		h, e := hashPassword(v.Password)
		if e != nil {
			return e
		}
		id := rand.Text()
		_, e = a.Store.DB.ExecContext(r.Context(), "INSERT INTO users(id,username,password_hash,created_at) VALUES(?,?,?,?)", id, v.Username, h, time.Now().Unix())
		if e != nil {
			return dbError(e)
		}
		writeJSON(w, map[string]string{"id": id})
		return nil
	})
	a.route("PUT /api/users/{id}", "accounts.manage", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		id := r.PathValue("id")
		if id == "owner" {
			return bad("所有者账号请在 config.yaml 中修改")
		}
		var v struct {
			Disabled bool   `json:"disabled"`
			Password string `json:"password"`
		}
		if e := decode(w, r, &v); e != nil {
			return e
		}
		tx, e := a.Store.DB.BeginTx(r.Context(), nil)
		if e != nil {
			return e
		}
		defer tx.Rollback()
		if v.Password != "" {
			if !ValidPassword(v.Password) {
				return bad("密码至少 32 位，仅英文字母和数字")
			}
			h, e := hashPassword(v.Password)
			if e != nil {
				return e
			}
			if _, e = tx.Exec("UPDATE users SET password_hash=? WHERE id=?", h, id); e != nil {
				return e
			}
		}
		result, e := tx.Exec("UPDATE users SET disabled=? WHERE id=?", v.Disabled, id)
		if e != nil {
			return e
		}
		n, _ := result.RowsAffected()
		if n == 0 {
			return sql.ErrNoRows
		}
		if _, e = tx.Exec("DELETE FROM sessions WHERE user_id=?", id); e != nil {
			return e
		}
		if e = tx.Commit(); e != nil {
			return e
		}
		writeJSON(w, map[string]bool{"ok": true})
		return nil
	})
	a.route("DELETE /api/users/{id}", "accounts.manage", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		if r.PathValue("id") == "owner" {
			return bad("不能删除配置中的所有者")
		}
		_, e := a.Store.DB.ExecContext(r.Context(), "DELETE FROM users WHERE id=?", r.PathValue("id"))
		if e == nil {
			writeJSON(w, map[string]bool{"ok": true})
		}
		return e
	})
	a.route("GET /api/roles", "accounts.manage", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		rows, e := a.list(r.Context(), "SELECT id,name,capabilities FROM roles ORDER BY name")
		if e != nil {
			return e
		}
		for _, row := range rows {
			var caps []string
			if e = json.Unmarshal([]byte(row["capabilities"].(string)), &caps); e != nil {
				return e
			}
			row["capabilities"] = caps
		}
		writeJSON(w, rows)
		return nil
	})
	saveRole := func(w http.ResponseWriter, r *http.Request, p Principal) error {
		var role Role
		if e := decode(w, r, &role); e != nil {
			return e
		}
		role.ID = r.PathValue("id")
		if role.ID == "owner" {
			return bad("所有者角色不可修改")
		}
		if strings.TrimSpace(role.Name) == "" {
			return bad("角色名称不能为空")
		}
		for _, cap := range role.Capabilities {
			if !slices.Contains(Capabilities, cap) {
				return bad("未知权限: " + cap)
			}
		}
		b, _ := json.Marshal(role.Capabilities)
		if role.ID == "" {
			role.ID = rand.Text()
			_, e := a.Store.DB.ExecContext(r.Context(), "INSERT INTO roles VALUES(?,?,?)", role.ID, role.Name, string(b))
			if e != nil {
				return dbError(e)
			}
		} else {
			result, e := a.Store.DB.ExecContext(r.Context(), "UPDATE roles SET name=?,capabilities=? WHERE id=?", role.Name, string(b), role.ID)
			if e != nil {
				return dbError(e)
			}
			if n, _ := result.RowsAffected(); n == 0 {
				return sql.ErrNoRows
			}
		}
		writeJSON(w, map[string]string{"id": role.ID})
		return nil
	}
	a.route("POST /api/roles", "accounts.manage", saveRole)
	a.route("PUT /api/roles/{id}", "accounts.manage", saveRole)
	a.route("DELETE /api/roles/{id}", "accounts.manage", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		if r.PathValue("id") == "owner" {
			return bad("不能删除所有者角色")
		}
		_, e := a.Store.DB.ExecContext(r.Context(), "DELETE FROM roles WHERE id=?", r.PathValue("id"))
		if e == nil {
			writeJSON(w, map[string]bool{"ok": true})
		}
		return e
	})
	a.route("GET /api/bindings", "accounts.manage", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		rows, e := a.list(r.Context(), "SELECT id,user_id,role_id,server_id,channel_id FROM bindings ORDER BY user_id")
		if e == nil {
			writeJSON(w, rows)
		}
		return e
	})
	a.route("POST /api/bindings", "accounts.manage", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		var b Binding
		if e := decode(w, r, &b); e != nil {
			return e
		}
		if b.UserID == "owner" || b.RoleID == "owner" {
			return bad("所有者绑定由配置管理")
		}
		if b.ChannelID < 0 || (b.ChannelID != 0 && b.ServerID == "") {
			return bad("频道授权必须指定服务器")
		}
		if b.ServerID != "" {
			var id string
			if e := a.Store.DB.QueryRowContext(r.Context(), "SELECT id FROM servers WHERE id=?", b.ServerID).Scan(&id); e != nil {
				return bad("服务器不存在")
			}
		}
		b.ID = rand.Text()
		_, e := a.Store.DB.ExecContext(r.Context(), "INSERT INTO bindings VALUES(?,?,?,?,?)", b.ID, b.UserID, b.RoleID, b.ServerID, b.ChannelID)
		if e != nil {
			return dbError(e)
		}
		writeJSON(w, b)
		return nil
	})
	a.route("DELETE /api/bindings/{id}", "accounts.manage", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		if r.PathValue("id") == "owner" {
			return bad("不能删除所有者绑定")
		}
		_, e := a.Store.DB.ExecContext(r.Context(), "DELETE FROM bindings WHERE id=?", r.PathValue("id"))
		if e == nil {
			writeJSON(w, map[string]bool{"ok": true})
		}
		return e
	})
	a.route("GET /api/audit", "audit.read", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
		rows, e := a.list(r.Context(), "SELECT a.id,a.at,COALESCE(u.username,a.actor) AS actor,a.action,a.target,a.outcome FROM audit a LEFT JOIN users u ON a.actor=u.id WHERE (?=0 OR a.id<?) ORDER BY a.id DESC LIMIT 100", before, before)
		if e == nil {
			writeJSON(w, rows)
		}
		return e
	})
}

// Server permissiondoc.txt: global permissions retain global effects even on
// channel tiers. Delegated channel editors may change only local properties.
var channelPermissionNames = map[string]bool{
	"i_channel_needed_join_power": true, "i_channel_needed_subscribe_power": true,
	"i_channel_needed_description_view_power": true, "i_client_needed_talk_power": true,
	"i_client_talk_power": true, "b_client_is_priority_speaker": true,
	"b_client_channel_textmessage_send": true, "b_channel_modify_name": true,
	"b_channel_modify_topic": true, "b_channel_modify_description": true,
	"b_channel_modify_password": true, "b_channel_modify_codec": true,
	"b_channel_modify_codec_quality": true, "b_channel_join_permanent": true,
	"b_channel_join_semi_permanent": true, "b_channel_join_temporary": true,
}

var scopedCommands = map[string]bool{"ftgetfileinfo": true, "ftrenamefile": true, "permissionlist": true, "channelgrouplist": true, "channelgroupclientlist": true, "channelpermlist": true, "channeladdperm": true, "channeldelperm": true, "channelclientpermlist": true, "channelclientaddperm": true, "channelclientdelperm": true, "channellist": true, "clientlist": true, "channelinfo": true, "channeledit": true, "clientinfo": true, "clientmove": true, "clientkick": true, "clientpoke": true, "ftgetfilelist": true, "ftcreatedir": true, "ftdeletefile": true}

func canDiscover(grants []Grant, c Command, server string) bool {
	// Instance queries and credentials of the saved Query account cross virtual-server grants.
	if c.Capability == "connections.manage" {
		return allowed(grants, c.Capability, "", 0)
	}
	if allowed(grants, c.Capability, server, 0) || (c.Name == "serverinfo" && allowed(grants, "servers.manage", server, 0)) {
		return true
	}
	if !scopedCommands[c.Name] {
		return false
	}
	for _, g := range grants {
		if (g.ServerID == "" || g.ServerID == server) && slices.Contains(g.Capabilities, c.Capability) {
			return true
		}
	}
	return false
}
func (a *App) runCommand(w http.ResponseWriter, r *http.Request, p Principal) error {
	var definition *Command
	for i := range CommandCatalog {
		if CommandCatalog[i].Name == r.PathValue("command") {
			definition = &CommandCatalog[i]
			break
		}
	}
	if definition == nil {
		return fail(404, "未知管理操作")
	}
	serverID := r.PathValue("id")
	if !canDiscover(p.Grants, *definition, serverID) {
		return fail(403, "没有此操作的权限")
	}
	var input struct {
		Params map[string]string `json:"params"`
	}
	if e := decode(w, r, &input); e != nil {
		return e
	}
	if input.Params == nil {
		input.Params = map[string]string{}
	}
	for key := range input.Params {
		found := false
		for _, f := range definition.Fields {
			if key == f.Name {
				found = true
				break
			}
		}
		if !found {
			return bad("不支持的参数: " + key)
		}
	}
	for _, f := range definition.Fields {
		if f.Required && input.Params[f.Name] == "" {
			return bad("请填写" + f.Label)
		}
	}
	if definition.Name == "ftstop" {
		if input.Params["delete"] != "0" && input.Params["delete"] != "1" {
			return bad("请选择是否删除未完成文件")
		}
		if _, e := positiveID(input.Params["serverftfid"]); e != nil {
			return e
		}
	}
	if definition.Name == "apikeyadd" {
		if !slices.Contains([]string{"manage", "write", "read"}, input.Params["scope"]) {
			return bad("API 密钥范围须为 manage、write 或 read")
		}
		if raw := input.Params["lifetime"]; raw != "" {
			n, e := strconv.ParseInt(raw, 10, 32)
			if e != nil || n < 0 {
				return bad("API 密钥有效期须为非负整数天")
			}
		}
	}
	if definition.Name == "apikeydel" || definition.Name == "messageget" || definition.Name == "messagedel" || definition.Name == "messageupdateflag" {
		if _, e := positiveID(input.Params[map[string]string{"apikeydel": "id", "messageget": "msgid", "messagedel": "msgid", "messageupdateflag": "msgid"}[definition.Name]]); e != nil {
			return e
		}
	}
	if definition.Name == "messageupdateflag" && input.Params["flag"] != "0" && input.Params["flag"] != "1" {
		return bad("已读标记须为 1 或 0")
	}
	if definition.Name == "messageadd" && (strings.TrimSpace(input.Params["cluid"]) == "" || strings.TrimSpace(input.Params["subject"]) == "" || strings.TrimSpace(input.Params["message"]) == "") {
		return bad("请填写收件人、主题和内容")
	}
	if definition.Name == "serveredit" {
		if err := validateServerSettings(input.Params); err != nil {
			return err
		}
	}
	if strings.HasPrefix(definition.Name, "complain") && definition.Write {
		for _, key := range []string{"tcldbid", "fcldbid"} {
			if raw, present := input.Params[key]; present {
				if _, err := positiveID(raw); err != nil {
					return err
				}
			}
		}
	}
	if definition.Name == "banadd" || definition.Name == "banclient" {
		if definition.Name == "banclient" {
			if _, err := positiveID(input.Params["clid"]); err != nil {
				return err
			}
		} else if input.Params["ip"] == "" && input.Params["name"] == "" && input.Params["uid"] == "" && input.Params["mytsid"] == "" {
			return bad("请指定至少一种封禁条件")
		}
		if raw := input.Params["time"]; raw != "" {
			n, err := strconv.ParseInt(raw, 10, 32)
			if err != nil || n < 0 {
				return bad("封禁时长须为非负整数秒，0 表示永久")
			}
		}
	}
	if definition.Name == "bandel" {
		if _, err := positiveID(input.Params["banid"]); err != nil {
			return err
		}
	}
	if definition.Domain == "files" {
		for _, key := range []string{"path", "dirname", "name", "oldname", "newname"} {
			if raw := input.Params[key]; raw != "" {
				clean, e := filePath(raw)
				if e != nil {
					return e
				}
				input.Params[key] = clean
			}
		}
	}
	if definition.Name == "clientedit" {
		if _, e := positiveID(input.Params["clid"]); e != nil {
			return e
		}
		if len(input.Params) == 1 {
			return bad("请至少修改一项在线用户资料")
		}
		if v, present := input.Params["client_is_talker"]; present && v != "0" && v != "1" {
			return bad("允许发言须为 1 或 0")
		}
		if len([]rune(input.Params["client_nickname"])) > 64 || len([]rune(input.Params["client_description"])) > 200 {
			return bad("昵称最多 64 字，描述最多 200 字")
		}
	}
	if definition.Name == "clientdbinfo" || definition.Name == "clientdbedit" || definition.Name == "clientdbdelete" {
		if _, e := positiveID(input.Params["cldbid"]); e != nil {
			return e
		}
		if definition.Name == "clientdbedit" {
			description, present := input.Params["client_description"]
			if !present || len([]rune(description)) > 200 {
				return bad("请提供用户描述，最多 200 字；留空可清除")
			}
		}
	}
	if definition.Name == "servertemppasswordadd" {
		duration, err := strconv.ParseInt(input.Params["duration"], 10, 32)
		if err != nil || duration < 1 {
			return bad("临时密码有效期须为正整数秒，最多 2147483647 秒")
		}
		if input.Params["tcid"] != "0" {
			if _, err = positiveID(input.Params["tcid"]); err != nil {
				return err
			}
		}
		// These parameters are part of the native syntax even when empty.
		for _, key := range []string{"desc", "tcpw"} {
			if _, present := input.Params[key]; !present {
				input.Params[key] = ""
			}
		}
	}
	if definition.Name == "tokenadd" {
		if input.Params["tokentype"] != "0" && input.Params["tokentype"] != "1" {
			return bad("请选择服务器权限组或频道权限组")
		}
		if _, err := positiveID(input.Params["tokenid1"]); err != nil {
			return err
		}
		if input.Params["tokentype"] == "0" {
			if input.Params["tokenid2"] != "0" {
				return bad("服务器权限组密钥不指定频道")
			}
		} else if _, err := positiveID(input.Params["tokenid2"]); err != nil {
			return err
		}
	}
	if definition.Name == "clientdblist" || definition.Name == "banlist" || definition.Name == "apikeylist" {
		for key, fallback := range map[string]string{"start": "0", "duration": "100"} {
			if input.Params[key] == "" {
				input.Params[key] = fallback
			}
			n, err := strconv.ParseInt(input.Params[key], 10, 32)
			if err != nil || n < 0 || (key == "duration" && (n < 1 || n > 200)) {
				return bad("每页读取 1–200 条记录，起始位置须为非负整数")
			}
		}
	}
	v, e := a.Store.Server(r.Context(), serverID)
	if e != nil {
		return e
	}
	wide := allowed(p.Grants, definition.Capability, serverID, 0) || (definition.Name == "serverinfo" && allowed(p.Grants, "servers.manage", serverID, 0))
	if !wide {
		if definition.Write && strings.HasSuffix(definition.Name, "perm") && !channelPermissionNames[input.Params["permsid"]] {
			return fail(403, "此权限可能影响整个服务器，需要服务器范围的权限管理授权")
		}
		cid := int64(0)
		if raw := input.Params["cid"]; raw != "" {
			cid, e = positiveID(raw)
			if e != nil {
				return e
			}
			if !allowed(p.Grants, definition.Capability, serverID, cid) {
				return fail(403, "没有该频道的权限")
			}
		}
		if raw := input.Params["tcid"]; raw != "" {
			destination, e := positiveID(raw)
			if e != nil {
				return e
			}
			if !allowed(p.Grants, definition.Capability, serverID, destination) {
				return fail(403, "没有目标频道的文件权限")
			}
		}
		if raw := input.Params["clid"]; raw != "" {
			if _, e = positiveID(raw); e != nil {
				return e
			}
			info, e := a.Query.Do(r.Context(), v, "clientinfo", map[string]string{"clid": raw}, nil)
			if e != nil {
				return fail(502, e.Error())
			}
			if len(info) != 1 {
				return fail(403, "无法确定用户所在频道")
			}
			current, e := positiveID(info[0]["cid"])
			if e != nil {
				return fail(403, "无法确定用户所在频道")
			}
			if !allowed(p.Grants, definition.Capability, serverID, current) {
				return fail(403, "用户不在授权频道")
			}
			cid = current
		}
		if definition.Name == "clientkick" && input.Params["reasonid"] != "4" {
			return fail(403, "频道管理员只能从频道踢出用户")
		}
		if definition.Name != "channellist" && definition.Name != "clientlist" && definition.Name != "permissionlist" && definition.Name != "channelgrouplist" && cid == 0 {
			return fail(403, "此操作需要服务器范围授权")
		}
	}
	if definition.Name == "logview" && input.Params["instance"] == "1" && !allowed(p.Grants, "connections.manage", "", 0) {
		return fail(403, "实例日志需要全局连接管理权限")
	}
	if definition.Write {
		groupParams := input.Params
		if definition.Name == "tokenadd" {
			key := "sgid"
			if input.Params["tokentype"] == "1" {
				key = "cgid"
			}
			groupParams = map[string]string{key: input.Params["tokenid1"]}
		}
		if e := a.checkGroupScope(r.Context(), p.Grants, v, groupParams); e != nil {
			return e
		}
	}
	if definition.Name == "ftrenamefile" {
		if e := a.checkFileDestination(r.Context(), v, input.Params); e != nil {
			return e
		}
	}
	if definition.Name == "clientdbdelete" {
		info, err := a.Query.Do(r.Context(), v, "clientdbinfo", map[string]string{"cldbid": input.Params["cldbid"]}, nil)
		if err != nil || len(info) != 1 || info[0]["client_unique_identifier"] != input.Params["expected_uid"] {
			return fail(409, "身份资料已变化或不存在，请刷新后重新选择")
		}
		online, err := a.Query.Do(r.Context(), v, "clientlist", nil, nil)
		if err != nil {
			return fail(502, err.Error())
		}
		if slices.ContainsFunc(online, func(row map[string]string) bool { return row["client_database_id"] == input.Params["cldbid"] }) {
			return fail(409, "该身份当前在线，请在其离线后删除资料")
		}
		delete(input.Params, "expected_uid")
	}
	if definition.Name == "banclient" {
		info, e := a.Query.Do(r.Context(), v, "clientinfo", map[string]string{"clid": input.Params["clid"]}, nil)
		if e != nil || len(info) != 1 || info[0]["client_unique_identifier"] != input.Params["expected_uid"] {
			return fail(409, "所选成员已离线或身份已变化，请重新选择")
		}
		delete(input.Params, "expected_uid")
	}
	rows, e := a.Query.Do(r.Context(), v, definition.Name, input.Params, definition.Flags)
	if e != nil {
		var qe *QueryError
		if errors.As(e, &qe) {
			if qe.Code == 1541 && definition.Domain == "permissions" && input.Params["name"] != "" {
				return fail(422, "组名或参数长度无效，请缩短名称后重试")
			}
			return fail(422, e.Error())
		}
		return fail(502, e.Error())
	}
	if !wide && (definition.Name == "channellist" || definition.Name == "clientlist") {
		filtered := []map[string]string{}
		for _, row := range rows {
			cid, _ := strconv.ParseInt(row["cid"], 10, 64)
			if cid > 0 && allowed(p.Grants, definition.Capability, serverID, cid) {
				filtered = append(filtered, row)
			}
		}
		rows = filtered
	}
	writeJSON(w, map[string]any{"rows": rows, "command": definition.Name})
	return nil
}

// Query/template groups can affect the instance, outside a virtual-server grant.
func (a *App) checkGroupScope(ctx context.Context, grants []Grant, server Server, params map[string]string) error {
	global := allowed(grants, "connections.manage", "", 0)
	if kind := params["type"]; kind != "" {
		if kind != "0" && kind != "1" && kind != "2" {
			return bad("组类型无效")
		}
		if kind != "1" && !global {
			return fail(403, "Query 组和模板组需要全局连接管理权限")
		}
	}
	if global {
		return nil
	}
	for _, family := range []struct {
		command, key string
		fields       []string
	}{
		{"servergrouplist", "sgid", []string{"sgid", "ssgid", "tsgid", "virtualserver_default_server_group"}},
		{"channelgrouplist", "cgid", []string{"cgid", "scgid", "tcgid", "virtualserver_default_channel_group", "virtualserver_default_channel_admin_group"}},
	} {
		ids := []string{}
		for _, field := range family.fields {
			if id := params[field]; id != "" && !(id == "0" && (field == "tsgid" || field == "tcgid")) {
				if _, e := positiveID(id); e != nil {
					return e
				}
				ids = append(ids, id)
			}
		}
		if len(ids) == 0 {
			continue
		}
		rows, e := a.Query.Do(ctx, server, family.command, nil, nil)
		if e != nil {
			return fail(502, e.Error())
		}
		for _, id := range ids {
			ordinary := slices.ContainsFunc(rows, func(row map[string]string) bool { return row[family.key] == id && row["type"] == "1" })
			if !ordinary {
				return fail(403, "只能修改当前服务器的普通组；Query 组和模板组需要全局授权")
			}
		}
	}
	return nil
}
