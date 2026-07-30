package constellation

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"
)

const (
	terminalWebSocketAuthTimeout = 10 * time.Second
	terminalWebSocketReadLimit   = 1 << 20
)

type terminalCreateRequest struct {
	Shell   string `json:"shell"`
	Profile string `json:"profile,omitempty"`
}

type terminalControlMessage struct {
	Type  string `json:"type"`
	Token string `json:"token,omitempty"`
	Cols  int    `json:"cols,omitempty"`
	Rows  int    `json:"rows,omitempty"`
}

type terminalExitMessage struct {
	Type     string `json:"type"`
	Status   string `json:"status"`
	ExitCode *int   `json:"exit_code,omitempty"`
	Error    string `json:"error,omitempty"`
}

func validateTerminalServeConfig(config TerminalConfig) error {
	if config.Enabled && strings.TrimSpace(config.Token) == "" {
		return newError("serve", "terminal.enabled=true のとき terminal.token が必要です")
	}
	return nil
}

func (s *server) handleTerminalSessions(w http.ResponseWriter, r *http.Request) {
	config, err := s.authorizeTerminalRequest(r)
	if err != nil {
		respondError(w, "", err)
		return
	}
	if isMutationMethod(r.Method) {
		if err := s.validateMutationRequest(r); err != nil {
			respondError(w, "", err)
			return
		}
	}
	switch r.Method {
	case http.MethodGet:
		respondJSON(w, http.StatusOK, s.terminal.list())
	case http.MethodPost:
		var body terminalCreateRequest
		if err := decodeBody(r, &body); err != nil {
			badRequest(w, err)
			return
		}
		if strings.TrimSpace(body.Profile) != "" {
			badRequest(w, newError("terminal",
				"terminal session の profile は使用できません。shell を指定してください"))
			return
		}
		shellName := strings.TrimSpace(body.Shell)
		if shellName == "" {
			badRequest(w, newError("terminal", "shell が必要です"))
			return
		}
		shell, ok := config.Shells[shellName]
		if !ok {
			unprocessable(w, newError("terminal", "terminal.shells に %s がありません", shellName))
			return
		}
		session, err := s.terminal.create(shellName, shell, config.Scrollback)
		if err != nil {
			s.respondTerminalStartError(w, err)
			return
		}
		respondJSON(w, http.StatusCreated, session.summary())
	default:
		respondError(w, "", boundaryError(http.StatusMethodNotAllowed, "method_not_allowed",
			newError("terminal", "%s は %s に対応していません", r.URL.Path, r.Method)))
	}
}

func (s *server) respondTerminalStartError(w http.ResponseWriter, err error) {
	if errors.Is(err, errTerminalUnsupported) {
		respondError(w, "", boundaryError(http.StatusNotImplemented, "terminal_unsupported", err))
		return
	}
	respondError(w, "", boundaryError(http.StatusUnprocessableEntity, "terminal_start_failed",
		newError("terminal", "シェルを起動できません: %v", err)))
}

func (s *server) handleTerminalSessionDelete(w http.ResponseWriter, r *http.Request) {
	if _, err := s.authorizeTerminalRequest(r); err != nil {
		respondError(w, "", err)
		return
	}
	if err := s.validateMutationRequest(r); err != nil {
		respondError(w, "", err)
		return
	}
	id := strings.TrimSpace(strings.TrimPrefix(r.URL.Path, "/api/terminal/sessions/"))
	if id == "" || strings.Contains(id, "/") {
		badRequest(w, newError("terminal", "session id が必要です"))
		return
	}
	session, ok := s.terminal.remove(id)
	if !ok {
		respondError(w, "", boundaryError(http.StatusNotFound, "not_found",
			newError("terminal", "セッションがありません: %s", id)))
		return
	}
	if err := session.stop(); err != nil {
		respondError(w, "", err)
		return
	}
	respondJSON(w, http.StatusOK, session.summary())
}

func (s *server) authorizeTerminalRequest(r *http.Request) (TerminalConfig, error) {
	config := s.config().Terminal.normalized()
	if !config.Enabled {
		return config, boundaryError(http.StatusForbidden, "terminal_disabled",
			newError("terminal", "Web ターミナルは無効です"))
	}
	token, supplied := terminalRequestToken(r)
	if !supplied || !terminalTokensEqual(config.Token, token) {
		return config, boundaryError(http.StatusUnauthorized, "terminal_unauthorized",
			newError("terminal", "ターミナルトークンが一致しません"))
	}
	return config, nil
}

func terminalRequestToken(r *http.Request) (string, bool) {
	authorization := strings.TrimSpace(r.Header.Get("Authorization"))
	if authorization != "" {
		parts := strings.SplitN(authorization, " ", 2)
		if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
			return parts[1], true
		}
		return "", true
	}
	if values, ok := r.Header["X-Constellation-Terminal-Token"]; ok {
		if len(values) == 0 {
			return "", true
		}
		return values[0], true
	}
	if values, ok := r.URL.Query()["token"]; ok {
		if len(values) == 0 {
			return "", true
		}
		return values[0], true
	}
	return "", false
}

func terminalTokensEqual(expected, actual string) bool {
	expectedHash := sha256.Sum256([]byte(expected))
	actualHash := sha256.Sum256([]byte(actual))
	return subtle.ConstantTimeCompare(expectedHash[:], actualHash[:]) == 1
}

func (s *server) handleTerminalWebSocket(w http.ResponseWriter, r *http.Request) {
	config := s.config().Terminal.normalized()
	if !config.Enabled {
		respondError(w, "", boundaryError(http.StatusForbidden, "terminal_disabled",
			newError("terminal", "Web ターミナルは無効です")))
		return
	}

	token, tokenSupplied := terminalRequestToken(r)
	if tokenSupplied && !terminalTokensEqual(config.Token, token) {
		respondError(w, "", boundaryError(http.StatusUnauthorized, "terminal_unauthorized",
			newError("terminal", "ターミナルトークンが一致しません")))
		return
	}
	if err := s.validateMutationRequest(r); err != nil {
		respondError(w, "", err)
		return
	}
	sessionID := strings.TrimSpace(r.URL.Query().Get("session"))
	if sessionID == "" {
		badRequest(w, newError("terminal", "session が必要です"))
		return
	}
	if tokenSupplied {
		if _, ok := s.terminal.get(sessionID); !ok {
			respondError(w, "", boundaryError(http.StatusNotFound, "not_found",
				newError("terminal", "セッションがありません: %s", sessionID)))
			return
		}
	}

	connection, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer connection.CloseNow()
	connection.SetReadLimit(terminalWebSocketReadLimit)

	if !tokenSupplied {
		if err := authenticateTerminalWebSocket(r.Context(), connection, config.Token); err != nil {
			_ = connection.Close(websocket.StatusPolicyViolation, "unauthorized")
			return
		}
	}
	session, ok := s.terminal.get(sessionID)
	if !ok {
		_ = connection.Close(websocket.StatusPolicyViolation, "session not found")
		return
	}

	replay, subscription, unsubscribe := session.subscribe()
	defer unsubscribe()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	failures := make(chan error, 2)
	go func() {
		failures <- writeTerminalWebSocket(ctx, connection, replay, subscription, session)
	}()
	go func() {
		failures <- readTerminalWebSocket(ctx, connection, session, config.Token)
	}()
	err = <-failures
	cancel()
	if err == nil || websocket.CloseStatus(err) == websocket.StatusNormalClosure {
		_ = connection.Close(websocket.StatusNormalClosure, "")
		return
	}
	_ = connection.Close(websocket.StatusGoingAway, "terminal detached")
}

func authenticateTerminalWebSocket(
	parent context.Context,
	connection *websocket.Conn,
	expectedToken string,
) error {
	ctx, cancel := context.WithTimeout(parent, terminalWebSocketAuthTimeout)
	defer cancel()
	messageType, data, err := connection.Read(ctx)
	if err != nil {
		return err
	}
	if messageType != websocket.MessageText {
		return errors.New("最初の WebSocket メッセージは auth 制御メッセージである必要があります")
	}
	var message terminalControlMessage
	if err := json.Unmarshal(data, &message); err != nil {
		return err
	}
	if message.Type != "auth" || !terminalTokensEqual(expectedToken, message.Token) {
		return errors.New("ターミナルトークンが一致しません")
	}
	return nil
}

func writeTerminalWebSocket(
	ctx context.Context,
	connection *websocket.Conn,
	replay []byte,
	subscription terminalSubscription,
	session *terminalSession,
) error {
	if len(replay) > 0 {
		if err := connection.Write(ctx, websocket.MessageBinary, replay); err != nil {
			return err
		}
	}
	for {
		select {
		case data, ok := <-subscription.output:
			if !ok {
				return errors.New("WebSocket クライアントへの出力が追いつきません")
			}
			if err := connection.Write(ctx, websocket.MessageBinary, data); err != nil {
				return err
			}
		case <-subscription.done:
			summary := session.summary()
			return writeTerminalWebSocketJSON(ctx, connection, terminalExitMessage{
				Type: "exit", Status: summary.Status, ExitCode: summary.ExitCode, Error: summary.Error,
			})
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func readTerminalWebSocket(
	ctx context.Context,
	connection *websocket.Conn,
	session *terminalSession,
	expectedToken string,
) error {
	for {
		messageType, data, err := connection.Read(ctx)
		if err != nil {
			return err
		}
		switch messageType {
		case websocket.MessageBinary:
			if err := session.write(data); err != nil {
				return err
			}
		case websocket.MessageText:
			var message terminalControlMessage
			if err := json.Unmarshal(data, &message); err != nil {
				return fmt.Errorf("ターミナル制御メッセージを読めません: %w", err)
			}
			switch message.Type {
			case "resize":
				if message.Cols < 2 || message.Cols > 1000 || message.Rows < 1 || message.Rows > 1000 {
					return errors.New("resize の cols / rows が範囲外です")
				}
				if err := session.resize(message.Cols, message.Rows); err != nil {
					return err
				}
			case "ping":
				if err := writeTerminalWebSocketJSON(ctx, connection,
					terminalControlMessage{Type: "pong"}); err != nil {
					return err
				}
			case "auth":
				if !terminalTokensEqual(expectedToken, message.Token) {
					return errors.New("ターミナルトークンが一致しません")
				}
			default:
				return fmt.Errorf("未知のターミナル制御メッセージです: %s", message.Type)
			}
		default:
			return errors.New("未対応の WebSocket メッセージ形式です")
		}
	}
}

func writeTerminalWebSocketJSON(ctx context.Context, connection *websocket.Conn, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return connection.Write(ctx, websocket.MessageText, data)
}
