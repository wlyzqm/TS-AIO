package audio

import (
	"context"
	"errors"
	"math"
	"sync"
)

// Control is shared by one channel's queue and audio stream. Its zero value is
// unpaused and muted. NewControl starts at the requested volume, from 0 to 100.
type Control struct {
	mu     sync.Mutex
	volume float64
	resume chan struct{}
}

func NewControl(volume float64) (*Control, error) {
	c := &Control{}
	return c, c.SetVolume(volume)
}

func (c *Control) SetVolume(volume float64) error {
	if math.IsNaN(volume) || math.IsInf(volume, 0) || volume < 0 || volume > 100 {
		return errors.New("volume must be between 0 and 100")
	}
	c.mu.Lock()
	c.volume = volume / 100
	c.mu.Unlock()
	return nil
}

func (c *Control) Volume() float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.volume * 100
}

func (c *Control) Pause(paused bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if paused && c.resume == nil {
		c.resume = make(chan struct{})
	} else if !paused && c.resume != nil {
		close(c.resume)
		c.resume = nil
	}
}

func (c *Control) wait(ctx context.Context) (bool, error) {
	waited := false
	for {
		c.mu.Lock()
		resume := c.resume
		c.mu.Unlock()
		if resume == nil {
			return waited, ctx.Err()
		}
		waited = true
		select {
		case <-ctx.Done():
			return waited, ctx.Err()
		case <-resume:
		}
	}
}
