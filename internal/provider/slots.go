package provider

import "context"

// Both waiting and executing requests contribute to the shared cap.
// Removing a cancelled waiter can itself free capacity.
func (c *Client) acquire(ctx context.Context, key string, limit int) (func(), error) {
	c.mu.Lock()
	s := c.slots[key]
	if s == nil {
		s = &slot{changed: make(chan struct{}), limits: make(map[int]int), limit: limit}
		c.slots[key] = s
	}
	s.limits[limit]++
	s.limit = min(limit, s.limit)
	drop := func() {
		s.limits[limit]--
		if s.limits[limit] == 0 {
			delete(s.limits, limit)
		}
		if len(s.limits) == 0 {
			delete(c.slots, key)
			return
		}
		s.limit = 0
		for n := range s.limits {
			if s.limit == 0 || n < s.limit {
				s.limit = n
			}
		}
		close(s.changed)
		s.changed = make(chan struct{})
	}
	for s.active >= s.limit && ctx.Err() == nil {
		changed := s.changed
		c.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-changed:
		}
		c.mu.Lock()
	}
	if err := ctx.Err(); err != nil {
		drop()
		c.mu.Unlock()
		return nil, err
	}
	s.active++
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		s.active--
		drop()
		c.mu.Unlock()
	}, nil
}
