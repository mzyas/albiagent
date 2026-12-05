package core

// Event delivery. An event gets its Seq under s.mu, in the same critical section as the state change
// it reports, and reaches the listeners outside that lock: in Seq order and one event at a time.

// delivery is an event that has its Seq and still has to reach the listeners it was published to.
type delivery struct {
	event     LoggedEvent
	listeners []func(LoggedEvent)
	done      chan struct{} // closed once the listeners have returned; may be nil
}

// publishLocked gives e its Seq, logs it and queues it for the listeners subscribed now. The caller
// holds s.mu and calls deliver after unlocking. done, if not nil, is closed once e has reached them.
func (s *Session) publishLocked(e KernelEvent, done chan struct{}) {
	d := delivery{event: s.appendEventLocked(e), done: done}
	d.listeners = make([]func(LoggedEvent), 0, len(s.eventListeners))
	for _, fn := range s.eventListeners {
		d.listeners = append(d.listeners, fn)
	}
	s.outbox = append(s.outbox, d)
}

// deliver hands the queued events to their listeners. Only one goroutine does so at a time: if another
// is at it, deliver returns at once and leaves the events to that one. So emitting never waits for a
// busy listener, and a listener may call back into the session.
func (s *Session) deliver() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.delivering {
		return
	}
	s.delivering = true
	for len(s.outbox) > 0 {
		next := s.outbox[0]
		s.outbox[0] = delivery{}
		s.outbox = s.outbox[1:]
		s.mu.Unlock()
		next.run()
		s.mu.Lock()
	}
	s.outbox = nil
	s.delivering = false
}

func (d delivery) run() {
	for _, fn := range d.listeners {
		safeInvokeEvent(fn, d.event)
	}
	if d.done != nil {
		close(d.done)
	}
}

// safeInvokeEvent keeps a panicking listener from stopping delivery to everyone else.
func safeInvokeEvent(fn func(LoggedEvent), ev LoggedEvent) {
	defer func() { _ = recover() }()
	fn(ev)
}

func (s *Session) emit(e KernelEvent) {
	s.emitApplying(nil, e)
}

// emitApplying emits e and, under the same lock that picks its listeners, runs apply to update the
// state a snapshot reports. A client attaching meanwhile then gets e's content from its snapshot or
// from the event, never both. apply must not call anything that takes s.mu.
func (s *Session) emitApplying(apply func(), e KernelEvent) {
	s.publishApplying(apply, e)
	s.deliver()
}

// publishApplying is emitApplying without the delivery, for a caller holding a lock that a listener
// must not run under. It calls deliver after releasing it.
func (s *Session) publishApplying(apply func(), e KernelEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if apply != nil {
		apply()
	}
	s.publishLocked(e, nil)
}
