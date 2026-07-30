import {
  html,
  render as renderPreact
} from './vendor/preact-standalone.module.js';

const NAVIGATION_ITEMS = [
  { key: 'tasks', label: 'タスク管理', note: '依頼の全量と、いま要対応のもの' },
  { key: 'knowledge', label: '知識管理', note: '知識エントリと知識候補の閲覧' },
  { key: 'agents', label: 'エージェント管理', note: '実行の様子と実行プロファイル' },
  { key: 'repos', label: 'リポジトリ管理', note: '変更・作業場所・repo 設定' },
  { key: 'terminal', label: 'ターミナル', note: 'operator シェルへ接続する Web ターミナル' },
  { key: 'settings', label: '設定', note: 'cst config の編集' }
];
const ICONS = {
  tasks: '✓',
  knowledge: '◆',
  agents: '▶',
  repos: '⌘',
  terminal: '›_',
  settings: '⚙'
};

let shellState = {
  active: 'tasks',
  badge: 0,
  drawerOpen: false,
  items: []
};

function closeDrawer() {
  if (!shellState.drawerOpen) {
    return;
  }
  shellState.drawerOpen = false;
  paint();
}

function setDrawer(open) {
  shellState.drawerOpen = open;
  paint();
}

function Navigation() {
  return html`
    <div>
      <button
        type="button"
        class="drawer-scrim"
        aria-label="ナビゲーションを閉じる"
        onClick=${closeDrawer}
        hidden=${!shellState.drawerOpen}
      ></button>
      <aside class=${'sidebar' + (shellState.drawerOpen ? ' open' : '')} aria-label="管理領域">
        <div class="sidebar-brand">constellation</div>
        <nav class="sidebar-nav" aria-label="管理領域">
          ${shellState.items.map((item) => html`
            <a
              key=${item.key}
              class=${'nav-item' + (shellState.active === item.key ? ' active' : '')}
              href=${'#/' + item.key}
              data-view=${item.key}
              title=${item.note || ''}
              onClick=${closeDrawer}
            >
              <span class="nav-icon" aria-hidden="true">${ICONS[item.key] || '•'}</span>
              <span class="nav-label">${item.label}</span>
              ${item.key === 'tasks' && shellState.badge > 0
                ? html`<span class="badge" id="tasks-badge">${shellState.badge}</span>`
                : null}
            </a>
          `)}
        </nav>
      </aside>
    </div>
  `;
}

function Header() {
  const current = shellState.items.find((item) => item.key === shellState.active);
  return html`
    <div class="shell-header">
      <button
        type="button"
        class="drawer-toggle ghost"
        aria-label="ナビゲーションを開く"
        aria-controls="navigation-root"
        aria-expanded=${String(shellState.drawerOpen)}
        onClick=${() => setDrawer(!shellState.drawerOpen)}
      >
        <span aria-hidden="true">☰</span>
      </button>
      <span class="current-area">${current ? current.label : ''}</span>
    </div>
  `;
}

function paint() {
  renderPreact(html`<${Navigation} />`, document.getElementById('navigation-root'));
  renderPreact(html`<${Header} />`, document.getElementById('header-root'));
  document.body.classList.toggle('drawer-open', shellState.drawerOpen);
}

export function mountNavigation(active) {
  shellState.items = NAVIGATION_ITEMS;
  shellState.active = active || 'tasks';
  paint();

  const onKeyDown = (event) => {
    if (event.key === 'Escape') {
      closeDrawer();
    }
  };
  window.addEventListener('keydown', onKeyDown);

  return {
    setActive(view) {
      shellState.active = view;
      shellState.drawerOpen = false;
      paint();
    },
    setBadge(count) {
      shellState.badge = Number(count) || 0;
      paint();
    },
    close: closeDrawer,
    destroy() {
      window.removeEventListener('keydown', onKeyDown);
      renderPreact(null, document.getElementById('navigation-root'));
      renderPreact(null, document.getElementById('header-root'));
    }
  };
}
