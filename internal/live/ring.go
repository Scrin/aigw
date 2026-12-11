package live

import "time"

// ring is a series of slots of one length, kept for a window: a slot is found by its start time, and one left from
// an earlier lap is cleared as it's reused.
type ring struct {
	step  time.Duration
	slots []Slot
}

func newRing(step time.Duration, n int) *ring { return &ring{step: step, slots: make([]Slot, n)} }

// span is how far back the ring reaches: all its slots but the one in progress.
func (r *ring) span() time.Duration { return time.Duration(len(r.slots)-1) * r.step }

// at is the slot that holds t.
func (r *ring) at(t time.Time) *Slot {
	start := t.Truncate(r.step)
	i := int((start.UnixNano() / int64(r.step)) % int64(len(r.slots)))
	s := &r.slots[i]
	if !s.At.Equal(start) {
		*s = Slot{At: start}
	}
	return s
}

// peek is the slot that holds t, if it's kept, without clearing anything.
func (r *ring) peek(t time.Time) (Slot, bool) {
	start := t.Truncate(r.step)
	s := r.slots[int((start.UnixNano()/int64(r.step))%int64(len(r.slots)))]
	if !s.At.Equal(start) {
		return Slot{At: start}, false
	}
	return s, true
}

// between are the slots that start in [from, to), oldest first, empty ones as zeroes.
func (r *ring) between(from, to time.Time) []Slot {
	from = from.Truncate(r.step)
	if oldest := to.Truncate(r.step).Add(-r.span()); from.Before(oldest) {
		from = oldest
	}
	var out []Slot
	for t := from; t.Before(to); t = t.Add(r.step) {
		s, _ := r.peek(t)
		out = append(out, s)
	}
	return out
}

// rates are the per-second rates over the window w before the slot in progress at now, w capped at the ring's span.
func (r *ring) rates(now time.Time, w time.Duration) Rates {
	w = min(w, r.span())
	cur := now.Truncate(r.step)
	var sum Slot
	for _, s := range r.between(cur.Add(-w), cur) {
		sum.Requests += s.Requests
		sum.Errors += s.Errors
		sum.Rejected += s.Rejected
		sum.Input += s.Input
		sum.Output += s.Output
		sum.Chunks += s.Chunks
	}
	sec := w.Seconds()
	if sec <= 0 {
		return Rates{}
	}
	return Rates{
		Requests: float64(sum.Requests) / sec, Errors: float64(sum.Errors) / sec, Rejected: float64(sum.Rejected) / sec,
		Input: float64(sum.Input) / sec, Output: float64(sum.Output) / sec, Chunks: float64(sum.Chunks) / sec,
	}
}

// kept are the slots that start in [from, to) that something was recorded in, oldest first: the ones worth saving.
func (r *ring) kept(from, to time.Time) []Slot {
	var out []Slot
	for _, s := range r.between(from, to) {
		if s.Requests|s.Errors|s.Rejected|s.Input|s.Output|s.Chunks != 0 || len(s.Cost) > 0 || s.Active != 0 || s.Streams != 0 {
			out = append(out, s)
		}
	}
	return out
}

// put puts back a slot kept from before a restart, if it's still within the ring's reach of now, and reports whether
// it was.
func (r *ring) put(s Slot, now time.Time) bool {
	start := s.At.Truncate(r.step)
	if !start.Equal(s.At) || start.After(now) || !start.After(now.Add(-r.span()-r.step)) {
		return false
	}
	r.slots[int((start.UnixNano()/int64(r.step))%int64(len(r.slots)))] = s
	return true
}
