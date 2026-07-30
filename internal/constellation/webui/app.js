'use strict';

// constellation WebUI のルータとライブ更新。ナビの描画は Preact の shell.js、
// 各領域の描画は webui/views/<area>.js が担当する。

const ROUTES = {
  tasks: {
    view: 'tasks',
    render: function (parts, mounted) {
      return import('/views/tasks.js').then(function (module) {
        return module.renderTasks(parts[0] || '', mounted);
      });
    }
  },
  knowledge: { view: 'knowledge', render: function (parts, mounted) { return renderKnowledgeArea(parts, mounted); } },
  agents: { view: 'agents', render: function (parts, mounted) { return renderAgents(parts, mounted); } },
  repos: { view: 'repos', render: function (parts, mounted) { return renderRepos(parts, mounted); } },
  terminal: {
    view: 'terminal',
    render: function (parts, mounted) {
      return import('/views/terminal.js').then(function (module) {
        return module.renderTerminalArea(parts, mounted);
      });
    }
  },
  settings: { view: 'settings', render: function (parts, mounted) { return renderSettings(parts, mounted); } }
};

const DEFAULT_ROUTE = 'tasks';
let ACTIVE_VIEW_CLEANUP = null;
let NAVIGATION = null;
const HEALTH_POLL_MS = 30000;
let HEALTH_POLL = null;
// board-seen はタスクビューの mount / unmount と独立して保持する。確認状態は API 上も
// 単調増加なので、status の再読込は既知の ID を消さずにマージする。
const BOARD_SEEN = new Set();
const BOARD_SEEN_SUBSCRIBERS = new Set();
let BOARD_SEEN_SYNC = null;

function boardSeenIDs(result) {
  if (Array.isArray(result)) {
    return result.filter(function (id) { return typeof id === 'string' && id !== ''; });
  }
  if (!result || typeof result !== 'object') {
    return [];
  }
  const ids = result.seen || result.ids || result.board_seen || (result.id ? [result.id] : []);
  return Array.isArray(ids) ? ids.filter(function (id) { return typeof id === 'string' && id !== ''; }) : [];
}

function publishBoardSeen() {
  BOARD_SEEN_SUBSCRIBERS.forEach(function (listener) { listener(); });
}

function mergeBoardSeen(result) {
  let changed = false;
  boardSeenIDs(result).forEach(function (id) {
    if (!BOARD_SEEN.has(id)) {
      BOARD_SEEN.add(id);
      changed = true;
    }
  });
  if (changed) {
    publishBoardSeen();
  }
}

function syncBoardSeen() {
  if (BOARD_SEEN_SYNC) {
    return BOARD_SEEN_SYNC;
  }
  BOARD_SEEN_SYNC = getJSON('/api/status?summary=1').then(function (status) {
    mergeBoardSeen(status);
  }).catch(function (error) {
    // SSE 復帰時の補完は表示中の画面を失敗にしない。次回の再接続/タブ表示で再試行する。
    log('board seen sync: ' + error.message);
  }).finally(function () {
    BOARD_SEEN_SYNC = null;
  });
  return BOARD_SEEN_SYNC;
}

window.ConstellationBoardSeen = {
  has: function (id) { return BOARD_SEEN.has(id); },
  merge: mergeBoardSeen,
  snapshot: function () { return new Set(BOARD_SEEN); },
  subscribe: function (listener) {
    BOARD_SEEN_SUBSCRIBERS.add(listener);
    return function () { BOARD_SEEN_SUBSCRIBERS.delete(listener); };
  },
  sync: syncBoardSeen
};
window.addEventListener('constellation:board-seen', function (event) {
  mergeBoardSeen(event.detail);
});

function currentRoute() {
  const hash = (location.hash || '#/' + DEFAULT_ROUTE).replace(/^#/, '');
  const parts = hash.split('/').filter(function (part) { return part !== ''; })
    .map(function (part) { return decodeURIComponent(part); });
  const route = ROUTES[parts[0]];
  if (!route) {
    return { entry: ROUTES[DEFAULT_ROUTE], parts: [] };
  }
  return { entry: route, parts: parts.slice(1) };
}

async function renderApp() {
  const mounted = beginViewMount();
  if (ACTIVE_VIEW_CLEANUP) {
    ACTIVE_VIEW_CLEANUP();
    ACTIVE_VIEW_CLEANUP = null;
  }
  clearTimers();
  const route = currentRoute();
  if (NAVIGATION) {
    NAVIGATION.setActive(route.entry.view);
  }
  showLoading(viewElement);
  try {
    const cleanup = await route.entry.render(route.parts, mounted);
    if (!mounted()) {
      if (typeof cleanup === 'function') {
        cleanup();
      }
      return;
    }
    if (typeof cleanup === 'function') {
      ACTIVE_VIEW_CLEANUP = cleanup;
    }
  } catch (error) {
    if (!mounted()) {
      return;
    }
    showError(error);
  }
  if (route.entry.view !== 'tasks') {
    try {
      const inbox = await getJSON('/api/inbox');
      if (!mounted()) {
        return;
      }
      setTasksBadge((inbox.items || []).length);
    } catch (error) {
      if (!mounted()) {
        return;
      }
      setTasksBadge(0);
    }
  }
}

function setTasksBadge(count) {
  if (NAVIGATION) {
    NAVIGATION.setBadge(count);
  }
}

async function loadHealth() {
  try {
    const report = await getJSON('/api/health');
    showSystemHealth(report);
  } catch (error) {
    showSystemHealth({
      status: 'unavailable',
      components: [{
        component: 'serve',
        status: 'unavailable',
        code: error.code || 'health_unavailable',
        message: error.message,
        consecutive_failures: 1
      }]
    });
  }
}

function startHealthPolling() {
  loadHealth();
  if (HEALTH_POLL !== null) {
    return;
  }
  HEALTH_POLL = window.setInterval(loadHealth, HEALTH_POLL_MS);
}

// SSE は投影の変更だけを画面へ反映する。serve 側だけの運転イベントは購読しない。
function connectEvents() {
  const source = new EventSource('/api/events');
  source.addEventListener('ready', function () {
    liveElement.classList.add('on');
  });
  source.addEventListener('open', function () {
    // 再接続中に取りこぼした board-seen を status の永続状態から補完する。
    syncBoardSeen();
    startHealthPolling();
  });
  source.addEventListener('change', function () {
    renderApp();
  });
  // 完了カードの確認はボード内だけで整合させる。ここで renderApp() を呼ぶと
  // スケルトンと全体再描画が入り、楽観的に消したカードと横スクロール位置を失う。
  source.addEventListener('board-seen', function (event) {
    try {
      mergeBoardSeen(JSON.parse(event.data));
    } catch (error) {
      log('board seen event: ' + error.message);
    }
  });
  source.addEventListener('error', function () {
    liveElement.classList.remove('on');
  });
}

async function boot() {
  const shell = await import('/shell.js');
  NAVIGATION = shell.mountNavigation(currentRoute().entry.view);
  await renderApp();
  connectEvents();
}

window.setTasksBadge = setTasksBadge;
window.renderApp = renderApp;
window.addEventListener('hashchange', renderApp);
boot();
