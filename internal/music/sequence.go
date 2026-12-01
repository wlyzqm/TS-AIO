package music

import (
	"context"
	"crypto/rand"
	"slices"
	"time"
	"ts-aio/internal/audio"
)

// One entry can be reserved ahead of the audible track. Position events commit
// the handoff; decoding alone never advances the visible song while paused.
type sequenceEntry struct {
	item       QueueTrack
	media      preparedAudio
	token      string
	entered    chan struct{}
	started    bool
	fromQueue  bool
	recycle    bool
	queueEpoch uint64
}

func (e *sequenceEntry) source() audio.SequenceTrack {
	return audio.SequenceTrack{ID: e.token, Path: e.media.path, GainDB: e.media.loudness.GainDB, DurationMS: e.media.loudness.DurationMS}
}

func (r *botRun) playContinuous(ctx, lifetime context.Context, media *Media, item QueueTrack, prepared preparedAudio, epoch uint64, channel int64, send func([]byte) error) (QueueTrack, preparedAudio, audio.Stats, error) {
	var offset int64
	for {
		work, cancel := context.WithCancel(ctx)
		r.mu.Lock()
		r.seekCancel, r.seekPosition = cancel, -1
		r.playback.PositionMS = offset
		r.mu.Unlock()
		current, cached, stats, err := r.playSequenceFrom(work, lifetime, media, item, prepared, epoch, channel, offset, send)
		cancel()
		r.mu.Lock()
		seek := r.seekPosition
		r.seekCancel = nil
		retry := seek >= 0 && ctx.Err() == nil && epoch == r.epoch && cached.path != ""
		r.mu.Unlock()
		if !retry {
			return current, cached, stats, err
		}
		item, prepared, offset = current, cached, seek
	}
}

func (r *botRun) playSequenceFrom(ctx, lifetime context.Context, media *Media, item QueueTrack, prepared preparedAudio, epoch uint64, channel int64, offset int64, send func([]byte) error) (QueueTrack, preparedAudio, audio.Stats, error) {
	active := &sequenceEntry{item: item, media: prepared, token: rand.Text(), entered: make(chan struct{})}
	r.mu.Lock()
	r.playback.Current = &active.item
	r.playback.DurationMS = active.media.loudness.DurationMS
	r.mu.Unlock()
	decoded := active          // Only the decoder worker reads/writes this pointer.
	var pending *sequenceEntry // Protected by r.mu together with active and playback.
	next := func(work context.Context) (*audio.SequenceTrack, error) {
		// Prevent eager decoding of short/repeated songs from consuming an unbounded
		// queue. At most one unaudible successor is owned by this encoder.
		select {
		case <-decoded.entered:
		case <-work.Done():
			return nil, work.Err()
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		if work.Err() != nil {
			return nil, work.Err()
		}
		if epoch != r.epoch {
			return nil, context.Canceled
		}
		if err := r.checkPlayback(channel); err != nil {
			return nil, err
		}
		candidate := active.item
		ready := active.media
		fromQueue := false
		if r.playback.Mode == "repeat_one" && len(r.playback.Queue) > 0 {
			return nil, nil
		}
		if r.playback.Mode != "repeat_one" {
			if len(r.playback.Queue) == 0 {
				if r.playback.Mode != "repeat_all" {
					return nil, nil
				}
			} else {
				index := r.nextIndexLocked()
				candidate = r.playback.Queue[index]
				// Cross-type handoffs return to the scheduler; a newly queued song must
				// not be trapped behind a lower-priority successor already being decoded.
				if trackPriority(candidate.Track) != trackPriority(active.item.Track) || candidate.Track.Reference.Provider == "radio" {
					return nil, nil
				}
				if !sameSource(active.media.ref, candidate.Track.Reference) {
					jobIndex := slices.IndexFunc(r.prefetch, func(j *prefetchJob) bool { return j.item.ID == candidate.ID })
					if jobIndex < 0 {
						return nil, nil
					}
					job := r.prefetch[jobIndex]
					select {
					case <-job.done:
					default:
						return nil, nil
					}
					if job.err != nil {
						return nil, nil
					} // The preload worker removes failed sources.
					r.takePrefetchLocked(candidate.ID)
					job.cancel()
					ready = job.media
				}
				r.playback.Queue = slices.Delete(r.playback.Queue, index, index+1)
				fromQueue = true
			}
		}
		if candidate.Track.DurationMS <= 0 {
			candidate.Track.DurationMS = ready.loudness.DurationMS
		}
		pending = &sequenceEntry{item: candidate, media: ready, token: rand.Text(), entered: make(chan struct{}), fromQueue: fromQueue, recycle: fromQueue && r.playback.Mode == "repeat_all", queueEpoch: r.queueEpoch}
		r.playback.Incoming = &pending.item
		r.wakePrefetchLocked()
		decoded = pending
		source := pending.source()
		return &source, nil
	}
	opts := audio.Options{FFmpeg: media.FFmpeg, Crossfade: func() time.Duration {
		r.mu.Lock()
		defer r.mu.Unlock()
		s := r.config.PlaybackSettings
		if !s.CrossfadeEnabled {
			return 0
		}
		return time.Duration(s.CrossfadeSeconds) * time.Second
	}}
	first := active.source()
	first.StartMS = offset
	stats, err := audio.PlaySequence(ctx, first, r.control, opts, next, func(packet []byte, position audio.Position) error {
		r.mu.Lock()
		defer r.mu.Unlock()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := r.checkPlayback(channel); err != nil {
			return err
		}
		if pending != nil && position.TrackID == pending.token {
			old := active
			r.rememberTrackLocked(old.item)
			active = pending
			pending = nil
			r.playback.Incoming = nil
			r.playback.Current = &active.item
			r.playback.DurationMS = active.media.loudness.DurationMS
			r.servedLocked(active.item)
			r.sortQueueLocked()
			r.wakeMetadataLocked()
			r.playback.ActualSource = active.media.actual
			r.playback.PositionMS = 0
			if active.recycle && requestOwner(active.item) == requestOwner(old.item) && !r.otherWaitingLocked(old.item) && active.queueEpoch == r.queueEpoch && len(r.playback.Queue) < MaxQueueTracks {
				r.playback.Queue = append(r.playback.Queue, old.item)
				r.sortQueueLocked()
			}
			if old.media.path != active.media.path {
				old.media.remove()
			}
			r.wakePrefetchLocked()
		}
		if err := send(packet); err != nil {
			return err
		}
		r.monitorPacketLocked(packet)
		r.playback.PositionMS = position.PositionMS
		if !active.started {
			active.started = true
			close(active.entered)
		}
		return nil
	})
	// PlaySequence has joined all workers. A manual skip/network recovery must not
	// lose a successor which was reserved but never became audible. Stop/clear and
	// channel moves invalidate the queue epoch, so they cannot resurrect that item.
	r.mu.Lock()
	if pending != nil {
		if pending.fromQueue && pending.queueEpoch == r.queueEpoch {
			r.playback.Queue = slices.Insert(r.playback.Queue, 0, pending.item)
			if lifetime.Err() == nil && !(r.seekPosition >= 0 && pending.media.path == active.media.path) {
				done := make(chan struct{})
				close(done)
				job := &prefetchJob{item: pending.item, media: pending.media, done: done, cancel: func() {}}
				r.prefetch = slices.Insert(r.prefetch, 0, job)
				if pending.media.path == active.media.path {
					active.media.path = ""
				} // Transfer sole file ownership.
			} else if pending.media.path != active.media.path {
				pending.media.remove()
			}
		} else if pending.media.path != active.media.path {
			pending.media.remove()
		}
	}
	r.playback.Incoming = nil
	r.sortQueueLocked()
	r.mu.Unlock()
	return active.item, active.media, stats, err
}
