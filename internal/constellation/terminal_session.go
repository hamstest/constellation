package constellation

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	terminalScrollbackBytesPerLine = 256
	terminalSubscriberBuffer       = 128
	terminalStopTimeout            = 5 * time.Second
)

var errTerminalUnsupported = errors.New("Web ターミナルはこの OS では利用できません")

type terminalProcess interface {
	io.Reader
	io.Writer
	Resize(cols, rows int) error
	Wait(context.Context) (int, error)
	Close() error
	PID() int
}

type terminalProcessStarter func(TerminalShellConfig) (terminalProcess, error)

// terminalByteRing は scrollback 行数を平均バイト数へ換算した上限付きバッファ。
// VT 出力の行境界を壊さず厳密に数えるより、切断耐性に必要な直近出力を低コストで保持する。
type terminalByteRing struct {
	max  int
	data []byte
}

func terminalScrollbackByteLimit(lines int) int {
	if lines <= 0 {
		lines = defaultTerminalScrollback
	}
	maxInt := int(^uint(0) >> 1)
	if lines > maxInt/terminalScrollbackBytesPerLine {
		return maxInt
	}
	return lines * terminalScrollbackBytesPerLine
}

func (r *terminalByteRing) append(data []byte) {
	if r.max <= 0 || len(data) == 0 {
		return
	}
	if len(data) >= r.max {
		r.data = append(r.data[:0], data[len(data)-r.max:]...)
		return
	}
	overflow := len(r.data) + len(data) - r.max
	if overflow > 0 {
		copy(r.data, r.data[overflow:])
		r.data = r.data[:len(r.data)-overflow]
	}
	r.data = append(r.data, data...)
}

func (r *terminalByteRing) bytes() []byte {
	return append([]byte(nil), r.data...)
}

type terminalSessionSummary struct {
	ID        string     `json:"id"`
	Shell     string     `json:"shell"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`
	Status    string     `json:"status"`
	ExitCode  *int       `json:"exit_code,omitempty"`
	Error     string     `json:"error,omitempty"`
	PID       int        `json:"pid,omitempty"`
}

type terminalSubscription struct {
	output <-chan []byte
	done   <-chan struct{}
}

type terminalSession struct {
	id        string
	shell     string
	startedAt time.Time
	process   terminalProcess

	mu              sync.Mutex
	status          string
	endedAt         *time.Time
	exitCode        *int
	processError    string
	stopRequested   bool
	buffer          terminalByteRing
	subscribers     map[chan []byte]struct{}
	writeMu         sync.Mutex
	closeProcessOne sync.Once
	done            chan struct{}
	readDone        chan struct{}
}

func newTerminalSession(
	id, shell string,
	process terminalProcess,
	scrollback int,
	startedAt time.Time,
) *terminalSession {
	session := &terminalSession{
		id:          id,
		shell:       shell,
		startedAt:   startedAt,
		process:     process,
		status:      "running",
		buffer:      terminalByteRing{max: terminalScrollbackByteLimit(scrollback)},
		subscribers: map[chan []byte]struct{}{},
		done:        make(chan struct{}),
		readDone:    make(chan struct{}),
	}
	go session.readOutput()
	go session.wait()
	return session
}

func (s *terminalSession) readOutput() {
	defer close(s.readDone)
	buffer := make([]byte, 32*1024)
	for {
		count, err := s.process.Read(buffer)
		if count > 0 {
			s.publish(buffer[:count])
		}
		if err != nil {
			return
		}
	}
}

func (s *terminalSession) publish(data []byte) {
	chunk := append([]byte(nil), data...)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.buffer.append(chunk)
	for subscriber := range s.subscribers {
		select {
		case subscriber <- chunk:
		default:
			delete(s.subscribers, subscriber)
			close(subscriber)
		}
	}
}

func (s *terminalSession) wait() {
	exitCode, waitErr := s.process.Wait(context.Background())

	// ConPTY の出力 Read はプロセス終了だけでは解除されない。正常終了を含め、
	// Wait が戻った直後に必ず Close してから read goroutine の終了を待つ。
	closeErr := s.closeProcess()
	<-s.readDone

	now := time.Now().UTC()
	s.mu.Lock()
	if s.stopRequested {
		s.status = "terminated"
	} else if waitErr != nil {
		s.status = "failed"
	} else {
		s.status = "exited"
	}
	s.endedAt = &now
	if waitErr == nil {
		code := exitCode
		s.exitCode = &code
	}
	if waitErr != nil {
		s.processError = waitErr.Error()
	} else if closeErr != nil {
		s.processError = closeErr.Error()
	}
	s.mu.Unlock()
	close(s.done)
}

func (s *terminalSession) closeProcess() error {
	var result error
	s.closeProcessOne.Do(func() {
		result = s.process.Close()
	})
	return result
}

func (s *terminalSession) requestStop() {
	s.mu.Lock()
	s.stopRequested = true
	s.mu.Unlock()
	_ = s.closeProcess()
}

func (s *terminalSession) waitStopped() error {
	select {
	case <-s.done:
		return nil
	case <-time.After(terminalStopTimeout):
		return errors.New("ターミナルプロセスの終了を待ち切れませんでした")
	}
}

func (s *terminalSession) stop() error {
	s.requestStop()
	return s.waitStopped()
}

func (s *terminalSession) write(data []byte) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.process.Write(data)
	return err
}

func (s *terminalSession) resize(cols, rows int) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.process.Resize(cols, rows)
}

func (s *terminalSession) subscribe() ([]byte, terminalSubscription, func()) {
	output := make(chan []byte, terminalSubscriberBuffer)
	s.mu.Lock()
	replay := s.buffer.bytes()
	s.subscribers[output] = struct{}{}
	s.mu.Unlock()
	unsubscribe := func() {
		s.mu.Lock()
		if _, ok := s.subscribers[output]; ok {
			delete(s.subscribers, output)
			close(output)
		}
		s.mu.Unlock()
	}
	return replay, terminalSubscription{output: output, done: s.done}, unsubscribe
}

func (s *terminalSession) summary() terminalSessionSummary {
	s.mu.Lock()
	defer s.mu.Unlock()
	return terminalSessionSummary{
		ID: s.id, Shell: s.shell, StartedAt: s.startedAt, EndedAt: s.endedAt,
		Status: s.status, ExitCode: s.exitCode, Error: s.processError, PID: s.process.PID(),
	}
}

type terminalManager struct {
	mu       sync.Mutex
	sessions map[string]*terminalSession
	start    terminalProcessStarter
	closed   bool
}

func newTerminalManager(start terminalProcessStarter) *terminalManager {
	if start == nil {
		start = startTerminalProcess
	}
	return &terminalManager{sessions: map[string]*terminalSession{}, start: start}
}

func (m *terminalManager) create(
	shellName string,
	shell TerminalShellConfig,
	scrollback int,
) (*terminalSession, error) {
	shellName = strings.TrimSpace(shellName)
	if shellName == "" {
		return nil, errors.New("shell が必要です")
	}
	if len(shell.Command) == 0 || strings.TrimSpace(shell.Command[0]) == "" {
		return nil, errors.New("terminal.shells の command が空です")
	}
	process, err := m.start(shell)
	if err != nil {
		return nil, err
	}
	id, err := newTerminalSessionID()
	if err != nil {
		_ = process.Close()
		return nil, err
	}
	session := newTerminalSession(id, shellName, process, scrollback, time.Now().UTC())
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		_ = session.stop()
		return nil, errors.New("ターミナルセッション管理は終了済みです")
	}
	m.sessions[id] = session
	m.mu.Unlock()
	return session, nil
}

func newTerminalSessionID() (string, error) {
	random := make([]byte, 16)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	return hex.EncodeToString(random), nil
}

func (m *terminalManager) get(id string) (*terminalSession, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	session, ok := m.sessions[id]
	return session, ok
}

func (m *terminalManager) list() []terminalSessionSummary {
	m.mu.Lock()
	sessions := make([]*terminalSession, 0, len(m.sessions))
	for _, session := range m.sessions {
		sessions = append(sessions, session)
	}
	m.mu.Unlock()
	summaries := make([]terminalSessionSummary, 0, len(sessions))
	for _, session := range sessions {
		summaries = append(summaries, session.summary())
	}
	sort.Slice(summaries, func(i, j int) bool {
		return summaries[i].StartedAt.After(summaries[j].StartedAt)
	})
	return summaries
}

func (m *terminalManager) remove(id string) (*terminalSession, bool) {
	m.mu.Lock()
	session, ok := m.sessions[id]
	if ok {
		delete(m.sessions, id)
	}
	m.mu.Unlock()
	return session, ok
}

func (m *terminalManager) close() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	sessions := make([]*terminalSession, 0, len(m.sessions))
	for _, session := range m.sessions {
		sessions = append(sessions, session)
	}
	m.mu.Unlock()

	for _, session := range sessions {
		session.requestStop()
	}
	var result error
	for _, session := range sessions {
		if err := session.waitStopped(); err != nil && result == nil {
			result = err
		}
	}
	return result
}
