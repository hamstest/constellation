package constellation

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/require"
)

type fakeTerminalWait struct {
	code int
	err  error
}

type fakeTerminalProcess struct {
	reader *io.PipeReader
	writer *io.PipeWriter
	echo   bool

	finishOnce sync.Once
	closeOnce  sync.Once
	wait       chan fakeTerminalWait
	closed     chan struct{}

	mu         sync.Mutex
	writes     [][]byte
	resizes    [][2]int
	closeCount int
}

func newFakeTerminalProcess(echo bool) *fakeTerminalProcess {
	reader, writer := io.Pipe()
	return &fakeTerminalProcess{
		reader: reader, writer: writer, echo: echo,
		wait: make(chan fakeTerminalWait, 1), closed: make(chan struct{}),
	}
}

func (p *fakeTerminalProcess) Read(data []byte) (int, error) {
	return p.reader.Read(data)
}

func (p *fakeTerminalProcess) Write(data []byte) (int, error) {
	copyData := append([]byte(nil), data...)
	p.mu.Lock()
	p.writes = append(p.writes, copyData)
	p.mu.Unlock()
	if p.echo {
		return p.writer.Write(copyData)
	}
	return len(data), nil
}

func (p *fakeTerminalProcess) Resize(cols, rows int) error {
	p.mu.Lock()
	p.resizes = append(p.resizes, [2]int{cols, rows})
	p.mu.Unlock()
	return nil
}

func (p *fakeTerminalProcess) Wait(ctx context.Context) (int, error) {
	select {
	case result := <-p.wait:
		return result.code, result.err
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

func (p *fakeTerminalProcess) Close() error {
	p.closeOnce.Do(func() {
		p.mu.Lock()
		p.closeCount++
		p.mu.Unlock()
		p.finish(1, nil)
		_ = p.writer.Close()
		close(p.closed)
	})
	return nil
}

func (p *fakeTerminalProcess) PID() int {
	return 4242
}

func (p *fakeTerminalProcess) emit(data string) error {
	_, err := p.writer.Write([]byte(data))
	return err
}

func (p *fakeTerminalProcess) finish(code int, err error) {
	p.finishOnce.Do(func() {
		p.wait <- fakeTerminalWait{code: code, err: err}
	})
}

func (p *fakeTerminalProcess) resizeSeen(cols, rows int) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, size := range p.resizes {
		if size == [2]int{cols, rows} {
			return true
		}
	}
	return false
}

func (p *fakeTerminalProcess) closes() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closeCount
}

func TestTerminalByteRingKeepsNewestBytes(t *testing.T) {
	ring := terminalByteRing{max: 5}
	ring.append([]byte("abc"))
	ring.append([]byte("defg"))
	require.Equal(t, []byte("cdefg"), ring.bytes())
	ring.append([]byte("0123456789"))
	require.Equal(t, []byte("56789"), ring.bytes())
}

func TestTerminalSessionSurvivesDetachAndReplaysBuffer(t *testing.T) {
	process := newFakeTerminalProcess(false)
	manager := newTerminalManager(func(TerminalShellConfig) (terminalProcess, error) {
		return process, nil
	})
	t.Cleanup(func() { require.NoError(t, manager.close()) })
	session, err := manager.create("shell", TerminalShellConfig{Command: []string{"fake"}}, 10)
	require.NoError(t, err)
	require.NoError(t, process.emit("before-detach"))

	require.Eventually(t, func() bool {
		replay, _, unsubscribe := session.subscribe()
		unsubscribe()
		return strings.Contains(string(replay), "before-detach")
	}, time.Second, 10*time.Millisecond)

	_, _, detach := session.subscribe()
	detach()
	require.Equal(t, "running", session.summary().Status)
	require.NoError(t, process.emit("-after-detach"))

	require.Eventually(t, func() bool {
		replay, _, unsubscribe := session.subscribe()
		unsubscribe()
		return strings.Contains(string(replay), "before-detach-after-detach")
	}, time.Second, 10*time.Millisecond)

	process.finish(0, nil)
	require.NoError(t, session.waitStopped())
	require.Equal(t, "exited", session.summary().Status)
	require.Equal(t, 1, process.closes(), "正常終了後も Close は 1 回必ず呼ばれる")
	require.Len(t, manager.list(), 1, "終了済みセッションも一覧と再生用バッファに残す")
}

func newTerminalHTTPTestServer(
	t *testing.T,
	config TerminalConfig,
	manager *terminalManager,
) (*server, *httptest.Server) {
	t.Helper()
	s := newServer(Config{Terminal: config}, io.Discard)
	if manager != nil {
		s.terminal = manager
	}
	httpServer := httptest.NewUnstartedServer(s.handler())
	s.listenAddr = httpServer.Listener.Addr().String()
	httpServer.Start()
	t.Cleanup(func() {
		httpServer.Close()
		require.NoError(t, s.close())
	})
	return s, httpServer
}

func terminalAPIRequest(
	t *testing.T,
	client *http.Client,
	method, url, token, origin, body string,
) (*http.Response, []byte) {
	t.Helper()
	request, err := http.NewRequest(method, url, strings.NewReader(body))
	require.NoError(t, err)
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	if origin != "" {
		request.Header.Set("Origin", origin)
	}
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := client.Do(request)
	require.NoError(t, err)
	raw := readHTTPResponse(t, response)
	return response, raw
}

func TestTerminalAuthorizationClassifiesTokenAndOriginFailures(t *testing.T) {
	config := TerminalConfig{
		Enabled: true, Token: "correct", Shells: map[string]TerminalShellConfig{}, Scrollback: 10,
	}
	_, httpServer := newTerminalHTTPTestServer(t, config, nil)

	response, raw := terminalAPIRequest(t, httpServer.Client(), http.MethodGet,
		httpServer.URL+"/api/terminal/sessions", "wrong", "", "")
	var failure actionResult
	decodeJSON(t, raw, &failure)
	require.Equal(t, http.StatusUnauthorized, response.StatusCode)
	require.Equal(t, "terminal_unauthorized", failure.Code)

	request, err := http.NewRequest(http.MethodGet,
		httpServer.URL+"/api/terminal/ws?session=missing&token=correct", nil)
	require.NoError(t, err)
	request.Header.Set("Origin", "https://attacker.example")
	response, err = httpServer.Client().Do(request)
	require.NoError(t, err)
	raw = readHTTPResponse(t, response)
	decodeJSON(t, raw, &failure)
	require.Equal(t, http.StatusForbidden, response.StatusCode)
	require.Equal(t, "invalid_origin", failure.Code)
}

func TestTerminalWebSocketTrustedHostValidation(t *testing.T) {
	config := TerminalConfig{Enabled: true, Token: "correct", Shells: map[string]TerminalShellConfig{}, Scrollback: 10}
	server, _ := newTerminalHTTPTestServer(t, config, nil)
	server.setConfig(Config{Serve: ServeConfig{TrustedHosts: []string{"console.example"}}, Terminal: config})

	request := httptest.NewRequest(http.MethodGet, "/api/terminal/ws?session=missing&token=correct", nil)
	request.Host = "CONSOLE.example:8443"
	request.Header.Set("Origin", "http://console.example:8080")
	recorder := httptest.NewRecorder()
	server.handleTerminalWebSocket(recorder, request)
	var failure actionResult
	decodeJSON(t, recorder.Body.Bytes(), &failure)
	require.Equal(t, http.StatusNotFound, recorder.Code)
	require.NotEqual(t, "invalid_host", failure.Code)
	require.NotEqual(t, "invalid_origin", failure.Code)

	request = httptest.NewRequest(http.MethodGet, "/api/terminal/ws?session=missing&token=correct", nil)
	request.Host = "other.example:8443"
	request.Header.Set("Origin", "https://console.example")
	recorder = httptest.NewRecorder()
	server.handleTerminalWebSocket(recorder, request)
	decodeJSON(t, recorder.Body.Bytes(), &failure)
	require.Equal(t, http.StatusForbidden, recorder.Code)
	require.Equal(t, "invalid_host", failure.Code)
}

func TestTerminalDisabledPrecedesTokenValidation(t *testing.T) {
	_, httpServer := newTerminalHTTPTestServer(t, TerminalConfig{}, nil)
	response, raw := terminalAPIRequest(t, httpServer.Client(), http.MethodGet,
		httpServer.URL+"/api/terminal/sessions", "wrong", "", "")
	var failure actionResult
	decodeJSON(t, raw, &failure)
	require.Equal(t, http.StatusForbidden, response.StatusCode)
	require.Equal(t, "terminal_disabled", failure.Code)
}

func TestTerminalConfigAPIHidesAndPreservesToken(t *testing.T) {
	home, document := validValidationConfig(t)
	writeValidationConfig(t, home, document)
	config, err := LoadConfig(home)
	require.NoError(t, err)
	s := newServer(config, io.Discard)
	httpServer := httptest.NewUnstartedServer(s.handler())
	s.listenAddr = httpServer.Listener.Addr().String()
	httpServer.Start()
	t.Cleanup(func() {
		httpServer.Close()
		require.NoError(t, s.close())
	})

	payload := `{
		"terminal": {
			"enabled": true,
			"token": "setting-secret",
			"shells": {"shell": {"command": ["powershell.exe", "-NoLogo"], "cwd": ""}},
			"scrollback": 321
		}
	}`
	response, raw := terminalAPIRequest(t, httpServer.Client(), http.MethodPut,
		httpServer.URL+"/api/config", "", "", payload)
	require.Equal(t, http.StatusOK, response.StatusCode, string(raw))
	require.NotContains(t, string(raw), "setting-secret")
	var view configView
	decodeJSON(t, raw, &view)
	require.True(t, view.Terminal.Enabled)
	require.True(t, view.Terminal.TokenSet)
	require.Equal(t, 321, view.Terminal.Scrollback)

	saved, err := LoadConfig(home)
	require.NoError(t, err)
	require.Equal(t, "setting-secret", saved.Terminal.Token)

	payload = `{
		"terminal": {
			"enabled": true,
			"token": "",
			"shells": {"shell": {"command": ["powershell.exe", "-NoLogo"], "cwd": ""}},
			"scrollback": 654
		}
	}`
	response, raw = terminalAPIRequest(t, httpServer.Client(), http.MethodPut,
		httpServer.URL+"/api/config", "", "", payload)
	require.Equal(t, http.StatusOK, response.StatusCode, string(raw))
	saved, err = LoadConfig(home)
	require.NoError(t, err)
	require.Equal(t, "setting-secret", saved.Terminal.Token)
	require.Equal(t, 654, saved.Terminal.Scrollback)
}

func TestTerminalWebSocketRoundTripDetachAndReplay(t *testing.T) {
	var processesMu sync.Mutex
	var processes []*fakeTerminalProcess
	manager := newTerminalManager(func(TerminalShellConfig) (terminalProcess, error) {
		process := newFakeTerminalProcess(true)
		processesMu.Lock()
		processes = append(processes, process)
		processesMu.Unlock()
		return process, nil
	})
	config := TerminalConfig{
		Enabled: true,
		Token:   "secret",
		Shells: map[string]TerminalShellConfig{
			"shell": {Command: []string{"fake"}},
		},
		Scrollback: 10,
	}
	_, httpServer := newTerminalHTTPTestServer(t, config, manager)
	response, raw := terminalAPIRequest(t, httpServer.Client(), http.MethodPost,
		httpServer.URL+"/api/terminal/sessions", "secret", "", `{"profile":"shell"}`)
	require.Equal(t, http.StatusBadRequest, response.StatusCode, string(raw))
	require.Contains(t, string(raw), "shell を指定してください")

	response, raw = terminalAPIRequest(t, httpServer.Client(), http.MethodPost,
		httpServer.URL+"/api/terminal/sessions", "secret", "", `{"shell":"shell"}`)
	require.Equal(t, http.StatusCreated, response.StatusCode, string(raw))
	var summary terminalSessionSummary
	decodeJSON(t, raw, &summary)
	require.NotEmpty(t, summary.ID)

	processesMu.Lock()
	process := processes[0]
	processesMu.Unlock()
	require.NoError(t, process.emit("replay-before"))

	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") +
		"/api/terminal/ws?session=" + summary.ID + "&token=secret"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	connection, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{httpServer.URL}},
	})
	require.NoError(t, err)
	messageType, data, err := connection.Read(ctx)
	require.NoError(t, err)
	require.Equal(t, websocket.MessageBinary, messageType)
	require.Contains(t, string(data), "replay-before")

	require.NoError(t, connection.Write(ctx, websocket.MessageBinary, []byte("-roundtrip")))
	messageType, data, err = connection.Read(ctx)
	require.NoError(t, err)
	require.Equal(t, websocket.MessageBinary, messageType)
	require.Contains(t, string(data), "-roundtrip")
	require.NoError(t, connection.Write(ctx, websocket.MessageText,
		[]byte(`{"type":"resize","cols":120,"rows":30}`)))
	require.Eventually(t, func() bool { return process.resizeSeen(120, 30) }, time.Second, 10*time.Millisecond)
	require.NoError(t, connection.Write(ctx, websocket.MessageText, []byte(`{"type":"ping"}`)))
	messageType, data, err = connection.Read(ctx)
	require.NoError(t, err)
	require.Equal(t, websocket.MessageText, messageType)
	require.JSONEq(t, `{"type":"pong"}`, string(data))
	require.NoError(t, connection.Close(websocket.StatusNormalClosure, "detach"))

	require.Equal(t, "running", manager.list()[0].Status, "WS 切断でプロセスを終了しない")

	wsURL = "ws" + strings.TrimPrefix(httpServer.URL, "http") +
		"/api/terminal/ws?session=" + summary.ID
	connection, _, err = websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{httpServer.URL}},
	})
	require.NoError(t, err)
	auth, err := json.Marshal(terminalControlMessage{Type: "auth", Token: "secret"})
	require.NoError(t, err)
	require.NoError(t, connection.Write(ctx, websocket.MessageText, auth))
	messageType, data, err = connection.Read(ctx)
	require.NoError(t, err)
	require.Equal(t, websocket.MessageBinary, messageType)
	require.Contains(t, string(data), "replay-before-roundtrip")
	require.NoError(t, connection.Close(websocket.StatusNormalClosure, "done"))

	response, raw = terminalAPIRequest(t, httpServer.Client(), http.MethodDelete,
		httpServer.URL+"/api/terminal/sessions/"+summary.ID, "secret", "", "")
	require.Equal(t, http.StatusOK, response.StatusCode, string(raw))
	require.Equal(t, 1, process.closes())
	require.Empty(t, manager.list())
}

func TestTerminalServerCloseStopsAllSessions(t *testing.T) {
	processes := []*fakeTerminalProcess{newFakeTerminalProcess(false), newFakeTerminalProcess(false)}
	next := 0
	manager := newTerminalManager(func(TerminalShellConfig) (terminalProcess, error) {
		process := processes[next]
		next++
		return process, nil
	})
	for range processes {
		_, err := manager.create("shell", TerminalShellConfig{Command: []string{"fake"}}, 10)
		require.NoError(t, err)
	}
	s := newServer(Config{}, io.Discard)
	s.terminal = manager
	require.NoError(t, s.close())
	for _, process := range processes {
		require.Equal(t, 1, process.closes())
		select {
		case <-process.closed:
		default:
			t.Fatal("serve 終了時に子プロセスが閉じられていません")
		}
	}
}
