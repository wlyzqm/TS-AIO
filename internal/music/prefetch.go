package music

import (
	"context"
	"errors"
	randv2 "math/rand/v2"
	"os"
	"slices"
	"time"
	"ts-aio/internal/audio"
)

type preparedAudio struct {
	ref      Reference
	path     string
	loudness audio.Loudness
	actual   *Track
}

func (p *preparedAudio) remove() {
	if p != nil && p.path != "" {
		_ = os.Remove(p.path)
	}
}
func sameSource(a, b Reference) bool {
	return a.Provider == b.Provider && a.Kind == b.Kind && a.ID == b.ID
}

type prefetchJob struct {
	stage  string
	item   QueueTrack
	cancel context.CancelFunc
	done   chan struct{}
	media  preparedAudio
	err    error
}

func (j *prefetchJob) discard() {
	if j != nil {
		j.cancel()
		<-j.done
		j.media.remove()
	}
}

func (r *botRun) wakePrefetchLocked() {
	select {
	case r.prefetchWake <- struct{}{}:
	default:
	}
}
func (r *botRun) takePrefetchLocked(id string) *prefetchJob {
	for i, j := range r.prefetch {
		if j.item.ID == id {
			r.prefetch = slices.Delete(r.prefetch, i, i+1)
			return j
		}
	}
	return nil
}
func (r *botRun) nextIndexLocked() int {
	r.sortQueueLocked()
	if i := slices.IndexFunc(r.playback.Queue, func(t QueueTrack) bool { return t.ID == r.nextTrackID }); i >= 0 {
		return i
	}
	if r.playback.Mode != "shuffle" {
		return 0
	}
	limit := r.priorityLimitLocked()
	for _, j := range r.prefetch {
		if i := slices.IndexFunc(r.playback.Queue, func(t QueueTrack) bool { return t.ID == j.item.ID }); i >= 0 && i < limit && requestOwner(r.playback.Queue[i]) == requestOwner(r.playback.Queue[0]) {
			return i
		}
	}
	candidates := []int{}
	for i := 0; i < limit; i++ {
		if requestOwner(r.playback.Queue[i]) == requestOwner(r.playback.Queue[0]) {
			candidates = append(candidates, i)
		}
	}
	return candidates[randv2.IntN(len(candidates))]
}
func (r *botRun) plannedPrefetchLocked() []QueueTrack {
	count := r.config.PlaybackSettings.PreloadCount
	if count <= 0 || r.status.State != "connected" || (r.playback.State != "playing" && r.playback.State != "preparing" && r.playback.State != "waiting") {
		return nil
	}
	if len(r.playback.Queue) == 0 {
		return nil
	}
	planned := make([]QueueTrack, 0, count)
	add := func(item QueueTrack) {
		if item.Track.Reference.Provider == "radio" {
			return
		}
		if len(planned) >= count || slices.ContainsFunc(planned, func(t QueueTrack) bool { return t.ID == item.ID }) {
			return
		}
		if r.playback.Current != nil && sameSource(item.Track.Reference, r.playback.Current.Track.Reference) {
			return
		}
		planned = append(planned, item)
	}
	if r.playback.Mode == "shuffle" {
		add(r.playback.Queue[r.nextIndexLocked()])
		limit := r.priorityLimitLocked()
		for _, j := range r.prefetch {
			if slices.ContainsFunc(r.playback.Queue[:limit], func(t QueueTrack) bool { return t.ID == j.item.ID }) {
				add(j.item)
			}
		}
		// At most five choices; avoid a full shuffled copy of a 10,000-item queue.
		offset := randv2.IntN(limit)
		for n := 0; n < limit && len(planned) < count; n++ {
			add(r.playback.Queue[(offset+n)%limit])
		}
	} else {
		for _, item := range r.playback.Queue {
			add(item)
			if len(planned) == count {
				break
			}
		}
	}
	return planned
}

// One preparation at a time per bot, plus bounded ready files. The global
// Media preparation semaphore also remains one; foreground requests take priority.
func (r *botRun) prefetchLoop(ctx context.Context, m *Media) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	defer func() {
		r.mu.Lock()
		jobs := r.prefetch
		r.prefetch = nil
		r.mu.Unlock()
		for _, j := range jobs {
			j.discard()
		}
	}()
	for ctx.Err() == nil {
		r.mu.Lock()
		want := r.plannedPrefetchLocked()
		var discard []*prefetchJob
		pending := false
		for i := 0; i < len(r.prefetch); {
			j := r.prefetch[i]
			keep := slices.ContainsFunc(want, func(t QueueTrack) bool { return t.ID == j.item.ID })
			select {
			case <-j.done:
				if j.err != nil {
					keep = false
					if !errors.Is(j.err, errPrefetchYielded) && !errors.Is(j.err, context.Canceled) {
						if index := slices.IndexFunc(r.playback.Queue, func(t QueueTrack) bool { return t.ID == j.item.ID }); index >= 0 {
							r.playback.Queue = slices.Delete(r.playback.Queue, index, index+1)
							r.recordSkippedLocked(j.item, j.err)
						}
					}
				}
			default:
				if keep {
					pending = true
				}
			}
			if !keep {
				r.prefetch = slices.Delete(r.prefetch, i, i+1)
				discard = append(discard, j)
			} else {
				i++
			}
		}
		r.mu.Unlock()
		for _, j := range discard {
			j.discard()
		}
		r.mu.Lock()
		// Re-plan after releasing the lock: a foreground handoff or queue edit may
		// have changed ownership while obsolete downloads were being canceled.
		want = r.plannedPrefetchLocked()
		if !pending && r.playback.State == "playing" && ctx.Err() == nil {
			for _, item := range want {
				if slices.ContainsFunc(r.prefetch, func(j *prefetchJob) bool { return j.item.ID == item.ID }) {
					continue
				}
				work, cancel := context.WithCancel(ctx)
				job := &prefetchJob{item: item, cancel: cancel, done: make(chan struct{})}
				r.prefetch = append(r.prefetch, job)
				go func() {
					job.media.ref = job.item.Track.Reference
					job.media.path, job.media.loudness, job.media.actual, job.err = m.prepareAhead(withPreparationProgress(work, func(stage string) {
						r.mu.Lock()
						job.stage = stage
						if r.playback.Current != nil && r.playback.Current.ID == job.item.ID {
							r.playback.Stage = stage
						}
						r.mu.Unlock()
					}), job.media.ref, job.item.Track.DurationMS, job.item.Track)
					close(job.done)
					// Foreground priority may reject background work immediately.
					// Retry on the bounded ticker, not a self-waking busy loop.
					if !errors.Is(job.err, errPrefetchYielded) && !errors.Is(job.err, context.Canceled) {
						r.mu.Lock()
						r.wakePrefetchLocked()
						r.mu.Unlock()
					}
				}()
				break
			}
		}
		r.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-r.prefetchWake:
		case <-tick.C:
		}
	}
}
