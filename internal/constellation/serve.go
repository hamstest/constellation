package constellation

// serve(C6)は CLI 動詞と 1:1 の HTTP API と、同梱の WebUI を出すだけの薄い層。
// ドメイン状態もドメインルールも持たない(持つのは SSE 通知のための投影キャッシュ = 状態ハッシュだけ)。
// 各ハンドラは CLI と同じ内部関数(Inbox / Status / Approve / …)をそのまま呼ぶ。
// 依存は stdlib のみ(ファイル監視ライブラリは入れず、ポーリング+SSE で live 更新する)。

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	pathpkg "path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"constellation/internal/forge"
)

// webuiFS は同梱の WebUI(ビルドツール無し・外部参照なしの Preact+vanilla JS/CSS)。
//
//go:embed webui
var webuiFS embed.FS

const (
	defaultServeAddr         = "127.0.0.1:9700"
	defaultPollIntervalSecs  = 3.0
	metricsCacheTTL          = 30 * time.Second
	sseClientBuffer          = 32
	sseKeepAliveInterval     = 20 * time.Second
	serveReadHeaderTimeout   = 10 * time.Second
	serveRequestBodyMaxBytes = 1 << 20
)

// ServeConfig は config.json の `serve`。未設定でも既定値で動く(tolerant)。
type ServeConfig struct {
	// Addr は待ち受けアドレス(既定 127.0.0.1:9700)。ループバック以外は拒否する。
	Addr string `json:"addr"`
	// PollInterval は状態の再計算周期(秒。既定 3)。
	PollInterval float64 `json:"poll_interval"`
	// Autopilot は起動時の自動運転(既定 false)。実行中は API で切り替える。
	Autopilot    bool     `json:"autopilot"`
	TrustedHosts []string `json:"trusted_hosts"`
}

func (c ServeConfig) normalized() ServeConfig {
	if c.TrustedHosts == nil {
		c.TrustedHosts = []string{}
	}
	if strings.TrimSpace(c.Addr) == "" {
		c.Addr = defaultServeAddr
	}
	if c.PollInterval <= 0 {
		c.PollInterval = defaultPollIntervalSecs
	}
	return c
}

func (c ServeConfig) interval() time.Duration {
	return time.Duration(c.normalized().PollInterval * float64(time.Second))
}

// checkAddr はループバック以外へのバインドを拒む。
// serve は認証を作らない(単一利用者)。遠隔からの利用は Tailscale 等のネットワーク層で解決する。
func checkAddr(addr string) error {
	host, port, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return newError("serve", "--addr は <host:port> の形式です: %s", addr)
	}
	if strings.TrimSpace(port) == "" {
		return newError("serve", "--addr にポートが必要です: %s", addr)
	}
	if host == "" {
		return newError("serve", "全インタフェースへはバインドしません: %s(127.0.0.1 のみ)", addr)
	}
	if strings.EqualFold(host, "localhost") {
		return nil
	}
	if ip := net.ParseIP(strings.Trim(host, "[]")); ip != nil && ip.IsLoopback() {
		return nil
	}
	return newError("serve",
		"127.0.0.1(ループバック)以外にはバインドしません: %s(遠隔からの利用は Tailscale 等のネットワーク層で)", addr)
}

// ServeOptions は `cst serve` の引数。
type ServeOptions struct {
	// Addr は --addr(空なら config の serve.addr)。
	Addr string
}

// Serve は HTTP API + WebUI を提供する(ブロックする)。
func Serve(cfg Config, out io.Writer, options ServeOptions) error {
	cfg.Serve = cfg.Serve.normalized()
	cfg.Terminal = cfg.Terminal.normalized()
	if err := validateTerminalServeConfig(cfg.Terminal); err != nil {
		return err
	}
	addr := strings.TrimSpace(options.Addr)
	if addr == "" {
		addr = cfg.Serve.Addr
	}
	if err := checkAddr(addr); err != nil {
		return err
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return newError("serve", "%s を listen できません: %v", addr, err)
	}
	s := newServer(cfg, out)
	defer s.close()
	s.listenAddr = listener.Addr().String()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.refresh()
	go s.loop(ctx, cfg.Serve.interval())

	fmt.Fprintf(out, "serve: http://%s/(自動運転 %s / ポーリング %s)\n",
		listener.Addr().String(), onOff(s.autopilotEnabled()), cfg.Serve.interval())
	httpServer := &http.Server{Handler: s.handler(), ReadHeaderTimeout: serveReadHeaderTimeout}
	if err := httpServer.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return newError("serve", "%v", err)
	}
	return nil
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// --- サーバ本体 -------------------------------------------------------------

type sseMessage struct {
	event string
	data  string
}

// server は 1 プロセス分の serve。投影キャッシュ(hashes / known / cache)以外の状態は持たない。
type server struct {
	out io.Writer

	// write は書き込み動詞と自動運転パスの直列化(多重に走らせない)。
	write sync.Mutex
	// projection は投影の読み取りから cache/hash 公開までと board-seen 更新を直列化する。
	projection sync.Mutex
	metrics    sync.Mutex

	mu sync.Mutex
	// cfg は読み込み済み config の写し(`PUT /api/config` の保存成功時に読み直して差し替える)。
	cfg                          Config
	autopilot                    bool
	autopilotConsecutiveFailures int
	autopilotStopReason          *autopilotStopReason
	// listenAddr は Host ヘッダと実際の待ち受けポートを照合するための値。
	// httptest など handler 単体利用では空でもよく、その場合も loopback Host は必須。
	listenAddr string
	primed     bool
	hashes     map[string]string
	known      map[string]bool
	clients    map[chan sseMessage]struct{}

	// cache は GET /api/inbox・/api/status と mutation 用の投影キャッシュ(再計算可能な結合状態の写し)。
	cache       projectionCache
	metricCache metricCache
	// computes は refreshProjection の呼び出し回数(GET がキャッシュから応答すること — 再計算が
	// 走らないこと — をテストで検証するための内部カウンタ)。
	computes int
	health   map[string]ComponentHealth
	terminal *terminalManager

	registeredWorktrees func(string) ([]forge.RegisteredWorktree, error)
	loaders             domainLoaders
	// afterProjectionRead は古い投影を読んだ直後の並行順序を固定するテスト用フック。
	afterProjectionRead func()
	// afterRefreshRead は poll が State を読み終えた順序を固定するテスト用フック。
	afterRefreshRead func()
}

// projectionCache は結合状態を 1 回読み直した時点の GET 用投影(inbox/status/metrics)。
// computedAt が鮮度の基準(X-State-Age-Ms ヘッダの元)。
type projectionCache struct {
	computedAt time.Time
	state      *State
	inbox      InboxResult
	status     StatusResult // project == "" の全件(project 絞り込みは応答時に filterStatus で行う)
	err        error
}

type metricCache struct {
	computedAt  time.Time
	trackerHome string
	result      MetricsResult
	err         error
}

type refreshEffects struct {
	primed  bool
	changed []string
	fresh   []InboxItem
}

func newServer(cfg Config, out io.Writer) *server {
	if out == nil {
		out = io.Discard
	}
	cfg.Serve = cfg.Serve.normalized()
	cfg.Terminal = cfg.Terminal.normalized()
	return &server{
		cfg:                 cfg,
		out:                 out,
		autopilot:           cfg.Serve.Autopilot,
		hashes:              map[string]string{},
		known:               map[string]bool{},
		clients:             map[chan sseMessage]struct{}{},
		health:              map[string]ComponentHealth{},
		terminal:            newTerminalManager(nil),
		registeredWorktrees: forge.RegisteredWorktrees,
		loaders:             defaultDomainLoaders(),
	}
}

func (s *server) close() error {
	return s.terminal.close()
}

// config は現在の config(`PUT /api/config` で差し替わり得るので必ずここから取る)。
func (s *server) config() Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

// setConfig は保存済み config を読み直した結果へ差し替える。
func (s *server) setConfig(cfg Config) {
	cfg.Serve = cfg.Serve.normalized()
	cfg.Terminal = cfg.Terminal.normalized()
	s.mu.Lock()
	s.cfg = cfg
	s.mu.Unlock()
}

// state は 1 リクエスト分の結合状態(CLI の 1 回の起動と同じ読み)。
func (s *server) state() *State {
	stateTools := newTools(s.config())
	stateTools.loaders = s.loaders
	state := loadState(stateTools)
	s.observeHealth(state.observations...)
	return state
}

// routes はハンドラ登録の唯一の場所(領域別ファイルに実装した API もここに 1 行ずつ並べる)。
// 追加順がそのまま UI の静的検証(存在する API の一覧)の基準になる。
func (s *server) routes() map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{
		// C6: 判断待ち / 結合ビュー / 承認系
		"GET /api/inbox":      s.handleInbox,
		"GET /api/status":     s.handleStatus,
		"GET /api/metrics":    s.handleMetrics,
		"GET /api/health":     s.handleHealth,
		"GET /api/show":       s.handleShow,
		"GET /api/explain":    s.handleExplain,
		"GET /api/diff":       s.handleDiff,
		"GET /api/events":     s.handleEvents,
		"GET /api/autopilot":  s.handleAutopilotGet,
		"POST /api/autopilot": s.handleAutopilotPost,
		"POST /api/approve":   s.handleApprove,
		"POST /api/submit":    s.handleSubmit,
		"POST /api/accept":    s.handleAccept,
		"POST /api/resolve":   s.handleResolve,
		"POST /api/cancel":    s.handleCancel,
		"POST /api/review":    s.handleReview,
		"POST /api/reconcile": s.handleReconcile,

		// C6.6: ボード完了列の確認状態(serve_api_board.go)
		"POST /api/board/seen": s.handleBoardSeen,

		// C6.2 A/B: 実行ビュー(serve_api_runs.go)
		"GET /api/runs":        s.handleRuns,
		"GET /api/run":         s.handleRun,
		"GET /api/run/tail":    s.handleRunTail,
		"POST /api/run/cancel": s.handleRunCancel,
		"POST /api/run/resume": s.handleRunResume,
		"POST /api/run/rerun":  s.handleRunRerun,

		// C6.2 A: 知識ビュー(serve_api_knowledge.go。読み取りのみ — 編集 UI は持たない)
		"GET /api/knowledge/entries":    s.handleKnowledgeEntries,
		"GET /api/knowledge/entry":      s.handleKnowledgeEntry,
		"GET /api/knowledge/select":     s.handleKnowledgeSelect,
		"GET /api/knowledge/search":     s.handleKnowledgeSearch,
		"GET /api/knowledge/candidates": s.handleKnowledgeCandidates,

		// C6.2 A/B: 依頼ビュー(serve_api_requests.go)
		"GET /api/requests":         s.handleRequests,
		"GET /api/request":          s.handleRequest,
		"POST /api/request/new":     s.handleRequestNew,
		"POST /api/request/edit":    s.handleRequestEdit,
		"GET /api/request/template": s.handleRequestTemplate,

		// C6.2 B/C: リポジトリビュー(serve_api_repo.go)
		"GET /api/repo":         s.handleRepo,
		"POST /api/repo/return": s.handleRepoReturn,

		// C6.2 C: 設定編集(serve_api_settings.go)
		"GET /api/profile-options": s.handleProfileOptions,
		"GET /api/profiles":        s.handleProfiles,
		"GET /api/profile":         s.handleProfileGet,
		"PUT /api/profile":         s.handleProfilePut,
		"POST /api/profile/new":    s.handleProfileNew,
		"GET /api/config":          s.handleConfigGet,
		"PUT /api/config":          s.handleConfigPut,
		"GET /api/repo-config":     s.handleRepoConfigGet,
		"PUT /api/repo-config":     s.handleRepoConfigPut,

		// operator 用 Web ターミナル(既定無効・独立トークン必須)
		"GET /api/terminal/sessions":     s.handleTerminalSessions,
		"POST /api/terminal/sessions":    s.handleTerminalSessions,
		"DELETE /api/terminal/sessions/": s.handleTerminalSessionDelete,
		"GET /api/terminal/ws":           s.handleTerminalWebSocket,
	}
}

func (s *server) handleExplain(w http.ResponseWriter, r *http.Request) {
	ref := strings.TrimSpace(r.URL.Query().Get("ref"))
	if ref == "" {
		badRequest(w, newError("serve", "ref が必要です"))
		return
	}
	result, err := Explain(s.state(), ref)
	respondValue(w, result, err)
}

// apiPaths は登録済み API のパターン一覧(決定的な順序。UI の静的検証の基準でもある)。
func (s *server) apiPaths() []string {
	patterns := make([]string, 0, len(s.routes()))
	for pattern := range s.routes() {
		patterns = append(patterns, pattern)
	}
	sortStrings(patterns)
	return patterns
}

func (s *server) mux() *http.ServeMux {
	mux := http.NewServeMux()
	for pattern, handler := range s.routes() {
		mux.HandleFunc(pattern, handler)
	}
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		mux.HandleFunc(method+" /api/", func(w http.ResponseWriter, r *http.Request) {
			respondError(w, "", boundaryError(http.StatusNotFound, "route_not_found",
				newError("serve", "API がありません: %s", r.URL.Path)))
		})
	}
	if sub, err := fs.Sub(webuiFS, "webui"); err == nil {
		mux.Handle("GET /", staticHandler(sub))
	}
	return mux
}

func staticHandler(root fs.FS) http.Handler {
	files := http.FileServer(http.FS(root))
	etags := map[string]string{}
	_ = fs.WalkDir(root, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		content, readErr := fs.ReadFile(root, name)
		if readErr != nil {
			return readErr
		}
		sum := sha256.Sum256(content)
		etags[name] = `"` + hex.EncodeToString(sum[:]) + `"`
		return nil
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(pathpkg.Clean("/"+r.URL.Path), "/")
		if name == "" || name == "." {
			name = "index.html"
		} else if info, err := fs.Stat(root, name); err == nil && info.IsDir() {
			name = pathpkg.Join(name, "index.html")
		}
		if etag, ok := etags[name]; ok {
			w.Header().Set("ETag", etag)
			w.Header().Set("Cache-Control", "no-cache")
			if ifNoneMatch(r.Header.Get("If-None-Match"), etag) {
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
		files.ServeHTTP(w, r)
	})
}

func ifNoneMatch(header, etag string) bool {
	for _, candidate := range strings.Split(header, ",") {
		candidate = strings.TrimSpace(candidate)
		if candidate == "*" || strings.TrimPrefix(candidate, "W/") == etag {
			return true
		}
	}
	return false
}

func (s *server) handler() http.Handler {
	next := s.mux()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy",
			"default-src 'self'; connect-src 'self' ws: wss:; frame-ancestors 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if isMutationMethod(r.Method) {
			if !strings.HasPrefix(r.URL.Path, "/api/terminal/") {
				if err := s.validateMutationRequest(r); err != nil {
					respondError(w, "", err)
					return
				}
			}
			r.Body = http.MaxBytesReader(w, r.Body, serveRequestBodyMaxBytes)
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			routes := s.routes()
			if route, ok := matchServeRoute(routes, r.Method, r.URL.Path); ok {
				route(w, r)
				return
			}
			for pattern := range routes {
				_, registeredPath, _ := strings.Cut(pattern, " ")
				pathMatches := registeredPath == r.URL.Path ||
					strings.HasSuffix(registeredPath, "/") && strings.HasPrefix(r.URL.Path, registeredPath)
				if pathMatches {
					respondError(w, "", boundaryError(http.StatusMethodNotAllowed, "method_not_allowed",
						newError("serve", "%s は %s に対応していません", r.URL.Path, r.Method)))
					return
				}
			}
			respondError(w, "", boundaryError(http.StatusNotFound, "route_not_found",
				newError("serve", "API がありません: %s", r.URL.Path)))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func matchServeRoute(
	routes map[string]http.HandlerFunc,
	method, path string,
) (http.HandlerFunc, bool) {
	if route, ok := routes[method+" "+path]; ok {
		return route, true
	}
	for pattern, route := range routes {
		registeredMethod, registeredPath, ok := strings.Cut(pattern, " ")
		if ok && registeredMethod == method && strings.HasSuffix(registeredPath, "/") &&
			strings.HasPrefix(path, registeredPath) {
			return route, true
		}
	}
	return nil, false
}

// --- 応答の型 ---------------------------------------------------------------

// actionResult は書き込み動詞の応答(中継先の出力をそのまま持ち上げる)。
type actionResult struct {
	Ok     bool   `json:"ok"`
	Output string `json:"output,omitempty"`
	Error  string `json:"error,omitempty"`
	Code   string `json:"code,omitempty"`
}

// diffResult は `GET /api/diff` の応答。
type diffResult struct {
	Ref  string `json:"ref"`
	Ps   int    `json:"ps,omitempty"`
	Diff string `json:"diff"`
}

// autopilotStopReason は circuit breaker が自動停止した理由。
type autopilotStopReason struct {
	At    time.Time `json:"at"`
	Error string    `json:"error"`
}

// autopilotState は自動運転の on/off と circuit breaker の状態。
type autopilotState struct {
	On                     bool                 `json:"on"`
	ConsecutiveFailures    int                  `json:"consecutive_failures"`
	MaxConsecutiveFailures int                  `json:"max_consecutive_failures"`
	StopReason             *autopilotStopReason `json:"stop_reason,omitempty"`
}

// reconcileResult は `POST /api/reconcile` の応答(1 パスのアクション列と件数)。
type reconcileResult struct {
	Ok       bool   `json:"ok"`
	DryRun   bool   `json:"dry_run"`
	Planned  int    `json:"planned"`
	Executed int    `json:"executed"`
	Failed   int    `json:"failed"`
	Output   string `json:"output,omitempty"`
	Error    string `json:"error,omitempty"`
	Code     string `json:"code,omitempty"`
}

func respondJSON(w http.ResponseWriter, code int, value any) {
	raw, err := json.Marshal(value)
	if err != nil {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"ok":false,"error":"JSON にできません","code":"internal_error"}`+"\n")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_, _ = w.Write(append(raw, '\n'))
}

// httpStatusFor は動詞の失敗を HTTP へ写す。保留(exit 2 相当)は 409、それ以外のエラーは 500。
type httpBoundaryError struct {
	status int
	code   string
	err    error
}

func (e *httpBoundaryError) Error() string { return e.err.Error() }
func (e *httpBoundaryError) Unwrap() error { return e.err }

func boundaryError(status int, code string, err error) error {
	return &httpBoundaryError{status: status, code: code, err: err}
}

func classifyHTTPError(err error) (int, string) {
	var boundary *httpBoundaryError
	if errors.As(err, &boundary) {
		return boundary.status, boundary.code
	}
	var typed *Error
	if errors.As(err, &typed) && typed.Exit == 2 {
		return http.StatusConflict, "prerequisite_not_met"
	}
	message := err.Error()
	if strings.Contains(message, " does not exist:") {
		return http.StatusNotFound, "not_found"
	}
	for _, marker := range []string{
		"依頼がありません:", "run がありません:", "Change がありません:", "エントリがありません:",
		"エントリが見つかりません:", "プロファイルがありません:", "リポジトリが config.repos にありません:",
		"issue がありません:", "bug がありません:", "patchset がありません:", "ブランチがありません:",
	} {
		if strings.Contains(message, marker) {
			return http.StatusNotFound, "not_found"
		}
	}
	if errors.As(err, &typed) {
		switch typed.Kind {
		case "review", "resolve", "issue", "profile", "request":
			return http.StatusUnprocessableEntity, "invalid_value"
		}
	}
	return http.StatusInternalServerError, "internal_error"
}

func httpStatusFor(err error) int {
	status, _ := classifyHTTPError(err)
	return status
}

// respondAction は書き込み動詞の結果を返す。
func respondAction(w http.ResponseWriter, output string, err error) {
	if err != nil {
		respondError(w, output, err)
		return
	}
	respondJSON(w, http.StatusOK, actionResult{Ok: true, Output: output})
}

// respondValue は読みの結果を返す(CLI の --json と同じ本体)。
func respondValue(w http.ResponseWriter, value any, err error) {
	if err != nil {
		respondError(w, "", err)
		return
	}
	respondJSON(w, http.StatusOK, value)
}

func respondError(w http.ResponseWriter, output string, err error) {
	status, code := classifyHTTPError(err)
	respondJSON(w, status, actionResult{Output: output, Error: err.Error(), Code: code})
}

// decodeBody は POST の JSON ボディを読む(空ボディは既定値のまま)。
// ここだけは動詞の失敗ではなく HTTP 層の失敗なので 400 を返す。
func decodeBody(r *http.Request, value any) error {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return boundaryError(http.StatusRequestEntityTooLarge, "body_too_large",
				newError("serve", "リクエスト本文は 1 MiB 以下にしてください"))
		}
		return newError("serve", "リクエストを読めません: %v", err)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, value); err != nil {
		return boundaryError(http.StatusBadRequest, "malformed_json",
			newError("serve", "リクエストの JSON を読めません: %v", err))
	}
	return nil
}

func badRequest(w http.ResponseWriter, err error) {
	var boundary *httpBoundaryError
	if !errors.As(err, &boundary) {
		err = boundaryError(http.StatusBadRequest, "invalid_request", err)
	}
	respondError(w, "", err)
}

func unprocessable(w http.ResponseWriter, err error) {
	respondError(w, "", boundaryError(http.StatusUnprocessableEntity, "invalid_value", err))
}

func conflict(w http.ResponseWriter, err error) {
	respondError(w, "", boundaryError(http.StatusConflict, "prerequisite_not_met", err))
}

func isMutationMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

func (s *server) validateMutationRequest(r *http.Request) error {
	requestHost, requestPort, err := splitRequestHost(r.Host)
	if err != nil || !s.isAllowedRequestHost(requestHost) {
		return boundaryError(http.StatusForbidden, "invalid_host",
			newError("serve", "Host は loopback の待ち受けアドレスと一致する必要があります"))
	}
	if s.listenAddr != "" && isLoopbackHost(requestHost) {
		_, listenPort, splitErr := net.SplitHostPort(s.listenAddr)
		if splitErr == nil && listenPort != "" && requestPort != listenPort {
			return boundaryError(http.StatusForbidden, "invalid_host",
				newError("serve", "Host のポートが待ち受けポートと一致しません"))
		}
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return nil
	}
	parsed, err := url.Parse(origin)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") ||
		parsed.User != nil || parsed.Host == "" || !s.isAllowedRequestHost(parsed.Hostname()) {
		return boundaryError(http.StatusForbidden, "invalid_origin",
			newError("serve", "Origin は loopback のみ許可します"))
	}
	return nil
}

func splitRequestHost(value string) (string, string, error) {
	host, port, err := net.SplitHostPort(value)
	if err == nil {
		return host, port, nil
	}
	if strings.Contains(err.Error(), "missing port in address") && !strings.Contains(value, ":") {
		return value, "", nil
	}
	return "", "", err
}

func isLoopbackHost(host string) bool {
	host = strings.Trim(strings.TrimSpace(host), "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (s *server) isAllowedRequestHost(host string) bool {
	if isLoopbackHost(host) {
		return true
	}
	for _, trusted := range s.config().Serve.TrustedHosts {
		if strings.EqualFold(strings.TrimSpace(host), strings.TrimSpace(trusted)) {
			return true
		}
	}
	return false
}

// --- 読み(CLI の inbox / status / metrics / show と 1:1) --------------------
//
// inbox / status / metrics はドメイン状態を再走査して計算する。
// ポーリングループと書き込みハンドラの成功直後が保守する投影キャッシュ(cache)から即答し、
// 未計算(起動直後の最初の 1 回)だけその場で計算する。`?fresh=1` は強制再計算。
// 応答には X-State-Age-Ms(キャッシュの計算時刻からの経過 ms)を添える。

func (s *server) handleInbox(w http.ResponseWriter, r *http.Request) {
	cache := s.cachedProjection(isFreshRequested(r))
	setStateAgeHeader(w, cache.computedAt)
	respondValue(w, cache.inbox, cache.err)
}

func (s *server) handleStatus(w http.ResponseWriter, r *http.Request) {
	cache := s.cachedProjection(isFreshRequested(r))
	setStateAgeHeader(w, cache.computedAt)
	result := filterStatus(cache.status, r.URL.Query().Get("project"))
	if r.URL.Query().Get("summary") == "1" {
		result = statusWithoutRequestBodies(result)
	}
	respondValue(w, result, cache.err)
}

func (s *server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	cache := s.cachedMetrics(isFreshRequested(r))
	setStateAgeHeader(w, cache.computedAt)
	respondValue(w, cache.result, cache.err)
}

// filterStatus はキャッシュ済み StatusResult(project 全件)から project 絞り込みを行う
// (Status(state, project) と同じ規則: project=="" ならそのまま。orphan は project=="" のときだけ持つ)。
func filterStatus(full StatusResult, project string) StatusResult {
	if project == "" {
		return full
	}
	result := StatusResult{
		Rows: []Joined{}, OrphanChanges: []Change{}, OrphanRuns: []Run{},
		StageCodes: full.StageCodes, BoardSeen: full.BoardSeen, Warnings: full.Warnings,
	}
	for _, row := range full.Rows {
		if row.Request.Project == project {
			result.Rows = append(result.Rows, row)
		}
	}
	return result
}

// statusWithoutRequestBodies は一覧画面向けに契約本文だけを除いた StatusResult の写しを作る。
// 既定の /api/status は CLI と同じ完全な応答のまま保ち、summary=1 の呼び出しだけに適用する。
// キャッシュの Joined / Request は値コピーしてから変更し、以後の詳細読みへ影響させない。
func statusWithoutRequestBodies(full StatusResult) StatusResult {
	result := full
	result.Rows = append([]Joined(nil), full.Rows...)
	for i := range result.Rows {
		result.Rows[i].Request.Body = ""
	}
	return result
}

// isFreshRequested は `?fresh=1`(投影キャッシュを無視して強制再計算する)の指定。
func isFreshRequested(r *http.Request) bool {
	return r.URL.Query().Get("fresh") == "1"
}

// setStateAgeHeader は投影キャッシュの鮮度を返す(respondJSON が応答コードを書く前に呼ぶこと)。
func setStateAgeHeader(w http.ResponseWriter, computedAt time.Time) {
	age := time.Since(computedAt)
	if age < 0 {
		age = 0
	}
	w.Header().Set("X-State-Age-Ms", strconv.FormatInt(age.Milliseconds(), 10))
}

func (s *server) handleShow(w http.ResponseWriter, r *http.Request) {
	ref := strings.TrimSpace(r.URL.Query().Get("ref"))
	if ref == "" {
		badRequest(w, newError("serve", "ref が必要です"))
		return
	}
	result, err := Show(s.state(), ref)
	respondValue(w, result, err)
}

// handleDiff は Change 詳細用の diff テキスト(`forge change diff` の 1:1 中継)。
func (s *server) handleDiff(w http.ResponseWriter, r *http.Request) {
	ps := 0
	if raw := strings.TrimSpace(r.URL.Query().Get("ps")); raw != "" {
		number, err := strconv.Atoi(raw)
		if err != nil {
			badRequest(w, newError("serve", "ps は整数です: %s", raw))
			return
		}
		ps = number
	}
	ref := r.URL.Query().Get("ref")
	if strings.TrimSpace(ref) == "" {
		badRequest(w, newError("serve", "ref が必要です"))
		return
	}
	text, err := ChangeDiff(s.state(), ref, ps)
	if err != nil {
		respondValue(w, nil, err)
		return
	}
	respondValue(w, diffResult{Ref: ref, Ps: ps, Diff: text}, nil)
}

// ChangeDiff は `forge change diff` への 1:1 中継(WebUI の diff 表示用。cst の CLI 動詞ではない)。
func ChangeDiff(state *State, ref string, ps int) (string, error) {
	repoPath, changeID, _, err := resolveChange(state, ref)
	if err != nil {
		return "", err
	}
	args := []string{"change", "diff", changeID}
	var patchset *int
	if ps > 0 {
		args = append(args, "--ps", strconv.Itoa(ps))
		patchset = &ps
	}
	c, ok := state.tools.forge(repoPath, args...)
	if err := requireTool(c, ok, "forge"); err != nil {
		return "", err
	}
	diff, err := forge.ChangeDiff(repoPath, changeID, patchset)
	return diff, domainError(err)
}

// --- 書き(承認系。CLI と同じ内部関数を呼ぶだけ) ----------------------------

func (s *server) handleApprove(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID  string `json:"id"`
		Ref string `json:"ref"`
	}
	if err := decodeBody(r, &body); err != nil {
		badRequest(w, err)
		return
	}
	ref := firstNonEmpty(body.ID, body.Ref)
	if strings.TrimSpace(ref) == "" {
		badRequest(w, newError("serve", "id または ref が必要です"))
		return
	}
	s.write.Lock()
	defer s.write.Unlock()
	state := s.state()
	output, err := Approve(state, ref)
	s.refreshAfterMutation(state, err, syncTrackerState)
	respondAction(w, output, err)
}

func (s *server) handleAccept(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID  string `json:"id"`
		Ref string `json:"ref"`
	}
	if err := decodeBody(r, &body); err != nil {
		badRequest(w, err)
		return
	}
	ref := firstNonEmpty(body.ID, body.Ref)
	if strings.TrimSpace(ref) == "" {
		badRequest(w, newError("serve", "id または ref が必要です"))
		return
	}
	s.write.Lock()
	defer s.write.Unlock()
	state := s.state()
	output, err := Accept(state, ref)
	s.refreshAfterMutation(state, err, syncTrackerState)
	respondAction(w, output, err)
}

func (s *server) handleSubmit(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Ref string `json:"ref"`
	}
	if err := decodeBody(r, &body); err != nil {
		badRequest(w, err)
		return
	}
	if strings.TrimSpace(body.Ref) == "" {
		badRequest(w, newError("serve", "ref が必要です"))
		return
	}
	s.write.Lock()
	defer s.write.Unlock()
	state := s.state()
	output, err := Submit(state, body.Ref)
	s.refreshAfterMutation(state, err, syncAllForgeState)
	respondAction(w, output, err)
}

func (s *server) handleCancel(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Ref string `json:"ref"`
	}
	if err := decodeBody(r, &body); err != nil {
		badRequest(w, err)
		return
	}
	if strings.TrimSpace(body.Ref) == "" {
		badRequest(w, newError("serve", "ref が必要です"))
		return
	}
	s.write.Lock()
	defer s.write.Unlock()
	state := s.state()
	output, err := Cancel(state, body.Ref)
	s.refreshAfterMutation(state, err, mutationSyncForRef(body.Ref))
	respondAction(w, output, err)
}

func (s *server) handleReview(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Ref     string `json:"ref"`
		Verdict string `json:"verdict"`
		By      string `json:"by"`
		Kind    string `json:"kind"`
		Notes   string `json:"notes"`
	}
	if err := decodeBody(r, &body); err != nil {
		badRequest(w, err)
		return
	}
	if strings.TrimSpace(body.Ref) == "" || strings.TrimSpace(body.Verdict) == "" || strings.TrimSpace(body.By) == "" {
		badRequest(w, newError("serve", "ref / verdict / by が必要です"))
		return
	}
	s.write.Lock()
	defer s.write.Unlock()
	state := s.state()
	output, err := Review(state, body.Ref, ReviewOptions{
		Verdict: body.Verdict, By: body.By, Kind: body.Kind, NotesFile: body.Notes,
	})
	s.refreshAfterMutation(state, err, syncAllForgeState)
	respondAction(w, output, err)
}

func (s *server) handleResolve(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Ref    string `json:"ref"`
		Choice int    `json:"choice"`
	}
	if err := decodeBody(r, &body); err != nil {
		badRequest(w, err)
		return
	}
	if strings.TrimSpace(body.Ref) == "" {
		badRequest(w, newError("serve", "ref が必要です"))
		return
	}
	s.write.Lock()
	defer s.write.Unlock()
	state := s.state()
	result, err := Resolve(state, body.Ref, body.Choice)
	s.refreshAfterMutation(state, err, syncRunnerState)
	respondValue(w, result, err)
}

func (s *server) handleReconcile(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DryRun bool `json:"dry_run"`
	}
	if err := decodeBody(r, &body); err != nil {
		badRequest(w, err)
		return
	}
	s.write.Lock()
	defer s.write.Unlock()
	state := s.state()
	var buffer bytes.Buffer
	summary, err := Reconcile(state, &buffer, ReconcileOptions{
		DryRun: body.DryRun, Once: true, UpdateState: !body.DryRun,
	})
	s.refreshAfterMutation(state, err, nil)
	result := reconcileResult{
		Ok:       err == nil,
		DryRun:   body.DryRun,
		Planned:  summary.Planned,
		Executed: summary.Executed,
		Failed:   summary.Failed,
		Output:   buffer.String(),
	}
	if err != nil {
		result.Error = err.Error()
		status, code := classifyHTTPError(err)
		result.Code = code
		respondJSON(w, status, result)
		return
	}
	respondJSON(w, http.StatusOK, result)
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

// --- 自動運転 ---------------------------------------------------------------

func (s *server) autopilotEnabled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.autopilot
}

func (s *server) autopilotState() autopilotState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.autopilotStateLocked()
}

func (s *server) autopilotStateLocked() autopilotState {
	maxFailures := s.cfg.AutopilotMaxConsecutiveFailures
	if maxFailures <= 0 {
		maxFailures = defaultAutopilotMaxConsecutiveFailures
	}
	var reason *autopilotStopReason
	if s.autopilotStopReason != nil {
		copy := *s.autopilotStopReason
		reason = &copy
	}
	return autopilotState{
		On: s.autopilot, ConsecutiveFailures: s.autopilotConsecutiveFailures,
		MaxConsecutiveFailures: maxFailures, StopReason: reason,
	}
}

// setAutopilotHuman は人間の API 操作だけが呼ぶ。ON は breaker を明示的に再開する操作。
func (s *server) setAutopilotHuman(on bool) autopilotState {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.autopilot = on
	if on {
		s.autopilotConsecutiveFailures = 0
		s.autopilotStopReason = nil
	}
	return s.autopilotStateLocked()
}

func (s *server) handleAutopilotGet(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusOK, s.autopilotState())
}

func (s *server) handleAutopilotPost(w http.ResponseWriter, r *http.Request) {
	var body struct {
		On *bool `json:"on"`
	}
	if err := decodeBody(r, &body); err != nil {
		badRequest(w, err)
		return
	}
	if body.On == nil {
		badRequest(w, newError("serve", "on が必要です"))
		return
	}
	state := s.setAutopilotHuman(*body.On)
	fmt.Fprintf(s.out, "自動運転: %s\n", onOff(*body.On))
	s.refresh() // 状態変更(自動運転の on/off)も投影キャッシュに即時反映し、他クライアントへ SSE で知らせる
	respondJSON(w, http.StatusOK, state)
}

// autopilotPass は poll 周期ごとの reconcile 1 パス。アクション列は SSE と serve のログへ流す。
func (s *server) autopilotPass() {
	var buffer bytes.Buffer
	s.write.Lock()
	freshState := s.state()
	summary, err := Reconcile(freshState, &buffer, ReconcileOptions{Once: true, UpdateState: true})
	s.refreshState(freshState)
	s.write.Unlock()

	state, stopped := s.recordAutopilotPass(summary, err, buffer.String(), time.Now().UTC())
	if summary.Planned == 0 && err == nil {
		return // 進められるものが無いパスは黙る(SSE を無駄に鳴らさない)
	}
	fmt.Fprint(s.out, buffer.String())
	data := map[string]any{
		"planned":  summary.Planned,
		"executed": summary.Executed,
		"failed":   summary.Failed,
		"lines":    splitLogLines(buffer.String()),
	}
	if err != nil {
		data["error"] = err.Error()
	}
	data["consecutive_failures"] = state.ConsecutiveFailures
	if stopped {
		data["stopped"] = true
		data["stop_reason"] = state.StopReason
		fmt.Fprintf(s.out, "自動運転を停止しました: %s\n", state.StopReason.Error)
	}
	s.broadcast("autopilot", data)
}

func (s *server) recordAutopilotPass(summary ReconcileSummary, passErr error, output string, now time.Time) (autopilotState, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.autopilot {
		return s.autopilotStateLocked(), false
	}
	failed := passErr != nil || summary.Failed > 0
	if !failed {
		s.autopilotConsecutiveFailures = 0
		return s.autopilotStateLocked(), false
	}
	s.autopilotConsecutiveFailures++
	maxFailures := s.cfg.AutopilotMaxConsecutiveFailures
	if maxFailures <= 0 {
		maxFailures = defaultAutopilotMaxConsecutiveFailures
	}
	if s.autopilotConsecutiveFailures < maxFailures {
		return s.autopilotStateLocked(), false
	}
	lastError := ""
	if passErr != nil {
		lastError = passErr.Error()
	}
	if lastError == "" {
		lastError = lastReconcileFailure(output)
	}
	if lastError == "" {
		lastError = fmt.Sprintf("%d 件のアクションが失敗しました", summary.Failed)
	}
	s.autopilot = false
	s.autopilotStopReason = &autopilotStopReason{At: now, Error: lastError}
	return s.autopilotStateLocked(), true
}

func lastReconcileFailure(output string) string {
	lines := splitLogLines(output)
	for index := len(lines) - 1; index >= 0; index-- {
		if marker := strings.Index(lines[index], "失敗:"); marker >= 0 {
			return strings.TrimSpace(lines[index][marker+len("失敗:"):])
		}
	}
	return ""
}

func splitLogLines(text string) []string {
	lines := []string{}
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// --- ポーリングと SSE -------------------------------------------------------

func (s *server) subscribe() chan sseMessage {
	channel := make(chan sseMessage, sseClientBuffer)
	s.mu.Lock()
	s.clients[channel] = struct{}{}
	s.mu.Unlock()
	return channel
}

func (s *server) unsubscribe(channel chan sseMessage) {
	s.mu.Lock()
	delete(s.clients, channel)
	s.mu.Unlock()
}

func (s *server) broadcast(event string, data any) {
	raw, err := json.Marshal(data)
	if err != nil {
		return
	}
	message := sseMessage{event: event, data: string(raw)}
	s.mu.Lock()
	defer s.mu.Unlock()
	for channel := range s.clients {
		select {
		case channel <- message:
		default: // 詰まっている購読者は落とさず読み飛ばす(次の変化で再通知される)
		}
	}
}

func (s *server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		respondError(w, "", newError("serve", "SSE に対応していません"))
		return
	}
	channel := s.subscribe()
	defer s.unsubscribe(channel)

	header := w.Header()
	header.Set("Content-Type", "text/event-stream; charset=utf-8")
	header.Set("Cache-Control", "no-store")
	header.Set("Connection", "keep-alive")
	header.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, "event: ready\ndata: {}\n\n")
	flusher.Flush()

	keepAlive := time.NewTicker(sseKeepAliveInterval)
	defer keepAlive.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case message := <-channel:
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", message.event, message.data)
			flusher.Flush()
		case <-keepAlive.C:
			fmt.Fprint(w, ": keep-alive\n\n")
			flusher.Flush()
		}
	}
}

func hashOf(value any) string {
	raw, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// refreshProjection は結合状態を 1 回読み直し、GET 用の投影キャッシュ(inbox/status/metrics)を作り直す。
// 呼び出し元: ポーリングループの refresh()・書き込みハンドラの成功直後(同期)・GET の未計算時 / `?fresh=1`。
func (s *server) refreshProjection() projectionCache {
	s.projection.Lock()
	defer s.projection.Unlock()
	return s.refreshProjectionLocked()
}

// refreshProjectionLocked は projection を保持した呼び出し元用の投影再計算。
func (s *server) refreshProjectionLocked() projectionCache {
	return s.publishProjectionLocked(s.state())
}

// publishProjectionLocked publishes a state that was already loaded for a
// mutation decision. The caller must hold s.projection.
func (s *server) publishProjectionLocked(state *State) projectionCache {
	cache := projectionCache{
		computedAt: time.Now(),
		state:      state,
		inbox:      Inbox(state),
		status:     Status(state, ""),
		err:        state.readError(),
	}
	if s.afterProjectionRead != nil {
		s.afterProjectionRead()
	}
	if cache.err == nil {
		s.observeHealth(healthyObservation("serve"))
	} else {
		s.observeHealth(failedObservation("serve", "projection_unavailable", cache.err))
	}
	s.mu.Lock()
	s.cache = cache
	s.computes++
	s.mu.Unlock()
	return cache
}

// cachedProjection は投影キャッシュを返す。fresh なら強制再計算、そうでなければ未計算のときだけ計算する
// (GET はここから即答し、ドメイン状態を毎回再走査しない)。
func (s *server) cachedProjection(fresh bool) projectionCache {
	if fresh {
		return s.refreshProjection()
	}
	s.mu.Lock()
	cache := s.cache
	s.mu.Unlock()
	if cache.computedAt.IsZero() {
		return s.refreshProjection()
	}
	return cache
}

func (s *server) cachedMetrics(fresh bool) metricCache {
	projection := s.cachedProjection(fresh)
	s.metrics.Lock()
	defer s.metrics.Unlock()
	if projection.err == nil && !fresh && !s.metricCache.computedAt.IsZero() &&
		time.Since(s.metricCache.computedAt) < metricsCacheTTL &&
		s.metricCache.trackerHome == projection.state.cfg.TrackerHome {
		return s.metricCache
	}
	metricTools := newTools(projection.state.cfg)
	metricTools.warnings = append([]string(nil), projection.state.tools.warnings...)
	metricState := &State{
		cfg: projection.state.cfg, tools: metricTools,
		Requests: projection.state.Requests, Runs: projection.state.Runs,
	}
	computed := metricCache{
		computedAt:  time.Now(),
		trackerHome: projection.state.cfg.TrackerHome,
		result:      Metrics(metricState),
		err:         projection.err,
	}
	if projection.err != nil {
		s.metricCache = metricCache{}
		return computed
	}
	s.metricCache = computed
	return computed
}

// projectionComputeCount は refreshProjection の呼び出し回数(テストで「GET がキャッシュから
// 応答し、再計算が走らないこと」を検証するための内部カウンタ)。
func (s *server) projectionComputeCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.computes
}

// refreshAfterMutation は判断に使った fresh State を投影にも再利用する。
// 成功時は変更対象だけを再読込みし、フルロードを重ねずに書込み後の状態を公開する。
func (s *server) refreshAfterMutation(state *State, actionErr error, sync func(*State) error) {
	if actionErr == nil && sync != nil {
		_ = sync(state)
	}
	s.refreshState(state)
}

// refresh は投影キャッシュを作り直し、ハッシュの変化を SSE で通知する。
// ポーリング周期では fresh load の直後に呼ばれる(書込みでは refreshState が同じ役割を担う)。
// 最初の 1 回は基準を取るだけ(起動直後に全項目を「新着」として鳴らさない)。
func (s *server) refresh() {
	s.projection.Lock()
	state := s.state()
	if s.afterRefreshRead != nil {
		s.afterRefreshRead()
	}
	effects := s.refreshStateLocked(state)
	s.projection.Unlock()
	s.finishRefresh(effects)
}

// refreshState publishes a supplied state and emits the same cache/SSE updates
// as refresh, without performing another full domain load.
func (s *server) refreshState(state *State) {
	s.projection.Lock()
	effects := s.refreshStateLocked(state)
	s.projection.Unlock()
	s.finishRefresh(effects)
}

// refreshStateLocked updates cache/hash state while the caller holds projection.
func (s *server) refreshStateLocked(state *State) refreshEffects {
	cache := s.publishProjectionLocked(state)
	next := map[string]string{
		"inbox":  hashOf(cache.inbox),
		"status": hashOf(cache.status),
	}

	s.mu.Lock()
	primed := s.primed
	changed := []string{}
	for _, area := range []string{"inbox", "status"} {
		if s.hashes[area] != next[area] {
			changed = append(changed, area)
		}
	}
	s.hashes = next
	s.primed = true

	fresh := []InboxItem{}
	known := make(map[string]bool, len(cache.inbox.Items))
	for _, item := range cache.inbox.Items {
		key := item.Kind + "\x00" + item.Ref + "\x00" + item.Detail
		known[key] = true
		if primed && !s.known[key] {
			fresh = append(fresh, item)
		}
	}
	s.known = known
	s.mu.Unlock()
	return refreshEffects{primed: primed, changed: changed, fresh: fresh}
}

func (s *server) finishRefresh(effects refreshEffects) {
	if !effects.primed {
		return
	}
	if len(effects.changed) > 0 {
		s.broadcast("change", map[string]any{"areas": effects.changed})
	}
	for _, item := range effects.fresh {
		s.notify(item)
	}
}

// notify は inbox の新項目を config の notify_command へ委譲する(1 引数 = 項目の要約 JSON)。
func (s *server) notify(item InboxItem) {
	cfg := s.config()
	if cfg.NotifyCommand == nil {
		return
	}
	name := strings.TrimSpace(*cfg.NotifyCommand)
	if name == "" {
		return
	}
	raw, err := json.Marshal(item)
	if err != nil {
		return
	}
	c := command{name: filepath.Base(name), bin: name, args: []string{string(raw)}}
	if _, err := c.exec(); err != nil {
		fmt.Fprintf(s.out, "通知に失敗しました: %v\n", err)
	}
}

// tick は 1 周期分(自動運転 → 状態の読み直し)。
func (s *server) tick() {
	if s.autopilotEnabled() {
		s.autopilotPass()
		return
	}
	s.refresh()
}

func (s *server) loop(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = time.Duration(defaultPollIntervalSecs * float64(time.Second))
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.tick()
		}
	}
}
