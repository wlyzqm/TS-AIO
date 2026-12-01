package music

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strconv"
	"sync"
	"time"

	ts "github.com/honeybbq/teamspeak-go"
	"github.com/honeybbq/teamspeak-go/crypto"
	"ts-aio/internal/audio"
)

type BotConfig struct {
	PlaybackSettings PlaybackSettings `json:"-"`
	ChatNotices      ChatNotices      `json:"-"`
	ID               string           `json:"id"`
	ServerID         string           `json:"server_id"`
	Name             string           `json:"name"`
	ChannelID        int64            `json:"channel_id"`
	AutoStart        bool             `json:"auto_start"`
	VoiceAddress     string           `json:"-"`
	Identity         string           `json:"-"`
	ServerPassword   string           `json:"-"`
	ChannelPassword  string           `json:"-"`
}
type BotStatus struct {
	StartupError  string    `json:"startup_error,omitempty"`
	RetryAt       time.Time `json:"retry_at,omitzero"`
	MetadataError string    `json:"metadata_error,omitempty"`
	ChatError     string    `json:"chat_error,omitempty"`
	State         string    `json:"state"`
	Error         string    `json:"error,omitempty"`
	ClientID      uint16    `json:"client_id,omitempty"`
	ChannelID     int64     `json:"channel_id,omitempty"`
	UID           string    `json:"uid,omitempty"`
	ConnectedAt   time.Time `json:"connected_at,omitempty"`
}
type botRun struct {
	startup        func(context.Context, BotConfig) error
	startupPending bool
	nicknameMu     sync.Mutex
	metadataWake   chan struct{}
	history        []QueueTrack
	skipHistory    bool
	nextTrackID    string
	noticeWake     chan struct{}
	prefetch       []*prefetchJob
	prefetchWake   chan struct{}
	monitors       map[chan []byte]struct{}
	config         BotConfig
	recovering     bool
	playback       Playback
	control        *audio.Control
	wake           chan struct{}
	trackCancel    context.CancelFunc
	seekCancel     context.CancelFunc
	seekPosition   int64
	epoch          uint64
	queueEpoch     uint64
	served         map[string]uint64
	turn           uint64
	radioDeadline  time.Time
	mu             sync.Mutex
	status         BotStatus
	cancel         context.CancelFunc
	done           chan struct{}
	client         *ts.Client
}
type Bots struct {
	Startup func(context.Context, BotConfig) error
	Chat    func(context.Context, string, int64, ts.TextMessage, ChatCommand) string
	Media   *Media
	mu      sync.Mutex
	runs    map[string]*botRun
	closed  bool
}

// Rename keeps the connection, queue and independent identity intact.
func (m *Bots) Rename(id, name string) error {
	r, err := m.run(id)
	if err != nil {
		return err
	}
	r.mu.Lock()
	state, client := r.status.State, r.client
	nickname, _, _ := playbackMetadata(name, r.playback, r.config.PlaybackSettings)
	if state == "connecting" || state == "reconnecting" {
		r.mu.Unlock()
		return errors.New("请等待机器人连接完成后修改昵称")
	}
	r.mu.Unlock()
	if state == "connected" && client != nil {
		if err = r.setNickname(client, nickname); err != nil {
			return err
		}
	}
	r.mu.Lock()
	r.config.Name = name
	r.wakeMetadataLocked()
	r.mu.Unlock()
	return nil
}

func (m *Bots) Status(id string) BotStatus {
	m.mu.Lock()
	r := m.runs[id]
	m.mu.Unlock()
	if r == nil {
		return BotStatus{State: "stopped"}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status
}
func (m *Bots) Start(cfg BotConfig) error {
	identity, e := crypto.IdentityFromString(cfg.Identity)
	if e != nil {
		return errors.New("机器人身份无法读取，请恢复原始数据密钥")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errors.New("机器人管理器正在关闭")
	}
	if m.runs == nil {
		m.runs = map[string]*botRun{}
	}
	active := 0
	for id, r := range m.runs {
		select {
		case <-r.done:
		default:
			if id == cfg.ID {
				return nil
			}
			active++
		}
	}
	// ponytail: eight simultaneous native clients bound this small-host runtime;
	// expose a deployment limit when larger installations are validated.
	if active >= 8 {
		return errors.New("当前版本最多同时运行 8 个音乐机器人")
	}
	ctx, cancel := context.WithCancel(context.Background())
	control, _ := audio.NewControl(50)
	run := &botRun{startup: m.Startup, startupPending: true, config: cfg, noticeWake: make(chan struct{}, 1), playback: Playback{State: "idle", Mode: "sequential"}, control: control, wake: make(chan struct{}, 1), status: BotStatus{State: "connecting"}, cancel: cancel, done: make(chan struct{})}
	m.runs[cfg.ID] = run
	go run.supervise(ctx, identity, m.Media, m.Chat)
	return nil
}
func (r *botRun) connect(ctx context.Context, cfg BotConfig, identity *crypto.Identity, media *Media, chat func(context.Context, string, int64, ts.TextMessage, ChatCommand) string) error {
	name, _, _ := playbackMetadata(cfg.Name, Playback{}, cfg.PlaybackSettings)
	c := ts.NewClient(identity, cfg.VoiceAddress, name, ts.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))), ts.WithServerPassword(cfg.ServerPassword))
	r.mu.Lock()
	r.client = c
	r.mu.Unlock()
	defer func() {
		_ = c.Disconnect()
		r.mu.Lock()
		r.client = nil
		r.closeMonitorsLocked()
		if !r.recovering {
			r.stopPlaybackLocked()
		}
		r.playback.Current = nil
		r.playback.ActualSource = nil
		r.playback.State = "idle"
		if ctx.Err() != nil {
			r.status = BotStatus{State: "stopped"}
		}
		r.mu.Unlock()
	}()
	stopChat := r.startChat(ctx, c, cfg.ID, chat)
	defer stopChat()
	lost := make(chan error, 1)
	c.OnDisconnected(func(e error) {
		select {
		case lost <- e:
		default:
		}
	})
	c.OnClientMoved(func(e ts.ClientMovedEvent) {
		if e.ID == c.ClientID() {
			r.mu.Lock()
			if r.status.State == "connected" && r.status.ChannelID != 0 && r.status.ChannelID != int64(e.TargetChannelID) {
				r.closeMonitorsLocked()
				r.stopPlaybackLocked()
			}
			if r.status.State == "connected" && r.config.ChannelID != int64(e.TargetChannelID) {
				r.config.ChannelID = int64(e.TargetChannelID)
				r.config.ChannelPassword = ""
			}
			r.status.ChannelID = int64(e.TargetChannelID)
			r.mu.Unlock()
		}
	})

	if e := c.Connect(); e != nil {
		return e
	}
	connected, cancel := context.WithTimeout(ctx, 20*time.Second)
	ready := make(chan error, 1)
	go func() { ready <- c.WaitConnected(connected) }()
	var e error
	select {
	case e = <-ready:
	case e = <-lost:
		if e == nil {
			e = io.EOF
		}
	case <-connected.Done():
		e = connected.Err()
	}
	cancel()
	if e != nil {
		return fmt.Errorf("连接 TeamSpeak 失败：%w", e)
	}
	info, e := c.GetClientInfo(c.ClientID())
	if e != nil {
		return e
	}
	if info["cid"] != strconv.FormatInt(cfg.ChannelID, 10) {
		if e = c.ClientMove(c.ClientID(), uint64(cfg.ChannelID), cfg.ChannelPassword); e != nil {
			return fmt.Errorf("进入频道失败：%w", e)
		}
	}
	info, e = c.GetClientInfo(c.ClientID())
	if e != nil {
		return e
	}
	if info["cid"] != strconv.FormatInt(cfg.ChannelID, 10) {
		return errors.New("机器人未进入所选频道，请检查频道权限或密码")
	}
	r.mu.Lock()
	r.recovering = false
	r.status = BotStatus{State: "connected", ClientID: c.ClientID(), ChannelID: cfg.ChannelID, UID: info["client_unique_identifier"], ConnectedAt: time.Now().UTC()}
	r.mu.Unlock()
	r.startupPlayback(ctx)
	if media != nil {
		playCtx, stopPlay := context.WithCancel(ctx)
		played := make(chan struct{})
		go func() {
			defer close(played)
			r.playLoop(playCtx, media, func(packet []byte) error { return c.SendVoiceEncrypted(packet, audio.MusicCodec) })
		}()
		metadataDone := make(chan struct{})
		go func() { defer close(metadataDone); r.metadataLoop(playCtx, media, c, cfg.VoiceAddress) }()
		defer func() { stopPlay(); <-played; <-metadataDone }()
	}

	select {
	case <-ctx.Done():
		return ctx.Err()
	case e = <-lost:
		if e == nil {
			e = io.EOF
		}
		r.mu.Lock()
		r.recovering = retryBotConnection(e)
		r.mu.Unlock()
		return e
	}
}

// Run once per explicit start; reconnects keep the existing queue.
func (r *botRun) startupPlayback(ctx context.Context) {
	r.mu.Lock()
	pending, cfg := r.startupPending, r.config
	r.startupPending = false
	r.mu.Unlock()
	if !pending || cfg.PlaybackSettings.StartupPlaylistID == "" || r.startup == nil {
		return
	}
	if err := r.startup(ctx, cfg); err != nil {
		r.mu.Lock()
		r.status.StartupError = "启动歌单未播放：" + err.Error()
		r.mu.Unlock()
	}
}

func retryBotConnection(err error) bool {
	var rejected *ts.ServerError
	var removed *ts.RemovedError
	if errors.As(err, &rejected) || errors.As(err, &removed) {
		return false
	}
	var network net.Error
	return errors.As(err, &network) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.ErrClosedPipe) || errors.Is(err, ts.ErrCommandTimeout)
}
func (r *botRun) supervise(ctx context.Context, identity *crypto.Identity, media *Media, chat func(context.Context, string, int64, ts.TextMessage, ChatCommand) string) {
	defer close(r.done)
	defer func() {
		r.mu.Lock()
		if ctx.Err() != nil {
			r.status = BotStatus{State: "stopped"}
			r.stopPlaybackLocked()
		}
		r.mu.Unlock()
	}()
	delay := 5 * time.Second
	for ctx.Err() == nil {
		r.mu.Lock()
		cfg := r.config
		r.status.State = "connecting"
		r.status.RetryAt = time.Time{}
		r.mu.Unlock()
		began := time.Now()
		err := r.connect(ctx, cfg, identity, media, chat)
		if ctx.Err() != nil {
			return
		}
		r.mu.Lock()
		r.status = BotStatus{State: "failed", ChannelID: r.config.ChannelID, Error: err.Error()}
		if !retryBotConnection(err) {
			r.mu.Unlock()
			return
		}
		if time.Since(began) > time.Minute {
			delay = 5 * time.Second
		}
		r.status.State = "reconnecting"
		r.status.RetryAt = time.Now().Add(delay).UTC()
		r.mu.Unlock()
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		delay = min(delay*2, time.Minute)
	}
}

func (m *Bots) Stop(id string) {
	m.mu.Lock()
	r := m.runs[id]
	m.mu.Unlock()
	if r == nil {
		return
	}
	r.cancel()
	<-r.done
}
func (m *Bots) Forget(id string) { m.Stop(id); m.mu.Lock(); delete(m.runs, id); m.mu.Unlock() }
func (m *Bots) Close() {
	m.mu.Lock()
	m.closed = true
	runs := m.runs
	m.runs = nil
	for _, r := range runs {
		r.cancel()
	}
	m.mu.Unlock()
	for _, r := range runs {
		<-r.done
	}
}

func (m *Bots) Move(id string, channel int64, password string) error {
	m.mu.Lock()
	r := m.runs[id]
	m.mu.Unlock()
	if r == nil {
		return errors.New("机器人尚未启动")
	}
	r.mu.Lock()
	c, state := r.client, r.status.State
	if state == "connected" {
		r.stopPlaybackLocked()
	}
	r.mu.Unlock()
	if c == nil || state != "connected" {
		return errors.New("机器人尚未连接")
	}
	if e := c.ClientMove(c.ClientID(), uint64(channel), password); e != nil {
		return e
	}
	info, e := c.GetClientInfo(c.ClientID())
	if e != nil {
		return e
	}
	if info["cid"] != strconv.FormatInt(channel, 10) {
		return errors.New("未确认机器人已进入目标频道")
	}
	r.mu.Lock()
	r.config.ChannelID = channel
	r.config.ChannelPassword = password
	r.status.ChannelID = channel
	r.mu.Unlock()
	return nil
}
