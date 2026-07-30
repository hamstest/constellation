'use strict';

// constellation WebUI の共有部品(C6.2 / C6.3 / C6.4)。
// ここに置くのは「HTTP の器」と「描画の器」だけ。選択肢の語彙も判断の規則もサーバが持つ
// (UI は /api/... が返した語彙をそのまま <select> や checkbox に並べる)。
// C6.6: API のコードは対訳せず、そのまま表示する。
// C6.4: 画面のレイアウトもここが持つ(テーブル / マスター・ディテール / 内部タブ / モーダル)。
//       各領域のビューはこの部品を宣言的に組むだけで、独自の縦積み描画は持たない。

const viewElement = document.getElementById('view');
const logElement = document.getElementById('log');
const liveElement = document.getElementById('live');
const systemHealthElement = document.getElementById('system-health');
const warningLogElement = document.getElementById('warning-log');
const LEGACY_WARNINGS = new Map();
let HEALTH_WARNINGS = [];

// --- 表示中ビューのタイマー(ビュー切替で必ず止める) ------------------------

const TIMERS = [];
let VIEW_MOUNT_GENERATION = 0;

// beginViewMount は描画世代ごとの生存確認関数を返す。
// await 後は対象要素も渡し、別の描画に置き換わった世代や破棄済み DOM への更新を止める。
function beginViewMount() {
  const generation = ++VIEW_MOUNT_GENERATION;
  return function (target) {
    return generation === VIEW_MOUNT_GENERATION && (!target || target.isConnected);
  };
}

function addTimer(id) {
  TIMERS.push(id);
}

function clearTimers() {
  while (TIMERS.length > 0) {
    clearInterval(TIMERS.pop());
  }
}

// --- API -------------------------------------------------------------------

const REFERENCE_CACHE_TTL_MS = 30000;
const REFERENCE_CACHE_PATHS = new Set(['/api/config', '/api/profile-options']);
const referenceCache = new Map();

function referenceCachePath(path) {
  return String(path || '').split('?')[0];
}

function invalidateReferenceCache(path) {
  const basePath = referenceCachePath(path);
  if (basePath === '/api/config' || basePath === '/api/profile' || basePath === '/api/profile/new') {
    referenceCache.delete('/api/config');
    referenceCache.delete('/api/profile-options');
  }
}

function makeError(body, status) {
  const labels = {
    400: '入力形式',
    401: '認証',
    403: '許可',
    404: '未存在',
    409: '保留',
    413: '本文サイズ超過',
    422: '入力値',
    500: 'サーバー内部'
  };
  const code = body && body.code ? body.code : 'http_error';
  const prefix = (labels[status] || 'HTTP ' + status) + ' [' + code + ']: ';
  const error = new Error(prefix + (body && body.error ? body.error : '要求に失敗しました'));
  error.status = status;
  error.code = code;
  return error;
}

async function send(method, path, payload) {
  const init = { method: method, headers: { 'Accept': 'application/json' } };
  if (payload !== undefined) {
    init.headers['Content-Type'] = 'application/json';
    init.body = JSON.stringify(payload === null ? {} : payload);
  }
  const response = await fetch(path, init);
  const body = await response.json().catch(function () { return {}; });
  if (!response.ok) {
    throw makeError(body, response.status);
  }
  if (method !== 'GET') {
    invalidateReferenceCache(path);
  }
  return body;
}

function getJSON(path) {
  const basePath = referenceCachePath(path);
  if (!REFERENCE_CACHE_PATHS.has(basePath)) {
    return send('GET', path);
  }
  const now = Date.now();
  const cached = referenceCache.get(basePath);
  if (cached && cached.expiresAt > now) {
    return cached.promise;
  }
  const entry = { expiresAt: now + REFERENCE_CACHE_TTL_MS, promise: null };
  entry.promise = send('GET', path).catch(function (error) {
    if (referenceCache.get(basePath) === entry) {
      referenceCache.delete(basePath);
    }
    throw error;
  });
  referenceCache.set(basePath, entry);
  return entry.promise;
}

async function postJSON(path, payload) {
  return send('POST', path, payload || {});
}

async function putJSON(path, payload) {
  return send('PUT', path, payload || {});
}

// --- 表示ユーティリティ ----------------------------------------------------

function escapeHtml(value) {
  return String(value === undefined || value === null ? '' : value)
    .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;').replace(/'/g, '&#39;');
}

function log(text) {
  const stamp = new Date().toLocaleTimeString('ja-JP');
  logElement.textContent = (stamp + ' ' + text + '\n' + logElement.textContent).slice(0, 20000);
}

function stateClass(value) {
  return 'state-' + String(value || '').replace(/[^a-z_]/g, '');
}

function chip(text, extra) {
  if (text === undefined || text === null || text === '') {
    return '';
  }
  return '<span class="chip ' + (extra || '') + '">' + escapeHtml(text) + '</span>';
}

const TAG_DISPLAY_LIMIT = 4;
const TAG_OPTION_LIMIT = 12;
let CONTROL_SEQUENCE = 0;

// tagChips は大量タグを上限付きで表示する。残りは同じ DOM に置き、
// 「+残り件数」で展開するため、展開時の再取得は不要。
function tagChips(tags, limit) {
  const values = tags || [];
  const visible = limit || TAG_DISPLAY_LIMIT;
  let html = '<span class="tag-chips">';
  values.forEach(function (tag, index) {
    html += '<span class="chip tag-value"' + (index >= visible ? ' hidden data-tag-extra' : '') + '>' +
      escapeHtml(tag) + '</span>';
  });
  if (values.length > visible) {
    html += '<button type="button" class="tag-more" data-tag-more aria-expanded="false"' +
      ' data-rest="' + (values.length - visible) + '">+' + (values.length - visible) + '</button>';
  }
  return html + '</span>';
}

function bindTagExpanders(root) {
  (root || document).querySelectorAll('[data-tag-more]').forEach(function (button) {
    if (button.dataset.bound === '1') {
      return;
    }
    button.dataset.bound = '1';
    button.addEventListener('click', function (event) {
      event.stopPropagation();
      const expanded = button.getAttribute('aria-expanded') !== 'true';
      button.setAttribute('aria-expanded', String(expanded));
      button.closest('.tag-chips').querySelectorAll('[data-tag-extra]').forEach(function (tag) {
        tag.hidden = !expanded;
      });
      button.textContent = expanded ? '折りたたむ' : '+' + button.dataset.rest;
    });
  });
}

// --- 領域ルート(C6.4。ナビは 5 領域で、詳細は領域内の選択として表す) ---------

function requestHref(id) {
  return '#/tasks/' + encodeURIComponent(id);
}

// changeHref は変更をリポジトリ管理の「変更」タブで開く(`<repo>:CH-0001` の repo で領域を選ぶ)。
function changeHref(ref) {
  const repo = String(ref || '').split(':')[0];
  if (repo === '' || repo === ref) {
    return '#/repos';
  }
  return '#/repos/' + encodeURIComponent(repo) + '/changes/' + encodeURIComponent(ref);
}

function runHref(id) {
  return '#/agents/runs/' + encodeURIComponent(id);
}

function knowledgeHref(name) {
  return '#/knowledge/entry/' + encodeURIComponent(name);
}

function profileHref(name) {
  return '#/agents/profiles/' + encodeURIComponent(name);
}

// --- ステージ表示(C6.3。段階も表記もサーバが返した stage をそのまま出す) ----

// stageBar は ●●●○○ のプログレスと表記(進行中タブと依頼詳細で共用)。
function stageBar(stage) {
  if (!stage || !stage.stage) {
    return '';
  }
  const total = stage.total || 0;
  let dots = '';
  for (let index = 0; index < total; index += 1) {
    dots += index <= stage.index ? '●' : '○';
  }
  return '<div class="stage' + (stage.blocked ? ' stuck' : '') + '">' +
    '<span class="stage-dots" aria-hidden="true">' + dots + '</span>' +
    '<span class="stage-label">' + escapeHtml(stage.stage) + '</span>' +
    (stage.note ? '<span class="stage-note">' + escapeHtml(stage.note) + '</span>' : '') +
    '</div>';
}

// evidenceChips は判断の根拠バッジ(サーバが作った文字列をそのまま出す)。
function evidenceChips(evidence) {
  const list = evidence || [];
  if (list.length === 0) {
    return '';
  }
  return '<div class="evidence" aria-label="evidence">' +
    list.map(function (text) {
      const tone = text.indexOf('NG') >= 0 || text.indexOf('不足') >= 0 || text.indexOf('見つかりません') >= 0 ?
        ' bad' : (text.indexOf('OK') >= 0 || text.indexOf('済み') >= 0 ? ' good' : '');
      return '<span class="chip' + tone + '">' + escapeHtml(text) + '</span>';
    }).join('') + '</div>';
}

// cliDetails は「コマンドで実行する場合」の折りたたみ(人間 ⇄ CLI の対応を残す)。
function cliDetails(command) {
  if (!command) {
    return '';
  }
  return '<details class="cli"><summary>cli' +
    '</summary><code class="command">' + escapeHtml(command) + '</code></details>';
}

// --- 要求時ロード(C6.4) ----------------------------------------------------
//
// 一覧の初期表示に長文(diff・実行ログ・知識の本文・契約本文)を含めない。
// それらは「選択した / 展開した」ときに初めて取りに行く。lazyGet がその唯一の入口で、
// serve の静的検証はこの入口を通っているかどうかで要求時ロードを判定する。

function emptyState(message, icon) {
  return '<div class="empty-state" role="status"><span class="empty-icon" aria-hidden="true">' +
    escapeHtml(icon || '○') + '</span><p>' + escapeHtml(message || 'ありません') + '</p></div>';
}

function skeletonState(lines) {
  const count = Math.max(1, Number(lines) || 3);
  let html = '<div class="skeleton-state" aria-label="読み込み中">';
  for (let index = 0; index < count; index += 1) {
    html += '<span></span>';
  }
  return html + '</div>';
}

function uniqueValues(values) {
  const seen = {};
  const result = [];
  values.forEach(function (value) {
    if (value === undefined || value === null || value === '' || seen[value]) {
      return;
    }
    seen[value] = true;
    result.push(value);
  });
  result.sort();
  return result;
}

function showLoading(target) {
  if (!target) {
    return;
  }
  if (target.tagName === 'PRE' || target.tagName === 'TEXTAREA') {
    target.textContent = '読み込み中…';
    return;
  }
  target.innerHTML = skeletonState(3);
}

// Preact は自身が作成していない既存 DOM を初回 render の管理対象にしない。
// classic 側の showLoading が置いたスケルトンを、Preact 領域の描画直前に明示的に外す。
function clearLoading(target) {
  if (target) {
    target.replaceChildren();
  }
}

async function lazyGet(target, path) {
  showLoading(target);
  return getJSON(path);
}

// diffDetails は差分をその場で展開する折りたたみ(開いたときに初めて取得する)。
function diffDetails(ref, label) {
  if (!ref) {
    return '';
  }
  return '<details class="diff-box" data-diff="' + escapeHtml(ref) + '"><summary>' +
    escapeHtml(label || 'diff') + '</summary>' +
    '<div class="diff"><div class="meta">開くと読み込みます</div></div></details>';
}

// bindDiffDetails は diffDetails の初回展開で /api/diff を読む(展開するまで読まない)。
function bindDiffDetails(root, mounted) {
  root.querySelectorAll('details[data-diff]').forEach(function (box) {
    box.addEventListener('toggle', async function () {
      if (!box.open || box.dataset.loaded === '1') {
        return;
      }
      box.dataset.loaded = '1';
      const target = box.querySelector('.diff');
      try {
        const result = await lazyGet(target, '/api/diff?ref=' + encodeURIComponent(box.dataset.diff));
        if (mounted && !mounted(target)) {
          return;
        }
        target.innerHTML = renderDiff(result.diff || '');
      } catch (error) {
        if (mounted && !mounted(target)) {
          return;
        }
        target.innerHTML = '<div class="meta">' + escapeHtml(error.message) + '</div>';
        box.dataset.loaded = '';
      }
    });
  });
}

// --- 実行ログの tail(要求時に開始し、running のあいだだけ追いかける) ---------

const TAIL_POLL_MS = 2000;
const TAIL_LINES = 200;

// tailPanel は「ログを見る」で初めて tail を開始するパネル(初期表示では取得しない)。
function tailPanel(runID) {
  return '<div class="tail-panel" data-tail="' + escapeHtml(runID) + '">' +
    '<div class="actions"><button type="button" class="ghost tail-start">' +
    'run_tailを見る</button>' +
    '<label class="switch"><input type="checkbox" class="tail-stderr"><span>stderr</span></label></div>' +
    '<pre class="plain tail" hidden></pre></div>';
}

function bindTailPanels(root, statusOf, mounted) {
  root.querySelectorAll('.tail-panel').forEach(function (panel) {
    const runID = panel.dataset.tail;
    const target = panel.querySelector('pre.tail');
    const stderrToggle = panel.querySelector('.tail-stderr');
    const start = panel.querySelector('.tail-start');
    const load = async function () {
      try {
        const result = await lazyGet(target, '/api/run/tail?id=' + encodeURIComponent(runID) +
          '&stream=' + (stderrToggle.checked ? 'err' : 'out') + '&lines=' + TAIL_LINES);
        if (mounted && !mounted(target)) {
          return;
        }
        target.textContent = result.text || '(出力はありません)';
      } catch (error) {
        if (mounted && !mounted(target)) {
          return;
        }
        target.textContent = error.message;
      }
    };
    start.addEventListener('click', function () {
      target.hidden = false;
      start.disabled = true;
      load();
      if (!statusOf || statusOf(runID) === 'running') {
        addTimer(setInterval(load, TAIL_POLL_MS));
      }
    });
    stderrToggle.addEventListener('change', function () {
      if (!target.hidden) {
        load();
      }
    });
  });
}

// --- 変更の判定ヘルパ(根拠バッジの材料。判断そのものはサーバが持つ) ----------

function latestPs(change) {
  let latest = 0;
  (change.verify || []).concat(change.reviews || []).forEach(function (record) {
    if (record.ps > latest) { latest = record.ps; }
  });
  return latest;
}

function verifyGreen(change) {
  const latest = latestPs(change);
  let green = false;
  (change.verify || []).forEach(function (record) {
    if (record.ps === latest) { green = record.ok; }
  });
  return latest > 0 && green;
}

// changeMarks は変更 1 件の根拠バッジ(全領域で同じ語彙)。
function changeMarks(change) {
  const marks = [];
  if (!(change.verify || []).length) {
    marks.push('verify_pending');
  } else {
    marks.push(verifyGreen(change) ? 'verify_green' : 'verify_red');
  }
  marks.push((change.reviews || []).some(function (review) { return review.verdict === 'pass'; }) ?
    'review_passed' : 'review_missing');
  const ps = latestPs(change);
  if (ps > 0) {
    marks.push('patchset ps' + ps);
  }
  return marks;
}

// --- 承認系の操作(全領域で共用) ---------------------------------------------

// ACTION_ENDPOINTS は内部動詞 → API。規則はサーバ、ここは配線だけ。
const ACTION_ENDPOINTS = {
  approve: function (ref) { return ['/api/approve', { id: ref }]; },
  accept: function (ref) { return ['/api/accept', { id: ref }]; },
  submit: function (ref) { return ['/api/submit', { ref: ref }]; },
  cancel: function (ref) { return ['/api/cancel', { ref: ref }]; }
};

// runVerb は 1 つの承認系操作を投げて、成功したら現在ビューを即再取得する。
async function runVerb(element, action, ref, payload, mounted) {
  setBusy(element, true);
  try {
    let result;
    if (action === 'resolve') {
      result = await postJSON('/api/resolve', { ref: ref, choice: (payload && payload.choice) || 0 });
    } else if (action === 'review') {
      result = await postJSON('/api/review', {
        ref: ref, verdict: payload.verdict, by: payload.by, kind: payload.kind || 'human'
      });
    } else if (ACTION_ENDPOINTS[action]) {
      const call = ACTION_ENDPOINTS[action](ref);
      result = await postJSON(call[0], call[1]);
    } else {
      throw new Error('未知の操作です: ' + action);
    }
    if (mounted && !mounted(element)) {
      return false;
    }
    log(action + ' ' + ref + ': ' + ((result && (result.output || result.chosen)) || 'ok').trim());
    // POST 成功直後に現在ビューを即再取得する(SSE の到着を待たない。サーバ側も同期的に
    // 投影キャッシュを作り直し済みなので、ここでの GET は最新の結果を即答する)。
    await window.renderApp();
    return true;
  } catch (error) {
    if (mounted && !mounted(element)) {
      return false;
    }
    // 409(保留)/500 とも同じ扱い: ボタンを元に戻し、メッセージを表示する。
    log(action + ' ' + ref + ': ' + error.message);
    setBusy(element, false);
    return false;
  }
}

// verbButton は承認系の 1 ボタン(API の動詞コードをそのまま表示する)。
function verbButton(action, ref, style, labelOverride, choice, reviewKind) {
  return '<button type="button" class="' + (style || '') + '" data-verb="' + escapeHtml(action) +
    '" data-ref="' + escapeHtml(ref) + '"' +
    (choice === undefined ? '' : ' data-choice="' + choice + '"') +
    (reviewKind ? ' data-review-kind="' + escapeHtml(reviewKind) + '"' : '') + '>' +
    escapeHtml(labelOverride || action) + '</button>';
}

function reviewPayload(element, kind, verdict) {
  const scope = element.closest('.judgement') || document;
  const input = scope.querySelector('.review-by');
  const by = (input && input.value.trim()) || localStorage.getItem('cst.by') || 'human';
  localStorage.setItem('cst.by', by);
  return { verdict: verdict || 'pass', by: by, kind: kind || 'human' };
}

// bindVerbButtons は verbButton をまとめて配線する。
function bindVerbButtons(root, mounted) {
  root.querySelectorAll('button[data-verb]').forEach(function (element) {
    element.addEventListener('click', function () {
      const action = element.dataset.verb;
      const payload = action === 'review' ?
        reviewPayload(element, element.dataset.reviewKind, 'pass') :
        { choice: Number(element.dataset.choice || 0) };
      runVerb(element, action, element.dataset.ref, payload, mounted);
    });
  });
}

// diff は行頭の +/- で着色するだけ(ライブラリ不使用)。
function renderDiff(text) {
  if (text.trim() === '') {
    return '<div class="meta">(差分はありません)</div>';
  }
  return text.replace(/\r\n/g, '\n').split('\n').map(function (line) {
    let kind = '';
    if (line.startsWith('+++') || line.startsWith('---') || line.startsWith('diff ') ||
      line.startsWith('index ') || line.startsWith('new file') || line.startsWith('deleted file')) {
      kind = 'meta';
    } else if (line.startsWith('@@')) {
      kind = 'hunk';
    } else if (line.startsWith('+')) {
      kind = 'add';
    } else if (line.startsWith('-')) {
      kind = 'del';
    }
    return '<div class="' + kind + '">' + escapeHtml(line === '' ? ' ' : line) + '</div>';
  }).join('');
}

// setBusy はボタン押下の即時無効化+処理中表示。失敗時に戻せるよう元の文言を退避する。
function setBusy(element, busy) {
  element.disabled = busy;
  if (busy) {
    if (element.dataset.label === undefined) {
      element.dataset.label = element.textContent;
    }
    element.textContent = '処理中…';
  } else if (element.dataset.label !== undefined) {
    element.textContent = element.dataset.label;
    delete element.dataset.label;
  }
}

function renderWarnings(warnings) {
  (warnings || []).forEach(function (warning) {
    LEGACY_WARNINGS.set('projection\u0000legacy_warning', {
      component: 'projection', code: 'legacy_warning', message: warning, count: 1
    });
  });
  paintWarningLog();
}

function paintWarningLog() {
  const combined = HEALTH_WARNINGS.concat(Array.from(LEGACY_WARNINGS.values()));
  warningLogElement.textContent = combined.map(function (warning) {
    return warning.component + ' / ' + warning.code + ' ×' + warning.count +
      (warning.message ? ' - ' + warning.message : '');
  }).join('\n');
}

function showSystemHealth(report) {
  const components = report.components || [];
  HEALTH_WARNINGS = components.filter(function (component) {
    return component.status !== 'healthy';
  }).map(function (component) {
    return {
      component: component.component,
      code: component.code,
      message: component.message || '',
      count: component.consecutive_failures || 1
    };
  });
  const unavailable = components.filter(function (component) {
    return component.status === 'unavailable';
  }).length;
  const degraded = components.filter(function (component) {
    return component.status === 'degraded';
  }).length;
  systemHealthElement.className = 'system-health ' + stateClass(report.status);
  systemHealthElement.textContent = report.status === 'healthy' ? 'system healthy' :
    'system ' + report.status + ' (unavailable ' + unavailable + ' / degraded ' + degraded + ')';
  paintWarningLog();
}

function showError(error) {
  viewElement.innerHTML = '<p class="error">' + escapeHtml(error.message) + '</p>';
}

// --- フォーム部品 ----------------------------------------------------------

const OTHER_VALUE = '__other__';

// selectField は選択式の 1 項目。allowOther のときだけ「その他(自由入力)」を足す。
function selectField(name, label, options, value, allowOther, blankLabel) {
  const list = options || [];
  const known = list.indexOf(value) >= 0;
  let html = '<div class="field"><label for="f-' + name + '">' + escapeHtml(label) + '</label>';
  html += '<select id="f-' + name + '" data-field="' + name + '" data-other="' + (allowOther ? '1' : '') + '">';
  html += '<option value=""' + (value ? '' : ' selected') + '>' +
    escapeHtml(blankLabel || '(未設定)') + '</option>';
  list.forEach(function (option) {
    html += '<option value="' + escapeHtml(option) + '"' + (option === value ? ' selected' : '') + '>' +
      escapeHtml(option) + '</option>';
  });
  if (allowOther) {
    html += '<option value="' + OTHER_VALUE + '"' + (!known && value ? ' selected' : '') + '>その他(自由入力)</option>';
  }
  html += '</select>';
  if (allowOther) {
    html += '<input type="text" class="other" data-other-for="' + name + '"' +
      (!known && value ? '' : ' hidden') + ' value="' + escapeHtml(known ? '' : (value || '')) + '"' +
      ' placeholder="自由入力">';
  }
  return html + '</div>';
}

// textField / numberField / textareaField は自由入力が本質の項目だけに使う。
function textField(name, label, value, placeholder) {
  return '<div class="field"><label for="f-' + name + '">' + escapeHtml(label) + '</label>' +
    '<input id="f-' + name + '" type="text" data-field="' + name + '" value="' + escapeHtml(value || '') +
    '" placeholder="' + escapeHtml(placeholder || '') + '"></div>';
}

function numberField(name, label, value, min) {
  return '<div class="field"><label for="f-' + name + '">' + escapeHtml(label) + '</label>' +
    '<input id="f-' + name + '" type="number" data-field="' + name + '" value="' + escapeHtml(value) +
    '" min="' + (min === undefined ? 0 : min) + '"></div>';
}

function textareaField(name, label, value, rows) {
  return '<div class="field"><label for="f-' + name + '">' + escapeHtml(label) + '</label>' +
    '<textarea id="f-' + name + '" data-field="' + name + '" rows="' + (rows || 10) + '">' +
    escapeHtml(value || '') + '</textarea></div>';
}

function checkboxField(name, label, checked) {
  return '<label class="switch"><input type="checkbox" data-field="' + name + '"' +
    (checked ? ' checked' : '') + '><span>' + escapeHtml(label) + '</span></label>';
}

// checkboxGroup は候補のチェックを組み立て、自由追加は listEditor 側で受ける。
function checkboxGroup(name, label, options, values) {
  const selected = values || [];
  let html = '<div class="field"><span class="field-label">' + escapeHtml(label) + '</span><div class="checks">';
  (options || []).forEach(function (option) {
    html += '<label class="switch"><input type="checkbox" data-group="' + name + '" value="' +
      escapeHtml(option) + '"' + (selected.indexOf(option) >= 0 ? ' checked' : '') + '><span>' +
      escapeHtml(option) + '</span></label>';
  });
  return html + '</div></div>';
}

// listEditor は行の追加・削除式リストエディタ。columns は [{key,label,kind,options}]。
// kind: 'text'(既定)/ 'lines'(改行区切りの配列)/ 'select'(options から選ぶ)。
function listEditor(name, label, columns, rows) {
  const spec = columns || [{ key: 'value', label: '値' }];
  let html = '<div class="field"><span class="field-label">' + escapeHtml(label) + '</span>' +
    '<div class="list-editor" data-list="' + name + '" data-columns="' + escapeHtml(JSON.stringify(spec)) + '">';
  (rows || []).forEach(function (row) { html += listRow(spec, row); });
  html += '</div><button type="button" class="ghost row-add" data-add="' + name + '">行を追加</button></div>';
  return html;
}

function listRow(columns, row) {
  let html = '<div class="list-row">';
  columns.forEach(function (column) {
    const value = row && row[column.key] !== undefined ? row[column.key] : '';
    if (column.kind === 'lines') {
      html += '<textarea data-key="' + column.key + '" rows="2" placeholder="' +
        escapeHtml(column.label) + '(1 行 1 要素)">' +
        escapeHtml(Array.isArray(value) ? value.join('\n') : value) + '</textarea>';
    } else if (column.kind === 'select') {
      html += '<select data-key="' + column.key + '"><option value="">' +
        escapeHtml('(' + column.label + ')') + '</option>';
      const appendOption = function (option) {
        const optionValueText = optionValue(option);
        html += '<option value="' + escapeHtml(optionValueText) + '"' +
          (optionValueText === value ? ' selected' : '') + '>' + escapeHtml(optionLabel(option)) + '</option>';
      };
      if (column.groups) {
        column.groups.forEach(function (group) {
          html += '<optgroup label="' + escapeHtml(group.label) + '">';
          (group.options || []).forEach(appendOption);
          html += '</optgroup>';
        });
      } else {
        (column.options || []).forEach(appendOption);
      }
      html += '</select>';
    } else {
      html += '<input type="text" data-key="' + column.key + '" placeholder="' +
        escapeHtml(column.label) + '" value="' + escapeHtml(value) + '">';
    }
  });
  return html + '<button type="button" class="ghost row-del">削除</button></div>';
}

// bindForm は selectField の「その他」切替と listEditor の行操作をつなぐ。
function bindForm(root) {
  root.querySelectorAll('select[data-other="1"]').forEach(function (select) {
    select.addEventListener('change', function () {
      const other = root.querySelector('[data-other-for="' + select.dataset.field + '"]');
      if (other) {
        other.hidden = select.value !== OTHER_VALUE;
      }
    });
  });
  root.querySelectorAll('button[data-add]').forEach(function (button) {
    button.addEventListener('click', function () {
      const editor = root.querySelector('.list-editor[data-list="' + button.dataset.add + '"]');
      const columns = JSON.parse(editor.dataset.columns);
      editor.insertAdjacentHTML('beforeend', listRow(columns, {}));
    });
  });
  root.addEventListener('click', function (event) {
    if (event.target.classList && event.target.classList.contains('row-del')) {
      event.target.closest('.list-row').remove();
    }
  });
}

// --- フォームの読み出し ----------------------------------------------------

function fieldValue(root, name) {
  const element = root.querySelector('[data-field="' + name + '"]');
  if (!element) {
    return '';
  }
  if (element.type === 'checkbox') {
    return element.checked;
  }
  if (element.tagName === 'SELECT' && element.value === OTHER_VALUE) {
    const other = root.querySelector('[data-other-for="' + name + '"]');
    return other ? other.value.trim() : '';
  }
  return typeof element.value === 'string' ? element.value.trim() : element.value;
}

function fieldRaw(root, name) {
  const element = root.querySelector('[data-field="' + name + '"]');
  return element ? element.value : '';
}

function fieldNumber(root, name) {
  const value = Number(fieldValue(root, name));
  return Number.isFinite(value) ? value : 0;
}

function groupValues(root, name) {
  const values = [];
  root.querySelectorAll('[data-group="' + name + '"]').forEach(function (input) {
    if (input.checked) {
      values.push(input.value);
    }
  });
  return values;
}

function listValues(root, name) {
  const editor = root.querySelector('.list-editor[data-list="' + name + '"]');
  if (!editor) {
    return [];
  }
  const columns = JSON.parse(editor.dataset.columns);
  const rows = [];
  editor.querySelectorAll('.list-row').forEach(function (element) {
    const row = {};
    let empty = true;
    columns.forEach(function (column) {
      const input = element.querySelector('[data-key="' + column.key + '"]');
      const raw = input ? input.value : '';
      if (column.kind === 'lines') {
        row[column.key] = raw.split('\n').map(function (line) { return line.trim(); })
          .filter(function (line) { return line !== ''; });
        if (row[column.key].length > 0) { empty = false; }
      } else {
        row[column.key] = raw.trim();
        if (row[column.key] !== '') { empty = false; }
      }
    });
    if (!empty) {
      rows.push(row);
    }
  });
  return rows;
}

// listStrings は 1 列の listEditor を文字列配列として読む。
function listStrings(root, name) {
  return listValues(root, name).map(function (row) { return row.value; });
}

// --- 保存前の確認ダイアログ -------------------------------------------------

// summarizeChanges は「変更のあったキー: 前 → 後」の行を作る(確認ダイアログ用)。
function summarizeChanges(before, after) {
  const lines = [];
  const keys = Object.keys(after);
  Object.keys(before || {}).forEach(function (key) {
    if (keys.indexOf(key) < 0) { keys.push(key); }
  });
  keys.sort().forEach(function (key) {
    const from = JSON.stringify((before || {})[key]);
    const to = JSON.stringify(after[key]);
    if (from !== to) {
      lines.push(key + ': ' + (from === undefined ? '(なし)' : from) + ' → ' + (to === undefined ? '(なし)' : to));
    }
  });
  return lines;
}

// confirmSave は差分の要約を見せてから保存の可否を尋ねる。
function confirmSave(title, lines) {
  if (lines.length === 0) {
    log(title + ': 変更はありません');
    return false;
  }
  return window.confirm(title + '\n\n' + lines.join('\n') + '\n\nこの内容で保存しますか?');
}

// saveWith は保存ボタンの共通処理(処理中表示・失敗時のメッセージ表示)。
async function saveWith(element, label, action) {
  setBusy(element, true);
  try {
    const result = await action();
    log(label + ': 保存しました');
    setBusy(element, false);
    return result;
  } catch (error) {
    log(label + ': ' + error.message);
    setBusy(element, false);
    return null;
  }
}

// ============================================================================
// C6.4 レイアウト部品
// ============================================================================
//
// 各領域のビューは以下の部品だけで画面を組む(ビューが独自に <table> を書いたり、
// カードを縦に積み上げたりはしない)。
//   dataTable      … 一覧(列ソート・フィルタ・検索・20 件ページング・件数表示)
//   masterDetail   … 左=一覧 / 右=詳細。狭幅では詳細を全画面にするスタック遷移
//   innerTabs      … 領域内 / 詳細ペイン内のタブ
//   openModal      … 起票などの入力フォーム
//   ruleMatrix     … 行 × 列のチェック表(submit_rules)

// --- 一覧テーブル -----------------------------------------------------------

const TABLE_PAGE_SIZE = 20;

// tableState は一覧の表示状態(ソート / フィルタ / 検索 / 表示件数)。
// 再描画(SSE の change や操作後の再取得)で失われないよう、呼び出し側が
// モジュール変数として持ち、そのまま dataTable へ渡す。
function tableState(initial) {
  return Object.assign({ sort: '', dir: 1, page: 0, pageSize: TABLE_PAGE_SIZE, query: '', filters: {} }, initial || {});
}

// tableLoading は一覧の読込中表示(空状態と読込中を必ず持つための入口)。
function tableLoading(container) {
  container.innerHTML = skeletonState(5);
}

// pager は縦長一覧で共有する 20 件単位のページャ。件数表示・前後移動・
// 範囲外ページの補正を一か所で扱う。
function pager(container, spec) {
  const settings = spec || {};
  const total = Math.max(0, Number(settings.total) || 0);
  const pageSize = Math.max(1, Number(settings.pageSize) || TABLE_PAGE_SIZE);
  const pages = Math.max(1, Math.ceil(total / pageSize));
  const page = Math.min(Math.max(0, Number(settings.page) || 0), pages - 1);
  const first = total === 0 ? 0 : page * pageSize + 1;
  const last = Math.min(total, (page + 1) * pageSize);
  container.innerHTML = '<nav class="pager" aria-label="ページ">' +
    '<span class="pager-count">' + first + '–' + last + ' / ' + total + ' 件</span>' +
    '<button type="button" class="ghost" data-page-prev' + (page === 0 ? ' disabled' : '') +
    ' aria-label="前のページ">←</button>' +
    '<span class="pager-page">' + (page + 1) + ' / ' + pages + '</span>' +
    '<button type="button" class="ghost" data-page-next' + (page >= pages - 1 ? ' disabled' : '') +
    ' aria-label="次のページ">→</button></nav>';
  const move = function (next) {
    if (typeof settings.onChange === 'function') {
      settings.onChange(next);
    }
  };
  container.querySelector('[data-page-prev]').addEventListener('click', function () { move(page - 1); });
  container.querySelector('[data-page-next]').addEventListener('click', function () { move(page + 1); });
  return page;
}

// optionValue / optionLabel はフィルタの選択肢(文字列 または {value,label})。
function optionValue(option) {
  return option !== null && typeof option === 'object' ? option.value : option;
}

function optionLabel(option) {
  return option !== null && typeof option === 'object' ? option.label : option;
}

// mountTagCombobox は検索可能な複数タグ選択を素の DOM で組み立てる。
// input / listbox / option と選択済みチップを一つの共通部品として扱う。
function mountTagCombobox(host, filter, selectedValues, onChange, refocus) {
  const selected = Array.isArray(selectedValues) ? selectedValues.slice() : [];
  const options = (filter.options || []).map(function (option) {
    return { value: String(optionValue(option)), label: String(optionLabel(option)) };
  });
  if (!host.dataset.controlId) {
    CONTROL_SEQUENCE += 1;
    host.dataset.controlId = 'tag-options-' + CONTROL_SEQUENCE;
  }
  const listID = host.dataset.controlId;
  let html = '<span class="combo-label">' + escapeHtml(filter.label) + '</span>';
  html += '<span class="selected-tags" aria-label="選択済みタグ">';
  selected.forEach(function (value) {
    html += '<button type="button" class="selected-tag" data-remove-tag="' + escapeHtml(value) +
      '" aria-label="' + escapeHtml(value) + ' を外す">' + escapeHtml(value) +
      '<span aria-hidden="true"> ×</span></button>';
  });
  html += '</span><input type="search" role="combobox" aria-autocomplete="list"' +
    ' aria-expanded="false" aria-controls="' + listID + '" autocomplete="off"' +
    ' placeholder="' + escapeHtml(filter.placeholder || 'タグを絞り込み') + '" data-tag-input>' +
    '<div class="combo-options" id="' + listID + '" role="listbox" aria-label="' +
    escapeHtml(filter.label + '候補') + '" data-tag-options hidden></div>';
  host.innerHTML = html;

  const input = host.querySelector('[data-tag-input]');
  const list = host.querySelector('[data-tag-options]');
  let showAll = false;

  const close = function () {
    list.hidden = true;
    input.setAttribute('aria-expanded', 'false');
  };
  const renderOptions = function () {
    const query = input.value.trim().toLowerCase();
    const matched = options.filter(function (option) {
      return selected.indexOf(option.value) < 0 && option.label.toLowerCase().indexOf(query) >= 0;
    });
    const shown = showAll ? matched : matched.slice(0, TAG_OPTION_LIMIT);
    list.innerHTML = shown.map(function (option) {
      return '<button type="button" role="option" aria-selected="false" data-tag-option="' +
        escapeHtml(option.value) + '">' + escapeHtml(option.label) + '</button>';
    }).join('') + (!showAll && matched.length > shown.length ?
      '<button type="button" class="combo-more" data-combo-more>+残り ' +
      (matched.length - shown.length) + ' 件</button>' : '');
    list.hidden = false;
    input.setAttribute('aria-expanded', 'true');
    list.querySelectorAll('[data-tag-option]').forEach(function (button) {
      button.addEventListener('click', function () {
        onChange(selected.concat([button.dataset.tagOption]), true);
      });
    });
    const more = list.querySelector('[data-combo-more]');
    if (more) {
      more.addEventListener('click', function () {
        showAll = true;
        renderOptions();
        const first = list.querySelector('[data-tag-option]');
        if (first) {
          first.focus();
        }
      });
    }
  };

  host.querySelectorAll('[data-remove-tag]').forEach(function (button) {
    button.addEventListener('click', function () {
      onChange(selected.filter(function (value) { return value !== button.dataset.removeTag; }), true);
    });
  });
  input.addEventListener('focus', renderOptions);
  input.addEventListener('input', function () {
    showAll = false;
    renderOptions();
  });
  input.addEventListener('keydown', function (event) {
    if (event.key === 'ArrowDown') {
      event.preventDefault();
      if (list.hidden) {
        renderOptions();
      }
      const first = list.querySelector('[data-tag-option]');
      if (first) {
        first.focus();
      }
    } else if (event.key === 'Escape') {
      close();
    }
  });
  list.addEventListener('keydown', function (event) {
    const choices = Array.from(list.querySelectorAll('[data-tag-option]'));
    const index = choices.indexOf(document.activeElement);
    if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
      event.preventDefault();
      const delta = event.key === 'ArrowDown' ? 1 : -1;
      const next = choices[(index + delta + choices.length) % choices.length];
      if (next) {
        next.focus();
      }
    } else if (event.key === 'Escape') {
      event.preventDefault();
      close();
      input.focus();
    }
  });
  host.addEventListener('focusout', function () {
    setTimeout(function () {
      if (!host.contains(document.activeElement)) {
        close();
      }
    }, 0);
  });
  if (refocus) {
    input.focus();
    renderOptions();
  }
}

// dataTable は一覧の唯一の描画部品。
//
// spec:
//   columns  [{key, label, cell(row)->html, text(row)->string, sort:false, wide:true}]
//   rows     表示対象の配列
//   key(row) 行の識別子(選択のハイライト・行アクションに使う)
//   filters  [{key, label, options, blank, match(row,value)->bool}]
//   search   {placeholder, text(row)->string}
//   action   {cell(row)->html, run(row, button)}  … 行の主アクション(1 つまで)
//   toolbar  ツールバー右端に置く追加ボタンの html
//   selected 選択中のキー / onSelect(row)
//   empty    空状態の文 / state 表示状態(tableState)
function dataTable(container, spec) {
  const state = spec.state || tableState();
  if (!state.filters) {
    state.filters = {};
  }
  if (!state.pageSize) {
    state.pageSize = TABLE_PAGE_SIZE;
  }
  if (!Number.isFinite(state.page) || state.page < 0) {
    state.page = 0;
  }
  const columns = spec.columns || [];
  const filters = spec.filters || [];
  const rows = spec.rows || [];
  const span = columns.length + (spec.action ? 1 : 0);
  const preferred = columns.filter(function (column) { return column.priority; });
  const selectColumn = (preferred[0] || columns[0] || {}).key;

  const textOf = function (column, row) {
    if (column.text) {
      const value = column.text(row);
      return String(value === undefined || value === null ? '' : value);
    }
    const raw = row[column.key];
    return String(raw === undefined || raw === null ? '' : raw);
  };

  const keep = function (row) {
    for (let index = 0; index < filters.length; index += 1) {
      const filter = filters[index];
      const value = state.filters[filter.key] || (filter.combobox ? [] : '');
      if (value === '' || (Array.isArray(value) && value.length === 0)) {
        continue;
      }
      const matched = filter.match ? filter.match(row, value) : String(row[filter.key] || '') === value;
      if (!matched) {
        return false;
      }
    }
    if (state.query !== '' && spec.search) {
      if (String(spec.search.text(row)).toLowerCase().indexOf(state.query.toLowerCase()) < 0) {
        return false;
      }
    }
    return true;
  };

  const ordered = function (list) {
    const column = columns.filter(function (item) { return item.key === state.sort; })[0];
    if (!column) {
      return list;
    }
    return list.slice().sort(function (left, right) {
      const a = textOf(column, left);
      const b = textOf(column, right);
      if (a === b) {
        return 0;
      }
      return a < b ? -state.dir : state.dir;
    });
  };

  // 骨格(ツールバー + 表の枠)。ソートを切り替えたときだけ描き直す。
  const skeleton = function () {
    let html = '<div class="toolbar">';
    filters.forEach(function (filter) {
      if (filter.combobox) {
        html += '<div class="tf combo-filter" data-combo-filter="' + escapeHtml(filter.key) + '"></div>';
        return;
      }
      html += '<label class="tf"><span>' + escapeHtml(filter.label) + '</span>' +
        '<select data-filter="' + escapeHtml(filter.key) + '">' +
        '<option value="">' + escapeHtml(filter.blank || '(すべて)') + '</option>';
      (filter.options || []).forEach(function (option) {
        const value = String(optionValue(option));
        html += '<option value="' + escapeHtml(value) + '"' +
          (state.filters[filter.key] === value ? ' selected' : '') + '>' +
          escapeHtml(optionLabel(option)) + '</option>';
      });
      html += '</select></label>';
    });
    if (spec.search) {
      html += '<label class="tf grow"><span>検索</span><input type="search" data-search value="' +
        escapeHtml(state.query) + '" placeholder="' +
        escapeHtml(spec.search.placeholder || '部分一致') + '"></label>';
    }
    html += '<span class="count" data-count></span>';
    if (spec.toolbar) {
      html += '<span class="toolbar-actions">' + spec.toolbar + '</span>';
    }
    html += '</div><div class="table-wrap"><table class="grid"><thead><tr>';
    columns.forEach(function (column) {
      const sortable = column.sort !== false;
      const classes = [sortable ? 'sortable' : '', column.priority ? 'mobile-priority' : 'mobile-secondary']
        .filter(function (name) { return name !== ''; }).join(' ');
      const current = state.sort === column.key;
      html += '<th class="' + classes + '"' +
        (sortable ? ' data-sort="' + escapeHtml(column.key) + '" aria-sort="' +
          (current ? (state.dir > 0 ? 'ascending' : 'descending') : 'none') + '"' : '') + '>';
      if (sortable) {
        html += '<button type="button" class="sort-button" data-sort-button="' +
          escapeHtml(column.key) + '">' + escapeHtml(column.label) +
          (current ? '<span class="arrow" aria-hidden="true">' + (state.dir > 0 ? '▲' : '▼') +
            '</span>' : '') + '</button>';
      } else {
        html += escapeHtml(column.label);
      }
      html += '</th>';
    });
    if (spec.action) {
      html += '<th class="act mobile-priority">' + escapeHtml(spec.action.label || '次の操作') + '</th>';
    }
    return html + '</tr></thead><tbody data-body></tbody></table></div><div data-pager></div>';
  };

  // 中身。フィルタ / 検索 / ページングのときはここだけ描き直す(入力欄のフォーカスを失わない)。
  const paint = function () {
    const filtered = ordered(rows.filter(keep));
    const lastPage = Math.max(0, Math.ceil(filtered.length / state.pageSize) - 1);
    state.page = Math.min(state.page, lastPage);
    const offset = state.page * state.pageSize;
    const shown = filtered.slice(offset, offset + state.pageSize);
    const body = container.querySelector('[data-body]');
    const byKey = {};
    if (shown.length === 0) {
      body.innerHTML = '<tr class="empty-row"><td colspan="' + span + '">' +
        emptyState(spec.empty || '該当するものはありません') + '</td></tr>';
    } else {
      body.innerHTML = shown.map(function (row) {
        const key = spec.key ? String(spec.key(row)) : '';
        byKey[key] = row;
        let html = '<tr data-key="' + escapeHtml(key) + '"' +
          (key !== '' && key === spec.selected ? ' class="sel"' : '') + '>';
        columns.forEach(function (column) {
          const classes = [
            column.wide ? 'wide' : '',
            column.priority ? 'mobile-priority' : 'mobile-secondary',
            column.key === selectColumn && spec.onSelect ? 'primary-cell' : ''
          ].filter(function (name) { return name !== ''; }).join(' ');
          html += '<td class="' + classes + '">' +
            (column.cell ? column.cell(row) : escapeHtml(textOf(column, row)));
          if (column.key === selectColumn && spec.onSelect) {
            const label = spec.selectLabel ? spec.selectLabel(row) : key + ' の詳細を開く';
            html += '<button type="button" class="row-select" data-row-select aria-label="' +
              escapeHtml(label) + '">詳細</button>';
          }
          html += '</td>';
        });
        if (spec.action) {
          html += '<td class="act mobile-priority">' + (spec.action.cell ? spec.action.cell(row) : '') + '</td>';
        }
        return html + '</tr>';
      }).join('');
    }

    container.querySelector('[data-count]').textContent = filtered.length === rows.length ?
      ('全 ' + rows.length + ' 件') : ('該当 ' + filtered.length + ' 件 / 全 ' + rows.length + ' 件');

    pager(container.querySelector('[data-pager]'), {
      total: filtered.length,
      page: state.page,
      pageSize: state.pageSize,
      onChange: function (page) {
        state.page = page;
        paint();
      }
    });

    body.querySelectorAll('tr[data-key]').forEach(function (line) {
      const row = byKey[line.dataset.key];
      if (spec.onSelect) {
        line.classList.add('clickable');
        line.addEventListener('click', function (event) {
          if (event.target.closest('button, a, input, select, textarea, label')) {
            return;
          }
          spec.onSelect(row);
        });
        line.querySelectorAll('[data-row-select]').forEach(function (button) {
          button.addEventListener('click', function (event) {
            event.stopPropagation();
            spec.onSelect(row);
          });
        });
      }
      line.querySelectorAll('[data-row-action]').forEach(function (button) {
        button.addEventListener('click', function (event) {
          event.stopPropagation();
          spec.action.run(row, button);
        });
      });
    });
    bindTagExpanders(body);
  };

  const draw = function () {
    container.innerHTML = skeleton();
    container.querySelectorAll('[data-sort-button]').forEach(function (button) {
      button.addEventListener('click', function () {
        const key = button.dataset.sortButton;
        if (state.sort === key) {
          state.dir = -state.dir;
        } else {
          state.sort = key;
          state.dir = 1;
        }
        container.querySelectorAll('th[data-sort]').forEach(function (head) {
          const current = state.sort === head.dataset.sort;
          head.setAttribute('aria-sort', current ? (state.dir > 0 ? 'ascending' : 'descending') : 'none');
          const sortButton = head.querySelector('[data-sort-button]');
          const column = columns.filter(function (item) { return item.key === head.dataset.sort; })[0];
          sortButton.innerHTML = escapeHtml(column.label) +
            (current ? '<span class="arrow" aria-hidden="true">' + (state.dir > 0 ? '▲' : '▼') +
              '</span>' : '');
        });
        paint();
      });
    });
    container.querySelectorAll('select[data-filter]').forEach(function (select) {
      select.addEventListener('change', function () {
        state.filters[select.dataset.filter] = select.value;
        state.page = 0;
        paint();
      });
    });
    const search = container.querySelector('input[data-search]');
    if (search) {
      search.addEventListener('input', function () {
        state.query = search.value.trim();
        state.page = 0;
        paint();
      });
    }
    filters.filter(function (filter) { return filter.combobox; }).forEach(function (filter) {
      const host = container.querySelector('[data-combo-filter="' + CSS.escape(filter.key) + '"]');
      const mount = function (focus) {
        mountTagCombobox(host, filter, state.filters[filter.key], function (values, refocus) {
          state.filters[filter.key] = values;
          state.page = 0;
          paint();
          mount(refocus);
        }, focus);
      };
      mount(false);
    });
    paint();
  };

  draw();
  return { repaint: paint, redraw: draw };
}

// --- マスター・ディテール ----------------------------------------------------

// masterDetail は左(広幅)= 一覧 / 右 = 詳細の 2 ペイン。
// 狭幅(スマホ)では 1 カラムになり、選択中は詳細だけを全画面で出す(スタック遷移)。
// spec: {open: 詳細を開いているか, backHash: 「戻る」の行き先, title: 詳細の見出し}
function masterDetail(container, spec) {
  const settings = spec || {};
  container.innerHTML = '<div class="md' + (settings.open ? ' open' : '') + '">' +
    '<section class="md-list" data-list></section>' +
    '<section class="md-detail" data-detail>' +
    '<div class="pane-head"><button type="button" class="ghost md-back">← 一覧へ戻る</button>' +
    '<span class="pane-title">' + escapeHtml(settings.title || '') + '</span></div>' +
    '<div class="pane-body" data-detail-body></div></section></div>';
  container.querySelector('.md-back').addEventListener('click', function () {
    if (settings.onBack) {
      settings.onBack();
      return;
    }
    location.hash = settings.backHash || '#/tasks';
  });
  return {
    list: container.querySelector('[data-list]'),
    detail: container.querySelector('[data-detail-body]')
  };
}

// --- 内部タブ ---------------------------------------------------------------

// innerTabs は領域内 / 詳細ペイン内のタブ。tabs = [{key, label, badge}]。
// onSelect(key) が呼ばれたら、呼び出し側が状態を更新して同じ描画関数を呼び直す。
function innerTabs(container, tabs, active, onSelect) {
  CONTROL_SEQUENCE += 1;
  const groupID = 'inner-tabs-' + CONTROL_SEQUENCE;
  const activeKey = tabs.some(function (tab) { return tab.key === active; }) ? active :
    ((tabs[0] || {}).key || '');
  let html = '<div class="inner-tabs" role="tablist" aria-label="詳細表示">';
  tabs.forEach(function (tab) {
    const selected = tab.key === activeKey;
    const tabID = groupID + '-tab-' + tab.key;
    const panelID = groupID + '-panel';
    html += '<button type="button" role="tab" id="' + escapeHtml(tabID) +
      '" aria-controls="' + escapeHtml(panelID) + '" aria-selected="' + String(selected) +
      '" tabindex="' + (selected ? '0' : '-1') + '" class="inner-tab' + (selected ? ' active' : '') +
      '" data-tab="' + escapeHtml(tab.key) + '">' + escapeHtml(tab.label) +
      (tab.badge ? '<span class="chip">' + escapeHtml(tab.badge) + '</span>' : '') + '</button>';
  });
  const selectedTabID = groupID + '-tab-' + activeKey;
  container.innerHTML = html + '</div><div class="inner-panel" role="tabpanel" tabindex="0" id="' +
    escapeHtml(groupID + '-panel') + '" aria-labelledby="' + escapeHtml(selectedTabID) +
    '" data-panel></div>';
  const buttons = Array.from(container.querySelectorAll('.inner-tab'));
  const activate = function (button) {
    const key = button.dataset.tab;
    onSelect(key);
    requestAnimationFrame(function () {
      const replacement = container.querySelector('[data-tab="' + CSS.escape(key) + '"]');
      if (replacement) {
        replacement.focus();
      }
    });
  };
  buttons.forEach(function (button, index) {
    button.addEventListener('click', function () { activate(button); });
    button.addEventListener('keydown', function (event) {
      let next = -1;
      if (event.key === 'ArrowRight' || event.key === 'ArrowDown') {
        next = (index + 1) % buttons.length;
      } else if (event.key === 'ArrowLeft' || event.key === 'ArrowUp') {
        next = (index - 1 + buttons.length) % buttons.length;
      } else if (event.key === 'Home') {
        next = 0;
      } else if (event.key === 'End') {
        next = buttons.length - 1;
      }
      if (next >= 0) {
        event.preventDefault();
        buttons[next].focus();
        activate(buttons[next]);
      }
    });
  });
  return container.querySelector('[data-panel]');
}

// --- モーダル ---------------------------------------------------------------

const modalRoot = document.getElementById('modal');
let modalOpener = null;

function closeModal() {
  if (modalRoot.open) {
    modalRoot.close();
  }
}

// openModal は入力フォーム(新規依頼・起票など)を前面に出す。
// buttons = [{label, style, run(form, button)}]。run が true を返したら閉じる。
function openModal(title, bodyHtml, buttons) {
  if (modalRoot.open) {
    modalRoot.close();
  }
  modalOpener = document.activeElement instanceof HTMLElement ? document.activeElement : null;
  CONTROL_SEQUENCE += 1;
  const titleID = 'modal-title-' + CONTROL_SEQUENCE;
  modalRoot.setAttribute('aria-labelledby', titleID);
  let html = '<div class="modal">' +
    '<div class="modal-head"><h2 id="' + titleID + '">' + escapeHtml(title) + '</h2>' +
    '<button type="button" class="ghost" data-close>閉じる</button></div>' +
    '<div class="modal-body" data-form>' + bodyHtml + '</div><div class="actions">';
  (buttons || []).forEach(function (button, index) {
    html += '<button type="button" class="' + escapeHtml(button.style || '') +
      '" data-modal-button="' + index + '">' + escapeHtml(button.label) + '</button>';
  });
  modalRoot.innerHTML = html + '</div></div>';

  const form = modalRoot.querySelector('[data-form]');
  bindForm(form);
  modalRoot.querySelector('[data-close]').addEventListener('click', closeModal);
  modalRoot.querySelectorAll('[data-modal-button]').forEach(function (element) {
    const spec = buttons[Number(element.dataset.modalButton)];
    element.addEventListener('click', async function () {
      if (await spec.run(form, element)) {
        closeModal();
      }
    });
  });
  modalRoot.showModal();
  const initial = form.querySelector('[autofocus], input:not([type="hidden"]), select, textarea, button') ||
    modalRoot.querySelector('[data-close]');
  if (initial) {
    initial.focus();
  }
  return form;
}

modalRoot.addEventListener('click', function (event) {
  if (event.target === modalRoot) {
    closeModal();
  }
});

modalRoot.addEventListener('close', function () {
  modalRoot.innerHTML = '';
  modalRoot.removeAttribute('aria-labelledby');
  const opener = modalOpener;
  modalOpener = null;
  if (opener && opener.isConnected) {
    opener.focus();
  }
});

// --- チェック表(行 × 列) ----------------------------------------------------

// ruleMatrix は水準 × 条件のような 2 次元のチェック表(submit_rules の編集)。
function ruleMatrix(label, rowLabels, columnKeys, values) {
  let html = '<div class="field"><span class="field-label">' + escapeHtml(label) + '</span>' +
    '<div class="table-wrap"><table class="grid rules"><thead><tr><th></th>';
  columnKeys.forEach(function (column) {
    html += '<th>' + escapeHtml(column) + '</th>';
  });
  html += '</tr></thead><tbody>';
  rowLabels.forEach(function (row) {
    html += '<tr><th>' + escapeHtml(row) + '</th>';
    columnKeys.forEach(function (column) {
      const on = ((values || {})[row] || {})[column];
      html += '<td class="act"><input type="checkbox" data-rule="' + escapeHtml(row + '.' + column) + '"' +
        (on ? ' checked' : '') + '></td>';
    });
    html += '</tr>';
  });
  return html + '</tbody></table></div></div>';
}

// ruleMatrixValues は ruleMatrix の入力を {行: {列: bool}} として読む。
function ruleMatrixValues(root, rowLabels, columnKeys) {
  const result = {};
  rowLabels.forEach(function (row) {
    result[row] = {};
    columnKeys.forEach(function (column) {
      const input = root.querySelector('[data-rule="' + row + '.' + column + '"]');
      result[row][column] = !!(input && input.checked);
    });
  });
  return result;
}

// --- 詳細ペインの共有部品 ----------------------------------------------------

// paneSection は詳細ペイン内の小見出し付きブロック。
function paneSection(title, bodyHtml, count) {
  return '<section class="pane-section"><h3>' + escapeHtml(title) +
    (count === undefined ? '' : '<span class="chip">' + escapeHtml(count) + '</span>') +
    '</h3>' + bodyHtml + '</section>';
}

// explainDetails は照合表の条件を、展開された時だけ取得する要求時ロード部品。
function explainDetails(ref) {
  return '<details class="cli explain" data-explain="' + escapeHtml(ref) + '">' +
    '<summary>進行の説明</summary><div class="explain-body"><p class="empty">展開すると現在の条件を読みます</p></div></details>';
}

function bindExplainDetails(root, mounted) {
  root.querySelectorAll('[data-explain]').forEach(function (box) {
    box.addEventListener('toggle', async function () {
      if (!box.open || box.dataset.loaded === 'true') {
        return;
      }
      const body = box.querySelector('.explain-body');
      showLoading(body);
      try {
        const result = await lazyGet(body, '/api/explain?ref=' + encodeURIComponent(box.dataset.explain));
        if (mounted && !mounted(body)) {
          return;
        }
        let html = '<div class="ref">' + chip(result.verdict, stateClass(result.verdict)) +
          chip(result.stage || '') + '</div>';
        (result.rules || []).forEach(function (rule) {
          html += '<h4>[' + escapeHtml(rule.row) + '] ' + escapeHtml(rule.action) + '</h4><ul class="rows">';
          (rule.conditions || []).forEach(function (item) {
            html += '<li class="' + (item.met ? 'state-succeeded' : 'state-failed') + '">' +
              escapeHtml((item.met ? '✓ ' : '✗ ') + item.text) +
              (item.evidence ? '<span class="detail block">根拠: ' + escapeHtml(item.evidence) + '</span>' : '') +
              (!item.met && item.remedy ? '<span class="detail block">解除: ' + escapeHtml(item.remedy) + '</span>' : '') +
              '</li>';
          });
          html += '</ul>';
        });
        body.innerHTML = html;
        box.dataset.loaded = 'true';
      } catch (error) {
        if (mounted && !mounted(body)) {
          return;
        }
        body.innerHTML = '<p class="error">' + escapeHtml(error.message) + '</p>';
      }
    });
  });
}

// keyValues は「名前: 値」の定義リスト(メタデータの表示)。
// pairs = [名前, 値, html を許すか]。
function keyValues(pairs) {
  let html = '<dl class="kv">';
  pairs.forEach(function (pair) {
    if (pair[1] === undefined || pair[1] === null || pair[1] === '') {
      return;
    }
    html += '<dt>' + escapeHtml(pair[0]) + '</dt><dd>' + (pair[2] ? pair[1] : escapeHtml(pair[1])) + '</dd>';
  });
  return html + '</dl>';
}

// changeDetail は変更 1 件の詳細(タスク管理の「変更」タブと リポジトリ管理の「変更」で共用)。
// 差分は diffDetails 経由なので、この html を出すだけでは取りに行かない(展開したときだけ)。
function changeDetail(change) {
  let html = '<div class="change-detail" data-change="' + escapeHtml(change.ref) + '">';
  html += '<div class="ref">' + escapeHtml(change.ref) +
    chip(change.status, stateClass(change.status)) +
    chip('level ' + change.level) + '</div>';
  html += evidenceChips(changeMarks(change));
  html += keyValues([
    ['タイトル', change.title || ''],
    ['worktree', change.branch || ''],
    ['request', change.task || '']
  ]);
  const records = (change.verify || []).map(function (record) {
    return '<li>patchset ps' + record.ps +
      ' <span class="' + (record.ok ? 'state-succeeded' : 'state-failed') + '">' +
      escapeHtml(record.ok ? 'verify_green' : 'verify_red') +
      '</span><span class="detail">' + escapeHtml(record.command) + '</span></li>';
  }).concat((change.reviews || []).map(function (record) {
    return '<li>patchset ps' + record.ps +
      ' <span class="' + (record.verdict === 'pass' ? 'state-succeeded' : 'state-failed') + '">' +
      escapeHtml(record.verdict) + '</span><span class="detail">' + escapeHtml(record.by) +
      ' (' + escapeHtml(record.kind || 'human') + ')</span>' +
      (record.notes ? '<pre class="detail">' + escapeHtml(record.notes) + '</pre>' : '') + '</li>';
  }));
  if (records.length > 0) {
    html += '<ul class="rows">' + records.join('') + '</ul>';
  }
  if (change.status === 'open') {
    html += '<div class="by"><label for="by-' + escapeHtml(change.ref) + '">レビュー者</label>' +
      '<input id="by-' + escapeHtml(change.ref) + '" class="review-by" type="text" value="' +
      escapeHtml(localStorage.getItem('cst.by') || 'human') + '"></div>';
    html += '<div class="actions">' +
      '<button type="button" class="review" data-verdict="pass">' +
      'review_pass</button>' +
      '<button type="button" class="review ghost" data-verdict="fail">' +
      'review_fail</button>' +
      verbButton('submit', change.ref) +
      verbButton('cancel', change.ref, 'warn', 'abandonedる') +
      '</div>';
  }
  html += diffDetails(change.ref);
  html += explainDetails(change.ref);
  html += cliDetails('cst submit ' + change.ref + '\ncst review ' + change.ref + ' --verdict pass --by <name>');
  return html + '</div>';
}

// bindChangeDetail は changeDetail のレビュー記録ボタン・承認系ボタン・差分を配線する。
function bindChangeDetail(root, mounted) {
  root.querySelectorAll('[data-change]').forEach(function (box) {
    const ref = box.dataset.change;
    box.querySelectorAll('button.review').forEach(function (button) {
      button.addEventListener('click', function () {
        const input = box.querySelector('.review-by');
        const by = (input && input.value.trim()) || 'human';
        localStorage.setItem('cst.by', by);
        runVerb(button, 'review', ref, { verdict: button.dataset.verdict, by: by }, mounted);
      });
    });
  });
  bindVerbButtons(root, mounted);
  bindDiffDetails(root, mounted);
  bindExplainDetails(root, mounted);
}

// --- 追送(resume) ----------------------------------------------------------

// resumeBox は run に自由文の追加指示を送る折りたたみ。
function resumeBox(runID) {
  return '<details class="cli"><summary>resume</summary>' +
    '<div class="resume" data-resume="' + escapeHtml(runID) + '">' +
    textareaField('resume-' + runID, '追送する指示(自由文)', '', 4) +
    '<div class="actions"><button type="button" class="resume-send">' +
    'resume</button></div></div></details>';
}

function bindResumeBoxes(root, mounted) {
  root.querySelectorAll('.resume').forEach(function (box) {
    const runID = box.dataset.resume;
    box.querySelector('.resume-send').addEventListener('click', async function () {
      const element = this;
      const input = fieldRaw(box, 'resume-' + runID);
      if (input.trim() === '') {
        log('resume: 追送の本文が空です');
        return;
      }
      setBusy(element, true);
      try {
        const result = await postJSON('/api/run/resume', { id: runID, input: input });
        if (mounted && !mounted(element)) {
          return;
        }
        log('resume ' + runID + ': ' + ((result && result.output) || 'ok').trim());
        await window.renderApp();
      } catch (error) {
        if (mounted && !mounted(element)) {
          return;
        }
        log('resume ' + runID + ': ' + error.message);
        setBusy(element, false);
      }
    });
  });
}

// --- 一覧セルの共通表現 ------------------------------------------------------

// stageBadge はサーバが返した統合ステージを表示する唯一の短縮表現。
// tracker status からの再計算や対訳はここでも行わない。
function stageBadge(stage, progress) {
  if (!stage || !stage.stage) {
    return '';
  }
  let dots = '';
  if (progress !== false) {
    for (let index = 0; index < (stage.total || 0); index += 1) {
      dots += index <= stage.index ? '●' : '○';
    }
  }
  return '<span class="stage-badge state-' + escapeHtml(stage.stage) +
    (stage.blocked ? ' stuck' : '') + '" title="' + escapeHtml(stage.note || '') + '">' +
    (dots ? '<span class="stage-dots" aria-hidden="true">' + dots + '</span>' : '') +
    escapeHtml(stage.stage) + '</span>';
}

// stateCell は状態コードと色を表示する。
function stateCell(value) {
  return '<span class="' + stateClass(value) + '">' + escapeHtml(value) + '</span>';
}

// Preact 化した領域は classic script の暗黙グローバルへ依存せず、この境界から
// HTTP・共通表示部品だけを受け取る。
window.ConstellationCore = {
  viewElement: viewElement,
  pageSize: TABLE_PAGE_SIZE,
  getJSON: getJSON,
  invalidateReferenceCache: invalidateReferenceCache,
  postJSON: postJSON,
  escapeHtml: escapeHtml,
  stateClass: stateClass,
  renderWarnings: renderWarnings,
  tableState: tableState,
  dataTable: dataTable,
  pager: pager,
  emptyState: emptyState,
  skeletonState: skeletonState,
  uniqueValues: uniqueValues,
  clearLoading: clearLoading,
  requestHref: requestHref,
  changeHref: changeHref,
  runHref: runHref,
  lazyGet: lazyGet,
  chip: chip,
  stageBar: stageBar,
  stageBadge: stageBadge,
  innerTabs: innerTabs,
  paneSection: paneSection,
  evidenceChips: evidenceChips,
  diffDetails: diffDetails,
  explainDetails: explainDetails,
  resumeBox: resumeBox,
  cliDetails: cliDetails,
  bindVerbButtons: bindVerbButtons,
  bindDiffDetails: bindDiffDetails,
  bindResumeBoxes: bindResumeBoxes,
  bindExplainDetails: bindExplainDetails,
  verbButton: verbButton,
  keyValues: keyValues,
  changeDetail: changeDetail,
  bindChangeDetail: bindChangeDetail,
  textareaField: textareaField,
  fieldRaw: fieldRaw,
  summarizeChanges: summarizeChanges,
  confirmSave: confirmSave,
  saveWith: saveWith,
  tailPanel: tailPanel,
  bindTailPanels: bindTailPanels,
  selectField: selectField,
  textField: textField,
  checkboxField: checkboxField,
  openModal: openModal,
  fieldValue: fieldValue,
  runVerb: runVerb
};
