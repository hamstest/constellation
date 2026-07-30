import {
  html,
  render as renderPreact,
  useCallback,
  useEffect,
  useRef,
  useState
} from '../vendor/preact-standalone.module.js';

const { clearLoading } = window.ConstellationCore;
const TOKEN_STORAGE_KEY = 'constellation.terminal.token';
const SESSION_REFRESH_MS = 3000;
const TERMINAL_PING_MS = 15000;
let terminalAssetsPromise;

function storedToken() {
  try {
    return window.localStorage.getItem(TOKEN_STORAGE_KEY) || '';
  } catch (error) {
    return '';
  }
}

function saveToken(token) {
  try {
    if (token) {
      window.localStorage.setItem(TOKEN_STORAGE_KEY, token);
    } else {
      window.localStorage.removeItem(TOKEN_STORAGE_KEY);
    }
  } catch (error) {
    // localStorage を使えないブラウザでも、このタブ内の接続は続けられる。
  }
}

function loadStyle(path) {
  if (document.querySelector('link[data-terminal-style="' + path + '"]')) {
    return;
  }
  const link = document.createElement('link');
  link.rel = 'stylesheet';
  link.href = path;
  link.dataset.terminalStyle = path;
  document.head.appendChild(link);
}

function loadScript(path, ready) {
  if (ready()) {
    return Promise.resolve();
  }
  const existing = document.querySelector('script[data-terminal-script="' + path + '"]');
  if (existing) {
    return new Promise(function (resolve, reject) {
      existing.addEventListener('load', resolve, { once: true });
      existing.addEventListener('error', reject, { once: true });
    });
  }
  return new Promise(function (resolve, reject) {
    const script = document.createElement('script');
    script.src = path;
    script.dataset.terminalScript = path;
    script.addEventListener('load', resolve, { once: true });
    script.addEventListener('error', function () {
      reject(new Error(path + ' を読み込めません'));
    }, { once: true });
    document.head.appendChild(script);
  });
}

function loadTerminalAssets() {
  if (!terminalAssetsPromise) {
    loadStyle('/vendor/xterm.css');
    terminalAssetsPromise = loadScript('/vendor/xterm.js', function () {
      return typeof window.Terminal === 'function';
    }).then(function () {
      return loadScript('/vendor/addon-fit.js', function () {
        return !!(window.FitAddon && window.FitAddon.FitAddon);
      });
    });
  }
  return terminalAssetsPromise;
}

async function readJSON(response) {
  const body = await response.json().catch(function () { return {}; });
  if (!response.ok) {
    const detail = body && body.error ? body.error : '要求に失敗しました';
    const error = new Error('HTTP ' + response.status + ' [' + (body.code || 'http_error') + ']: ' + detail);
    error.status = response.status;
    error.code = body.code || 'http_error';
    throw error;
  }
  return body;
}

function terminalFetch(path, token, options) {
  const init = Object.assign({}, options || {});
  init.headers = Object.assign({
    Accept: 'application/json',
    Authorization: 'Bearer ' + token
  }, init.headers || {});
  if (init.body !== undefined && typeof init.body !== 'string') {
    init.headers['Content-Type'] = 'application/json';
    init.body = JSON.stringify(init.body);
  }
  return fetch(path, init).then(readJSON);
}

function Guidance() {
  return html`
    <section class="terminal-guidance card" data-terminal-guidance>
      <h2>Web ターミナルは無効です</h2>
      <p>シェルは明示的に公開した時だけ利用できます。設定画面で次を設定し、serve を再起動してください。</p>
      <ol>
        <li><code>terminal.enabled</code> を有効にする</li>
        <li><code>terminal.token</code> と <code>terminal.shells</code> を設定する</li>
        <li>ターミナル画面で同じトークンを入力する</li>
      </ol>
      <a class="button" href="#/settings/config">設定を開く</a>
    </section>
  `;
}

function TokenForm({ token, onSave, onForget }) {
  const [draft, setDraft] = useState('');
  return html`
    <form class="terminal-token card" onSubmit=${function (event) {
      event.preventDefault();
      if (draft.trim()) {
        onSave(draft.trim());
        setDraft('');
      }
    }}>
      <div class="terminal-token-copy">
        <h2>ターミナルトークン</h2>
        <span class="detail">${token ? 'このブラウザに保存済みです' : '初回接続に必要です'}</span>
      </div>
      <input
        type="password"
        value=${draft}
        autocomplete="current-password"
        aria-label="ターミナルトークン"
        placeholder=${token ? '変更する場合だけ入力' : 'token'}
        onInput=${function (event) { setDraft(event.currentTarget.value); }}
      />
      <button type="submit">${token ? '変更' : '保存して接続'}</button>
      ${token && html`<button type="button" class="ghost" onClick=${onForget}>削除</button>`}
    </form>
  `;
}

function SessionTable({ sessions, attachedID, onAttach, onTerminate }) {
  return html`
    <div class="table-wrap terminal-session-list">
      <table class="grid">
        <thead>
          <tr><th>shell</th><th>起動時刻</th><th>状態</th><th class="act">操作</th></tr>
        </thead>
        <tbody>
          ${sessions.length === 0 && html`
            <tr class="empty-row"><td colspan="4">セッションはありません</td></tr>
          `}
          ${sessions.map(function (session) {
            return html`
              <tr key=${session.id} class=${attachedID === session.id ? 'sel' : ''}>
                <td class="mobile-priority"><span class="ref">${session.shell}</span></td>
                <td class="mobile-secondary">${new Date(session.started_at).toLocaleString('ja-JP')}</td>
                <td><span class=${'state-' + session.status}>${session.status}</span></td>
                <td class="act mobile-priority">
                  <button type="button" class="mini ghost" onClick=${function () { onAttach(session.id); }}>
                    アタッチ
                  </button>
                  <button type="button" class="mini warn" onClick=${function () { onTerminate(session); }}>
                    強制終了
                  </button>
                </td>
              </tr>
            `;
          })}
        </tbody>
      </table>
    </div>
  `;
}

function controlSequence(data, ctrl) {
  if (!ctrl) {
    return data;
  }
  const arrows = {
    '\u001b[A': '\u001b[1;5A',
    '\u001b[B': '\u001b[1;5B',
    '\u001b[C': '\u001b[1;5C',
    '\u001b[D': '\u001b[1;5D'
  };
  if (arrows[data]) {
    return arrows[data];
  }
  if (data.length === 1) {
    const code = data.toUpperCase().charCodeAt(0);
    if (code >= 64 && code <= 95) {
      return String.fromCharCode(code & 31);
    }
  }
  return data;
}

function TerminalPane({ session, token, scrollback, onDetach, onRefresh }) {
  const hostRef = useRef(null);
  const terminalRef = useRef(null);
  const socketRef = useRef(null);
  const ctrlRef = useRef(false);
  const [ctrl, setCtrl] = useState(false);
  const [connectionState, setConnectionState] = useState('接続準備中');
  const [error, setError] = useState('');

  const send = useCallback(function (data) {
    const socket = socketRef.current;
    if (!socket || socket.readyState !== WebSocket.OPEN) {
      return;
    }
    const transformed = controlSequence(data, ctrlRef.current);
    if (ctrlRef.current) {
      ctrlRef.current = false;
      setCtrl(false);
    }
    socket.send(new TextEncoder().encode(transformed));
    if (terminalRef.current) {
      terminalRef.current.focus();
    }
  }, []);

  useEffect(function () {
    let disposed = false;
    let reconnectTimer;
    let pingTimer;
    let resizeObserver;
    let windowResize;
    let reconnectAttempt = 0;
    let terminal;
    let fitAddon;
    let dataDisposable;
    let resizeDisposable;
    let exited = false;

    function fit() {
      if (!disposed && fitAddon) {
        fitAddon.fit();
      }
    }

    function connect() {
      if (disposed || exited) {
        return;
      }
      setConnectionState(reconnectAttempt === 0 ? '接続中' : '再接続中');
      const scheme = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
      const url = scheme + '//' + window.location.host + '/api/terminal/ws?session=' +
        encodeURIComponent(session.id) + '&token=' + encodeURIComponent(token);
      const socket = new WebSocket(url);
      socket.binaryType = 'arraybuffer';
      socketRef.current = socket;
      socket.addEventListener('open', function () {
        if (disposed) {
          socket.close();
          return;
        }
        reconnectAttempt = 0;
        setError('');
        setConnectionState('接続済み');
        terminal.reset();
        fit();
        socket.send(JSON.stringify({ type: 'resize', cols: terminal.cols, rows: terminal.rows }));
        window.clearInterval(pingTimer);
        pingTimer = window.setInterval(function () {
          if (socket.readyState === WebSocket.OPEN) {
            socket.send(JSON.stringify({ type: 'ping' }));
          }
        }, TERMINAL_PING_MS);
        terminal.focus();
      });
      socket.addEventListener('message', function (event) {
        if (typeof event.data === 'string') {
          try {
            const message = JSON.parse(event.data);
            if (message.type === 'exit') {
              exited = true;
              setConnectionState(message.status || '終了');
              onRefresh();
            }
          } catch (parseError) {
            setError('制御メッセージを読めません');
          }
          return;
        }
        terminal.write(new Uint8Array(event.data));
      });
      socket.addEventListener('close', function () {
        window.clearInterval(pingTimer);
        if (socketRef.current === socket) {
          socketRef.current = null;
        }
        if (disposed || exited) {
          return;
        }
        reconnectAttempt += 1;
        const delay = Math.min(5000, 500 * Math.pow(2, reconnectAttempt));
        setConnectionState('切断・再接続待ち');
        reconnectTimer = window.setTimeout(connect, delay);
      });
      socket.addEventListener('error', function () {
        setError('WebSocket 接続に失敗しました');
      });
    }

    loadTerminalAssets().then(function () {
      if (disposed || !hostRef.current) {
        return;
      }
      terminal = new window.Terminal({
        cursorBlink: true,
        fontFamily: 'Consolas, "Cascadia Mono", monospace',
        fontSize: 14,
        scrollback: scrollback || 10000,
        theme: { background: '#0c0f14', foreground: '#e6edf3' }
      });
      fitAddon = new window.FitAddon.FitAddon();
      terminal.loadAddon(fitAddon);
      terminal.open(hostRef.current);
      terminalRef.current = terminal;
      dataDisposable = terminal.onData(send);
      resizeDisposable = terminal.onResize(function (size) {
        const socket = socketRef.current;
        if (socket && socket.readyState === WebSocket.OPEN) {
          socket.send(JSON.stringify({ type: 'resize', cols: size.cols, rows: size.rows }));
        }
      });
      if (window.ResizeObserver) {
        resizeObserver = new ResizeObserver(fit);
        resizeObserver.observe(hostRef.current);
      } else {
        windowResize = fit;
        window.addEventListener('resize', windowResize);
      }
      window.requestAnimationFrame(fit);
      connect();
    }).catch(function (assetError) {
      if (!disposed) {
        setError(assetError.message);
        setConnectionState('読込失敗');
      }
    });

    return function () {
      disposed = true;
      window.clearTimeout(reconnectTimer);
      window.clearInterval(pingTimer);
      if (resizeObserver) {
        resizeObserver.disconnect();
      }
      if (windowResize) {
        window.removeEventListener('resize', windowResize);
      }
      if (socketRef.current) {
        socketRef.current.close(1000, 'view changed');
        socketRef.current = null;
      }
      if (dataDisposable) {
        dataDisposable.dispose();
      }
      if (resizeDisposable) {
        resizeDisposable.dispose();
      }
      if (terminal) {
        terminal.dispose();
      }
      terminalRef.current = null;
    };
  }, [session.id, token, scrollback, send, onRefresh]);

  const keys = [
    ['Esc', '\u001b'], ['Tab', '\t'],
    ['↑', '\u001b[A'], ['↓', '\u001b[B'], ['←', '\u001b[D'], ['→', '\u001b[C'],
    ['Enter', '\r']
  ];
  return html`
    <section class="terminal-pane" data-terminal-pane>
      <div class="terminal-pane-head">
        <div>
          <strong>${session.shell}</strong>
          <span class="detail">${session.id} · ${connectionState}</span>
        </div>
        <button type="button" class="ghost" onClick=${onDetach}>一覧へ戻る</button>
      </div>
      ${error && html`<p class="error">${error}</p>`}
      <div class="terminal-screen" ref=${hostRef}></div>
      <div class="terminal-keybar" aria-label="モバイル補助キー">
        <button type="button" class="ghost" onClick=${function () {
          ctrlRef.current = !ctrlRef.current;
          setCtrl(ctrlRef.current);
          if (terminalRef.current) {
            terminalRef.current.focus();
          }
        }} aria-pressed=${ctrl}>Ctrl</button>
        ${keys.map(function (key) {
          return html`<button type="button" class="ghost" key=${key[0]} onClick=${function () {
            send(key[1]);
          }}>${key[0]}</button>`;
        })}
      </div>
    </section>
  `;
}

function TerminalPage({ config }) {
  const [token, setToken] = useState(storedToken());
  const [sessions, setSessions] = useState([]);
  const [attachedID, setAttachedID] = useState('');
  const [shell, setShell] = useState(Object.keys(config.shells || {}).sort()[0] || '');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');

  const refresh = useCallback(function () {
    if (!config.enabled || !token) {
      setSessions([]);
      return Promise.resolve([]);
    }
    return terminalFetch('/api/terminal/sessions', token).then(function (items) {
      setSessions(items || []);
      setError('');
      return items || [];
    }).catch(function (requestError) {
      setError(requestError.message);
      throw requestError;
    });
  }, [config.enabled, token]);

  useEffect(function () {
    if (!config.enabled || !token) {
      return undefined;
    }
    let stopped = false;
    refresh().catch(function () {});
    const timer = window.setInterval(function () {
      if (!stopped) {
        refresh().catch(function () {});
      }
    }, SESSION_REFRESH_MS);
    return function () {
      stopped = true;
      window.clearInterval(timer);
    };
  }, [config.enabled, token, refresh]);

  if (!config.enabled) {
    return html`<${Guidance} />`;
  }

  const attached = sessions.filter(function (item) { return item.id === attachedID; })[0];
  const shellNames = Object.keys(config.shells || {}).sort();

  async function createSession() {
    if (!shell || busy) {
      return;
    }
    setBusy(true);
    setError('');
    try {
      const created = await terminalFetch('/api/terminal/sessions', token, {
        method: 'POST', body: { shell: shell }
      });
      await refresh();
      setAttachedID(created.id);
    } catch (requestError) {
      setError(requestError.message);
    }
    setBusy(false);
  }

  async function terminate(session) {
    if (!window.confirm(session.shell + ' (' + session.id + ') を強制終了しますか?')) {
      return;
    }
    setBusy(true);
    try {
      await terminalFetch('/api/terminal/sessions/' + encodeURIComponent(session.id), token, {
        method: 'DELETE'
      });
      if (attachedID === session.id) {
        setAttachedID('');
      }
      await refresh();
    } catch (requestError) {
      setError(requestError.message);
    }
    setBusy(false);
  }

  return html`
    <div class="terminal-area">
      <${TokenForm}
        token=${token}
        onSave=${function (nextToken) { saveToken(nextToken); setToken(nextToken); }}
        onForget=${function () { saveToken(''); setToken(''); setAttachedID(''); }}
      />
      ${!token && html`<p class="empty">トークンを保存するとセッション一覧へ接続します。</p>`}
      ${token && html`
        <div class="terminal-toolbar">
          <label>新しいセッション
            <select value=${shell} onChange=${function (event) { setShell(event.currentTarget.value); }}>
              ${shellNames.map(function (name) { return html`<option value=${name} key=${name}>${name}</option>`; })}
            </select>
          </label>
          <button type="button" disabled=${busy || !shell} onClick=${createSession}>作成してアタッチ</button>
          <button type="button" class="ghost" disabled=${busy} onClick=${function () {
            refresh().catch(function () {});
          }}>更新</button>
        </div>
        ${shellNames.length === 0 && html`<p class="error">terminal.shells が設定されていません。</p>`}
        ${error && html`<p class="error">${error}</p>`}
        <${SessionTable}
          sessions=${sessions}
          attachedID=${attachedID}
          onAttach=${setAttachedID}
          onTerminate=${terminate}
        />
        ${attached && html`
          <${TerminalPane}
            session=${attached}
            token=${token}
            scrollback=${config.scrollback}
            onDetach=${function () { setAttachedID(''); }}
            onRefresh=${refresh}
          />
        `}
      `}
    </div>
  `;
}

export async function renderTerminalArea(parts, mounted) {
  const root = document.getElementById('view');
  try {
    const config = await window.ConstellationCore.getJSON('/api/config');
    if (!mounted(root)) {
      return;
    }
    clearLoading(root);
    renderPreact(html`<${TerminalPage} config=${config.terminal} />`, root);
  } catch (error) {
    if (!mounted(root)) {
      return;
    }
    clearLoading(root);
    renderPreact(html`<p class="error">${error.message}</p>`, root);
  }
  return function () {
    renderPreact(null, root);
  };
}
