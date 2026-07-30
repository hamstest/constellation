'use strict';

// 領域: リポジトリ管理(C6.4 / design-c64 §リポジトリ管理)。
//
// ツールバーで repo を選び、内部タブで 変更 / 作業場所 / 設定 を切り替える。
// タブごとに必要な API だけを読む(開いていないタブのデータは取りに行かない)。

const REPO_CHANGES_TABLE = tableState({ sort: 'ref', dir: -1 });
const REPO_WORKTREES_TABLE = tableState({ sort: 'branch', dir: 1 });

const REPO_TABS = ['changes', 'worktrees', 'config'];

let REPOS_SELECTED = '';
let REPOS_TAB = 'changes';

async function renderRepos(parts, mounted) {
  const config = await getJSON('/api/config');
  if (!mounted(viewElement)) {
    return;
  }
  const labels = Object.keys(config.repos || {}).sort();
  if (labels.length === 0) {
    viewElement.innerHTML = emptyState('config.repos が空です(設定タブから追加してください)', '○');
    return;
  }

  let repo = parts[0] || REPOS_SELECTED;
  if (labels.indexOf(repo) < 0) {
    repo = labels[0];
  }
  REPOS_SELECTED = repo;
  let tab = parts[1] || REPOS_TAB;
  if (REPO_TABS.indexOf(tab) < 0) {
    tab = 'changes';
  }
  REPOS_TAB = tab;
  const selected = parts[2] || '';

  let html = '<div class="toolbar repo-bar"><label class="tf"><span>リポジトリ</span><select id="repo-pick">';
  labels.forEach(function (label) {
    html += '<option value="' + escapeHtml(label) + '"' + (label === repo ? ' selected' : '') + '>' +
      escapeHtml(label) + '</option>';
  });
  html += '</select></label><span class="detail">' + escapeHtml(config.repos[repo]) + '</span></div>';
  viewElement.innerHTML = html + '<div id="repo-tabs"></div>';

  document.getElementById('repo-pick').addEventListener('change', function () {
    location.hash = '#/repos/' + encodeURIComponent(this.value) + '/' + REPOS_TAB;
  });

  const panel = innerTabs(document.getElementById('repo-tabs'), [
    { key: 'changes', label: 'change' },
    { key: 'worktrees', label: 'worktree' },
    { key: 'config', label: '設定' }
  ], tab, function (key) {
    location.hash = '#/repos/' + encodeURIComponent(repo) + '/' + key;
  });

  if (tab === 'worktrees') {
    await drawWorktrees(panel, repo, mounted);
    return;
  }
  if (tab === 'config') {
    await drawRepoConfig(panel, repo, mounted);
    return;
  }
  await drawRepoChanges(panel, repo, selected, mounted);
}

function repoHash(repo, tab, selection) {
  return '#/repos/' + encodeURIComponent(repo) + '/' + tab +
    (selection ? '/' + encodeURIComponent(selection) : '');
}

// --- 変更 --------------------------------------------------------------------

async function drawRepoChanges(container, repo, selected, mounted) {
  // Change 一覧にも依頼の契約本文は不要。summary で本文の初期取得を避ける。
  const status = await getJSON('/api/status?summary=1');
  if (!mounted(container)) {
    return;
  }
  renderWarnings(status.warnings);
  const all = [];
  (status.rows || []).forEach(function (row) {
    (row.changes || []).forEach(function (change) { all.push(change); });
  });
  (status.orphan_changes || []).forEach(function (change) { all.push(change); });
  const changes = all.filter(function (change) { return change.repo === repo; });

  const panes = masterDetail(container, {
    open: selected !== '', backHash: repoHash(repo, 'changes'), title: selected
  });
  const statuses = uniqueValues(changes.map(function (change) { return change.status; }));
  const levels = uniqueValues(changes.map(function (change) { return change.level; }));

  dataTable(panes.list, {
    state: REPO_CHANGES_TABLE,
    rows: changes,
    key: function (change) { return change.ref; },
    selected: selected,
    empty: 'changeはありません',
    columns: [
      {
        key: 'ref', label: '対象', priority: true,
        cell: function (change) { return '<span class="ref">' + escapeHtml(change.ref) + '</span>'; }
      },
      { key: 'status', label: '状態', priority: true, cell: function (change) { return stateCell(change.status); } },
      { key: 'level', label: 'level' },
      { key: 'branch', label: 'branch' },
      {
        key: 'title', label: 'タイトル', wide: true,
        cell: function (change) {
          return escapeHtml(change.title || '') + (change.task ?
            '<span class="detail block">' + escapeHtml(change.task) + '</span>' : '');
        }
      }
    ],
    filters: [
      { key: 'status', label: '状態', options: statuses.map(function (s) { return { value: s, label: s }; }) },
      { key: 'level', label: 'level', options: levels }
    ],
    search: {
      placeholder: 'ID・タイトル・branch の部分一致',
      text: function (change) { return change.ref + ' ' + (change.title || '') + ' ' + change.branch; }
    },
    onSelect: function (change) { location.hash = repoHash(repo, 'changes', change.ref); }
  });

  const found = changes.filter(function (change) { return change.ref === selected; })[0];
  if (!found) {
    panes.detail.innerHTML = emptyState('左の一覧からchange' +
      'を選ぶと、ここに詳細が出ます。', '↗');
    return;
  }
  panes.detail.innerHTML = '<div class="detail-head"><h2>' +
    escapeHtml(found.title || found.ref) + '</h2></div>' +
    (found.task ? paneSection('request',
      '<a class="button" href="' + requestHref(found.task) + '">' +
      escapeHtml(found.task + ' を開く') + '</a>') : '') +
    paneSection('このchange', changeDetail(found));
  bindChangeDetail(panes.detail, mounted);
}

// --- 作業場所(貸与中 worktree) ----------------------------------------------

async function drawWorktrees(container, repo, mounted) {
  const detail = await getJSON('/api/repo?name=' + encodeURIComponent(repo));
  if (!mounted(container)) {
    return;
  }
  dataTable(container, {
    state: REPO_WORKTREES_TABLE,
    rows: detail.worktrees || [],
    key: function (worktree) { return worktree.dir; },
    empty: '貸与中のworktreeはありません',
    columns: [
      { key: 'branch', label: '対象', priority: true, text: function (worktree) { return worktree.branch || '(detached)'; } },
      {
        key: 'dir', label: 'ディレクトリ', wide: true,
        cell: function (worktree) { return '<span class="ref">' + escapeHtml(worktree.dir) + '</span>'; }
      },
      {
        key: 'change', label: '状態 / change', priority: true,
        text: function (worktree) { return worktree.change || ''; },
        cell: function (worktree) {
          return worktree.change ? '<a href="' + repoHash(repo, 'changes', worktree.change) + '">' +
            escapeHtml(worktree.change) + '</a>' + chip(worktree.change_status) : '';
        }
      },
      { key: 'head', label: 'HEAD', cell: function (worktree) { return '<span class="ref">' + escapeHtml((worktree.head || '').slice(0, 10)) + '</span>'; } }
    ],
    search: {
      placeholder: 'branch・ディレクトリの部分一致',
      text: function (worktree) { return (worktree.branch || '') + ' ' + worktree.dir; }
    },
    action: {
      cell: function () { return '<button type="button" class="mini warn" data-row-action>返却する</button>'; },
      run: async function (worktree, button) {
        if (!window.confirm(worktree.dir +
          '\n\nこの貸与worktreeを返却しますか?(ブランチとchangeは残ります)')) {
          return;
        }
        setBusy(button, true);
        try {
          const result = await postJSON('/api/repo/return', { name: repo, dir: worktree.dir });
          if (!mounted(button)) {
            return;
          }
          log('return ' + worktree.dir + ': ' + ((result && result.output) || 'ok').trim());
          await window.renderApp();
        } catch (error) {
          if (!mounted(button)) {
            return;
          }
          log('return: ' + error.message);
          setBusy(button, false);
        }
      }
    }
  });
}

// --- repo 設定(forge) -------------------------------------------------------

const RULE_COLUMNS = [
  'human', 'operator', 'agent', 'verify'
];

async function drawRepoConfig(container, repo, mounted) {
  const result = await getJSON('/api/repo-config?name=' + encodeURIComponent(repo));
  if (!mounted(container)) {
    return;
  }
  const config = result.config;

  let html = '<div id="repo-config-form">';
  html += keyValues([
    ['path', result.path],
    ['name', config.name + '(表示のみ)'],
    ['default_branch', config.default_branch + '(表示のみ)']
  ]);
  const ruleView = {};
  result.levels.forEach(function (level) {
    const rule = config.submit_rules[level] || {};
    const requiredKinds = rule.require || [];
    ruleView[level] = {
      human: requiredKinds.indexOf('human') >= 0,
      operator: requiredKinds.indexOf('operator') >= 0,
      agent: requiredKinds.indexOf('agent') >= 0,
      verify: rule.verify === true
    };
  });
  html += ruleMatrix(
    'submit_rules(チェックした項目が submit の必須条件。確認は agent → operator → human の順)',
    result.levels, RULE_COLUMNS, ruleView
  );
  html += textField('verify', 'verify(検証コマンド。空なら未設定)', config.verify || '', 'go test ./...');
  html += listEditor('collect_exclude', 'collect_exclude', [{ key: 'value', label: 'glob' }],
    (config.collect_exclude || []).map(function (value) { return { value: value }; }));
  html += '<div class="actions"><button type="button" id="repo-config-save">保存する</button></div>';
  container.innerHTML = html + '</div>';

  const form = container.querySelector('#repo-config-form');
  bindForm(form);
  container.querySelector('#repo-config-save').addEventListener('click', async function () {
    const element = this;
    const matrix = ruleMatrixValues(form, result.levels, RULE_COLUMNS);
    const submitRules = {};
    result.levels.forEach(function (level) {
      submitRules[level] = {
        require: ['human', 'operator', 'agent'].filter(function (kind) {
          return matrix[level][kind];
        }),
        verify: matrix[level].verify
      };
    });
    const payload = {
      verify: fieldValue(form, 'verify'),
      collect_exclude: listStrings(form, 'collect_exclude'),
      submit_rules: submitRules
    };
    const before = {
      verify: config.verify || '',
      collect_exclude: config.collect_exclude || [],
      submit_rules: config.submit_rules
    };
    if (!confirmSave('repo 設定 ' + result.name + ' を保存', summarizeChanges(before, payload))) {
      return;
    }
    const saved = await saveWith(element, result.name, function () {
      return putJSON('/api/repo-config?name=' + encodeURIComponent(result.name), payload);
    });
    if (!mounted(element)) {
      return;
    }
    if (saved) {
      await window.renderApp();
    }
  });
}
