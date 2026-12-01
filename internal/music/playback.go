package music

import (
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"time"

	"ts-aio/internal/audio"
)

const MaxQueueTracks = 10000

type QueueTrack struct {
	ID          string `json:"id"`
	Track       Track  `json:"track"`
	RequestedBy string `json:"requested_by"`
	RequesterID string `json:"-"`
}
type Playback struct {
	DurationMS   int64           `json:"duration_ms"`
	RadioWaitMS  int64           `json:"radio_wait_ms,omitempty"`
	Stage        string          `json:"stage,omitempty"`
	CanPrevious  bool            `json:"can_previous"`
	Preloads     []PreloadStatus `json:"preloads"`
	Skipped      []SkippedTrack  `json:"skipped"`
	Preload      *PreloadStatus  `json:"preload,omitempty"`
	State        string          `json:"state"`
	Paused       bool            `json:"paused"`
	Volume       float64         `json:"volume"`
	Mode         string          `json:"mode"`
	ActualSource *Track          `json:"actual_source,omitempty"`
	Incoming     *QueueTrack     `json:"incoming,omitempty"`
	Current      *QueueTrack     `json:"current"`
	Queue        []QueueTrack    `json:"queue"`
	Total        int             `json:"total"`
	PositionMS   int64           `json:"position_ms"`
	Error        string          `json:"error,omitempty"`
	LastStats    audio.Stats     `json:"last_stats"`
}
type PreloadStatus struct {
	Title string `json:"title"`
	Stage string `json:"stage,omitempty"`
	State string `json:"state"`
}
type PlaybackCommand struct {
	PositionMS int64   `json:"position_ms"`
	Action     string  `json:"action"`
	Volume     float64 `json:"volume"`
	Mode       string  `json:"mode"`
	TrackID    string  `json:"track_id"`
	TargetID   string  `json:"target_id"`
	Position   int     `json:"position"`
}

func (m *Bots) run(id string) (*botRun, error) {
	m.mu.Lock()
	r := m.runs[id]
	m.mu.Unlock()
	if r == nil {
		return nil, errors.New("机器人尚未启动")
	}
	return r, nil
}
func (m *Bots) Playback(id string, offset int) Playback {
	r, e := m.run(id)
	if e != nil {
		return Playback{State: "idle", Volume: 50, Mode: "sequential", Queue: []QueueTrack{}}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sortQueueLocked()
	p := r.playback
	if !r.radioDeadline.IsZero() {
		p.RadioWaitMS = max(1, time.Until(r.radioDeadline).Milliseconds())
	}
	p.CanPrevious = len(r.history) > 0
	p.Preload = nil
	p.Preloads = []PreloadStatus{}
	p.Skipped = slices.Clone(p.Skipped)
	for _, job := range r.prefetch {
		status := PreloadStatus{Title: job.item.Track.Title, State: "preparing", Stage: job.stage}
		if p.Current != nil && p.Current.ID == job.item.ID {
			p.Stage = job.stage
		}
		select {
		case <-job.done:
			if job.err == nil {
				status.State = "ready"
			} else if errors.Is(job.err, errPrefetchYielded) {
				status.State = "waiting"
			} else {
				status.State = "failed"
			}
		default:
		}
		p.Preloads = append(p.Preloads, status)
	}
	if len(p.Preloads) > 0 {
		first := p.Preloads[0]
		p.Preload = &first
	}
	p.Volume = r.control.Volume()
	p.Total = len(p.Queue)
	offset = min(max(0, offset), p.Total)
	p.Queue = slices.Clone(p.Queue[offset:min(offset+100, p.Total)])
	if p.Queue == nil {
		p.Queue = []QueueTrack{}
	}
	return p
}
func (r *botRun) checkPlayback(channel int64) error {
	if r.status.State != "connected" || r.status.ChannelID != channel {
		return errors.New("机器人未连接到该频道，请确认频道后重试")
	}
	return nil
}

// Requests are songs unless they explicitly use the Bilibili video or radio source.
func trackPriority(t Track) int {
	switch t.Reference.Provider {
	case "radio":
		return 1
	case "bilibili":
		return 2
	default:
		return 3
	}
}
func requestOwner(t QueueTrack) string {
	if t.RequesterID != "" {
		return t.RequesterID
	}
	return t.RequestedBy
}
func (r *botRun) servedLocked(t QueueTrack) {
	if r.served == nil {
		r.served = map[string]uint64{}
	}
	r.turn++
	r.served[requestOwner(t)] = r.turn
}
func (r *botRun) sortQueueLocked() {
	// Linear grouping keeps large collections cheap; each user gets one item per round.
	queue := r.playback.Queue
	ordered := make([]QueueTrack, 0, len(queue))
	for priority := 3; priority >= 1; priority-- {
		groups := map[string][]QueueTrack{}
		owners := []string{}
		for _, t := range queue {
			if trackPriority(t.Track) == priority {
				owner := requestOwner(t)
				if len(groups[owner]) == 0 {
					owners = append(owners, owner)
				}
				groups[owner] = append(groups[owner], t)
			}
		}
		slices.SortStableFunc(owners, func(a, b string) int {
			if r.served[a] < r.served[b] {
				return -1
			}
			if r.served[a] > r.served[b] {
				return 1
			}
			return 0
		})
		for len(owners) > 0 {
			remaining := owners[:0]
			for _, owner := range owners {
				ordered = append(ordered, groups[owner][0])
				groups[owner] = groups[owner][1:]
				if len(groups[owner]) > 0 {
					remaining = append(remaining, owner)
				}
			}
			owners = remaining
		}
	}
	r.playback.Queue = ordered
	waiting := r.playback.Current != nil && trackPriority(r.playback.Current.Track) == 1 && len(ordered) > 0
	if !waiting {
		r.radioDeadline = time.Time{}
	} else if r.radioDeadline.IsZero() {
		r.radioDeadline = time.Now().Add(10 * time.Minute)
	}
	// Retain turns while the channel is busy: withdrawing and submitting again
	// must not reset a returning listener's place. Idle channels start fresh.
	// ponytail: history lasts until idle; bound it if thousands of distinct users
	// keep a channel continuously busy.
	if len(ordered) == 0 && r.playback.Current == nil {
		r.served = nil
		r.turn = 0
	}

}
func (r *botRun) priorityLimitLocked() int {
	if len(r.playback.Queue) == 0 {
		return 0
	}
	priority := trackPriority(r.playback.Queue[0].Track)
	i := 1
	for i < len(r.playback.Queue) && trackPriority(r.playback.Queue[i].Track) == priority {
		i++
	}
	return i
}

func (m *Bots) Enqueue(id string, channel int64, tracks []Track, requester string, identity ...string) error {
	if len(tracks) == 0 || len(tracks) > MaxQueueTracks {
		return errors.New("请选择歌曲；队列最多 10000 首")
	}
	r, e := m.run(id)
	if e != nil {
		return e
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if e = r.checkPlayback(channel); e != nil {
		return e
	}
	owner := requester
	if len(identity) > 0 {
		owner = identity[0]
	}
	pending := 0
	for _, t := range r.playback.Queue {
		if requestOwner(t) == owner {
			pending++
		}
	}
	if r.playback.Incoming != nil && requestOwner(*r.playback.Incoming) == owner {
		pending++
	}
	if pending+len(tracks) > 2000 {
		return errors.New("每位用户最多保留 2000 项待播内容，请先撤回自己的点播")
	}
	reserved := 0
	if r.playback.Incoming != nil {
		reserved = 1
	}
	if len(r.playback.Queue)+reserved+len(tracks) > MaxQueueTracks {
		return errors.New("播放队列已满，请先移除部分歌曲")
	}
	priority := 0
	for _, track := range tracks {
		if trackPriority(track) == 1 {
			if r.playback.Current != nil && sameSource(r.playback.Current.Track.Reference, track.Reference) {
				continue
			}
			if slices.ContainsFunc(r.playback.Queue, func(t QueueTrack) bool { return sameSource(t.Track.Reference, track.Reference) }) {
				continue
			}
		}
		priority = max(priority, trackPriority(track))
		r.playback.Queue = append(r.playback.Queue, QueueTrack{ID: rand.Text(), Track: track, RequestedBy: requester, RequesterID: owner})
	}
	r.sortQueueLocked()
	if r.playback.Current != nil && priority > trackPriority(r.playback.Current.Track) {
		r.nextTrackID = ""
		r.epoch++
		r.playback.Paused = false
		r.control.Pause(false)
		if r.trackCancel != nil {
			r.trackCancel()
		}
	}
	r.wakePlayback()
	return nil
}
func (r *botRun) wakePlayback() {
	r.wakePrefetchLocked()
	select {
	case r.wake <- struct{}{}:
	default:
	}
}
func (r *botRun) stopPlaybackLocked() {
	r.epoch++
	r.queueEpoch++
	r.playback.Queue = nil
	r.served = nil
	r.radioDeadline = time.Time{}
	r.history = nil
	r.skipHistory = true
	r.nextTrackID = ""
	if r.trackCancel != nil {
		r.trackCancel()
	}
	r.control.Pause(false)
	r.playback.Paused = false
	r.wakePlayback()
}
func (m *Bots) Control(id string, channel int64, cmd PlaybackCommand) error {
	r, e := m.run(id)
	if e != nil {
		return e
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if e = r.checkPlayback(channel); e != nil {
		if !r.recovering || r.config.ChannelID != channel || (cmd.Action != "stop" && cmd.Action != "clear" && cmd.Action != "remove") {
			return e
		}
	}
	switch cmd.Action {
	case "seek":
		current := r.playback.Current
		if current == nil || r.playback.State != "playing" || current.Track.Reference.Provider == "radio" || r.seekCancel == nil {
			return errors.New("当前内容尚不能跳转，直播不支持拖动进度")
		}
		if cmd.TrackID == "" || cmd.TrackID != current.ID {
			return errors.New("播放内容已切换，请重新拖动进度")
		}
		duration := r.playback.DurationMS
		if cmd.PositionMS < 0 || duration <= 0 || cmd.PositionMS >= duration {
			return errors.New("跳转位置超出歌曲时长")
		}
		r.seekPosition = cmd.PositionMS
		r.seekCancel()
		return nil
	case "pause", "resume":
		if r.playback.Current != nil && r.playback.Current.Track.Reference.Provider == "radio" {
			return errors.New("广播为实时串流，请使用切歌或停止；重新点台从实时位置播放")
		}
		r.playback.Paused = cmd.Action == "pause"
		r.control.Pause(r.playback.Paused)
		r.wakeMetadataLocked()
	case "volume":
		return r.control.SetVolume(cmd.Volume)
	case "mode":
		if !slices.Contains([]string{"sequential", "repeat_all", "repeat_one", "shuffle"}, cmd.Mode) {
			return errors.New("播放顺序无效")
		}
		r.playback.Mode = cmd.Mode
	case "next":
		r.epoch++
		if r.trackCancel != nil {
			r.trackCancel()
		}
		r.wakePlayback()
	case "play_now":
		index := cmd.Position
		if cmd.TrackID != "" {
			index = slices.IndexFunc(r.playback.Queue, func(t QueueTrack) bool { return t.ID == cmd.TrackID })
		}
		if index < 0 || index >= len(r.playback.Queue) {
			return errors.New("歌曲已不在待播队列中")
		}
		r.nextTrackID = r.playback.Queue[index].ID
		r.epoch++
		r.control.Pause(false)
		r.playback.Paused = false
		if r.trackCancel != nil {
			r.trackCancel()
		}
		r.wakePlayback()
	case "previous":
		if len(r.history) == 0 {
			return errors.New("还没有上一首歌曲")
		}
		if len(r.playback.Queue) >= MaxQueueTracks-2 {
			return errors.New("队列已满，请先移除歌曲")
		}
		previous := r.history[len(r.history)-1]
		r.history = r.history[:len(r.history)-1]
		if r.playback.Current != nil {
			r.playback.Queue = slices.Insert(r.playback.Queue, 0, *r.playback.Current)
		}
		r.playback.Queue = slices.Insert(r.playback.Queue, 0, previous)
		r.nextTrackID = previous.ID
		r.skipHistory = true
		r.epoch++
		if r.trackCancel != nil {
			r.trackCancel()
		}
		r.wakePlayback()
	case "stop":
		r.stopPlaybackLocked()
	case "clear":
		r.queueEpoch++
		r.playback.Queue = nil
	case "remove", "move":
		index := slices.IndexFunc(r.playback.Queue, func(t QueueTrack) bool { return t.ID == cmd.TrackID })
		if index < 0 {
			return errors.New("歌曲已不在待播队列中")
		}
		if cmd.Action == "remove" {
			r.playback.Queue = slices.Delete(r.playback.Queue, index, index+1)
		} else {
			if cmd.TargetID != "" {
				cmd.Position = slices.IndexFunc(r.playback.Queue, func(t QueueTrack) bool { return t.ID == cmd.TargetID })
			}
			if cmd.Position < 0 || cmd.Position >= len(r.playback.Queue) {
				return errors.New("队列位置无效")
			}
			item := r.playback.Queue[index]
			if requestOwner(item) != requestOwner(r.playback.Queue[cmd.Position]) {
				return errors.New("同类按用户轮换；只能调整同一用户的内容顺序，插队请使用抢播")
			}
			if trackPriority(item.Track) != trackPriority(r.playback.Queue[cmd.Position].Track) {
				return errors.New("歌曲 > 视频 > 广播；只能调整同类顺序，跨类型请使用抢播")
			}
			r.playback.Queue = slices.Delete(r.playback.Queue, index, index+1)
			r.playback.Queue = slices.Insert(r.playback.Queue, cmd.Position, item)
		}
	default:
		return errors.New("播放操作无效")
	}
	r.sortQueueLocked()
	r.wakePrefetchLocked()
	return nil
}
func (r *botRun) playLoop(ctx context.Context, media *Media, send func([]byte) error) {
	work, stopPrefetch := context.WithCancel(ctx)
	r.mu.Lock()
	r.prefetchWake = make(chan struct{}, 1)
	r.mu.Unlock()
	finished := make(chan struct{})
	go func() { defer close(finished); r.prefetchLoop(work, media) }()
	var cached *preparedAudio
	defer func() { stopPrefetch(); <-finished; cached.remove() }()
	for {
		if ctx.Err() != nil {
			return
		}
		r.mu.Lock()
		if len(r.playback.Queue) == 0 {
			r.playback.State = "idle"
			r.playback.Current = nil
			r.playback.ActualSource = nil
			r.playback.DurationMS = 0
			r.playback.PositionMS = 0
			r.wakeMetadataLocked()
			r.mu.Unlock()
			cached.remove()
			cached = nil
			select {
			case <-ctx.Done():
				return
			case <-r.wake:
				continue
			}
		}
		index := r.nextIndexLocked()
		item := r.playback.Queue[index]
		r.nextTrackID = ""
		ahead := r.takePrefetchLocked(item.ID)
		r.playback.Queue = slices.Delete(r.playback.Queue, index, index+1)
		trackCtx, cancel := context.WithCancel(ctx)
		r.trackCancel = cancel
		epoch := r.epoch
		channel := r.status.ChannelID
		r.playback.Current = &item
		r.servedLocked(item)
		r.radioDeadline = time.Time{}
		r.sortQueueLocked()
		r.playback.ActualSource = nil
		r.playback.DurationMS = 0
		r.playback.State = "preparing"
		r.wakeMetadataLocked()
		r.playback.PositionMS = 0
		r.playback.Error = ""
		r.playback.Stage = "等待音频准备资源"
		if ahead != nil && ahead.stage != "" {
			r.playback.Stage = ahead.stage
		}
		r.wakePrefetchLocked()
		r.mu.Unlock()
		var stats audio.Stats
		// ponytail: two concurrent decoders/encoders bound small-host process memory.
		// Increase this deployment ceiling after measuring additional active channels.
		r.mu.Lock()
		r.playback.State = "waiting"
		r.mu.Unlock()
		acquired := false
		select {
		case media.playing <- struct{}{}:
			acquired = true
		case <-trackCtx.Done():
		}
		prepared := preparedAudio{ref: item.Track.Reference}
		var e error
		isRadio := item.Track.Reference.Provider == "radio"
		if acquired && !isRadio {
			r.mu.Lock()
			r.playback.State = "preparing"
			r.mu.Unlock()
			if cached != nil && sameSource(cached.ref, item.Track.Reference) {
				prepared = *cached
				cached = nil
			}
			cached.remove()
			cached = nil
			if ahead != nil {
				select {
				case <-ahead.done:
				case <-trackCtx.Done():
					ahead.cancel()
					<-ahead.done
				}
				if ahead.err == nil && prepared.path == "" {
					prepared = ahead.media
				} else {
					if ahead.err != nil && !errors.Is(ahead.err, errPrefetchYielded) {
						e = ahead.err
					}
					ahead.media.remove()
				}
				ahead.cancel()
				ahead = nil
			}
			if prepared.path == "" && e == nil {
				prepared.path, prepared.loudness, prepared.actual, e = media.Prepare(withPreparationProgress(trackCtx, func(stage string) {
					r.mu.Lock()
					defer r.mu.Unlock()
					if r.epoch == epoch && r.playback.Current != nil && r.playback.Current.ID == item.ID {
						r.playback.Stage = stage
					}
				}), item.Track.Reference, item.Track.DurationMS, item.Track)
			}
		} else if !acquired {
			e = trackCtx.Err()
		}
		ahead.discard()
		if e == nil && isRadio {
			r.mu.Lock()
			r.playback.Paused = false
			r.control.Pause(false)
			r.playback.Stage = "正在连接广播串流"
			r.mu.Unlock()
			stats, e = r.playRadio(trackCtx, media, item, channel, send)
		} else if e == nil {
			r.mu.Lock()
			if item.Track.DurationMS <= 0 {
				item.Track.DurationMS = prepared.loudness.DurationMS
			}
			r.playback.ActualSource = prepared.actual
			r.playback.State = "playing"
			r.wakeMetadataLocked()
			r.wakePrefetchLocked()
			r.mu.Unlock()
			item, prepared, stats, e = r.playContinuous(trackCtx, ctx, media, item, prepared, epoch, channel, send)
		}
		if e == nil {
			cached = &prepared
		} else {
			prepared.remove()
		}
		if acquired {
			<-media.playing
		}
		interrupted := trackCtx.Err() != nil
		cancel()
		r.mu.Lock()
		r.trackCancel = nil
		if !r.skipHistory && !r.recovering && r.playback.PositionMS > 0 {
			r.rememberTrackLocked(item)
		}
		r.skipHistory = false
		r.playback.LastStats = stats
		if e != nil && !interrupted && !errors.Is(e, errRadioTurnEnded) {
			r.playback.Error = e.Error()
			r.recordSkippedLocked(item, e)
		}
		// A network recovery restarts the interrupted song; user skips and moves do not.
		// The current song may temporarily sit ahead of a full pending queue.
		if r.recovering && epoch == r.epoch && len(r.playback.Queue) <= MaxQueueTracks {
			r.playback.Queue = slices.Insert(r.playback.Queue, 0, item)
		}
		// User skips, stops, and channel changes never reinsert the interrupted item.
		if !r.recovering && e == nil && epoch == r.epoch && ctx.Err() == nil && len(r.playback.Queue) < MaxQueueTracks && !r.otherWaitingLocked(item) {
			if r.playback.Mode == "repeat_one" {
				r.playback.Queue = append(r.playback.Queue, item)
			} else if r.playback.Mode == "repeat_all" {
				r.playback.Queue = append(r.playback.Queue, item)
			}
		}
		r.playback.Current = nil
		r.playback.ActualSource = nil
		r.playback.DurationMS = 0
		r.sortQueueLocked()
		r.mu.Unlock()
		// Failed sources must not turn a repeated playlist into a tight retry loop.
		if e != nil && !interrupted && ctx.Err() == nil {
			timer := time.NewTimer(250 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}
}

func (r *botRun) rememberTrackLocked(item QueueTrack) {
	if len(r.history) > 0 && r.history[len(r.history)-1].ID == item.ID {
		return
	}
	r.history = append(r.history, item)
	if len(r.history) > 50 {
		r.history = slices.Clone(r.history[len(r.history)-50:])
	}
}

type SkippedTrack struct {
	Title  string `json:"title"`
	Reason string `json:"reason"`
}

func (r *botRun) recordSkippedLocked(item QueueTrack, err error) {
	r.playback.Skipped = append(r.playback.Skipped, SkippedTrack{Title: item.Track.Title, Reason: err.Error()})
	if len(r.playback.Skipped) > 20 {
		r.playback.Skipped = slices.Clone(r.playback.Skipped[len(r.playback.Skipped)-20:])
	}
}

func (r *botRun) otherWaitingLocked(item QueueTrack) bool {
	return slices.ContainsFunc(r.playback.Queue, func(t QueueTrack) bool { return requestOwner(t) != requestOwner(item) })
}

// CancelRequests withdraws only this listener's pending items. An already audible
// or reserved crossfade remains under playback-control permissions.
func (m *Bots) CancelRequests(id string, channel int64, owner string) (int, error) {
	r, err := m.run(id)
	if err != nil {
		return 0, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err = r.checkPlayback(channel); err != nil {
		return 0, err
	}
	before := len(r.playback.Queue)
	r.playback.Queue = slices.DeleteFunc(r.playback.Queue, func(t QueueTrack) bool { return requestOwner(t) == owner })
	r.sortQueueLocked()
	r.wakePrefetchLocked()
	return before - len(r.playback.Queue), nil
}
