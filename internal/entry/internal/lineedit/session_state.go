package lineedit

type queuedPasteLine struct {
	text     string
	complete bool
}

type SessionState struct {
	parser          VTParser
	pending         []Event
	pendingHead     int
	inPaste         bool
	pasteBytes      int
	pasteExceed     bool
	pasteAborted    bool
	pasteLines      [][]rune
	pasteCur        []rune
	pasteHasNewline bool
	queuedPaste     []queuedPasteLine
	queuedPasteHead int
}

func NewSessionState() *SessionState {
	return &SessionState{}
}

func (s *SessionState) enqueueBytes(data []byte) {
	if s == nil || len(data) == 0 {
		return
	}
	if evs := s.parser.Feed(data); len(evs) > 0 {
		s.pending = append(s.pending, evs...)
	}
}

func (s *SessionState) enqueueEvents(evs []Event) {
	if s == nil || len(evs) == 0 {
		return
	}
	s.pending = append(s.pending, evs...)
}

func (s *SessionState) hasPending() bool {
	return s != nil && s.pendingHead < len(s.pending)
}

func (s *SessionState) peekPending() (Event, bool) {
	if s == nil || s.pendingHead >= len(s.pending) {
		return Event{}, false
	}
	return s.pending[s.pendingHead], true
}

func (s *SessionState) popPending() (Event, bool) {
	if s == nil || s.pendingHead >= len(s.pending) {
		return Event{}, false
	}
	ev := s.pending[s.pendingHead]
	s.pendingHead++
	if s.pendingHead >= len(s.pending) {
		s.pending = nil
		s.pendingHead = 0
	}
	return ev, true
}

func (s *SessionState) pendingEsc() (bool, uint64) {
	if s == nil {
		return false, 0
	}
	return s.parser.PendingEsc(), s.parser.EscSeq()
}

func (s *SessionState) flushPendingEsc() {
	if s == nil {
		return
	}
	s.enqueueEvents(s.parser.FlushPendingEsc())
}

func (s *SessionState) flushEOF() {
	if s == nil {
		return
	}
	s.enqueueEvents(s.parser.Flush())
}

func (s *SessionState) startPaste() {
	if s == nil || s.inPaste {
		return
	}
	s.inPaste = true
	s.pasteBytes = 0
	s.pasteExceed = false
	s.pasteAborted = false
	s.pasteLines = nil
	s.pasteCur = nil
	s.pasteHasNewline = false
}

func (s *SessionState) abortPaste() {
	if s == nil || !s.inPaste {
		return
	}
	s.pasteBytes = 0
	s.pasteExceed = false
	s.pasteAborted = true
	s.pasteLines = nil
	s.pasteCur = nil
	s.pasteHasNewline = false
}

func (s *SessionState) resetPaste() {
	if s == nil {
		return
	}
	s.inPaste = false
	s.pasteBytes = 0
	s.pasteExceed = false
	s.pasteAborted = false
	s.pasteLines = nil
	s.pasteCur = nil
	s.pasteHasNewline = false
}

func (s *SessionState) enqueuePasteLine(text string, complete bool) {
	if s == nil {
		return
	}
	s.queuedPaste = append(s.queuedPaste, queuedPasteLine{text: text, complete: complete})
}

func (s *SessionState) popQueuedPaste() (queuedPasteLine, bool) {
	if s == nil || s.queuedPasteHead >= len(s.queuedPaste) {
		return queuedPasteLine{}, false
	}
	item := s.queuedPaste[s.queuedPasteHead]
	s.queuedPaste[s.queuedPasteHead] = queuedPasteLine{}
	s.queuedPasteHead++
	if s.queuedPasteHead >= len(s.queuedPaste) {
		s.queuedPaste = nil
		s.queuedPasteHead = 0
	}
	return item, true
}

func (s *SessionState) HasQueuedPaste() bool {
	return s != nil && s.queuedPasteHead < len(s.queuedPaste)
}

func (s *SessionState) ClearPasteQueue() {
	if s == nil {
		return
	}
	s.queuedPaste = nil
	s.queuedPasteHead = 0
}
