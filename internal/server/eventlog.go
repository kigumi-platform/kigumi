package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/store"
)

// EventLog keeps the window of events for every replica of core, in one order
// without gaps.
type EventLog interface {
	AppendEvents(records []string) (epoch string, last int64, err error)
	ReadEvents(epoch string, after int64, limit int) (store.EventPage, error)
	TrimEvents(keep time.Duration, max int) error
	OnNote(topic string, f func(value string))
}

const (
	// logPoll is how often a replica reads the log unasked: notes don't pass
	// every connection pooler, and one can be lost.
	logPoll = time.Second
	logTrim = 10 * time.Second
	logPage = 500
	// logBatch is how many events one write adds, of all who publish at
	// that moment.
	logBatch = 1000
	// maxCoreEvents is how many of core's own events wait for the log.
	maxCoreEvents = 1000
)

// errLogAway is a log that can't be reached.
var errLogAway = errors.New("kigumi can't reach its database; try again in a moment")

// logged is an event as the log keeps it.
type logged struct {
	Event   cloudEvent `json:"event"` // without its version
	To      []string   `json:"to,omitempty"`
	Browser bool       `json:"browser,omitempty"`
	Export  bool       `json:"export,omitempty"`
}

// sharedLog has a hub hand out the events of a log that every replica adds to.
// The hub hears its own events from the log too, so all replicas have the
// same order.
type sharedLog struct {
	h    *hub
	log  EventLog
	slog *slog.Logger
	kick chan struct{} // there may be more to read

	reading sync.Mutex // one read at a time

	mu      sync.Mutex
	queue   []*adding
	writing bool
	own     []string // core's own events, which wait for the log
	away    bool     // and it was said
}

// adding is a publish that waits for its events to be in the log.
type adding struct {
	records []string
	last    int64 // the number of the last of them, once done
	epoch   string
	done    chan error
}

// Share has the hub hand out the events of l, with every other replica that
// does, once Run runs. Call it before the hub is used.
func (e *EventHub) Share(l EventLog, log *slog.Logger) {
	s := &sharedLog{h: e.h, log: l, slog: log, kick: make(chan struct{}, 1)}
	l.OnNote(store.EventsNote, func(string) { s.wake() })
	e.h.shared, e.h.epoch, e.h.loaded = s, "", false
}

// Run reads what other replicas add to the shared log, until ctx ends. A hub
// that is not shared needs none.
func (e *EventHub) Run(ctx context.Context) {
	if e == nil || e.h.shared == nil {
		return
	}
	s := e.h.shared
	poll, trim := time.NewTicker(logPoll), time.NewTicker(logTrim)
	defer poll.Stop()
	defer trim.Stop()
	for {
		s.flushOwn()
		s.report(s.catchUp())
		select {
		case <-ctx.Done():
			s.flushOwn()
			return
		case <-poll.C:
		case <-s.kick:
		case <-trim.C:
			_ = s.log.TrimEvents(s.h.opts.Retention, s.h.opts.MaxEvents) // again in a while
		}
	}
}

func (s *sharedLog) wake() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

func (s *sharedLog) report(err error) {
	s.mu.Lock()
	was := s.away
	s.away = err != nil
	s.mu.Unlock()
	switch {
	case err != nil && !was:
		s.slog.Warn("events wait for the database; publishers and watchers try again", "error", err)
	case err == nil && was:
		s.slog.Info("events go on")
	}
}

func record(e *hubEvent) (string, error) {
	b, err := json.Marshal(logged{Event: e.ev, To: e.to, Browser: e.browser, Export: e.export})
	return string(b), err
}

// add puts evs in the log and gives them their versions. Once it answers,
// this replica has them in its window.
func (s *sharedLog) add(evs []*hubEvent) error {
	a := &adding{done: make(chan error, 1)}
	for _, e := range evs {
		r, err := record(e)
		if err != nil {
			return err
		}
		a.records = append(a.records, r)
	}
	s.mu.Lock()
	s.queue = append(s.queue, a)
	lead := !s.writing
	s.writing = true
	s.mu.Unlock()
	if lead {
		go s.write()
	}
	if err := <-a.done; err != nil {
		return err
	}
	for i, e := range evs {
		e.ev.ResourceVersion = version(a.epoch, uint64(a.last)-uint64(len(evs)-1-i))
	}
	return nil
}

// write adds what is queued, together, until nothing is.
func (s *sharedLog) write() {
	for {
		s.mu.Lock()
		n, size := 0, 0
		for n < len(s.queue) && (n == 0 || size+len(s.queue[n].records) <= logBatch) {
			size += len(s.queue[n].records)
			n++
		}
		batch := s.queue[:n:n]
		s.queue = s.queue[n:]
		if n == 0 {
			s.queue, s.writing = nil, false
			s.mu.Unlock()
			return
		}
		s.mu.Unlock()
		records := make([]string, 0, size)
		for _, a := range batch {
			records = append(records, a.records...)
		}
		epoch, last, err := s.log.AppendEvents(records)
		if err == nil {
			_ = s.catchUp() // else Run does, soon
		} else {
			s.slog.Debug("cannot add events", "error", err)
			err = errLogAway
		}
		at := last - int64(size)
		for _, a := range batch {
			at += int64(len(a.records))
			a.epoch, a.last = epoch, at
			a.done <- err
		}
	}
}

// addOwn has core's own event e in the log soon, without waiting: also
// after the database was away, unless too many wait by then.
func (s *sharedLog) addOwn(e *hubEvent) {
	r, err := record(e)
	if err != nil {
		return
	}
	s.mu.Lock()
	s.own = append(s.own, r)
	if over := len(s.own) - maxCoreEvents; over > 0 {
		s.own = s.own[over:]
	}
	s.mu.Unlock()
	s.wake()
}

func (s *sharedLog) flushOwn() {
	s.mu.Lock()
	own := s.own
	s.own = nil
	s.mu.Unlock()
	if len(own) == 0 {
		return
	}
	if _, _, err := s.log.AppendEvents(own); err != nil {
		s.mu.Lock()
		s.own = append(own, s.own...)
		s.mu.Unlock()
	}
}

// catchUp reads the log to its end.
func (s *sharedLog) catchUp() error {
	s.reading.Lock()
	defer s.reading.Unlock()
	for {
		epoch, after := s.h.position()
		p, err := s.log.ReadEvents(epoch, int64(after), logPage)
		if err != nil {
			return err
		}
		evs := make([]*hubEvent, len(p.Records))
		for i, r := range p.Records {
			var l logged
			if err := json.Unmarshal([]byte(r), &l); err != nil {
				// Its number must still pass, for the order.
				s.slog.Error("an event in the log can't be read; it is left out", "error", err)
			}
			evs[i] = &hubEvent{rv: uint64(p.First) + uint64(i), ev: l.Event, to: l.To, browser: l.Browser, export: l.Export}
		}
		if s.h.take(p, evs) {
			return nil
		}
	}
}

// position is how far the hub has read.
func (h *hub) position() (epoch string, head uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.epoch, h.head
}

// take adds a page of the log, evs, and reports whether the hub then has
// all there was.
func (h *hub) take(p store.EventPage, evs []*hubEvent) (all bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	head, gone := uint64(p.Head), uint64(p.Gone)
	if p.Epoch != h.epoch {
		h.restart(p.Epoch, gone)
	}
	switch {
	case len(evs) > 0 && evs[0].rv != h.head+1:
		h.restart(p.Epoch, evs[0].rv-1) // some left the window unread
	case len(evs) == 0 && head != h.head:
		h.restart(p.Epoch, head)
	}
	for _, e := range evs {
		h.addLocked(e)
	}
	h.cut(gone)
	h.trimCount()
	if h.head < head {
		return false
	}
	h.loaded = true
	return true
}

// restart empties the window, with head the latest event that is not in it.
// Its watchers missed some, so they end, come back and list again. Callers
// hold h.mu.
func (h *hub) restart(epoch string, head uint64) {
	for w := range h.watchers {
		w.ended.Do(func() { close(w.over) })
	}
	h.epoch, h.events, h.head, h.gone, h.loaded = epoch, nil, head, head, false
}
