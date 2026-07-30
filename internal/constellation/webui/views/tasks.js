import {
  html,
  render as renderPreact,
  useEffect,
  useRef,
  useState
} from '../vendor/preact-standalone.module.js';

// 領域: タスク管理(C6.5)。タブ骨格・kanban・SVG DAG は Preact、
// 詳細ペインは既存の共通部品をそのまま使う。

const core = window.ConstellationCore;
const {
  viewElement,
  pageSize: TABLE_PAGE_SIZE,
  getJSON,
  postJSON,
  escapeHtml,
  stateClass,
  renderWarnings,
  tableState,
  dataTable,
  pager,
  emptyState,
  uniqueValues,
  clearLoading,
  requestHref,
  changeHref,
  runHref,
  lazyGet,
  chip,
  stageBar,
  stageBadge,
  innerTabs,
  paneSection,
  evidenceChips,
  diffDetails,
  explainDetails,
  resumeBox,
  cliDetails,
  bindVerbButtons,
  bindDiffDetails,
  bindResumeBoxes,
  bindExplainDetails,
  verbButton,
  keyValues,
  changeDetail,
  bindChangeDetail,
  textareaField,
  fieldRaw,
  summarizeChanges,
  confirmSave,
  saveWith,
  tailPanel,
  bindTailPanels,
  selectField,
  textField,
  checkboxField,
  openModal,
  fieldValue,
  runVerb
} = core;

const DEFAULT_STAGE_FILTER = '__default_backlog__';
const TASKS_TABLE = tableState({
  sort: 'id',
  dir: -1,
  filters: { stage: DEFAULT_STAGE_FILTER }
});
const TASK_VIEW_TABS = [
  { key: 'backlog', label: 'バックログ' },
  { key: 'board', label: 'ボード' }
];
const BOARD_STAGE_KEYS = ['waiting', 'running', 'verifying', 'review', 'done', 'stuck'];
let TASK_VIEW_TAB = 'backlog';
let TASKS_TAB = 'overview';
let BOARD_SCROLL_LEFT = 0;

function stageLabel(key) {
  return key;
}

function orderedItemKinds(items) {
  return uniqueValues(items.map(function (item) { return item.kind; })).sort();
}

function EmptyView(props) {
  return html`<div dangerouslySetInnerHTML=${{ __html: emptyState(props.message, props.icon) }}></div>`;
}

function AttentionBar({ items, onPick }) {
  const active = TASKS_TABLE.filters.attention || '';
  const loose = items.filter(function (item) {
    return !item.request_ref && !/^[TIB]-/.test(item.ref);
  });
  return html`
    <section class=${'attention task-attention' + (items.length === 0 ? ' calm' : '')}>
      <h2>要対応<span class=${'chip' + (items.length > 0 ? ' bad' : '')}>${items.length} 件</span></h2>
      ${items.length === 0
        ? html`<p class="empty">いま判断を待っているものはありません。</p>`
        : html`<div class="chips">
            ${orderedItemKinds(items).map(function (kind) {
              const count = items.filter(function (item) { return item.kind === kind; }).length;
              if (count === 0) {
                return null;
              }
              return html`<button
                key=${kind}
                type="button"
                class=${'chip-button' + (active === kind ? ' on' : '') + (kind === 'blocked' ? ' bad' : '')}
                onClick=${function () { onPick(kind); }}
              >${kind}<span class="chip">${count}</span></button>`;
            })}
            ${active
              ? html`<button type="button" class="chip-button" onClick=${function () { onPick(''); }}>
                  絞り込みを外す
                </button>`
              : null}
          </div>`}
      ${loose.length > 0
        ? html`<ul class="rows loose">
            ${loose.map(function (item) {
              const href = item.run_ref ? runHref(item.run_ref) : changeHref(item.ref);
              return html`<li key=${item.ref}>
                <a href=${href}>${item.sentence || item.ref}</a>
                <span class="detail">${item.kind} / 依頼に紐づきません</span>
              </li>`;
            })}
          </ul>`
        : null}
    </section>
  `;
}

function TaskViewTabs({ active, onSelect }) {
  return html`
    <div class="task-view-tabs" role="tablist" aria-label="タスク表示">
      ${TASK_VIEW_TABS.map(function (tab) {
        const selected = tab.key === active;
        return html`<button
          key=${tab.key}
          type="button"
          role="tab"
          class=${'task-view-tab' + (selected ? ' active' : '')}
          aria-selected=${String(selected)}
          tabindex=${selected ? '0' : '-1'}
          data-task-tab=${tab.key}
          onClick=${function () { onSelect(tab.key); }}
        >${tab.label}</button>`;
      })}
    </div>
  `;
}

function BacklogView({ rows, items, stamps, selected, filterVersion, stageCodes }) {
  const host = useRef(null);
  useEffect(function () {
    drawTaskTable(host.current, rows, items, stamps, selected, stageCodes);
  }, [rows, items, stamps, selected, filterVersion, stageCodes]);
  return html`<div class="backlog-view" ref=${host}></div>`;
}

function BoardCard({ row, complete, selected, onSeen }) {
  const request = row.request;
  return html`
    <article
      class=${'kanban-card' + (selected ? ' selected' : '')}
      data-task-card=${request.id}
    >
      <button
        type="button"
        class="kanban-open"
        onClick=${function () { location.hash = requestHref(request.id); }}
      >
        <span class="kanban-ref">${request.id}</span>
        <span class="kanban-title">${request.title}</span>
        <span class="kanban-meta">
          <span class="chip">${request.kind}</span>
          ${request.project ? html`<span>${request.project}</span>` : null}
        </span>
        <span dangerouslySetInnerHTML=${{ __html: stageBadge(row.stage, false) }}></span>
        <span class="kanban-next">${row.stage.note || '次の一手はありません'}</span>
      </button>
      ${complete
        ? html`<button type="button" class="ghost board-seen" data-board-seen=${request.id}
            onClick=${function () { onSeen([request.id]); }}>確認</button>`
        : null}
    </article>
  `;
}

function BoardView({ rows, stamps, seen, selected }) {
  const [donePage, setDonePage] = useState(0);
  const [stageFilter, setStageFilter] = useState('');
  const [optimisticSeen, setOptimisticSeen] = useState(function () {
    const initial = window.ConstellationBoardSeen.snapshot();
    (seen || []).forEach(function (id) { initial.add(id); });
    return initial;
  });
  const [seenError, setSeenError] = useState('');
  const donePager = useRef(null);
  const board = useRef(null);
  const seenIDs = optimisticSeen;
  const byStage = {};
  BOARD_STAGE_KEYS.forEach(function (stage) {
    byStage[stage] = [];
  });
  rows.forEach(function (row) {
    const stage = row.stage.stage;
    const column = stage === 'merged' || stage === 'done' ? 'done' : stage;
    if (byStage[column] && !(column === 'done' && seenIDs.has(row.request.id))) {
      byStage[column].push(row);
    }
  });
  byStage.done.sort(function (left, right) {
    return String(stamps[right.request.id] || '').localeCompare(String(stamps[left.request.id] || ''));
  });
  const doneRows = byStage.done.slice(donePage * TABLE_PAGE_SIZE, (donePage + 1) * TABLE_PAGE_SIZE);
  const refreshSeen = function () {
    const confirmed = window.ConstellationBoardSeen.snapshot();
    setOptimisticSeen(function (current) {
      const next = new Set(current);
      let changed = false;
      confirmed.forEach(function (id) {
        if (!next.has(id)) {
          next.add(id);
          changed = true;
        }
      });
      return changed ? next : current;
    });
  };
  useEffect(function () {
    window.ConstellationBoardSeen.merge({ seen: seen || [] });
    refreshSeen();
  }, [seen]);
  useEffect(function () {
    const unsubscribe = window.ConstellationBoardSeen.subscribe(refreshSeen);
    refreshSeen();
    return unsubscribe;
  }, []);
  useEffect(function () {
    if (board.current) {
      board.current.scrollLeft = BOARD_SCROLL_LEFT;
    }
  });
  useEffect(function () {
    const lastPage = Math.max(0, Math.ceil(byStage.done.length / TABLE_PAGE_SIZE) - 1);
    if (donePage > lastPage) {
      setDonePage(lastPage);
    }
  }, [byStage.done.length, donePage]);
  useEffect(function () {
    if (!donePager.current) {
      return;
    }
    pager(donePager.current, {
      total: byStage.done.length,
      page: donePage,
      pageSize: TABLE_PAGE_SIZE,
      onChange: setDonePage
    });
  }, [byStage.done.length, donePage, stageFilter]);

  const markSeen = async function (ids) {
    ids = Array.from(new Set(ids)).filter(function (id) { return !seenIDs.has(id); });
    if (ids.length === 0) {
      return;
    }
    setSeenError('');
    setOptimisticSeen(function (current) {
      const next = new Set(current);
      ids.forEach(function (id) { next.add(id); });
      return next;
    });
    try {
      const result = await postJSON('/api/board/seen', ids.length === 1 ? { id: ids[0] } : { ids: ids });
      window.ConstellationBoardSeen.merge(result.seen || result.ids || (result.id ? [result.id] : ids));
    } catch (error) {
      log('board seen ' + ids.join(',') + ': ' + error.message);
      setOptimisticSeen(function (current) {
        const next = new Set(current);
        ids.forEach(function (id) {
          if (!window.ConstellationBoardSeen.has(id)) {
            next.delete(id);
          }
        });
        return next;
      });
      setSeenError('確認を保存できませんでした: ' + error.message);
    }
  };
  const shownStages = stageFilter ? [stageFilter] : BOARD_STAGE_KEYS;
  return html`
    <div class="board-view">
      <label class="tf board-stage-filter">
        <span>stage</span>
        <select data-board-stage-filter value=${stageFilter}
          onChange=${function (event) { setStageFilter(event.currentTarget.value); }}>
          <option value="">(all)</option>
          ${BOARD_STAGE_KEYS.map(function (stage) {
            return html`<option value=${stage} key=${stage}>${stage}</option>`;
          })}
        </select>
      </label>
      ${seenError ? html`<p class="error" data-board-seen-error>${seenError}</p>` : null}
      <div class="kanban" data-task-board ref=${board}
        onScroll=${function (event) { BOARD_SCROLL_LEFT = event.currentTarget.scrollLeft; }}>
        ${shownStages.map(function (stage) {
          const cards = stage === 'done' ? doneRows : byStage[stage];
          return html`<section class=${'kanban-column stage-' + stage} data-kanban-stage=${stage} key=${stage}>
            <h3><span>${stageLabel(stage)}<span class="chip">${byStage[stage].length}</span></span>
              ${stage === 'done'
                ? html`<button type="button" class="ghost board-seen-all" data-board-seen-all
                    disabled=${byStage.done.length === 0}
                    onClick=${function () { markSeen(byStage.done.map(function (row) { return row.request.id; })); }}>
                    すべて確認 (${byStage.done.length})
                  </button>`
                : null}
            </h3>
            <div class="kanban-cards">
              ${cards.length > 0
                ? cards.map(function (row) {
                    return html`<${BoardCard} key=${row.request.id} row=${row}
                      complete=${stage === 'done'} selected=${selected === row.request.id} onSeen=${markSeen} />`;
                  })
                : html`<${EmptyView} message=${stageLabel(stage) + 'の項目はありません'} />`}
            </div>
            ${stage === 'done' ? html`<div class="kanban-pager" ref=${donePager}></div>` : null}
          </section>`;
        })}
      </div>
    </div>
  `;
}

function dependencyRefs(request) {
  const links = request.links || {};
  const refs = [];
  if (links.parent) {
    refs.push({ ref: links.parent, kind: 'parent' });
  }
  (links.depends_on || []).forEach(function (ref) {
    refs.push({ ref: ref, kind: 'depends_on' });
  });
  return refs;
}

const TASK_DETAIL_CACHE = new Map();

function taskDetailHash(selected, items, rows, stageCodes) {
  if (!selected) {
    return '';
  }
  const selectedRow = rows.find(function (row) { return row.request.id === selected; }) || null;
  const selectedItems = items.filter(function (item) {
    return item.request_ref === selected || item.ref === selected;
  });
  const request = selectedRow ? selectedRow.request || {} : {};
  const detailState = selectedRow ? {
    request: {
      id: request.id, title: request.title, kind: request.kind, project: request.project,
      level: request.level, status: request.status, backlog: request.backlog, links: request.links
    },
    detail_revision: selectedRow.detail_revision,
    stage: selectedRow.stage,
    // status の Change 行は詳細・履歴・evidence が参照する安定した要約値なので、
    // 一部を手選別せず丸ごと含める。reviews / verify / current_ps の更新も世代を進める。
    changes: selectedRow.changes || [],
    runs: (selectedRow.runs || []).map(function (run) {
      return { id: run.run_id, status: run.status, started_at: run.started_at, ended_at: run.ended_at };
    }),
    repo: selectedRow.repo,
    profile: selectedRow.profile,
    dangling: selectedRow.dangling,
    missing: selectedRow.missing
  } : null;
  // SSE で届く全一覧の新しい配列参照ではなく、選択中の詳細に影響する要約だけを比較する。
  return JSON.stringify({ state: detailState, items: selectedItems, stageCodes: stageCodes });
}

function TaskDetailPane({ selected, items, rows, stageCodes, detailHash }) {
  const detail = useRef(null);
  useEffect(function () {
    let current = true;
    if (!selected) {
      detail.current.innerHTML = emptyState('一覧・カードから作業項目を選んでください', '↗');
      return function () { current = false; };
    }
    drawTaskDetail(detail.current, selected, items, rows, stageCodes, detailHash, function () { return current; });
    return function () { current = false; };
  }, [selected, detailHash]);
  return html`
    <section class="md-detail task-detail">
      <div class="pane-head">
        <a class="button md-back" href="#/tasks">← 一覧へ戻る</a>
        <span class="pane-title">${selected}</span>
      </div>
      <div class="pane-body" data-detail-body ref=${detail}></div>
    </section>
  `;
}

function TaskArea({ rows, items, stamps, selected, stageCodes, boardSeen }) {
  const [active, setActive] = useState(TASK_VIEW_TAB);
  const [attentionVersion, setAttentionVersion] = useState(0);
  const detailHash = taskDetailHash(selected, items, rows, stageCodes);
  const onPick = function (kind) {
    TASKS_TABLE.filters.attention = TASKS_TABLE.filters.attention === kind ? '' : kind;
    TASKS_TABLE.page = 0;
    setAttentionVersion(function (version) { return version + 1; });
  };
  const onSelectTab = function (key) {
    TASK_VIEW_TAB = key;
    setActive(key);
    if (key === 'board') {
      // タブ非表示中の通知ドロップも永続状態から補完する。
      window.ConstellationBoardSeen.sync();
    }
  };
  return html`
    <section class="tasks-area">
      <${AttentionBar} items=${items} onPick=${onPick} />
      <div class=${'task-master' + (selected ? ' open' : '')}>
        <section class="task-list-pane">
          <${TaskViewTabs} active=${active} onSelect=${onSelectTab} />
          <div class="task-view-panel" role="tabpanel" data-task-view=${active}>
            ${active === 'backlog'
              ? html`<${BacklogView}
                  rows=${rows}
                  items=${items}
                  stamps=${stamps}
                  selected=${selected}
                  filterVersion=${attentionVersion}
                  stageCodes=${stageCodes}
                />`
              : html`<${BoardView} rows=${rows} stamps=${stamps} seen=${boardSeen} selected=${selected} />`}
          </div>
        </section>
        <${TaskDetailPane} selected=${selected} items=${items} rows=${rows} stageCodes=${stageCodes}
          detailHash=${detailHash} />
      </div>
    </section>
  `;
}

export async function renderTasks(selected, mounted) {
  const results = await Promise.all([
    getJSON('/api/status?summary=1'),
    getJSON('/api/inbox'),
    getJSON('/api/metrics')
  ]);
  if (!mounted(viewElement)) {
    return;
  }
  const status = results[0];
  const inbox = results[1];
  const metrics = results[2];
  renderWarnings(status.warnings);
  const rows = status.rows || [];
  const stageCodes = status.stage_codes || [];
  const boardSeen = status.board_seen || [];
  window.ConstellationBoardSeen.merge({ seen: boardSeen });
  const items = inbox.items || [];
  window.setTasksBadge(items.length);
  if (TASKS_TABLE.filters.attention && !items.some(function (item) {
    return item.kind === TASKS_TABLE.filters.attention;
  })) {
    TASKS_TABLE.filters.attention = '';
  }
  const stamps = {};
  (metrics.requests || []).forEach(function (metric) {
    stamps[metric.id] = metric.done_at || metric.cancelled_at || metric.started_at ||
      metric.approved_at || metric.created_at || '';
  });
  clearLoading(viewElement);
  renderPreact(html`<${TaskArea} rows=${rows} items=${items} stamps=${stamps} selected=${selected}
    stageCodes=${stageCodes} boardSeen=${boardSeen} />`, viewElement);
  return function () {
    renderPreact(null, viewElement);
  };
}

// attentionRequests は要対応の項目を依頼 ID へ写す(分類 → 依頼 ID の集合)。
function attentionRequests(items) {
  const byKind = {};
  items.forEach(function (item) {
    const id = item.request_ref || (/^[TIB]-/.test(item.ref) ? item.ref : '');
    if (id === '') {
      return;
    }
    byKind[item.kind] = byKind[item.kind] || {};
    byKind[item.kind][id] = true;
  });
  return byKind;
}

// --- 一覧テーブル ------------------------------------------------------------

function drawTaskTable(container, rows, items, stamps, selected, stageCodes) {
  const attention = attentionRequests(items);
  const primary = {};
  items.forEach(function (item) {
    const id = item.request_ref || (/^[TIB]-/.test(item.ref) ? item.ref : '');
    if (id === '' || primary[id] || !item.action || item.action === 'resume' || item.action === 'resolve') {
      return;
    }
    primary[id] = { action: item.action, ref: item.ref, reviewKind: item.review_kind };
  });

  const projects = uniqueValues(rows.map(function (row) { return row.request.project; }));
  const kinds = uniqueValues(rows.map(function (row) { return row.request.kind; }));

  dataTable(container, {
    state: TASKS_TABLE,
    rows: rows,
    key: function (row) { return row.request.id; },
    selected: selected,
    empty: '該当する作業項目はありません',
    toolbar: '<button type="button" class="ghost" id="task-new">新規作業項目</button>',
    columns: [
      {
        key: 'id', label: '対象', priority: true, text: function (row) { return row.request.id; },
        cell: function (row) { return '<span class="ref">' + escapeHtml(row.request.id) + '</span>'; }
      },
      {
        key: 'kind', label: '種類',
        text: function (row) { return row.request.kind; },
        cell: function (row) { return escapeHtml(row.request.kind); }
      },
      {
        key: 'title', label: 'タイトル', wide: true, priority: true,
        text: function (row) { return row.request.title; },
        cell: function (row) {
          return escapeHtml(row.request.title) + (row.request.backlog ? chip('backlog') : '');
        }
      },
      {
        key: 'stage', label: 'ステージ', priority: true,
        text: function (row) { return String(row.stage.index) + row.stage.stage; },
        cell: function (row) { return stageBadge(row.stage); }
      },
      { key: 'project', label: 'project', text: function (row) { return row.request.project; } },
      {
        key: 'updated', label: '更新',
        text: function (row) { return stamps[row.request.id] || ''; },
        cell: function (row) {
          return '<span class="detail">' + escapeHtml((stamps[row.request.id] || '').replace('T', ' ').slice(0, 16)) +
            '</span>';
        }
      }
    ],
    filters: [
      {
        key: 'kind', label: '種類',
        options: kinds.map(function (kind) { return { value: kind, label: kind }; }),
        match: function (row, value) { return row.request.kind === value; }
      },
      {
        key: 'attention', label: '要対応', blank: '(すべて)',
        options: orderedItemKinds(items).filter(function (kind) {
          return items.some(function (item) { return item.kind === kind; });
        }),
        match: function (row, value) { return !!(attention[value] || {})[row.request.id]; }
      },
      {
        key: 'stage', label: 'ステージ',
        options: [{ value: DEFAULT_STAGE_FILTER, label: 'backlog / waiting (default)' }]
          .concat(stageCodes),
        match: function (row, value) {
          return value === DEFAULT_STAGE_FILTER ?
            (row.stage.stage === 'backlog' || row.stage.stage === 'waiting') :
            row.stage.stage === value;
        }
      },
      {
        key: 'project', label: 'project', options: projects,
        match: function (row, value) { return row.request.project === value; }
      }
    ],
    search: {
      placeholder: 'ID・タイトルの部分一致',
      text: function (row) { return row.request.id + ' ' + row.request.title; }
    },
    action: {
      cell: function (row) {
        const found = primary[row.request.id];
        return found ? '<button type="button" class="mini" data-row-action>' +
          escapeHtml(found.action) + '</button>' : '';
      },
      run: function (row, button) {
        const found = primary[row.request.id];
        const payload = found.action === 'review' ?
          reviewPayload(button, found.reviewKind, 'pass') : undefined;
        runVerb(button, found.action, found.ref, payload);
      }
    },
    onSelect: function (row) { location.hash = requestHref(row.request.id); }
  });

  const create = container.querySelector('#task-new');
  if (create) {
    create.addEventListener('click', openRequestModal);
  }
}

// --- 詳細ペイン --------------------------------------------------------------

const TASK_TABS = [
  { key: 'overview', label: '概要' },
  { key: 'dependencies', label: '依存関係' },
  { key: 'contract', label: '契約' },
  { key: 'changes', label: '変更' },
  { key: 'runs', label: '実行' },
  { key: 'history', label: '履歴' }
];

async function drawTaskDetail(container, id, items, rows, stageCodes, detailHash, isCurrent) {
  // 契約本文・紐づく変更 / 実行は「選択したとき」に初めて取りに行く(一覧の初期表示には含めない)。
  const cached = TASK_DETAIL_CACHE.get(id);
  let detail = cached && cached.hash === detailHash ? cached.detail : null;
  if (!detail) {
    try {
      detail = await lazyGet(container, '/api/request?id=' + encodeURIComponent(id));
    } catch (error) {
      if (!isCurrent()) {
        return;
      }
      container.innerHTML = '<p class="error">' + escapeHtml(error.message) + '</p>';
      return;
    }
    if (!isCurrent()) {
      return;
    }
    TASK_DETAIL_CACHE.set(id, { hash: detailHash, detail: detail });
  }
  const mine = items.filter(function (item) {
    return item.request_ref === id || item.ref === id;
  });

  const request = detail.request;
  container.innerHTML = '<div class="detail-head"><h2>' + escapeHtml(request.title) + '</h2>' +
    '<div class="ref">' + escapeHtml(request.id) + chip(request.kind) + chip(request.project) +
    chip('level ' + request.level) +
    (request.backlog ? chip('backlog') : '') + '</div>' +
    stageBar(detail.stage) + '</div><div id="task-tabs"></div>';

  const tabs = TASK_TABS.map(function (tab) {
    if (tab.key === 'changes') {
      return { key: tab.key, label: 'change', badge: String((detail.changes || []).length) };
    }
    if (tab.key === 'runs') {
      return { key: tab.key, label: 'run', badge: String((detail.runs || []).length) };
    }
    if (tab.key === 'overview' && mine.length > 0) {
      return { key: tab.key, label: tab.label, badge: String(mine.length) };
    }
    return tab;
  });
  // 内部タブの切替は取得済みの詳細を描き直すだけ(同じ依頼を何度も取りに行かない)。
  const tabsHost = container.querySelector('#task-tabs');
  if (!tabsHost) {
    return;
  }
  const paint = function () {
    const panel = innerTabs(tabsHost, tabs, TASKS_TAB, function (key) {
      TASKS_TAB = key;
      paint();
    });
    paintTaskPanel(panel, detail, mine, rows, stageCodes);
  };
  paint();
}

function paintTaskPanel(panel, detail, mine, rows, stageCodes) {
  if (TASKS_TAB === 'dependencies') {
    paintTaskDependencies(panel, detail, rows);
    return;
  }
  if (TASKS_TAB === 'contract') {
    paintTaskContract(panel, detail);
    return;
  }
  if (TASKS_TAB === 'changes') {
    paintTaskChanges(panel, detail);
    return;
  }
  if (TASKS_TAB === 'runs') {
    paintTaskRuns(panel, detail);
    return;
  }
  if (TASKS_TAB === 'history') {
    panel.innerHTML = taskHistory(detail, stageCodes);
    return;
  }
  paintTaskOverview(panel, detail, mine);
}

// 概要: ステージ・根拠バッジ・主アクション(判断ボタン)。ホームで完結していた判断をここへ集約する。
function paintTaskOverview(panel, detail, mine) {
  const request = detail.request;
  let html = '';
  if (mine.length > 0) {
    let cards = '';
    mine.forEach(function (item) {
      cards += '<div class="judgement' + (item.kind === 'blocked' ? ' stuck' : '') + '">' +
        '<p class="sentence">' + escapeHtml(item.sentence || item.title) + '</p>' +
        evidenceChips(item.evidence) +
        (item.detail ? '<p class="detail">' + escapeHtml(item.detail) + '</p>' : '') +
        '<div class="actions">' + judgementButtons(item) + '</div>' +
        diffDetails(item.diff_ref) +
        explainDetails(item.ref) +
        (item.kind === 'no_outcome_succeeded' || item.kind === 'invalid_output' ? resumeBox(item.ref) : '') +
        cliDetails(item.command) + '</div>';
    });
    html += paneSection('あなたの判断待ち', cards, String(mine.length));
  }
  if (detail.next_attention) {
    html += paneSection('次への注意', '<pre class="plain">' + escapeHtml(detail.next_attention) + '</pre>');
  }

  let meta = keyValues([
    ['ステージ', detail.stage.note || detail.stage.stage],
    ['worktree', detail.repo || ''],
    ['実行プロファイル', detail.profile || '']
  ]);
  (detail.dangling || []).forEach(function (text) {
    meta += '<p class="detail error">参照先が見つかりません: ' + escapeHtml(text) + '</p>';
  });
  (detail.missing || []).forEach(function (text) {
    meta += '<p class="detail error">設定不足: ' + escapeHtml(text) + '</p>';
  });
  meta += '<div class="actions">' + (detail.actions || []).map(function (action) {
    return verbButton(action, request.id, action === 'cancel' ? 'warn' : '');
  }).join('') + '</div>';
  meta += cliDetails((detail.actions || []).map(function (action) {
    return 'cst ' + action + ' ' + request.id;
  }).join('\n'));
  html += paneSection('この依頼', meta);
  html += paneSection('技術情報', keyValues([
    ['tracker status', request.status],
    ['parent', (request.links || {}).parent || ''],
    ['depends_on', ((request.links || {}).depends_on || []).join(' / ')]
  ]));
  html += paneSection('進行の説明', explainDetails(request.id));

  panel.innerHTML = html;
  bindVerbButtons(panel);
  bindDiffDetails(panel);
  bindResumeBoxes(panel);
  bindExplainDetails(panel);
}

function dependencyLink(ref, rows) {
  const row = rows.find(function (item) { return item.request.id === ref; });
  const title = row ? row.request.title : 'missing';
  const missing = row ? '' : ' class="error"';
  return '<a' + missing + ' href="' + requestHref(ref) + '" data-dependency-ref="' +
    escapeHtml(ref) + '"><span class="ref">' + escapeHtml(ref) + '</span> ' +
    escapeHtml(title) + '</a>';
}

function dependencyList(title, refs, rows) {
  if (refs.length === 0) {
    return '<div class="dependency-group"><h4>' + escapeHtml(title) +
      '</h4><p class="empty">none</p></div>';
  }
  return '<div class="dependency-group"><h4>' + escapeHtml(title) + '</h4><ul class="rows">' +
    refs.map(function (ref) { return '<li>' + dependencyLink(ref, rows) + '</li>'; }).join('') +
    '</ul></div>';
}

function paintTaskDependencies(panel, detail, rows) {
  const request = detail.request;
  const links = request.links || {};
  const parent = links.parent ? [links.parent] : [];
  const dependsOn = links.depends_on || [];
  const dependents = rows.filter(function (row) {
    const candidate = row.request.links || {};
    return candidate.parent === request.id || (candidate.depends_on || []).indexOf(request.id) >= 0;
  }).map(function (row) { return row.request.id; }).sort();

  const lists = '<div class="dependency-lists">' +
    dependencyList('parent', parent, rows) +
    dependencyList('depends_on', dependsOn, rows) +
    dependencyList('depended_on_by', dependents, rows) + '</div>';
  const upstream = parent.concat(dependsOn);
  const tree = '<div class="dependency-tree" role="tree" aria-label="依存関係の小規模ツリー">' +
    '<div class="dependency-branch upstream">' +
    (upstream.length === 0 ? '<span class="empty">upstream: none</span>' :
      upstream.map(function (ref) { return dependencyLink(ref, rows); }).join('')) +
    '</div><div class="dependency-current" role="treeitem"><span class="ref">' +
    escapeHtml(request.id) + '</span> ' + escapeHtml(request.title) +
    '</div><div class="dependency-branch downstream">' +
    (dependents.length === 0 ? '<span class="empty">downstream: none</span>' :
      dependents.map(function (ref) { return dependencyLink(ref, rows); }).join('')) +
    '</div></div>';
  panel.innerHTML = paneSection('一覧', lists) + paneSection('小規模ツリー', tree);
}

// judgementButtons は要対応 1 件の主ボタン(選択肢のある詰まりは選択肢そのものがボタンになる)。
function judgementButtons(item) {
  let html = '';
  if (item.kind === 'blocked') {
    html += (item.choices || []).map(function (choice, position) {
      return verbButton('resolve', item.ref, '', (position + 1) + ') ' + choice, position + 1);
    }).join('');
  } else if (item.action === 'review') {
    html += '<label class="by">レビュー者<input class="review-by" type="text" value="' +
      escapeHtml(localStorage.getItem('cst.by') || 'human') + '"></label>';
    html += verbButton('review', item.ref, '', 'review_' + item.review_kind,
      undefined, item.review_kind);
  } else if (item.action && item.action !== 'resume') {
    html += verbButton(item.action, item.ref);
  }
  if (item.run_ref) {
    html += '<a class="button" href="' + runHref(item.run_ref) + '">' +
      'run_tail</a>';
  }
  if (item.kind === 'approve_wait' || item.kind === 'blocked') {
    html += verbButton('cancel', item.ref, 'warn');
  }
  return html;
}

// 契約: 本文の表示と編集(frontmatter は動詞側の責務なので触らせない)。
function paintTaskContract(panel, detail) {
  const request = detail.request;
  panel.innerHTML = '<div id="contract-form">' +
    textareaField('body', '契約本文(frontmatter は動詞経由で変わります)', request.body, 18) +
    '<div class="actions"><button type="button" id="contract-save">本文を保存する</button></div></div>';
  const form = document.getElementById('contract-form');
  document.getElementById('contract-save').addEventListener('click', async function () {
    const element = this;
    const body = fieldRaw(form, 'body');
    const lines = summarizeChanges({ body: request.body }, { body: body });
    if (!confirmSave(request.id + ' の契約本文を保存', lines)) {
      return;
    }
    const result = await saveWith(element, request.id, function () {
      return postJSON('/api/request/edit', { id: request.id, body: body });
    });
    if (result) {
      TASK_DETAIL_CACHE.delete(request.id);
    }
    await window.renderApp();
  });
}

// 変更: 紐づく Change(差分は要求時ロード・レビュー記録・取り込み / 取り下げ)。
function paintTaskChanges(panel, detail) {
  const changes = detail.changes || [];
  if (changes.length === 0) {
    panel.innerHTML = '<p class="empty">まだchangeはありません</p>';
    return;
  }
  panel.innerHTML = changes.map(function (change) {
    return paneSection(change.title || change.ref, changeDetail(change));
  }).join('');
  bindChangeDetail(panel);
}

// 実行: run の状態と操作(tail は「実行の様子を見る」で初めて開始する)。
function paintTaskRuns(panel, detail) {
  const runs = detail.runs || [];
  if (runs.length === 0) {
    panel.innerHTML = '<p class="empty">まだrunはありません</p>';
    return;
  }
  const statuses = {};
  panel.innerHTML = runs.map(function (run) {
    statuses[run.run_id] = run.status;
    let html = '<div class="ref">' + escapeHtml(run.run_id) +
      chip(run.status, stateClass(run.status)) + chip(run.profile) + chip(run.adapter) + '</div>';
    html += keyValues([
      ['開始', run.started_at || ''],
      ['終了', run.ended_at || '']
    ]);
    html += '<div class="actions"><a class="button" href="' + runHref(run.run_id) + '">' +
      escapeHtml('エージェント管理で開く') + '</a>' +
      (run.status === 'running' ? verbButton('cancel', run.run_id, 'warn') : '') + '</div>';
    html += tailPanel(run.run_id);
    html += explainDetails(run.run_id);
    html += resumeBox(run.run_id);
    html += cliDetails('runner tail ' + run.run_id);
    return paneSection(run.run_id, html);
  }).join('');
  bindVerbButtons(panel);
  bindTailPanels(panel, function (id) { return statuses[id]; });
  bindResumeBoxes(panel);
  bindExplainDetails(panel);
}

// 履歴: 到達したステージと、記録から復元できる出来事。
function taskHistory(detail, stageCodes) {
  let html = '<ol class="timeline">';
  (stageCodes || []).slice(0, detail.stage.total || 0).forEach(function (stage, index) {
    const reached = index <= detail.stage.index;
    const current = stage === detail.stage.stage;
    html += '<li class="' + (current ? 'now' : (reached ? 'past' : 'future')) + '">' +
      escapeHtml(stage) + (current && detail.stage.note ?
        '<span class="detail">' + escapeHtml(detail.stage.note) + '</span>' : '') + '</li>';
  });
  if (detail.stage.blocked) {
    html += '<li class="now error">' + escapeHtml(detail.stage.stage) +
      '<span class="detail">' + escapeHtml(detail.stage.note || '') + '</span></li>';
  }
  html += '</ol>';

  const events = [];
  (detail.runs || []).forEach(function (run) {
    events.push({ at: run.started_at, text: 'run 開始 ' + run.run_id });
    if (run.ended_at) {
      events.push({
        at: run.ended_at,
        text: 'run 終了 ' + run.run_id + '(' + run.status + ')'
      });
    }
  });
  (detail.changes || []).forEach(function (change) {
    (change.verify || []).forEach(function (record) {
      events.push({
        at: '', text: change.ref + ' ps' + record.ps + ' ' +
          (record.ok ? 'verify_green' : 'verify_red')
      });
    });
    (change.reviews || []).forEach(function (record) {
      events.push({
        at: '', text: change.ref + ' ps' + record.ps + ' レビュー ' + record.verdict + ' by ' + record.by
      });
    });
    if (change.status === 'merged') {
      events.push({ at: '', text: change.ref + ' をsubmitました' });
    }
  });
  let rows = '';
  events.forEach(function (event) {
    rows += '<li>' + escapeHtml(event.text) +
      (event.at ? '<span class="detail">' + escapeHtml(event.at) + '</span>' : '') + '</li>';
  });
  return paneSection('ステージ', html) +
    paneSection('出来事', rows === '' ? '<p class="empty">記録はありません</p>' : '<ul class="rows">' + rows + '</ul>');
}

// --- 新規依頼(モーダル) -----------------------------------------------------

async function openRequestModal() {
  const template = await getJSON('/api/request/template');
  let html = selectField('kind', '種類', template.kinds || ['request', 'issue', 'bug'], 'request', false, '(選択)');
  html += textField('title', 'タイトル', '', '一行で');
  html += selectField('project', 'project', template.projects, '', false, '(指定なし)');
  html += selectField('level', 'level', template.levels, 'A', false, '(既定)');
  html += checkboxField('backlog', 'backlogとして起票する(すぐには実行しない)', false);
  html += textareaField('body', '契約本文', template.body, 12);
  html += cliDetails('track new --kind <種類> --title <タイトル> --project <対象> --level <水準>');
  openModal('新規作業項目', html, [{
    label: '起票する',
    run: async function (form, button) {
      const payload = {
        kind: fieldValue(form, 'kind'),
        title: fieldValue(form, 'title'),
        project: fieldValue(form, 'project'),
        level: fieldValue(form, 'level'),
        backlog: fieldValue(form, 'backlog') === true,
        body: fieldRaw(form, 'body')
      };
      if (!confirmSave('作業項目を起票', summarizeChanges({}, payload))) {
        return false;
      }
      const result = await saveWith(button, '起票', function () {
        return postJSON('/api/request/new', payload);
      });
      if (!result) {
        return false;
      }
      await window.renderApp();
      return true;
    }
  }]);
}
