package music

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	ts "github.com/honeybbq/teamspeak-go"
)

const ChatHelp = "点歌台 · 使用帮助（指令前缀支持 ! 和 ！）\n" +
	"!点歌 歌名（按设置的音源顺序搜索）\n" +
	"!点歌 酷我/QQ/酷狗/YouTube 歌名\n" +
	"!歌单 歌单链接，或 !点歌 歌曲链接\n" +
	"!点播 BV号/视频链接；!点播合集 公开合集链接/BV号\n" +
	"!电台 名称（模糊搜索）/ !电台 选 序号\n" +
	"!暂停 / !继续 / !切歌 / !停止\n" +
	"!音量 0–100 / !撤回点播（自己的待播内容）\n" +
	"!顺序 顺序/列表循环/单曲循环/随机\n" +
	"!队列（总数及下十首） / !抢播 序号（需开启及控制权限） / !帮助\n" +
	"在本频道发指令，或私信机器人；操作按管理员授权执行。"

type ChatNotices struct {
	HelpIntervalMinutes int    `json:"help_interval_minutes"`
	WelcomeMode         string `json:"welcome_mode"`
}

func DefaultChatNotices() ChatNotices {
	return ChatNotices{HelpIntervalMinutes: 30, WelcomeMode: "private"}
}

func (n ChatNotices) Validate() error {
	if n.HelpIntervalMinutes < 0 || n.HelpIntervalMinutes > 1440 {
		return errors.New("帮助间隔须为 0–1440 分钟，0 表示关闭")
	}
	if n.WelcomeMode != "off" && n.WelcomeMode != "private" && n.WelcomeMode != "channel" {
		return errors.New("请选择关闭、私信或频道新人引导")
	}
	return nil
}

func (m *Bots) UpdateChatNotices(id string, settings ChatNotices) {
	m.mu.Lock()
	r := m.runs[id]
	m.mu.Unlock()
	if r == nil {
		return
	}
	r.mu.Lock()
	r.config.ChatNotices = settings
	r.mu.Unlock()
	select {
	case r.noticeWake <- struct{}{}:
	default:
	}
}

// One worker and timer per connected bot. Events never block audio or spawn
// per-member timers; stopping/reconnecting discards the entire bounded queue.
func (r *botRun) startNotices(ctx context.Context, c *ts.Client) func() {
	joined := make(chan uint16, 32)
	enter := func(id uint16, channel uint64) {
		r.mu.Lock()
		active := r.status.State == "connected" && r.status.ChannelID == int64(channel)
		r.mu.Unlock()
		if !active || id == c.ClientID() || ctx.Err() != nil {
			return
		}
		select {
		case joined <- id:
		default:
		}
	}
	c.OnClientEnter(func(info ts.ClientInfo) {
		if info.Type == 0 {
			enter(info.ID, info.ChannelID)
		}
	})
	c.OnClientMoved(func(event ts.ClientMovedEvent) { enter(event.ID, event.TargetChannelID) })
	done := make(chan struct{})
	go func() {
		defer close(done)
		timer := time.NewTimer(time.Hour)
		defer timer.Stop()
		var tick <-chan time.Time
		var settings ChatNotices
		reset := func() {
			r.mu.Lock()
			settings = r.config.ChatNotices
			r.mu.Unlock()
			timer.Stop()
			tick = nil
			if settings.HelpIntervalMinutes > 0 {
				timer.Reset(time.Duration(settings.HelpIntervalMinutes) * time.Minute)
				tick = timer.C
			}
		}
		reset()
		seen := map[uint16]time.Time{}
		for {
			var id uint16
			select {
			case <-ctx.Done():
				return
			case <-r.noticeWake:
				reset()
				continue
			case <-tick:
				reset()
			case id = <-joined:
			}
			r.mu.Lock()
			channel, state, current := r.status.ChannelID, r.status.State, r.config.ChatNotices
			r.mu.Unlock()
			if ctx.Err() != nil || state != "connected" || (id == 0 && current.HelpIntervalMinutes == 0) {
				continue
			}
			mode, target, message := 2, uint64(channel), ChatHelp
			if id != 0 {
				if current.WelcomeMode == "off" || current.WelcomeMode == "" {
					continue
				}
				now := time.Now()
				for client, at := range seen {
					if now.Sub(at) >= time.Minute {
						delete(seen, client)
					}
				}
				if _, exists := seen[id]; exists || len(seen) >= 256 {
					continue
				}
				info, err := c.GetClientInfo(id)
				if err != nil || info["client_type"] != "0" || info["cid"] != strconv.FormatInt(channel, 10) {
					continue
				}
				if current.WelcomeMode == "private" {
					mode, target = 1, uint64(id)
				}
				name := []rune(strings.NewReplacer("[", "(", "]", ")", "\n", " ", "\r", " ").Replace(info["client_nickname"]))
				message = "欢迎 " + string(name[:min(len(name), 40)]) + "，这里可以点歌。\n" + ChatHelp
				seen[id] = now
			}
			r.mu.Lock()
			valid := r.status.State == "connected" && r.status.ChannelID == channel && r.config.ChatNotices == current
			r.mu.Unlock()
			if !valid || ctx.Err() != nil {
				continue
			}
			err := c.SendTextMessage(mode, target, limitChatReply(message))
			r.mu.Lock()
			r.status.ChatError = ""
			if err != nil {
				r.status.ChatError = limitChatReply("帮助通知未送达：" + err.Error())
			}
			r.mu.Unlock()
		}
	}()
	return func() { <-done }
}
