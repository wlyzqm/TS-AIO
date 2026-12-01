package music

import (
	"context"
	"errors"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	ts "github.com/honeybbq/teamspeak-go"
)

type ChatCommand struct {
	RadioChoice int
	Kind        string
	Input       string
	Provider    string
	Collection  bool
	Control     PlaybackCommand
}

var chatURL = regexp.MustCompile(`(?is)^\[url=(https?://[^\]]+)\].*\[/url\]$`)

func ParseChat(text string) (ChatCommand, error) {
	text = strings.TrimSpace(text)
	if len(text) > 4096 {
		return ChatCommand{}, errors.New("指令过长")
	}
	if !strings.HasPrefix(text, "!") && !strings.HasPrefix(text, "！") {
		return ChatCommand{}, nil
	}
	words := strings.Fields(strings.TrimLeft(text, "!！"))
	if len(words) == 0 {
		return ChatCommand{}, nil
	}
	name := strings.ToLower(words[0])
	arg := strings.TrimSpace(strings.Join(words[1:], " "))
	cmd := ChatCommand{Kind: "control"}
	switch name {
	case "help", "帮助":
		cmd.Kind = "help"
	case "撤回点播":
		cmd.Kind = "withdraw"
	case "queue", "队列":
		cmd.Kind = "queue"
	case "电台", "radio":
		cmd.Kind = "radio"
		cmd.Input = arg
		choice := arg
		if strings.HasPrefix(arg, "选 ") {
			choice = strings.TrimSpace(strings.TrimPrefix(arg, "选 "))
		} else if arg == "选" {
			return cmd, errors.New("用法：!电台 选 候选序号")
		}
		if n, e := strconv.Atoi(choice); e == nil {
			if n < 1 || n > 10 {
				return cmd, errors.New("电台候选序号应为 1–10")
			}
			cmd.RadioChoice = n
		} else if choice != arg {
			return cmd, errors.New("用法：!电台 选 候选序号")
		}
	case "点播", "点播合集":
		cmd.Kind = "request"
		cmd.Provider = "bilibili"
		cmd.Collection = name == "点播合集"
		if m := chatURL.FindStringSubmatch(arg); m != nil {
			arg = m[1]
		} else if strings.HasPrefix(strings.ToLower(arg), "[url]") && strings.HasSuffix(strings.ToLower(arg), "[/url]") {
			arg = arg[5 : len(arg)-6]
		}
		if arg == "" {
			return cmd, errors.New("用法：!点播 BV号或视频链接；!点播合集 公开合集链接或BV号（全部分P）")
		}
		cmd.Input = arg
	case "play", "点歌", "playlist", "歌单":
		cmd.Kind = "request"
		cmd.Provider = "auto"
		if len(words) > 2 {
			aliases := map[string]string{"kuwo": "kuwo", "酷我": "kuwo", "qq": "qq", "QQ": "qq", "kugou": "kugou", "酷狗": "kugou", "youtube": "youtube", "YouTube": "youtube", "yt": "youtube", "ytmusic": "youtube_music", "spotify": "spotify", "Spotify": "spotify", "soundcloud": "soundcloud", "SoundCloud": "soundcloud"}
			if provider := aliases[words[1]]; provider != "" {
				cmd.Provider = provider
				arg = strings.Join(words[2:], " ")
			}
		}
		if m := chatURL.FindStringSubmatch(arg); m != nil {
			arg = m[1]
		} else if strings.HasPrefix(strings.ToLower(arg), "[url]") && strings.HasSuffix(strings.ToLower(arg), "[/url]") {
			arg = arg[5 : len(arg)-6]
		}
		if arg == "" {
			return cmd, errors.New("用法：!点歌 歌名，或 !点歌 QQ 歌名，或 !歌单 歌单链接")
		}
		cmd.Input = arg
	case "抢播", "now":
		n, e := strconv.Atoi(arg)
		if e != nil || n < 1 || n > MaxQueueTracks {
			return cmd, errors.New("用法：!抢播 队列序号（用 !队列 查看）")
		}
		cmd.Control.Action = "play_now"
		cmd.Control.Position = n - 1
	case "pause", "暂停":
		cmd.Control.Action = "pause"
	case "resume", "继续":
		cmd.Control.Action = "resume"
	case "next", "skip", "切歌":
		cmd.Control.Action = "next"
	case "stop", "停止":
		cmd.Control.Action = "stop"
	case "volume", "音量":
		v, e := strconv.ParseFloat(arg, 64)
		if e != nil || v < 0 || v > 100 || math.IsNaN(v) {
			return cmd, errors.New("用法：!音量 0–100")
		}
		cmd.Control.Action = "volume"
		cmd.Control.Volume = v
	case "order", "顺序":
		modes := map[string]string{"顺序": "sequential", "sequential": "sequential", "列表循环": "repeat_all", "repeat_all": "repeat_all", "单曲循环": "repeat_one", "repeat_one": "repeat_one", "随机": "shuffle", "shuffle": "shuffle"}
		mode := modes[arg]
		if mode == "" {
			return cmd, errors.New("用法：!顺序 顺序 / 列表循环 / 单曲循环 / 随机")
		}
		cmd.Control.Action = "mode"
		cmd.Control.Mode = mode
	default:
		return ChatCommand{}, nil
	}
	return cmd, nil
}

// Each bot has one bounded request worker and one control worker, so a slow
// playlist lookup does not hold pause/skip commands behind it.
func (r *botRun) startChat(ctx context.Context, c *ts.Client, id string, handler func(context.Context, string, int64, ts.TextMessage, ChatCommand) string) func() {
	if handler == nil {
		return func() {}
	}
	chatCtx, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	requests, controls := make(chan ts.TextMessage, 4), make(chan ts.TextMessage, 4)
	for _, queue := range []chan ts.TextMessage{requests, controls} {
		workers.Add(1)
		go func(queue <-chan ts.TextMessage) {
			defer workers.Done()
			for {
				select {
				case <-chatCtx.Done():
					return
				case msg := <-queue:
					if chatCtx.Err() != nil {
						return
					}
					r.mu.Lock()
					channel, state := r.status.ChannelID, r.status.State
					r.mu.Unlock()
					if state != "connected" || !chatTarget(msg, c.ClientID(), channel) {
						continue
					}
					cmd, e := ParseChat(msg.Message)
					reply := ""
					if e != nil {
						reply = e.Error()
					} else {
						taskCtx, stop := context.WithTimeout(chatCtx, 90*time.Second)
						reply = handler(taskCtx, id, channel, msg, cmd)
						stop()
					}
					if reply != "" && chatCtx.Err() == nil {
						err := c.SendTextMessage(1, uint64(msg.InvokerID), limitChatReply(reply))
						r.mu.Lock()
						r.status.ChatError = ""
						if err != nil {
							r.status.ChatError = limitChatReply("聊天回复未送达：" + err.Error())
						}
						r.mu.Unlock()
					}
				}
			}
		}(queue)
	}
	var rateMu sync.Mutex
	seen := map[uint16]time.Time{}
	c.OnTextMessage(func(msg ts.TextMessage) {
		r.mu.Lock()
		channel := r.status.ChannelID
		r.mu.Unlock()
		if !chatTarget(msg, c.ClientID(), channel) || msg.InvokerID == c.ClientID() || msg.InvokerUID == "" || chatCtx.Err() != nil {
			return
		}
		cmd, e := ParseChat(msg.Message)
		if cmd.Kind == "" && e == nil {
			return
		}
		now := time.Now()
		rateMu.Lock()
		if now.Sub(seen[msg.InvokerID]) < 400*time.Millisecond {
			rateMu.Unlock()
			return
		}
		for client, last := range seen {
			if now.Sub(last) > time.Minute {
				delete(seen, client)
			}
		}
		if _, known := seen[msg.InvokerID]; !known && len(seen) >= 256 {
			rateMu.Unlock()
			return
		}
		seen[msg.InvokerID] = now
		rateMu.Unlock()
		queue := controls
		if cmd.Kind == "request" || cmd.Kind == "radio" {
			queue = requests
		}
		select {
		case queue <- msg:
		default:
		}
	})
	stopNotices := r.startNotices(chatCtx, c)
	return func() { cancel(); workers.Wait(); stopNotices() }
}

func chatTarget(msg ts.TextMessage, self uint16, channel int64) bool {
	if msg.TargetMode == 1 {
		return msg.TargetID == 0 || msg.TargetID == uint64(self)
	}
	return msg.TargetMode == 2 && (msg.TargetID == 0 || msg.TargetID == uint64(channel))
}

func limitChatReply(text string) string {
	if len(text) <= 900 {
		return text
	}
	var out strings.Builder
	for _, r := range text {
		if out.Len()+len(string(r)) > 897 {
			break
		}
		out.WriteRune(r)
	}
	return out.String() + "…"
}
