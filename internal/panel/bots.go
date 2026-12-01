package panel

import (
	"context"
	"crypto/rand"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/honeybbq/teamspeak-go/crypto"
	"ts-aio/internal/music"
)

func (a *App) botConfig(ctx context.Context, id string) (music.BotConfig, error) {
	var b music.BotConfig
	var identity, sp, cp string
	e := a.Store.DB.QueryRowContext(ctx, `SELECT b.id,b.server_id,b.name,b.channel_id,b.auto_start,b.identity,b.server_password,b.channel_password,s.voice_address FROM bots b JOIN servers s ON s.id=b.server_id WHERE b.id=?`, id).Scan(&b.ID, &b.ServerID, &b.Name, &b.ChannelID, &b.AutoStart, &identity, &sp, &cp, &b.VoiceAddress)
	if e != nil {
		return b, e
	}
	b.Identity, e = a.Store.Decrypt(identity)
	if e != nil {
		return b, e
	}
	b.ServerPassword, e = a.Store.Decrypt(sp)
	if e != nil {
		return b, e
	}
	b.ChannelPassword, e = a.Store.Decrypt(cp)
	if e == nil {
		var policy chatPolicy
		policy, e = a.chatPolicy(ctx, id)
		b.ChatNotices = policy.ChatNotices
	}
	if e == nil {
		b.PlaybackSettings, e = a.playbackSettings(ctx, id)
	}
	return b, e
}
func (a *App) registerBots() {
	// Serialize configuration/lifecycle mutations, not audio or status reads.
	var changes sync.Mutex
	a.route("GET /api/bots", "", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		rows, e := a.list(r.Context(), `SELECT b.id,b.server_id,b.name,b.channel_id,b.auto_start,length(b.server_password)>0 AS has_server_password,length(b.channel_password)>0 AS has_channel_password,s.name AS server_name FROM bots b JOIN servers s ON s.id=b.server_id ORDER BY b.name`)
		if e != nil {
			return e
		}
		out := []map[string]any{}
		for _, row := range rows {
			cid, _ := row["channel_id"].(int64)
			sid, _ := row["server_id"].(string)
			if !allowed(p.Grants, "music.read", sid, cid) && !allowed(p.Grants, "music.manage", sid, cid) {
				continue
			}
			row["status"] = a.Bots.Status(row["id"].(string))
			row["can_manage"] = allowed(p.Grants, "music.manage", sid, cid)
			row["can_repair_metadata"] = allowed(p.Grants, "music.manage", sid, cid) && allowed(p.Grants, "permissions.manage", sid, 0)
			out = append(out, row)
		}
		writeJSON(w, out)
		return nil
	})
	save := func(w http.ResponseWriter, r *http.Request, p Principal) error {
		changes.Lock()
		defer changes.Unlock()
		var in struct {
			ServerID        string `json:"server_id"`
			Name            string `json:"name"`
			ChannelID       int64  `json:"channel_id"`
			AutoStart       bool   `json:"auto_start"`
			ServerPassword  string `json:"server_password"`
			ChannelPassword string `json:"channel_password"`
			ClearPasswords  bool   `json:"clear_passwords"`
		}
		if e := decode(w, r, &in); e != nil {
			return e
		}
		if !allowed(p.Grants, "music.manage", in.ServerID, in.ChannelID) {
			return fail(403, "没有该频道的机器人管理权限")
		}
		if in.ChannelID <= 0 || strings.TrimSpace(in.Name) == "" || len([]rune(in.Name)) > 30 || strings.ContainsAny(in.Name, "\r\n") {
			return bad("请选择频道，并输入不超过 30 个字符的机器人名称")
		}
		if len(in.ServerPassword) > 256 || len(in.ChannelPassword) > 256 {
			return bad("密码过长")
		}
		server, e := a.Store.Server(r.Context(), in.ServerID)
		if e != nil {
			return e
		}
		channels, e := a.Query.Do(r.Context(), server, "channelinfo", map[string]string{"cid": strconv.FormatInt(in.ChannelID, 10)}, nil)
		if e != nil {
			return fail(502, e.Error())
		}
		if len(channels) != 1 {
			return bad("频道不存在")
		}
		id := r.PathValue("id")
		if id != "" {
			old, e := a.botConfig(r.Context(), id)
			if e != nil {
				return e
			}
			if !allowed(p.Grants, "music.manage", old.ServerID, old.ChannelID) {
				return fail(403, "没有原频道的机器人管理权限")
			}
			if state := a.Bots.Status(id).State; state != "stopped" && state != "failed" {
				return fail(409, "请先停止机器人，再修改连接设置")
			}
			_, e = a.Store.DB.ExecContext(r.Context(), `UPDATE bots SET server_id=?,name=?,channel_id=?,auto_start=?,server_password=CASE WHEN ? THEN ? ELSE server_password END,channel_password=CASE WHEN ? THEN ? ELSE channel_password END WHERE id=?`, in.ServerID, strings.TrimSpace(in.Name), in.ChannelID, in.AutoStart, in.ClearPasswords || in.ServerPassword != "", a.Store.Encrypt(in.ServerPassword), in.ClearPasswords || in.ChannelPassword != "", a.Store.Encrypt(in.ChannelPassword), id)
			if e != nil {
				return dbError(e)
			}
		} else {
			var n int
			if e = a.Store.DB.QueryRowContext(r.Context(), "SELECT count(*) FROM bots").Scan(&n); e != nil {
				return e
			}
			if n >= 64 {
				return fail(409, "最多保存 64 个机器人配置")
			}
			identity, e := crypto.GenerateIdentity(8)
			if e != nil {
				return e
			}
			id = rand.Text()
			_, e = a.Store.DB.ExecContext(r.Context(), "INSERT INTO bots VALUES(?,?,?,?,?,?,?,?)", id, in.ServerID, strings.TrimSpace(in.Name), in.ChannelID, in.AutoStart, a.Store.Encrypt(identity.String()), a.Store.Encrypt(in.ServerPassword), a.Store.Encrypt(in.ChannelPassword))
			if e != nil {
				return dbError(e)
			}
		}
		writeJSON(w, map[string]string{"id": id})
		return nil
	}
	a.route("POST /api/bots", "", save)
	a.route("PUT /api/bots/{id}", "", save)
	a.route("PATCH /api/bots/{id}/name", "", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		changes.Lock()
		defer changes.Unlock()
		var in struct {
			Name string `json:"name"`
		}
		if err := decode(w, r, &in); err != nil {
			return err
		}
		in.Name = strings.TrimSpace(in.Name)
		if in.Name == "" || len([]rune(in.Name)) > 30 || strings.ContainsAny(in.Name, "\r\n\x00") {
			return bad("昵称应为 1–30 个字符，不能包含换行")
		}
		b, err := a.botConfig(r.Context(), r.PathValue("id"))
		if err != nil {
			return err
		}
		actual := a.Bots.Status(b.ID).ChannelID
		if !allowed(p.Grants, "music.manage", b.ServerID, b.ChannelID) || (actual > 0 && !allowed(p.Grants, "music.manage", b.ServerID, actual)) {
			return fail(403, "没有该机器人的管理权限")
		}
		if state := a.Bots.Status(b.ID).State; state != "stopped" && state != "failed" {
			if err = a.Bots.Rename(b.ID, in.Name); err != nil {
				return fail(409, err.Error())
			}
		}
		if _, err = a.Store.DB.ExecContext(r.Context(), `UPDATE bots SET name=? WHERE id=?`, in.Name, b.ID); err != nil {
			return err
		}
		writeJSON(w, map[string]bool{"ok": true})
		return nil
	})
	for _, operation := range []string{"start", "stop", "reconnect"} {
		a.route("POST /api/bots/{id}/"+operation, "", func(w http.ResponseWriter, r *http.Request, p Principal) error {
			changes.Lock()
			defer changes.Unlock()
			b, e := a.botConfig(r.Context(), r.PathValue("id"))
			if e != nil {
				return e
			}
			actual := a.Bots.Status(b.ID).ChannelID
			if !allowed(p.Grants, "music.manage", b.ServerID, b.ChannelID) || (actual > 0 && !allowed(p.Grants, "music.manage", b.ServerID, actual)) {
				return fail(403, "没有该机器人的管理权限")
			}
			if operation != "start" {
				a.Bots.Stop(b.ID)
			}
			if operation != "stop" {
				if e = a.Bots.Start(b); e != nil {
					return fail(409, e.Error())
				}
			}
			writeJSON(w, a.Bots.Status(b.ID))
			return nil
		})
	}
	a.route("POST /api/bots/{id}/enable-description", "", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		changes.Lock()
		defer changes.Unlock()
		b, e := a.botConfig(r.Context(), r.PathValue("id"))
		if e != nil {
			return e
		}
		// A client permission applies across the server, so channel-only grants are insufficient.
		if !allowed(p.Grants, "music.manage", b.ServerID, b.ChannelID) || !allowed(p.Grants, "permissions.manage", b.ServerID, 0) {
			return fail(403, "需要机器人管理权限及该服务器的权限管理权限")
		}
		identity, e := crypto.IdentityFromString(b.Identity)
		if e != nil {
			return e
		}
		server, e := a.Store.Server(r.Context(), b.ServerID)
		if e != nil {
			return e
		}
		rows, e := a.Query.Do(r.Context(), server, "clientgetdbidfromuid", map[string]string{"cluid": crypto.GetUidFromPublicKey(identity.PublicKeyBase64())}, nil)
		if e != nil {
			return fail(502, e.Error())
		}
		if len(rows) != 1 {
			return fail(409, "请先让机器人连接一次服务器")
		}
		dbid, e := strconv.ParseInt(rows[0]["cldbid"], 10, 64)
		if e != nil || dbid <= 0 {
			return fail(502, "未获取到机器人身份")
		}
		_, e = a.Query.Do(r.Context(), server, "clientaddperm", map[string]string{"cldbid": strconv.FormatInt(dbid, 10), "permsid": "b_client_modify_own_description", "permvalue": "1", "permskip": "0"}, nil)
		if e != nil {
			return fail(502, e.Error())
		}
		rows, e = a.Query.Do(r.Context(), server, "clientpermlist", map[string]string{"cldbid": strconv.FormatInt(dbid, 10)}, []string{"-permsid"})
		if e != nil {
			return fail(502, "已发送授权，但权限回读失败，请刷新后检查")
		}
		for _, row := range rows {
			if row["permsid"] == "b_client_modify_own_description" && row["permvalue"] == "1" {
				writeJSON(w, map[string]bool{"ok": true})
				return nil
			}
		}
		return fail(502, "未确认歌名同步权限已生效")
	})
	a.route("POST /api/bots/{id}/move", "", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		changes.Lock()
		defer changes.Unlock()
		b, e := a.botConfig(r.Context(), r.PathValue("id"))
		if e != nil {
			return e
		}
		var in struct {
			ChannelID int64  `json:"channel_id"`
			Password  string `json:"password"`
		}
		if e = decode(w, r, &in); e != nil {
			return e
		}
		actual := a.Bots.Status(b.ID).ChannelID
		if !allowed(p.Grants, "music.manage", b.ServerID, b.ChannelID) || !allowed(p.Grants, "music.manage", b.ServerID, in.ChannelID) || (actual > 0 && !allowed(p.Grants, "music.manage", b.ServerID, actual)) {
			return fail(403, "需要原频道和目标频道的机器人管理权限")
		}
		if in.ChannelID <= 0 || len(in.Password) > 256 {
			return bad("目标频道或密码无效")
		}
		if e = a.Bots.Move(b.ID, in.ChannelID, in.Password); e != nil {
			return fail(502, e.Error())
		}
		_, e = a.Store.DB.ExecContext(r.Context(), "UPDATE bots SET channel_id=?,channel_password=? WHERE id=?", in.ChannelID, a.Store.Encrypt(in.Password), b.ID)
		if e != nil {
			a.Bots.Stop(b.ID)
			return fail(500, "机器人已停止：新的目标频道未能保存，请刷新后重试")
		}
		writeJSON(w, a.Bots.Status(b.ID))
		return nil
	})
	a.route("DELETE /api/bots/{id}", "", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		changes.Lock()
		defer changes.Unlock()
		b, e := a.botConfig(r.Context(), r.PathValue("id"))
		if e != nil {
			return e
		}
		actual := a.Bots.Status(b.ID).ChannelID
		if !allowed(p.Grants, "music.manage", b.ServerID, b.ChannelID) || (actual > 0 && !allowed(p.Grants, "music.manage", b.ServerID, actual)) {
			return fail(403, "没有该机器人的管理权限")
		}
		a.Bots.Forget(b.ID)
		_, e = a.Store.DB.ExecContext(r.Context(), "DELETE FROM bots WHERE id=?", b.ID)
		if e != nil {
			return e
		}
		writeJSON(w, map[string]bool{"ok": true})
		return nil
	})
	a.route("GET /api/servers/{id}/options/channels", "", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		sid := r.PathValue("id")
		caps := []string{"channels.read", "channels.manage", "clients.read", "clients.manage", "files.read", "files.manage", "music.read", "music.manage", "permissions.read", "permissions.manage", "access.manage", "accounts.manage"}
		visible := func(cid int64) bool {
			for _, cap := range caps {
				if allowed(p.Grants, cap, sid, cid) {
					return true
				}
			}
			return false
		}
		has := false
		for _, g := range p.Grants {
			if g.ServerID != "" && g.ServerID != sid {
				continue
			}
			for _, cap := range g.Capabilities {
				if cap == "*" || slices.Contains(caps, cap) {
					has = true
				}
			}
		}
		if !has {
			return fail(403, "没有此服务器的频道查看权限")
		}
		server, e := a.Store.Server(r.Context(), sid)
		if e != nil {
			return e
		}
		rows, e := a.Query.Do(r.Context(), server, "channellist", nil, []string{"-voice"})
		if e != nil {
			return fail(502, e.Error())
		}
		out := []map[string]any{}
		for _, row := range rows {
			cid, _ := strconv.ParseInt(row["cid"], 10, 64)
			if visible(cid) {
				out = append(out, map[string]any{"value": row["cid"], "label": row["channel_name"], "parent": row["pid"], "codec": row["channel_codec"]})
			}
		}
		writeJSON(w, out)
		return nil
	})
	a.route("GET /api/servers/{id}/options/{kind}", "", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		sid, kind := r.PathValue("id"), r.PathValue("kind")
		command, key, label := "", "", ""
		caps := []string{}
		switch kind {
		case "ban-targets":
			command, key, label = "clientlist", "clid", "client_nickname"
			caps = []string{"access.manage"}
		case "complaint-targets":
			command, key, label = "clientlist", "client_database_id", "client_nickname"
			caps = []string{"access.manage"}
		case "clients":
			command, key, label = "clientlist", "clid", "client_nickname"
			caps = []string{"clients.read", "clients.manage", "messages.send"}
		case "uids":
			command, key, label = "clientlist", "client_unique_identifier", "client_nickname"
			caps = []string{"clients.read", "clients.manage", "messages.send", "permissions.manage"}
		case "identities":
			command, key, label = "clientdblist", "cldbid", "client_nickname"
			caps = []string{"clients.read", "permissions.read", "permissions.manage"}
		case "servergroups":
			command, key, label = "servergrouplist", "sgid", "name"
			caps = []string{"permissions.read", "permissions.manage", "access.manage", "servers.manage"}
		case "channelgroups":
			command, key, label = "channelgrouplist", "cgid", "name"
			caps = []string{"permissions.read", "permissions.manage", "access.manage", "servers.manage"}
		case "permissions":
			command, key, label = "permissionlist", "permid", "permission_description"
			caps = []string{"permissions.read", "permissions.manage"}
		default:
			return fail(404, "未知选择项")
		}
		wide := false
		for _, cap := range caps {
			if allowed(p.Grants, cap, sid, 0) {
				wide = true
			}
		}
		// Permission definitions and channel-group names are needed to edit a
		// granted channel; they do not expose server-wide membership or grants.
		definitions := kind == "permissions" || kind == "channelgroups"
		channelIdentity := int64(0)
		if !wide && kind == "identities" {
			channelIdentity, _ = positiveID(r.URL.Query().Get("cid"))
			if channelIdentity == 0 || !(allowed(p.Grants, "permissions.read", sid, channelIdentity) || allowed(p.Grants, "permissions.manage", sid, channelIdentity)) {
				return fail(403, "请选择已授权频道中的用户")
			}
			command, key = "clientlist", "client_database_id"
		}
		if !wide && kind != "clients" && !definitions && channelIdentity == 0 {
			return fail(403, "该操作需要服务器范围权限")
		}
		if !wide {
			has := false
			for _, g := range p.Grants {
				if g.ServerID != "" && g.ServerID != sid {
					continue
				}
				for _, cap := range g.Capabilities {
					if slices.Contains(caps, cap) {
						has = true
					}
				}
			}
			if !has {
				return fail(403, "没有用户查看权限")
			}
		}
		server, e := a.Store.Server(r.Context(), sid)
		if e != nil {
			return e
		}
		params := map[string]string{}
		if kind == "identities" && channelIdentity == 0 {
			params["duration"] = "200"
			if raw := r.URL.Query().Get("start"); raw != "" {
				start, e := strconv.ParseInt(raw, 10, 32)
				if e != nil || start < 0 {
					return bad("身份列表位置无效")
				}
				params["start"] = raw
			}
		}
		var flags []string
		if kind == "ban-targets" {
			flags = []string{"-uid"}
		}
		rows, e := a.Query.Do(r.Context(), server, command, params, flags)
		if e != nil {
			return fail(502, e.Error())
		}
		out := []map[string]string{}
		for _, row := range rows {
			if (kind == "complaint-targets" || kind == "ban-targets" || kind == "uids") && row["client_type"] == "1" {
				continue
			}
			if (kind == "servergroups" || kind == "channelgroups") && row["type"] != "1" && !allowed(p.Grants, "connections.manage", "", 0) {
				continue
			}
			if channelIdentity != 0 && (row["cid"] != strconv.FormatInt(channelIdentity, 10) || row["client_type"] == "1") {
				continue
			}
			if kind == "clients" {
				if row["client_type"] == "1" {
					continue
				}
				if !wide {
					cid, _ := strconv.ParseInt(row["cid"], 10, 64)
					visible := false
					for _, cap := range caps {
						if allowed(p.Grants, cap, sid, cid) {
							visible = true
						}
					}
					if !visible {
						continue
					}
				}
			}
			option := map[string]string{"value": row[key], "label": row[label]}
			if kind == "ban-targets" {
				option["uid"] = row["client_unique_identifier"]
			}
			if kind == "servergroups" || kind == "channelgroups" {
				option["type"] = row["type"]
				if row["type"] == "0" {
					option["label"] += " · 模板"
				}
				if row["type"] == "2" {
					option["label"] += " · Query"
				}
			}
			if kind == "clients" {
				option["channel_id"] = row["cid"]
			}
			if kind == "permissions" {
				option["value"] = row["permission_name"]
				option["description"] = row["permission_description"]
				if option["value"] == "" {
					option["value"] = row["permname"]
					option["description"] = row["permdesc"]
				}
				option["label"] = option["description"]
				option["id"] = row["permid"]
				option["editable"] = strconv.FormatBool(allowed(p.Grants, "permissions.manage", sid, 0) || channelPermissionNames[option["value"]])
			}
			out = append(out, option)
		}
		if kind == "servergroups" || kind == "channelgroups" {
			slices.SortStableFunc(out, func(a, b map[string]string) int {
				if (a["type"] == "1") == (b["type"] == "1") {
					return 0
				}
				if a["type"] == "1" {
					return -1
				}
				return 1
			})
		}
		writeJSON(w, out)
		return nil
	})
}
func (a *App) startSavedBots() {
	rows, e := a.Store.DB.Query("SELECT id FROM bots WHERE auto_start=1 ORDER BY id LIMIT 8")
	if e != nil {
		return
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	for _, id := range ids {
		b, e := a.botConfig(context.Background(), id)
		if e == nil {
			_ = a.Bots.Start(b)
		}
	}
}
