//go:build windows

package constellation

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/UserExistsError/conpty"
	"github.com/coder/websocket"
	"github.com/stretchr/testify/require"
)

func requireConPTY(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("実 ConPTY テストは -short では省略します")
	}
	if !conpty.IsConPtyAvailable() {
		t.Skip("この Windows では ConPTY を利用できません")
	}
	path, err := exec.LookPath("powershell.exe")
	if err != nil {
		t.Skip("powershell.exe がありません")
	}
	return path
}

func TestTerminalConPTYWebSocketEcho(t *testing.T) {
	powerShell := requireConPTY(t)
	config := TerminalConfig{
		Enabled: true,
		Token:   "conpty-secret",
		Shells: map[string]TerminalShellConfig{
			"powershell": {Command: []string{powerShell, "-NoLogo", "-NoProfile"}},
		},
		Scrollback: 100,
	}
	_, httpServer := newTerminalHTTPTestServer(t, config, nil)
	response, raw := terminalAPIRequest(t, httpServer.Client(), http.MethodPost,
		httpServer.URL+"/api/terminal/sessions", "conpty-secret", "", `{"shell":"powershell"}`)
	require.Equal(t, http.StatusCreated, response.StatusCode, string(raw))
	var summary terminalSessionSummary
	decodeJSON(t, raw, &summary)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") +
		"/api/terminal/ws?session=" + summary.ID + "&token=conpty-secret"
	connection, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{httpServer.URL}},
	})
	require.NoError(t, err)
	defer connection.CloseNow()
	const marker = "constellation-conpty-echo-ok"
	require.NoError(t, connection.Write(ctx, websocket.MessageText,
		mustTerminalControlJSON(t, terminalControlMessage{Type: "resize", Cols: 120, Rows: 30})))
	require.NoError(t, connection.Write(ctx, websocket.MessageBinary,
		[]byte("Write-Output '"+marker+"'; exit 0\r")))

	var output strings.Builder
	for !strings.Contains(output.String(), marker) {
		messageType, data, err := connection.Read(ctx)
		require.NoError(t, err, output.String())
		if messageType == websocket.MessageBinary {
			output.Write(data)
		}
	}
	require.Contains(t, output.String(), marker)
}

func mustTerminalControlJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	require.NoError(t, err)
	return raw
}

func TestTerminalConPTYServerCloseStopsChild(t *testing.T) {
	powerShell := requireConPTY(t)
	s := newServer(Config{}, io.Discard)
	session, err := s.terminal.create("powershell", TerminalShellConfig{
		Command: []string{powerShell, "-NoLogo", "-NoProfile", "-Command", "Start-Sleep -Seconds 300"},
	}, 10)
	require.NoError(t, err)
	require.Equal(t, "running", session.summary().Status)
	require.NoError(t, s.close())
	select {
	case <-session.done:
	case <-time.After(10 * time.Second):
		t.Fatal("serve 終了後も ConPTY 子プロセスが終了しません")
	}
	require.Equal(t, "terminated", session.summary().Status)
}
