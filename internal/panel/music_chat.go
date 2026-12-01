package panel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	ts "github.com/honeybbq/teamspeak-go"
	"ts-aio/internal/music"
)

type radioChoiceKey struct {
	bot, uid string
	channel  int64
}
type radioChoice struct {
	stations []music.RadioStation
	expires  time.Time
}

func (a *App) rememberRadios(key radioChoiceKey, stations []music.RadioStation) {
	a.radioMu.Lock()
	defer a.radioMu.Unlock()
	if a.radioChoices == nil {
		a.radioChoices = make(map[radioChoiceKey]radioChoice)
	}
	now := time.Now()
	for k, v := range a.radioChoices {
		if !now.Before(v.expires) {
			delete(a.radioChoices, k)
		}
	}
	// ponytail: at most 256 active searches; evict the oldest if a larger crowd arrives.
	if len(a.radioChoices) >= 256 {
		var oldest radioChoiceKey
		at := now.Add(time.Hour)
		for k, v := range a.radioChoices {
			if v.expires.Before(at) {
				oldest = k
				at = v.expires
			}
		}
		delete(a.radioChoices, oldest)
	}
	a.radioChoices[key] = radioChoice{stations: slices.Clone(stations[:min(10, len(stations))]), expires: now.Add(3 * time.Minute)}
}
func (a *App) pickRadio(key radioChoiceKey, index int) (music.Track, error) {
	a.radioMu.Lock()
	defer a.radioMu.Unlock()
	choice, ok := a.radioChoices[key]
	if !ok || !time.Now().Before(choice.expires) {
		delete(a.radioChoices, key)
		return music.Track{}, errors.New("候选已过期或没有搜索记录，请先发送 !电台 电台名称")
	}
	if index < 1 || index > len(choice.stations) {
		return music.Track{}, errors.New("序号不在当前候选中，请按列表选择")
	}
	delete(a.radioChoices, key)
	return choice.stations[index-1].Track(), nil
}

type chatPolicy struct {
	music.ChatNotices
	AllowPlayNow         bool     `json:"allow_play_now"`
	AllMembersCanRequest bool     `json:"all_members_can_request"`
	RequestGroups        []string `json:"request_groups"`
	ControlGroups        []string `json:"control_groups"`
}

func (a *App) chatPolicy(ctx context.Context, id string) (chatPolicy, error) {
	p := chatPolicy{ChatNotices: music.DefaultChatNotices(), RequestGroups: []string{}, ControlGroups: []string{}}
	var raw string
	e := a.Store.DB.QueryRowContext(ctx, "SELECT policy FROM bot_chat_policies WHERE bot_id=?", id).Scan(&raw)
	if errors.Is(e, sql.ErrNoRows) {
		return p, nil
	}
	if e != nil {
		return p, e
	}
	e = json.Unmarshal([]byte(raw), &p)
	return p, e
}
func (a *App) registerMusicChat() {
	a.route("GET /api/bots/{id}/chat-permissions", "", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		b, e := a.playbackAccess(r, p, "music.manage")
		if e != nil {
			return e
		}
		policy, e := a.chatPolicy(r.Context(), b.ID)
		if e != nil {
			return e
		}
		server, e := a.Store.Server(r.Context(), b.ServerID)
		if e != nil {
			return e
		}
		groups, e := a.Query.Do(r.Context(), server, "servergrouplist", nil, nil)
		if e != nil {
			return fail(502, e.Error())
		}
		options := []map[string]string{}
		for _, group := range groups {
			if group["type"] != "1" {
				continue
			}
			options = append(options, map[string]string{"value": group["sgid"], "label": group["name"]})
			if policy.AllMembersCanRequest && !slices.Contains(policy.RequestGroups, group["sgid"]) {
				policy.RequestGroups = append(policy.RequestGroups, group["sgid"])
			}
		}
		channelGroups, e := a.Query.Do(r.Context(), server, "channelgrouplist", nil, nil)
		if e != nil {
			return fail(502, e.Error())
		}
		for _, group := range channelGroups {
			if group["type"] == "1" {
				options = append(options, map[string]string{"value": "channel:" + group["cgid"], "label": "频道组 · " + group["name"]})
			}
		}
		for i := range options {
			if !strings.HasPrefix(options[i]["value"], "channel:") {
				options[i]["label"] = "服务器组 · " + options[i]["label"]
			}
		}
		writeJSON(w, map[string]any{"policy": policy, "groups": options})
		return nil
	})
	a.route("PUT /api/bots/{id}/chat-permissions", "", func(w http.ResponseWriter, r *http.Request, p Principal) error {
		b, e := a.playbackAccess(r, p, "music.manage")
		if e != nil {
			return e
		}
		policy := chatPolicy{ChatNotices: music.DefaultChatNotices()}
		if e = decode(w, r, &policy); e != nil {
			return e
		}
		if e = policy.ChatNotices.Validate(); e != nil {
			return bad(e.Error())
		}
		if len(policy.RequestGroups) > 100 || len(policy.ControlGroups) > 100 {
			return bad("最多选择 100 个权限组")
		}
		server, e := a.Store.Server(r.Context(), b.ServerID)
		if e != nil {
			return e
		}
		rows, e := a.Query.Do(r.Context(), server, "servergrouplist", nil, nil)
		if e != nil {
			return fail(502, e.Error())
		}
		valid := map[string]bool{}
		for _, g := range rows {
			valid[g["sgid"]] = g["type"] == "1"
		}
		channelGroups, e := a.Query.Do(r.Context(), server, "channelgrouplist", nil, nil)
		if e != nil {
			return fail(502, e.Error())
		}
		for _, g := range channelGroups {
			valid["channel:"+g["cgid"]] = g["type"] == "1"
		}
		for _, groups := range [][]string{policy.RequestGroups, policy.ControlGroups} {
			for _, g := range groups {
				if !valid[g] {
					return bad("权限组已不存在，请刷新后选择")
				}
			}
		}
		data, _ := json.Marshal(policy)
		_, e = a.Store.DB.ExecContext(r.Context(), `INSERT INTO bot_chat_policies(bot_id,policy) VALUES(?,?) ON CONFLICT(bot_id) DO UPDATE SET policy=excluded.policy`, b.ID, string(data))
		if e != nil {
			return e
		}
		a.Bots.UpdateChatNotices(b.ID, policy.ChatNotices)
		writeJSON(w, map[string]bool{"ok": true})
		return nil
	})
}
func chatGroupAllowed(policy chatPolicy, groups []string, capability string) bool {
	if capability == "music.request" && policy.AllMembersCanRequest {
		return true
	}
	selected := policy.RequestGroups
	if capability == "music.control" {
		selected = policy.ControlGroups
	}
	if capability == "music.read" {
		selected = append(slices.Clone(policy.RequestGroups), policy.ControlGroups...)
		if policy.AllMembersCanRequest {
			return true
		}
	}
	for _, group := range groups {
		if slices.Contains(selected, group) {
			return true
		}
	}
	return false
}
func (a *App) chatAccess(ctx context.Context, b music.BotConfig, channel int64, msg ts.TextMessage, capability string) error {
	if b.ChannelID != channel || a.Bots.Status(b.ID).ChannelID != channel {
		return errors.New("机器人频道已改变，请在它当前所在的频道重试")
	}
	server, e := a.Store.Server(ctx, b.ServerID)
	if e != nil {
		return e
	}
	rows, e := a.Query.Do(ctx, server, "clientinfo", map[string]string{"clid": strconv.Itoa(int(msg.InvokerID))}, nil)
	if e != nil {
		return errors.New("暂时无法核对频道身份，请稍后重试")
	}
	if len(rows) != 1 || rows[0]["client_unique_identifier"] != msg.InvokerUID || rows[0]["client_type"] != "0" {
		return errors.New("身份或所在频道已改变，请重新发送指令")
	}
	sameChannel := rows[0]["cid"] == strconv.FormatInt(channel, 10)
	if msg.TargetMode != 1 && !sameChannel {
		return errors.New("所在频道已改变，请重新发送指令")
	}
	var user User
	e = a.Store.DB.QueryRowContext(ctx, `SELECT u.id,u.username,u.disabled FROM identities i JOIN users u ON u.id=i.user_id WHERE i.kind='teamspeak' AND i.issuer=? AND i.subject=?`, b.ServerID, msg.InvokerUID).Scan(&user.ID, &user.Username, &user.Disabled)
	if e == nil {
		if user.Disabled {
			return errors.New("关联面板账号已停用")
		}
		grants, e := a.Store.Grants(ctx, user.ID)
		if e != nil {
			return e
		}
		if allowed(grants, capability, b.ServerID, channel) {
			return nil
		}
	} else if !errors.Is(e, sql.ErrNoRows) {
		return e
	}
	policy, e := a.chatPolicy(ctx, b.ID)
	if e != nil {
		return e
	}
	if !sameChannel {
		policy.AllMembersCanRequest = false
	}
	groups := strings.Split(rows[0]["client_servergroups"], ",")
	if sameChannel && rows[0]["client_channel_group_id"] != "" {
		groups = append(groups, "channel:"+rows[0]["client_channel_group_id"])
	}
	if chatGroupAllowed(policy, groups, capability) {
		return nil
	}
	return errors.New("没有此频道的点歌台权限。请让管理员在「音乐机器人 → 聊天权限」授权 TS 权限组，或通过 TS 身份登录面板后授权")
}
func (a *App) musicChat(ctx context.Context, id string, channel int64, msg ts.TextMessage, cmd music.ChatCommand) string {
	outcome := "error"
	if cmd.Kind == "request" || cmd.Kind == "control" || cmd.Kind == "radio" || cmd.Kind == "withdraw" {
		defer func() {
			auditCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			action := "CHAT " + cmd.Kind
			if cmd.Kind == "control" {
				action += " " + cmd.Control.Action
			}
			if e := a.Store.Audit(auditCtx, "TS:"+msg.InvokerUID, action, id, outcome); e != nil {
				slog.Warn("chat audit write failed", "error", e)
			}
		}()
	}

	if cmd.Kind == "help" {
		return music.ChatHelp
	}
	capability := "music.read"
	if cmd.Kind == "request" || cmd.Kind == "radio" || cmd.Kind == "withdraw" {
		capability = "music.request"
	}
	if cmd.Kind == "control" {
		capability = "music.control"
	}
	b, e := a.botConfig(ctx, id)
	if e != nil {
		return "机器人配置已改变，请重试"
	}
	if e = a.chatAccess(ctx, b, channel, msg, capability); e != nil {
		return e.Error()
	}
	if cmd.Kind == "withdraw" {
		n, err := a.Bots.CancelRequests(b.ID, channel, a.chatRequester(ctx, b.ServerID, msg.InvokerUID))
		if err != nil {
			return err.Error()
		}
		outcome = "ok"
		return fmt.Sprintf("已撤回自己的 %d 项待播内容；当前播放及已开始衔接的内容保留", n)
	}
	if cmd.Kind == "control" {
		if cmd.Control.Action == "play_now" {
			policy, err := a.chatPolicy(ctx, id)
			if err != nil {
				return err.Error()
			}
			if !policy.AllowPlayNow {
				return "管理员尚未开启抢播指令"
			}
		}
		if e = a.Bots.Control(id, channel, cmd.Control); e != nil {
			return e.Error()
		}
		outcome = "ok"
		return "播放控制已执行"
	}
	if cmd.Kind == "queue" {
		p := a.Bots.Playback(id, 0)
		lines := []string{}
		if p.Current != nil {
			lines = append(lines, "当前："+chatQueueTitle(p.Current.Track.Title))
		}
		if p.Incoming != nil {
			lines = append(lines, "即将衔接："+chatQueueTitle(p.Incoming.Track.Title))
		}
		lines = append(lines, fmt.Sprintf("待播 %d 项", p.Total))
		for i, t := range p.Queue[:min(10, len(p.Queue))] {
			lines = append(lines, fmt.Sprintf("%d. %s", i+1, chatQueueTitle(t.Track.Title)))
		}
		return strings.Join(lines, "\n")
	}

	select {
	case a.musicSlots <- struct{}{}:
		defer func() { <-a.musicSlots }()
	default:
		return "音源正在处理其他请求，请稍后重试"
	}
	tracks := []music.Track{}

	if cmd.Kind == "radio" {
		key := radioChoiceKey{bot: id, uid: msg.InvokerUID, channel: channel}
		if cmd.RadioChoice > 0 {
			track, e := a.pickRadio(key, cmd.RadioChoice)
			if e != nil {
				return e.Error()
			}
			tracks = []music.Track{track}
		} else {
			// Invalidate the previous search even when this request returns no matches.
			a.radioMu.Lock()
			delete(a.radioChoices, key)
			a.radioMu.Unlock()
			rows, e := a.Catalog().Radios(ctx, cmd.Input)
			if e != nil {
				return e.Error()
			}
			if len(rows) == 0 {
				return "未找到可用电台，请缩短关键词后重试，例如：深圳、交通、中国之声"
			}
			a.rememberRadios(key, rows)
			lines := []string{fmt.Sprintf("找到 %d 个候选，显示前 %d 个：", len(rows), min(10, len(rows)))}
			for i, s := range rows[:min(10, len(rows))] {
				lines = append(lines, fmt.Sprintf("%d. %s · %s", i+1, chatQueueTitle(s.Name), chatQueueTitle(s.Country)))
			}
			lines = append(lines, "发送 !电台 选 1 确认（3分钟内有效，仅限本人和当前频道）。直播持续至切歌或停止。")
			return strings.Join(lines, "\n")
		}
	} else if cmd.Provider == "bilibili" {
		kind := "track"
		if cmd.Collection {
			kind = "playlist"
		}
		ref, e := music.Identify(cmd.Input, "bilibili", kind)
		if e != nil {
			return e.Error()
		}
		collection, e := a.Catalog().Read(ctx, ref)
		if e != nil {
			return e.Error()
		}
		tracks = collection.Tracks
	} else if strings.HasPrefix(cmd.Input, "http://") || strings.HasPrefix(cmd.Input, "https://") || strings.HasPrefix(cmd.Input, "spotify:") {
		ref, e := music.Identify(cmd.Input, "", "")
		if e != nil {
			return e.Error()
		}
		collection, e := a.Catalog().Read(ctx, ref)
		if e != nil {
			return "音源未返回完整歌曲或歌单，请稍后重试"
		}
		tracks = collection.Tracks
	} else {
		if len(cmd.Input) > 500 {
			return "搜索词过长"
		}
		found, e := a.Catalog().Search(ctx, cmd.Provider, cmd.Input, 1)
		if e != nil {
			return "搜索失败，请换一个音源或稍后重试"
		}
		if len(found) == 0 {
			return "没有找到相关歌曲，请换一个关键词"
		}
		tracks = found[:1]
	}
	// Recheck identity, TS group membership and panel grants after network lookup.
	if e = a.chatAccess(ctx, b, channel, msg, capability); e != nil {
		return e.Error()
	}
	if e = a.enqueueMusic(ctx, b, tracks, msg.InvokerName, a.chatRequester(ctx, b.ServerID, msg.InvokerUID)); e != nil {
		return e.Error()
	}
	outcome = "ok"
	if len(tracks) == 1 {
		return "已加入队列：" + chatTitle(tracks[0].Title)
	}
	return fmt.Sprintf("已加入完整列表，共 %d 项", len(tracks))
}
func chatTitle(s string) string {
	r := []rune(strings.NewReplacer("[", "(", "]", ")", "\n", " ", "\r", " ").Replace(s))
	if len(r) > 80 {
		r = append(r[:79], '…')
	}
	return string(r)
}
func (a *App) enqueueMusic(ctx context.Context, b music.BotConfig, tracks []music.Track, requester string, identity ...string) error {
	if len(tracks) == 0 {
		return bad("歌单为空，请先添加歌曲")
	}
	server, e := a.Store.Server(ctx, b.ServerID)
	if e != nil {
		return e
	}
	channel, e := a.Query.Do(ctx, server, "channelinfo", map[string]string{"cid": strconv.FormatInt(b.ChannelID, 10)}, nil)
	if e != nil {
		return fail(502, e.Error())
	}
	if len(channel) != 1 || channel[0]["channel_codec"] != "5" {
		return fail(409, "请先在频道设置中选择 Opus Music 编码，以保证立体声音质")
	}
	if e = a.Bots.Enqueue(b.ID, b.ChannelID, tracks, requester, identity...); e != nil {
		return fail(409, e.Error())
	}
	return nil
}

func chatQueueTitle(s string) string {
	r := []rune(s)
	if len(r) > 18 {
		r = append(r[:17], '…')
	}
	return chatTitle(string(r))
}

func (a *App) chatRequester(ctx context.Context, server, uid string) string {
	var id string
	if a.Store.DB.QueryRowContext(ctx, `SELECT user_id FROM identities WHERE kind='teamspeak' AND issuer=? AND subject=?`, server, uid).Scan(&id) == nil {
		return "user:" + id
	}
	return "ts:" + server + ":" + uid
}
