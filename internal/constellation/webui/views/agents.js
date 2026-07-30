'use strict';

// 領域: エージェント管理(C6.4 / design-c64 §エージェント管理)。
//
// 内部タブ 2 つ:
//   実行         … run テーブル + 詳細ペイン(manifest / セクション / blocked)。ログは「見る」で開始
//   プロファイル … 一覧 + 選択式フォーム編集(adapter 連動モデル・effort・権限・知識クエリ)
// role やモデルの設定はこの領域に集約する。

const AGENT_RUNS_TABLE = tableState({ sort: 'run_id', dir: -1 });
const AGENT_PROFILE_TABLES = {};
const NEW_PROFILE = '+new';

let AGENTS_TAB = 'runs';
let AGENT_RUN_TAB = 'overview';

async function renderAgents(parts, mounted) {
  let tab = parts[0] || AGENTS_TAB;
  let selected = parts[1] || '';
  if (tab === 'profile-new') {
    tab = 'profiles';
    selected = NEW_PROFILE;
  }
  if (tab !== 'runs' && tab !== 'profiles') {
    tab = 'runs';
    selected = '';
  }
  AGENTS_TAB = tab;

  viewElement.innerHTML = '<div id="agents-tabs"></div>';
  const panel = innerTabs(document.getElementById('agents-tabs'), [
    { key: 'runs', label: 'run' },
    { key: 'profiles', label: 'プロファイル' }
  ], tab, function (key) {
    location.hash = '#/agents/' + key;
  });

  if (tab === 'profiles') {
    await drawProfiles(panel, selected, mounted);
    return;
  }
  await drawRuns(panel, selected, mounted);
}

// --- 実行 --------------------------------------------------------------------

async function drawRuns(container, selected, mounted) {
  const result = await getJSON('/api/runs');
  if (!mounted(container)) {
    return;
  }
  const runs = result.runs || [];
  const panes = masterDetail(container, {
    open: selected !== '', backHash: '#/agents/runs', title: selected
  });

  const profiles = uniqueValues(runs.map(function (run) { return run.profile; }));
  const statuses = uniqueValues(runs.map(function (run) { return run.status; }));

  dataTable(panes.list, {
    state: AGENT_RUNS_TABLE,
    rows: runs,
    key: function (run) { return run.run_id; },
    selected: selected,
    empty: 'runはありません',
    columns: [
      {
        key: 'run_id', label: '対象', wide: true, priority: true,
        cell: function (run) { return '<span class="ref">' + escapeHtml(run.run_id) + '</span>'; }
      },
      { key: 'status', label: '状態', priority: true, cell: function (run) { return stateCell(run.status); } },
      {
        key: 'task', label: 'request',
        text: function (run) { return run.task || ''; },
        cell: function (run) {
          return run.task ? '<a href="' + requestHref(run.task) + '">' + escapeHtml(run.task) + '</a>' :
            '<span class="detail">(紐づきません)</span>';
        }
      },
      { key: 'profile', label: 'プロファイル' },
      {
        key: 'started_at', label: '開始',
        cell: function (run) {
          return '<span class="detail">' + escapeHtml((run.started_at || '').replace('T', ' ').slice(0, 19)) +
            '</span>';
        }
      }
    ],
    filters: [
      { key: 'status', label: '状態', options: statuses.map(function (s) { return { value: s, label: s }; }) },
      { key: 'profile', label: 'プロファイル', options: profiles },
      {
        key: 'task', label: 'request', blank: '(すべて)',
        options: [{ value: 'linked', label: '依頼あり' }, { value: 'orphan', label: '依頼に紐づかない' }],
        match: function (run, value) { return value === 'linked' ? !!run.task : !run.task; }
      }
    ],
    search: {
      placeholder: 'ID・プロファイルの部分一致',
      text: function (run) { return run.run_id + ' ' + run.profile + ' ' + (run.task || ''); }
    },
    onSelect: function (run) { location.hash = runHref(run.run_id); }
  });

  if (selected === '') {
    panes.detail.innerHTML = emptyState('左の一覧からrun' +
      'を選ぶと、ここに詳細が出ます。', '↗');
    return;
  }
  await drawRunDetail(panes.detail, selected, mounted);
}

async function drawRunDetail(container, runID, mounted) {
  let detail;
  try {
    // manifest / セクションは選択したときに初めて取りに行く。
    detail = await lazyGet(container, '/api/run?id=' + encodeURIComponent(runID));
  } catch (error) {
    if (!mounted(container)) {
      return;
    }
    container.innerHTML = '<p class="error">' + escapeHtml(error.message) + '</p>';
    return;
  }
  if (!mounted(container)) {
    return;
  }
  const manifest = detail.manifest || {};
  const status = detail.status || {};
  const sections = detail.sections;

  let html = '<div class="detail-head"><h2>' + escapeHtml(manifest.run_id || runID) + '</h2>' +
    '<div class="ref">' + chip(status.status, stateClass(status.status)) +
    chip(manifest.profile) + chip(manifest.adapter) + '</div></div>';
  html += '<div id="run-detail-tabs"></div>';
  container.innerHTML = html;

  const sectionCount = sections && sections.sections ? Object.keys(sections.sections).length : 0;
  const tabs = [
    { key: 'overview', label: '概要', badge: status.blocked ? '!' : '' },
    { key: 'sections', label: 'セクション', badge: String(sectionCount) },
    { key: 'log', label: 'run_tail' }
  ];
  const tabsHost = container.querySelector('#run-detail-tabs');
  const paint = function () {
    const panel = innerTabs(tabsHost, tabs, AGENT_RUN_TAB, function (key) {
      clearTimers(); // ログタブから離れたら 2 秒更新を即座に止める。
      AGENT_RUN_TAB = key;
      paint();
    });
    paintRunDetailPanel(panel, runID, manifest, status, sections, mounted);
  };
  paint();
}

function paintRunDetailPanel(panel, runID, manifest, status, sections, mounted) {
  if (AGENT_RUN_TAB === 'sections') {
    paintRunSections(panel, sections);
    return;
  }
  if (AGENT_RUN_TAB === 'log') {
    panel.innerHTML = tailPanel(runID) + cliDetails('runner tail ' + runID);
    bindTailPanels(panel, function () { return status.status; }, mounted);
    return;
  }

  let html = paneSection('manifest', keyValues([
    ['rerun_of', manifest.rerun_of ? '<a href="' + runHref(manifest.rerun_of) + '">' +
      escapeHtml(manifest.rerun_of) + '</a>' : '', true],
    ['request', manifest.task ?
      '<a href="' + requestHref(manifest.task) + '">' + escapeHtml(manifest.task) + '</a>' : '', true],
    ['project', manifest.project || ''],
    ['workspace', manifest.workspace || ''],
    ['result_source', manifest.result_source || 'none'],
    ['argv', (manifest.argv || []).join(' ')]
  ]) + (manifest.warnings || []).map(function (warning) {
      return '<p class="detail error">警告: ' + escapeHtml(warning) + '</p>';
    }).join(''));

  if (status.blocked) {
    html += paneSection('blocked', '<pre class="plain">' + escapeHtml(status.blocked.detail || '') + '</pre>');
  }
  const resumes = status.resumes || manifest.resumes || [];
  if (resumes.length > 0) {
    html += paneSection('追送の記録', '<ul class="rows">' + resumes.map(function (resume) {
      return '<li>追送 ' + escapeHtml(resume.attempt) + '<span class="detail">' +
        escapeHtml(resume.at || '') + '</span></li>';
    }).join('') + '</ul>', String(resumes.length));
  }

  html += paneSection('操作',
    (status.status === 'running' ?
      '<div class="actions"><button type="button" class="warn run-cancel">' +
      'cancel</button></div>' : '') +
    '<div class="actions"><button type="button" class="ghost run-rerun">' +
      'rerun</button></div>' +
    resumeBox(runID) +
    cliDetails('cst rerun ' + runID + ' [--profile <name>]'));
  html += paneSection('進行の説明', explainDetails(runID));

  panel.innerHTML = html;
  bindResumeBoxes(panel, mounted);
  bindExplainDetails(panel, mounted);
  panel.querySelectorAll('.run-cancel').forEach(function (button) {
    button.addEventListener('click', async function () {
      setBusy(button, true);
      try {
        const result = await postJSON('/api/run/cancel', { id: runID });
        if (!mounted(button)) {
          return;
        }
        log('cancel ' + runID + ': ' + ((result && result.output) || 'ok').trim());
        await window.renderApp();
      } catch (error) {
        if (!mounted(button)) {
          return;
        }
        log('cancel ' + runID + ': ' + error.message);
        setBusy(button, false);
      }
    });
  });
  panel.querySelectorAll('.run-rerun').forEach(function (button) {
    button.addEventListener('click', async function () {
      const selectedProfile = window.prompt('変更するプロファイル名（元と同じなら空欄）', '');
      if (selectedProfile === null) {
        return;
      }
      const profile = selectedProfile;
      setBusy(button, true);
      try {
        const result = await postJSON('/api/run/rerun', { id: runID, profile: profile });
        if (!mounted(button)) {
          return;
        }
        log('rerun ' + runID + ': ' + result.run_id);
        location.hash = runHref(result.run_id);
        await window.renderApp();
      } catch (error) {
        if (!mounted(button)) {
          return;
        }
        log('rerun ' + runID + ': ' + error.message);
        setBusy(button, false);
      }
    });
  });
}

function paintRunSections(panel, sections) {
  if (!sections || !sections.sections) {
    panel.innerHTML = emptyState('セクションはありません', '○');
    return;
  }
  let html = '';
  Object.keys(sections.sections).forEach(function (name) {
    html += paneSection(name, '<pre class="plain">' + escapeHtml(sections.sections[name]) + '</pre>');
  });
  (sections.missing || []).forEach(function (name) {
    html += '<p class="detail error">欠落: ' + escapeHtml(name) + '</p>';
  });
  panel.innerHTML = html || emptyState('セクションはありません', '○');
}

// --- プロファイル ------------------------------------------------------------

async function drawProfiles(container, selected, mounted) {
  const result = await getJSON('/api/profiles');
  if (!mounted(container)) {
    return;
  }
  const panes = masterDetail(container, {
    open: selected !== '', backHash: '#/agents/profiles', title: selected === NEW_PROFILE ? '新規' : selected
  });

  panes.list.innerHTML = '<div class="toolbar"><span class="toolbar-actions">' +
    '<button type="button" class="ghost" id="profile-new">新規作成</button></span>' +
    '<span class="detail">' + escapeHtml(result.dir) + '</span></div>' +
    '<div id="profile-groups"></div>';
  const groups = panes.list.querySelector('#profile-groups');
  drawProfileGroup(groups, '共有', result.shared || [], selected);
  Object.keys(result.projects || {}).sort().forEach(function (project) {
    drawProfileGroup(groups, project + ' 固有', result.projects[project] || [], selected);
  });

  panes.list.querySelector('#profile-new').addEventListener('click', function () {
    location.hash = '#/agents/profile-new';
  });

  if (selected === '') {
    panes.detail.innerHTML = emptyState('左の一覧からプロファイルを選ぶと、ここで編集できます。', '↗');
    return;
  }
  await drawProfileEditor(panes.detail, selected, mounted);
}

function drawProfileGroup(container, label, profiles, selected) {
  const section = document.createElement('section');
  section.className = 'profile-group';
  section.innerHTML = '<h3>' + escapeHtml(label) + '</h3><div class="profile-group-table"></div>';
  container.appendChild(section);
  if (!AGENT_PROFILE_TABLES[label]) {
    AGENT_PROFILE_TABLES[label] = tableState({ sort: 'name', dir: 1 });
  }
  dataTable(section.querySelector('.profile-group-table'), {
    state: AGENT_PROFILE_TABLES[label],
    rows: profiles,
    key: function (profile) { return profile.name; },
    selected: selected,
    empty: 'プロファイルはありません',
    columns: [
      { key: 'name', label: '対象', wide: true, priority: true },
      { key: 'adapter', label: 'adapter' },
      { key: 'model', label: 'model' },
      { key: 'effort', label: 'effort' },
      {
        key: 'valid', label: '状態', priority: true,
        text: function (profile) { return profile.valid ? 'ok' : 'ng'; },
        cell: function (profile) {
          return profile.valid ? '<span class="state-succeeded">OK</span>' :
            '<span class="state-failed" title="' + escapeHtml(profile.error || '') + '">NG</span>';
        }
      }
    ],
    search: {
      placeholder: '名前・adapter の部分一致',
      text: function (profile) { return profile.name + ' ' + (profile.adapter || '') + ' ' + (profile.model || ''); }
    },
    onSelect: function (profile) { location.hash = profileHref(profile.name); }
  });
}

async function drawProfileEditor(container, name, mounted) {
  const isNew = name === NEW_PROFILE;
  showLoading(container);
  // フォームの選択肢・knowledge 語彙・現在値は独立しているため、直列に待たない。
  const results = await Promise.all([
    getJSON('/api/profile-options'),
    getJSON('/api/knowledge/entries'),
    isNew ? Promise.resolve({ raw: {}, path: '' }) : getJSON('/api/profile?name=' + encodeURIComponent(name))
  ]);
  if (!mounted(container)) {
    return;
  }
  const options = results[0];
  const entries = results[1];
  const current = results[2];

  let html = '<div class="detail-head"><h2>' + escapeHtml(isNew ? '新しいプロファイル' : name) + '</h2>' +
    (current.path ? '<div class="ref">' + escapeHtml(current.path) + '</div>' : '') + '</div>';
  html += paneSection('設定', profileForm(current.raw, options, entries.tags || [], isNew));
  // 注入プレビューを同居させ、knowledge の条件の効果をその場で確認できるようにする。
  html += paneSection('注入プレビュー', '<div id="preview-form">' +
    textField('query', 'クエリ語', '', '') +
    selectField('project', 'project', options.projects, '', false, '(指定なし)') +
    selectField('tag', 'タグ', entries.tags, '', false, '(指定なし)') +
    '<div class="actions"><button type="button" id="preview-run">プレビューする</button></div>' +
    '</div><div id="preview-result"></div>');
  container.innerHTML = html;

  const form = container.querySelector('#profile-form');
  bindProfileForm(form, options);
  bindForm(container.querySelector('#preview-form'));
  container.querySelector('#preview-run').addEventListener('click', function () {
    runKnowledgePreview(this, container.querySelector('#preview-form'),
      container.querySelector('#preview-result'), mounted);
  });

  container.querySelector('#profile-save').addEventListener('click', async function () {
    const element = this;
    const raw = readProfileForm(form, current.raw);
    if (isNew) {
      const baseName = fieldValue(form, 'name');
      const scope = fieldValue(form, 'profile_scope');
      const created = scope === '' ? baseName : scope + '/' + baseName;
      if (!confirmSave('プロファイル ' + created + ' を作成', summarizeChanges({}, raw))) {
        return;
      }
      const result = await saveWith(element, created, function () {
        return postJSON('/api/profile/new', { name: created, profile: raw });
      });
      if (!mounted(element)) {
        return;
      }
      if (result) {
        location.hash = profileHref(created);
        await window.renderApp();
      }
      return;
    }
    if (!confirmSave('プロファイル ' + name + ' を保存', summarizeChanges(current.raw, raw))) {
      return;
    }
    const result = await saveWith(element, name, function () {
      return putJSON('/api/profile?name=' + encodeURIComponent(name), raw);
    });
    if (!mounted(element)) {
      return;
    }
    if (result) {
      await window.renderApp();
    }
  });
}

// --- プロファイルのフォーム(C6.2 の資産をそのまま使う) ------------------------

// knowledgeFromArgs は `know select` の引数列をフォームの値へ写す(未知の引数はそのまま残す)。
function knowledgeFromArgs(args) {
  const form = { enabled: args !== null && args !== undefined, tags: [], extra: [] };
  const list = args || [];
  for (let index = 0; index < list.length; index += 1) {
    const token = list[index];
    if (token === '--tags' && index + 1 < list.length) {
      form.tags = list[index + 1].split(',').map(function (tag) { return tag.trim(); })
        .filter(function (tag) { return tag !== ''; });
      index += 1;
    } else {
      form.extra.push(token);
    }
  }
  return form;
}

function knowledgeToArgs(form) {
  if (!form.enabled) {
    return null;
  }
  let args = [];
  if (form.tags.length > 0) {
    args = args.concat(['--tags', form.tags.join(',')]);
  }
  return args.concat(form.extra);
}

function mcpRows(servers) {
  return Object.keys(servers || {}).sort().map(function (name) {
    return { name: name, command: servers[name].command, args: servers[name].args || [] };
  });
}

function mcpFromRows(rows) {
  const servers = {};
  rows.forEach(function (row) {
    if (row.name === '') {
      return;
    }
    servers[row.name] = { command: row.command, args: row.args };
  });
  return servers;
}

function profileForm(raw, options, tags, isNew) {
  const adapter = raw.adapter || options.adapters[0];
  const knowledge = knowledgeFromArgs(raw.knowledge === undefined ? null : raw.knowledge);
  const known = options.allowed_tools || [];
  const checked = (raw.allowed_tools || []).filter(function (tool) { return known.indexOf(tool) >= 0; });
  const extraTools = (raw.allowed_tools || []).filter(function (tool) { return known.indexOf(tool) < 0; });

  let html = '<div id="profile-form">';
  if (isNew) {
    html += textField('name', 'プロファイル名', '', 'ファイル名になります');
    html += selectField('profile_scope', 'スコープ', options.projects, '', false, '共有');
  }
  html += selectField('adapter', 'adapter', options.adapters, adapter, false, '(選択)');
  html += '<div id="model-field">' + modelField(options, adapter, raw.model || '') + '</div>';
  html += selectField('effort', 'effort', options.efforts, raw.effort || '', false, '(未設定)');
  html += selectField('permission_mode', 'permission_mode', options.permission_modes,
    raw.permission_mode || '', true, '(未設定)');
  html += selectField('sandbox', 'sandbox', options.sandboxes, raw.sandbox || '', true, '(未設定)');
  html += checkboxGroup('allowed_tools', 'allowed_tools(よく使う候補)', known, checked);
  html += listEditor('allowed_tools_extra', 'allowed_tools(自由追加)', [{ key: 'value', label: 'ツール名' }],
    extraTools.map(function (tool) { return { value: tool }; }));
  html += listEditor('command', 'command(adapter=command のときの argv)', [{ key: 'value', label: '引数' }],
    (raw.command || []).map(function (value) { return { value: value }; }));
  html += listEditor('write_deny', 'write_deny', [{ key: 'value', label: 'glob' }],
    (raw.write_deny || []).map(function (value) { return { value: value }; }));
  html += listEditor('env_allowlist', 'env_allowlist', [{ key: 'value', label: '環境変数名' }],
    (raw.env_allowlist || []).map(function (value) { return { value: value }; }));
  html += listEditor('extra_args', 'extra_args', [{ key: 'value', label: '引数' }],
    (raw.extra_args || []).map(function (value) { return { value: value }; }));
  html += listEditor('output_contract', 'output_contract(空なら既定)', [{ key: 'value', label: 'セクション名' }],
    (raw.output_contract || []).map(function (value) { return { value: value }; }));
  html += textField('skills_dir', 'skills_dir(adapter=command のみ)', raw.skills_dir || '', 'workspace 相対');

  html += '<h4>knowledge(know select の基本引数)</h4>';
  html += checkboxField('knowledge_enabled', 'この プロファイルで知識を注入する', knowledge.enabled);
  html += checkboxGroup('knowledge_tags', 'タグ(store の実タグから選択)', tags, knowledge.tags);
  html += listEditor('knowledge_extra', 'knowledge のその他の引数', [{ key: 'value', label: '引数' }],
    knowledge.extra.map(function (value) { return { value: value }; }));
  html += listEditor('knowledge_base', 'knowledge_base(基礎知識)', [{ key: 'value', label: 'エントリ名' }],
    (raw.knowledge_base || []).map(function (value) { return { value: value }; }));

  html += '<h4>mcp_servers</h4>';
  html += listEditor('mcp_servers', 'MCP サーバ', [
    { key: 'name', label: '名前' },
    { key: 'command', label: 'command' },
    { key: 'args', label: 'args', kind: 'lines' }
  ], mcpRows(raw.mcp_servers));
  html += '<div class="actions">';
  (options.mcp_templates || []).forEach(function (template, index) {
    html += '<button type="button" class="ghost" data-template="' + index + '">' +
      escapeHtml(template.name) + ' を挿入</button>';
  });
  html += '</div>';

  html += '<div class="actions"><button type="button" id="profile-save">' +
    (isNew ? '作成する' : '保存する') + '</button></div>';
  return html + '</div>';
}

function modelField(options, adapter, value) {
  const models = (options.models || {})[adapter] || [];
  return selectField('model', 'model', models, value, true, '(未設定)');
}

// readProfileForm はフォームから保存する生 JSON を作る(検証はサーバ側)。
function readProfileForm(form, base) {
  // フォームが知らない将来のキーを編集保存で落とさない。既知キーだけを現在値で置き換える。
  const raw = Object.assign({}, base || {});
  raw.adapter = fieldValue(form, 'adapter');
  const optional = function (key, value) {
    if (value !== '') {
      raw[key] = value;
    } else {
      delete raw[key];
    }
  };
  optional('model', fieldValue(form, 'model'));
  optional('effort', fieldValue(form, 'effort'));
  optional('permission_mode', fieldValue(form, 'permission_mode'));
  optional('sandbox', fieldValue(form, 'sandbox'));
  optional('skills_dir', fieldValue(form, 'skills_dir'));
  raw.allowed_tools = groupValues(form, 'allowed_tools').concat(listStrings(form, 'allowed_tools_extra'));
  raw.command = listStrings(form, 'command');
  raw.write_deny = listStrings(form, 'write_deny');
  raw.env_allowlist = listStrings(form, 'env_allowlist');
  raw.extra_args = listStrings(form, 'extra_args');
  raw.output_contract = listStrings(form, 'output_contract');
  raw.knowledge_base = listStrings(form, 'knowledge_base');
  raw.mcp_servers = mcpFromRows(listValues(form, 'mcp_servers'));
  raw.knowledge = knowledgeToArgs({
    enabled: fieldValue(form, 'knowledge_enabled') === true,
    tags: groupValues(form, 'knowledge_tags'),
    extra: listStrings(form, 'knowledge_extra')
  });
  return raw;
}

function bindProfileForm(form, options) {
  bindForm(form);
  form.querySelector('[data-field="adapter"]').addEventListener('change', function () {
    const container = document.getElementById('model-field');
    container.innerHTML = modelField(options, this.value, '');
    bindForm(container);
  });
  form.querySelectorAll('button[data-template]').forEach(function (button) {
    button.addEventListener('click', function () {
      const template = options.mcp_templates[Number(button.dataset.template)];
      const editor = form.querySelector('.list-editor[data-list="mcp_servers"]');
      const columns = JSON.parse(editor.dataset.columns);
      editor.insertAdjacentHTML('beforeend', listRow(columns, {
        name: template.name, command: template.command, args: template.args
      }));
    });
  });
}
