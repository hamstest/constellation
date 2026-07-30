'use strict';

// 領域: 知識管理(C6.4 / design-c64 §知識管理)。
//
// 左 = フィルタ(kind / scope / inject / tag)+ エントリテーブル、右 = 詳細(本文・添付)。
// 本文は選択したときに初めて取りに行く(一覧の初期表示に本文を含めない)。
// ツールバーの「注入プレビュー」はモーダルで、クエリ + project から always / hint の結果を出す。
// 知識は読み取りのみ(編集の導線は置かない)。

const KNOWLEDGE_TABLE = tableState({ sort: 'name', dir: 1, filters: { tag: [] } });
let KNOWLEDGE_TAB = 'body';
let KNOWLEDGE_CANDIDATE_PAGE = 0;

async function renderKnowledgeArea(parts, mounted) {
  const route = knowledgeRoute(parts);
  if (route.error) {
    viewElement.innerHTML = '<p class="error">' + escapeHtml(route.error) + '</p>';
    return;
  }
  const areaTab = route.tab;
  const entryName = route.entry;
  viewElement.innerHTML = '<div id="knowledge-area-tabs"></div>';
  const panel = innerTabs(document.getElementById('knowledge-area-tabs'), [
    { key: 'entries', label: 'エントリ' },
    { key: 'candidates', label: '候補' }
  ], areaTab, function (key) {
    location.hash = '#/knowledge/tab/' + key;
  });
  if (areaTab === 'candidates') {
    await drawKnowledgeCandidates(panel, KNOWLEDGE_CANDIDATE_PAGE, mounted);
    return;
  }
  await drawKnowledgeEntries(panel, entryName, mounted);
}

// knowledgeRoute はタブとエントリを URL 上で別名前空間にする。
function knowledgeRoute(parts) {
  if (parts[0] === 'tab') {
    return { tab: parts[1] === 'candidates' ? 'candidates' : 'entries', entry: '' };
  }
  if (parts[0] === 'entry') {
    return { tab: 'entries', entry: parts.slice(1).join('/') };
  }
  if (parts.length === 0) {
    return { tab: 'entries', entry: '' };
  }
  return { error: 'knowledge URL が不正です。tab または entry 名前空間を指定してください' };
}

async function drawKnowledgeEntries(container, selected, mounted) {
  const result = await getJSON('/api/knowledge/entries');
  if (!mounted(container)) {
    return;
  }
  if (result.warning) {
    log('知識: ' + result.warning);
  }
  const entries = result.entries || [];

  container.innerHTML = '<div id="knowledge-body"></div>';
  const panes = masterDetail(container.querySelector('#knowledge-body'), {
    open: selected !== '', backHash: '#/knowledge', title: selected
  });

  dataTable(panes.list, {
    state: KNOWLEDGE_TABLE,
    rows: entries,
    key: function (entry) { return entry.name; },
    selected: selected,
    empty: '該当する知識はありません',
    toolbar: '<button type="button" class="ghost" id="knowledge-search">関連度検索</button>' +
      '<button type="button" class="ghost" id="knowledge-preview">注入プレビュー</button>' +
      '<span class="detail">store: ' + escapeHtml(result.store) + '</span>',
    columns: [
      {
        key: 'name', label: 'name', wide: true, priority: true,
        cell: function (entry) {
          return escapeHtml(entry.name) +
            '<span class="detail block">' + escapeHtml(entry.description) + '</span>';
        }
      },
      { key: 'kind', label: 'kind' },
      { key: 'scope', label: 'scope' },
      { key: 'inject', label: 'inject', priority: true },
      {
        key: 'tags', label: 'tags', sort: false,
        text: function (entry) { return (entry.tags || []).join(' '); },
        cell: function (entry) {
          return tagChips(entry.tags || []);
        }
      }
    ],
    filters: [
      { key: 'kind', label: 'kind', options: result.kinds },
      { key: 'scope', label: 'scope', options: result.scopes },
      { key: 'inject', label: 'inject', options: result.injects },
      {
        key: 'tag', label: 'タグ', options: result.tags, combobox: true,
        match: function (entry, values) {
          return values.every(function (value) { return (entry.tags || []).indexOf(value) >= 0; });
        }
      }
    ],
    search: {
      placeholder: '名前・説明の部分一致',
      text: function (entry) { return entry.name + ' ' + entry.description; }
    },
    onSelect: function (entry) { location.hash = knowledgeHref(entry.name); }
  });

  panes.list.querySelector('#knowledge-preview').addEventListener('click', function () {
    openPreviewModal(result.tags || [], mounted);
  });
  panes.list.querySelector('#knowledge-search').addEventListener('click', function () {
    openKnowledgeSearch(mounted);
  });

  if (selected === '') {
    panes.detail.innerHTML = emptyState('左の一覧から知識を選ぶと、ここに本文が出ます。', '↗');
    return;
  }
  await drawKnowledgeDetail(panes.detail, selected, mounted);
}

async function drawKnowledgeCandidates(container, page, mounted) {
  container.innerHTML = skeletonState(5);
  const result = await getJSON('/api/knowledge/candidates?page=' + (page + 1) +
    '&page_size=' + TABLE_PAGE_SIZE);
  if (!mounted(container)) {
    return;
  }
  (result.warnings || []).forEach(function (warning) {
    log('知識候補: ' + warning);
  });
  const candidates = result.candidates || [];
  let html = '<section class="knowledge-candidates" data-knowledge-candidates>' +
    '<p class="detail">run の収穫と、search_knowledge が 0 件だった検索需要を表示します。' +
    'この画面からの登録・編集はできません。</p><div class="candidate-list">';
  if (candidates.length === 0) {
    html += emptyState('知識候補はありません', '○');
  } else {
    candidates.forEach(function (candidate) {
      const sources = candidate.source_runs || [];
      let body = '';
      if (candidate.kind === 'search_miss') {
        body = '<div class="candidate-query">' + escapeHtml(candidate.query) + '</div>' +
          '<div class="detail">project: ' + escapeHtml(candidate.project || '(none)') +
          ' / miss count: ' + escapeHtml(candidate.count || 0) + '</div>';
      } else {
        body = '<div class="candidate-section">' + escapeHtml(candidate.section) + '</div>' +
          '<pre class="plain">' + escapeHtml(candidate.text) + '</pre>';
      }
      html += '<article class="candidate-card" data-candidate-kind="' + escapeHtml(candidate.kind) + '">' +
        '<div class="candidate-head">' + chip(candidate.kind) +
        (candidate.at ? '<span class="detail">' + escapeHtml(candidate.at) + '</span>' : '') + '</div>' +
        body + '<div class="candidate-sources"><span class="detail">source run:</span> ' +
        sources.map(function (runID) {
          return '<a href="' + runHref(runID) + '">' + escapeHtml(runID) + '</a>';
        }).join(' ') + '</div></article>';
    });
  }
  html += '</div><div data-candidate-pager></div></section>';
  container.innerHTML = html;
  const actualPage = Math.max(0, Number(result.page || 1) - 1);
  KNOWLEDGE_CANDIDATE_PAGE = actualPage;
  pager(container.querySelector('[data-candidate-pager]'), {
    total: result.total || 0,
    page: actualPage,
    pageSize: result.page_size || TABLE_PAGE_SIZE,
    onChange: function (next) {
      KNOWLEDGE_CANDIDATE_PAGE = next;
      drawKnowledgeCandidates(container, next, mounted).catch(function (error) {
        if (mounted(container)) {
          showError(error);
        }
      });
    }
  });
}

async function drawKnowledgeDetail(container, name, mounted) {
  let result;
  try {
    // 本文は選択したときに初めて取りに行く。
    result = await lazyGet(container, '/api/knowledge/entry?name=' + encodeURIComponent(name));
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
  const entry = result.entry;
  let html = '<div class="detail-head"><h2>' + escapeHtml(entry.name) + '</h2>' +
    '<div class="ref">' + chip(entry.kind) + chip(entry.scope) + chip(entry.inject) +
    tagChips(entry.tags || []) + '</div></div>';
  html += paneSection('メタデータ', keyValues([
    ['説明', entry.description],
    ['path', entry.path]
  ]));
  const attachments = result.attachments || [];
  html += '<div id="knowledge-detail-tabs"></div>';
  container.innerHTML = html;
  bindTagExpanders(container);

  // 本文と添付を同時に縦積みしない。本文の取得自体は上の選択時ロードで完了している。
  const tabsHost = container.querySelector('#knowledge-detail-tabs');
  const tabs = [
    { key: 'body', label: '本文' },
    { key: 'attachments', label: '添付', badge: String(attachments.length) }
  ];
  const paint = function () {
    const panel = innerTabs(tabsHost, tabs, KNOWLEDGE_TAB, function (key) {
      KNOWLEDGE_TAB = key;
      paint();
    });
    if (KNOWLEDGE_TAB === 'attachments') {
      panel.innerHTML = attachments.length === 0 ? emptyState('添付はありません', '○') :
        '<ul class="rows">' + attachments.map(function (attachment) {
          return '<li>' + escapeHtml(attachment.name) + '<span class="detail">' +
            escapeHtml(attachment.size) + ' bytes</span></li>';
        }).join('') + '</ul>';
      return;
    }
    // 本文はプレーン表示(Markdown レンダラは持たない = 依存を増やさない)。
    panel.innerHTML = '<pre class="plain">' + escapeHtml(result.body) + '</pre>';
  };
  paint();
}

// --- 注入プレビュー ----------------------------------------------------------

// openPreviewModal は「この条件で何が always / hint されるか」の確認(know select と同一)。
async function openPreviewModal(tags, mounted) {
  const options = await getJSON('/api/profile-options');
  if (!mounted()) {
    return;
  }
  let html = textField('query', 'クエリ語', '', '例: forge の submit 規則');
  html += selectField('project', 'project', options.projects, '', false, '(指定なし)');
  html += selectField('tag', 'タグ', tags, '', false, '(指定なし)');
  html += '<div id="preview-result"></div>';
  openModal('注入プレビュー', html, [{
    label: 'プレビューする',
    run: async function (form, button) {
      await runKnowledgePreview(button, form, form.querySelector('#preview-result'), mounted);
      return false; // 結果を見ながら条件を変えられるよう閉じない
    }
  }]);
}

// runKnowledgePreview はプロファイル編集画面からも同居利用する(その場で効果を確認する)。
async function runKnowledgePreview(element, form, target, mounted) {
  setBusy(element, true);
  try {
    const query = fieldValue(form, 'query');
    const project = fieldValue(form, 'project');
    const tag = fieldValue(form, 'tag');
    const manifest = await getJSON('/api/knowledge/select?query=' + encodeURIComponent(query) +
      '&project=' + encodeURIComponent(project) + '&tags=' + encodeURIComponent(tag));
    if (!mounted(target)) {
      return;
    }
    const list = manifest.entries || [];
    let html = '<h3>注入される知識<span class="chip">' + list.length + '</span></h3>';
    html += '<p class="detail">store_commit: ' + escapeHtml(manifest.store_commit || '') + '</p>';
    if (list.length === 0) {
      html += emptyState('この条件では何も注入されません', '○');
    } else {
      html += '<ul class="rows">';
      list.forEach(function (item) {
        const score = item.score == null ? '' : ' score=' + Number(item.score).toFixed(3);
        html += '<li>' + escapeHtml(item.name) + chip(item.source || '') +
          chip(item.mode === 'full' ? 'full(全文)' : 'hint(目次)') +
          chip(item.kind) + '<span class="detail">' + escapeHtml(item.description + score) + '</span></li>';
      });
      html += '</ul>';
    }
    const missing = manifest.missing || [];
    if (missing.length > 0) {
      html += '<h3>見つからない指定<span class="chip">' + missing.length + '</span></h3>' +
        '<p class="error">' + escapeHtml(missing.join(', ')) + '</p>';
    }
    target.innerHTML = html;
  } catch (error) {
    if (!mounted(target)) {
      return;
    }
    target.innerHTML = '<p class="error">' + escapeHtml(error.message) + '</p>';
  }
  if (mounted(element)) {
    setBusy(element, false);
  }
}

async function openKnowledgeSearch(mounted) {
  const options = await getJSON('/api/profile-options');
  if (!mounted()) {
    return;
  }
  let html = textField('query', '検索語', '', '例: forge の submit 規則');
  html += selectField('project', 'project', options.projects, '', false, '(指定なし)');
  html += '<div id="knowledge-search-result"></div>';
  openModal('知識を検索', html, [{
    label: '検索する',
    run: async function (form, button) {
      const target = form.querySelector('#knowledge-search-result');
      setBusy(button, true);
      try {
        const query = fieldValue(form, 'query');
        const project = fieldValue(form, 'project');
        const results = await getJSON('/api/knowledge/search?query=' + encodeURIComponent(query) +
          '&project=' + encodeURIComponent(project));
        if (!mounted(target)) {
          return false;
        }
        if (results.length === 0) {
          target.innerHTML = emptyState('一致する知識はありません', '○');
        } else {
          target.innerHTML = '<ul class="rows">' + results.map(function (item) {
            return '<li><a href="' + knowledgeHref(item.name) + '">' + escapeHtml(item.name) + '</a>' +
              '<span class="detail">score=' + escapeHtml(Number(item.score).toFixed(3)) + ' ' +
              escapeHtml(item.description) + '</span></li>';
          }).join('') + '</ul>';
        }
      } catch (error) {
        if (!mounted(target)) {
          return false;
        }
        target.innerHTML = '<p class="error">' + escapeHtml(error.message) + '</p>';
      }
      if (mounted(button)) {
        setBusy(button, false);
      }
      return false;
    }
  }]);
}
