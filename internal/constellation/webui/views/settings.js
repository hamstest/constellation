'use strict';

// 領域: 設定(C6.4 / design-c64 §設定)。
//
// cst config(repos / profiles 対応・WIP・serve・terminal・通知)の構造化フォーム。
// 実行プロファイルの編集はエージェント管理へ、repo 設定はリポジトリ管理へ置いた。

async function renderSettings(parts, mounted) {
  viewElement.innerHTML = '<div id="settings-config"></div>';
  await drawConfigEditor(viewElement.querySelector('#settings-config'), mounted);
}

// --- cst config --------------------------------------------------------------

function settingItem(control, help) {
  return '<div class="setting-item">' + control +
    '<p class="field-help">' + escapeHtml(help) + '</p></div>';
}

function readOnlySetting(name, value, help) {
  return '<div class="readonly-setting"><div class="ref">' + escapeHtml(name) + '</div>' +
    '<div class="readonly-value">' + escapeHtml(value || '') + '</div>' +
    '<p class="field-help">' + escapeHtml(help) + '</p></div>';
}

async function drawConfigEditor(container, mounted) {
  const config = await getJSON('/api/config');
  if (!mounted(container)) {
    return;
  }
  const repoLabels = Object.keys(config.repos || {}).sort();
  const profileGroups = groupedProfileOptions(config.available_profiles || []);

  let html = '<div id="config-form">';
  html += '<p class="detail">' + escapeHtml(config.path) + '</p>';
  html += settingItem(listEditor('repos', 'repos(名前とパス)', [
    { key: 'name', label: '名前' },
    { key: 'path', label: 'パス' }
  ], repoLabels.map(function (label) { return { name: label, path: config.repos[label] }; })),
  'project 名から操作対象のリポジトリへ解決する対応を設定します。');
  html += settingItem(listEditor('profiles', 'profiles(project の既定プロファイル)', [
    { key: 'project', label: 'project', kind: 'select', options: repoLabels },
    { key: 'profile', label: '実装プロファイル', kind: 'select', groups: profileGroups },
    { key: 'reviewer', label: 'レビュープロファイル', kind: 'select', groups: profileGroups }
  ], Object.keys(config.profiles || {}).sort().map(function (project) {
    return {
      project: project,
      profile: (config.profiles[project] || {}).default,
      reviewer: (config.profiles[project] || {}).reviewer || 'reviewer'
    };
  })), 'project ごとに実装担当とレビュー担当の実行プロファイルを選びます。');
  html += settingItem(numberField('wip_global', 'wip.global', config.wip.global, 1),
    '全 project を合わせて同時進行できる依頼数の上限です。');
  html += settingItem(numberField('wip_per_project', 'wip.per_project', config.wip.per_project, 1),
    '同じ project 内で同時進行できる依頼数の上限です。');
  html += settingItem(numberField('autopilot_max_consecutive_failures',
    'autopilot_max_consecutive_failures', config.autopilot_max_consecutive_failures, 1),
  '自動運転を停止するまで許容する連続失敗回数です。');
  html += settingItem(numberField('agent_review_max_rounds', 'agent_review_max_rounds',
    config.agent_review_max_rounds, 1),
  'エージェントレビューと修正を繰り返せる最大ラウンド数です。');
  html += settingItem(textField('serve_addr', 'serve.addr', config.serve.addr, '127.0.0.1:9700'),
    'WebUI と API を待ち受けるループバックアドレスとポートです。');
  html += settingItem(numberField('serve_poll', 'serve.poll_interval(秒)', config.serve.poll_interval, 0),
    '状態を読み直して画面へ通知するポーリング間隔です。');
  html += '<h3>Web ターミナル</h3>';
  html += settingItem(checkboxField('terminal_enabled', 'terminal.enabled(明示的に有効化)',
    config.terminal.enabled), 'Web ターミナル機能を明示的に有効化するスイッチです。');
  html += settingItem(listEditor('serve_trusted_hosts', 'serve.trusted_hosts', [
    { key: 'host', label: 'hostname' }
  ], (config.serve.trusted_hosts || []).map(function (host) { return { host: host }; })),
  'Tailscale 等で利用する際に Host / Origin として追加許可する hostname です。');
  html += settingItem('<div class="field"><label for="f-terminal_token">terminal.token</label>' +
    '<input id="f-terminal_token" type="password" data-field="terminal_token" value="" autocomplete="new-password" ' +
    'placeholder="' + escapeHtml(config.terminal.token_set ? '設定済み(空欄なら維持)' : '有効化時は必須') + '"></div>',
  'WebSocket 接続時に要求する、通常の serve とは独立した認証トークンです。');
  html += settingItem(numberField('terminal_scrollback', 'terminal.scrollback(行相当)',
    config.terminal.scrollback, 1), '各ターミナルセッションで保持する履歴の行数です。');
  html += settingItem(listEditor('terminal_shells', 'terminal.shells', [
    { key: 'name', label: 'シェル名' },
    { key: 'command', label: 'command', kind: 'lines' },
    { key: 'cwd', label: 'cwd(空なら serve の作業ディレクトリ)' }
  ], Object.keys(config.terminal.shells || {}).sort().map(function (name) {
    return {
      name: name,
      command: config.terminal.shells[name].command || [],
      cwd: config.terminal.shells[name].cwd || ''
    };
  })), 'WebUI から起動を許可するシェルの command と開始ディレクトリです。');
  html += settingItem(textField('notify_command', 'notify_command', config.notify_command || '',
    '未設定なら空のまま'), '新しい判断待ちを外部へ通知するコマンドのパスです。');
  html += '<div class="actions"><button type="button" id="config-save">保存する</button></div>';
  html += '</div>';

  let readOnly = readOnlySetting('tracker_home', config.tracker_home,
    '依頼・Issue・Bug を保存する tracker home の解決済みパスです。');
  readOnly += readOnlySetting('runner_home', config.runner_home,
    'run・profile・実行記録を保存する runner home の解決済みパスです。');
  readOnly += readOnlySetting('store', config.store,
    '知識エントリを読み取る store の解決済みパスです。');
  Object.keys(config.bins || {}).sort().forEach(function (name) {
    readOnly += readOnlySetting('bins.' + name, config.bins[name],
      name + ' コマンドとして使用する実行ファイルの解決済みパスです。');
  });
  container.innerHTML = html + paneSection('表示のみ', readOnly);

  const form = container.querySelector('#config-form');
  bindForm(form);
  container.querySelector('#config-save').addEventListener('click', async function () {
    const element = this;
    const repos = {};
    listValues(form, 'repos').forEach(function (row) { repos[row.name] = row.path; });
    const profiles = {};
    listValues(form, 'profiles').forEach(function (row) {
      profiles[row.project] = { default: row.profile, reviewer: row.reviewer };
    });
    const terminalShells = {};
    listValues(form, 'terminal_shells').forEach(function (row) {
      terminalShells[row.name] = { command: row.command, cwd: row.cwd };
    });
    const trustedHosts = listValues(form, 'serve_trusted_hosts').map(function (row) { return row.host; });
    const payload = {
      repos: repos,
      profiles: profiles,
      wip: { global: fieldNumber(form, 'wip_global'), per_project: fieldNumber(form, 'wip_per_project') },
      autopilot_max_consecutive_failures: fieldNumber(form, 'autopilot_max_consecutive_failures'),
      agent_review_max_rounds: fieldNumber(form, 'agent_review_max_rounds'),
      serve: {
        addr: fieldValue(form, 'serve_addr'),
        poll_interval: fieldNumber(form, 'serve_poll'),
        // UI が扱わない serve フィールドは更新時に現行値だけを保つ。
        autopilot: config.serve.autopilot,
        trusted_hosts: trustedHosts
      },
      terminal: {
        enabled: fieldValue(form, 'terminal_enabled') === true,
        token: fieldValue(form, 'terminal_token'),
        shells: terminalShells,
        scrollback: fieldNumber(form, 'terminal_scrollback')
      },
      notify_command: fieldValue(form, 'notify_command'),
      clear_notify_command: fieldValue(form, 'notify_command') === ''
    };
    const before = {
      repos: config.repos,
      profiles: config.profiles,
      wip: config.wip,
      autopilot_max_consecutive_failures: config.autopilot_max_consecutive_failures,
      agent_review_max_rounds: config.agent_review_max_rounds,
      serve: config.serve,
      terminal: {
        enabled: config.terminal.enabled,
        token: config.terminal.token_set ? '設定済み' : '未設定',
        shells: config.terminal.shells,
        scrollback: config.terminal.scrollback
      },
      notify_command: config.notify_command || ''
    };
    const after = {
      repos: payload.repos, profiles: payload.profiles, wip: payload.wip,
      autopilot_max_consecutive_failures: payload.autopilot_max_consecutive_failures,
      agent_review_max_rounds: payload.agent_review_max_rounds,
      serve: payload.serve,
      terminal: {
        enabled: payload.terminal.enabled,
        token: payload.terminal.token === '' ? '維持' : '変更',
        shells: payload.terminal.shells,
        scrollback: payload.terminal.scrollback
      },
      notify_command: payload.notify_command
    };
    if (!confirmSave('cst config を保存', summarizeChanges(before, after))) {
      return;
    }
    const result = await saveWith(element, 'config', function () {
      return putJSON('/api/config', payload);
    });
    if (!mounted(element)) {
      return;
    }
    if (result) {
      await window.renderApp();
    }
  });
}

function groupedProfileOptions(names) {
  const shared = [];
  const projects = {};
  (names || []).forEach(function (name) {
    const slash = name.indexOf('/');
    if (slash < 0) {
      shared.push(name);
      return;
    }
    const project = name.slice(0, slash);
    if (!projects[project]) {
      projects[project] = [];
    }
    projects[project].push(name);
  });
  const groups = [{ label: '共有', options: shared.sort() }];
  Object.keys(projects).sort().forEach(function (project) {
    groups.push({ label: project + ' 固有', options: projects[project].sort() });
  });
  return groups;
}
