package constellation

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func newSecurityTestServer(t *testing.T) (*server, *httptest.Server) {
	t.Helper()
	home := t.TempDir()
	cfg, err := LoadConfig(home)
	if err != nil {
		t.Fatal(err)
	}
	s := newServer(cfg, io.Discard)
	httpServer := httptest.NewUnstartedServer(s.handler())
	s.listenAddr = httpServer.Listener.Addr().String()
	httpServer.Start()
	t.Cleanup(httpServer.Close)
	return s, httpServer
}

func readHTTPResponse(t *testing.T, response *http.Response) []byte {
	t.Helper()
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestServeSecurityHeaders(t *testing.T) {
	_, httpServer := newSecurityTestServer(t)
	response, err := httpServer.Client().Get(httpServer.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	_ = readHTTPResponse(t, response)
	for name, want := range map[string]string{
		"Content-Security-Policy": "default-src 'self'; connect-src 'self' ws: wss:; frame-ancestors 'none'",
		"X-Content-Type-Options":  "nosniff",
		"Referrer-Policy":         "no-referrer",
	} {
		if got := response.Header.Get(name); got != want {
			t.Fatalf("%s=%q, want %q", name, got, want)
		}
	}
}

func TestServeMutationOriginAndHostValidation(t *testing.T) {
	_, httpServer := newSecurityTestServer(t)
	tests := []struct {
		name   string
		origin string
		host   string
		want   int
		code   string
	}{
		{name: "origin absent", want: http.StatusOK},
		{name: "loopback origin", origin: httpServer.URL, want: http.StatusOK},
		{name: "external origin", origin: "https://attacker.example", want: http.StatusForbidden, code: "invalid_origin"},
		{name: "rebound host", host: "attacker.example", want: http.StatusForbidden, code: "invalid_host"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request, err := http.NewRequest(http.MethodPost, httpServer.URL+"/api/autopilot",
				strings.NewReader(`{"on":false}`))
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Content-Type", "application/json")
			if test.origin != "" {
				request.Header.Set("Origin", test.origin)
			}
			if test.host != "" {
				request.Host = test.host
			}
			response, err := httpServer.Client().Do(request)
			if err != nil {
				t.Fatal(err)
			}
			raw := readHTTPResponse(t, response)
			if response.StatusCode != test.want {
				t.Fatalf("status=%d body=%s", response.StatusCode, raw)
			}
			if test.code != "" {
				var failure actionResult
				decodeJSON(t, raw, &failure)
				if failure.Code != test.code {
					t.Fatalf("code=%q body=%s", failure.Code, raw)
				}
			}
		})
	}
}

func TestServeTrustedHostsAllowPostWithCaseAndPort(t *testing.T) {
	_, httpServer := newSecurityTestServer(t)
	server := newServer(Config{Serve: ServeConfig{TrustedHosts: []string{"console.example"}}}, io.Discard)
	server.listenAddr = httpServer.Listener.Addr().String()
	trustedServer := httptest.NewServer(server.handler())
	t.Cleanup(trustedServer.Close)

	request, err := http.NewRequest(http.MethodPost, trustedServer.URL+"/api/autopilot", strings.NewReader(`{"on":false}`))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", "https://CONSOLE.example:443")
	request.Host = "Console.Example:8443"
	response, err := trustedServer.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.StatusCode, readHTTPResponse(t, response))
	}
	_ = readHTTPResponse(t, response)
}

func TestServeBodyLimitReturns413(t *testing.T) {
	_, httpServer := newSecurityTestServer(t)
	body := `{"on":true,"padding":"` + strings.Repeat("x", serveRequestBodyMaxBytes) + `"}`
	response, err := httpServer.Client().Post(httpServer.URL+"/api/autopilot", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	raw := readHTTPResponse(t, response)
	var failure actionResult
	decodeJSON(t, raw, &failure)
	if response.StatusCode != http.StatusRequestEntityTooLarge || failure.Code != "body_too_large" {
		t.Fatalf("status=%d response=%s", response.StatusCode, raw)
	}
}

func TestServeHTTPErrorClassification(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"malformed", boundaryError(http.StatusBadRequest, "malformed_json", errors.New("bad")), 400, "malformed_json"},
		{"missing", newError("show", "依頼がありません: T-9999"), 404, "not_found"},
		{"invalid", newError("review", "--verdict は pass / fail のいずれかです: x"), 422, "invalid_value"},
		{"conflict", newExitError("state", 2, "保留"), 409, "prerequisite_not_met"},
		{"too large", boundaryError(http.StatusRequestEntityTooLarge, "body_too_large", errors.New("large")), 413, "body_too_large"},
		{"internal", errors.New("boom"), 500, "internal_error"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			status, code := classifyHTTPError(test.err)
			if status != test.status || code != test.code {
				t.Fatalf("got %d/%s want %d/%s", status, code, test.status, test.code)
			}
		})
	}
}

func TestServeUnknownAPIReturnsJSON404(t *testing.T) {
	_, httpServer := newSecurityTestServer(t)
	response, err := httpServer.Client().Get(httpServer.URL + "/api/no-such-route")
	if err != nil {
		t.Fatal(err)
	}
	raw := readHTTPResponse(t, response)
	var failure actionResult
	decodeJSON(t, raw, &failure)
	if response.StatusCode != http.StatusNotFound || failure.Code != "route_not_found" {
		t.Fatalf("status=%d body=%s", response.StatusCode, raw)
	}
}

func TestAutopilotCircuitBreakerTransitions(t *testing.T) {
	cfg := Config{AutopilotMaxConsecutiveFailures: 2, Serve: ServeConfig{}}
	s := newServer(cfg, io.Discard)
	state := s.setAutopilotHuman(true)
	if !state.On || state.ConsecutiveFailures != 0 {
		t.Fatalf("ON: %+v", state)
	}

	state, stopped := s.recordAutopilotPass(ReconcileSummary{Failed: 1}, nil, "失敗: first\n", time.Unix(10, 0).UTC())
	if stopped || !state.On || state.ConsecutiveFailures != 1 {
		t.Fatalf("1 回目: %+v stopped=%v", state, stopped)
	}
	state, stopped = s.recordAutopilotPass(ReconcileSummary{Executed: 1}, nil, "", time.Unix(11, 0).UTC())
	if stopped || !state.On || state.ConsecutiveFailures != 0 {
		t.Fatalf("成功リセット: %+v stopped=%v", state, stopped)
	}
	_, _ = s.recordAutopilotPass(ReconcileSummary{Failed: 1}, nil, "失敗: second\n", time.Unix(12, 0).UTC())
	state, stopped = s.recordAutopilotPass(ReconcileSummary{Failed: 1}, nil, "  失敗: latest error\n", time.Unix(13, 0).UTC())
	if !stopped || state.On || state.ConsecutiveFailures != 2 || state.StopReason == nil {
		t.Fatalf("閾値停止: %+v stopped=%v", state, stopped)
	}
	if state.StopReason.Error != "latest error" || !state.StopReason.At.Equal(time.Unix(13, 0).UTC()) {
		t.Fatalf("停止理由: %+v", state.StopReason)
	}
	recorder := httptest.NewRecorder()
	s.handleAutopilotGet(recorder, httptest.NewRequest(http.MethodGet, "/api/autopilot", nil))
	var apiState autopilotState
	decodeJSON(t, recorder.Body.Bytes(), &apiState)
	if apiState.StopReason == nil || apiState.StopReason.Error != "latest error" {
		t.Fatalf("API に停止理由がありません: %+v", apiState)
	}
	state, stopped = s.recordAutopilotPass(ReconcileSummary{Executed: 1}, nil, "", time.Unix(14, 0).UTC())
	if stopped || state.On || state.StopReason == nil {
		t.Fatalf("自動停止後に人間操作なしで再開しました: %+v", state)
	}
	state = s.setAutopilotHuman(true)
	if !state.On || state.ConsecutiveFailures != 0 || state.StopReason != nil {
		t.Fatalf("人間の再開: %+v", state)
	}
}

func TestServeMalformedJSONResponseHasCode(t *testing.T) {
	_, httpServer := newSecurityTestServer(t)
	request, err := http.NewRequest(http.MethodPost, httpServer.URL+"/api/autopilot", bytes.NewBufferString("{"))
	if err != nil {
		t.Fatal(err)
	}
	response, err := httpServer.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	raw := readHTTPResponse(t, response)
	var failure actionResult
	decodeJSON(t, raw, &failure)
	if response.StatusCode != http.StatusBadRequest || failure.Code != "malformed_json" {
		t.Fatalf("status=%d body=%s", response.StatusCode, raw)
	}
}
