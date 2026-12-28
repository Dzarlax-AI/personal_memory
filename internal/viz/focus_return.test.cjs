const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

const graphSource = fs.readFileSync(path.join(__dirname, 'static/assets/js/graph.js'), 'utf8');
const timelineSource = fs.readFileSync(path.join(__dirname, 'static/assets/js/timeline.js'), 'utf8');

function functionSource(source, name) {
  const marker = new RegExp(`function ${name}\\s*\\(`);
  const match = marker.exec(source);
  const start = match ? match.index : -1;
  assert.notEqual(start, -1, `${name} exists`);
  const opening = source.indexOf('{', start);
  let depth = 0;
  for (let index = opening; index < source.length; index += 1) {
    if (source[index] === '{') depth += 1;
    if (source[index] === '}' && --depth === 0) return source.slice(start, index + 1);
  }
  throw new Error(`unclosed function ${name}`);
}

function runHideDetail({ viewName = 'memory-view', viewActive = true, openerConnected = true } = {}) {
  const focused = [];
  const view = { id: viewName, classList: { contains: name => name === 'active' && viewActive } };
  const opener = {
    isConnected: openerConnected,
    hidden: false,
    closest: selector => selector === '.view' ? view : null,
    focus: () => focused.push('opener'),
  };
  const fallback = { focus: () => focused.push('fallback') };
  const panel = {
    classList: {
      contains: name => name === 'visible',
      remove: name => assert.equal(name, 'visible'),
    },
    setAttribute: () => {},
  };
  const context = {
    panel,
    selectedFact: { id: 'fact-id' },
    detailRequest: 4,
    detailReturnFocus: opener,
    detailReturnFactID: 'fact-id',
    abortDetailRequests: () => {},
    document: {
      getElementById: id => {
        assert.equal(id, 'detail-panel');
        return panel;
      },
      querySelector: selector => {
        assert.equal(selector, '.view.active button, .view.active a, .view.active [tabindex="0"]');
        return fallback;
      },
    },
  };
  vm.runInNewContext(`${functionSource(graphSource, 'hideDetail')}; hideDetail();`, context);
  return { focused, context };
}

test('shared detail restores its opener in Memory, Graph, and Quality views', () => {
  for (const viewName of ['memory-view', 'graph-view', 'duplicates-view']) {
    const { focused, context } = runHideDetail({ viewName, viewActive: true });
    assert.deepEqual(focused, ['opener'], `${viewName} opener gets focus back`);
    assert.equal(context.detailReturnFocus, null);
  }
});

test('shared detail uses the active view fallback when its opener is hidden or detached', () => {
  assert.deepEqual(runHideDetail({ viewActive: false }).focused, ['fallback']);
  assert.deepEqual(runHideDetail({ openerConnected: false }).focused, ['fallback']);
});

test('timeline accessible list paginates at 50 events', () => {
  const items = [];
  const more = { hidden: true, textContent: '', addEventListener: (name, callback) => { more.onClick = callback; } };
  const list = { replaceChildren: () => { items.length = 0; }, appendChild: item => items.push(item) };
  const context = {
    TIMELINE_LIST_PAGE_SIZE: 50,
    timelineListShown: 50,
    timelineListNodes: [],
    document: {
      getElementById: id => id === 'timeline-list-items' ? list : more,
      createElement: () => ({ addEventListener: () => {}, textContent: '' }),
    },
    normalizeNamespace: node => node.namespace,
    factText: node => node.text,
    showDetail: () => {},
  };
  const renderSource = functionSource(timelineSource, 'renderTimelineList');
  const events = Array.from({ length: 123 }, (_, index) => ({ id: index, created_at: `2026-10-${String((index % 24) + 1).padStart(2, '0')}`, namespace: 'projects', text: `Fact ${index}` }));
  vm.runInNewContext(`${renderSource}; renderTimelineList(events, true);`, { ...context, events });
  assert.equal(items.length, 50);
  assert.equal(more.hidden, false);
  assert.match(more.textContent, /73 remaining/);

  context.timelineListNodes = events;
  context.timelineListShown = 100;
  vm.runInNewContext(`${renderSource}; renderTimelineList(timelineListNodes, false);`, context);
  assert.equal(items.length, 100);
  assert.match(more.textContent, /23 remaining/);
  context.timelineListShown = 150;
  vm.runInNewContext(`${renderSource}; renderTimelineList(timelineListNodes, false);`, context);
  assert.equal(items.length, 123);
  assert.equal(more.hidden, true);
});

// Runs the Memory list code against stub elements, starting from the given facts.
function memoryListContext(nodes) {
  const workspaceSource = fs.readFileSync(path.join(__dirname, 'static/assets/js/workspace.ts'), 'utf8');
  const sharedSource = fs.readFileSync(path.join(__dirname, 'static/assets/js/shared.js'), 'utf8');
  const elements = new Map();
  const element = () => ({ value: '', dataset: {}, children: [], html: '',
    get innerHTML() { return this.html; }, set innerHTML(value) { this.html = value; this.children = []; },
    textContent: '', hidden: false,
    replaceChildren() { this.children = []; this.innerHTML = ''; },
    appendChild(child) { this.children.push(child); }, addEventListener() {} });
  for (const id of ['memory-text-filter', 'memory-ns-filter', 'memory-tag-filter', 'memory-tag-options', 'memory-lifecycle-filter', 'memory-verification-filter', 'memory-verification-field', 'memory-verification-due', 'memory-list', 'memory-summary', 'memory-more']) elements.set(id, element());
  elements.get('memory-lifecycle-filter').value = 'current';
  const context = {
    memoryShown: 50,
    graphDataCache: null,
    duplicatesData: [{ a: { id: 'edited', tags: ['old'], primary_tag: 'old' }, b: { id: 'untouched', tags: ['keep'] } }],
    duplicatesLoaded: false,
    renderForgotten() {}, renderTreemap() {}, showDetail() {},
    document: { getElementById: id => elements.get(id), createElement: element },
  };
  const source = sharedSource + ['memoryFilters', 'populateMemoryFilters', 'updateVerificationFilter', 'compareMemoryFacts', 'renderMemory', 'filteredMemoryFacts', 'renderMemoryList'].map(name => functionSource(workspaceSource, name)).join('\n') + functionSource(graphSource, 'syncCachedFactTags');
  vm.createContext(context);
  context.initialNodes = nodes;
  vm.runInContext(source + '\nfactsData = { nodes: initialNodes }; renderMemory(factsData.nodes);', context);
  return { context, elements };
}

test('saved tag edits refresh Memory rows, active tag filtering, and suggestions', () => {
  const { context, elements } = memoryListContext([{ id: 'edited', text: 'Edited fact', namespace: 'projects', tags: ['old'], primary_tag: 'old', created_at: '2026-10-24' }]);
  assert.match(elements.get('memory-list').children[0].innerHTML, /old/);
  vm.runInContext("syncCachedFactTags('edited', ['new'], 'new');", context);
  assert.match(elements.get('memory-list').children[0].innerHTML, /new/);
  assert.equal(context.duplicatesData[0].a.primary_tag, 'new');
  assert.deepEqual(context.duplicatesData[0].b.tags, ['keep']);
  assert.deepEqual(elements.get('memory-tag-options').children.map(option => option.value), ['new']);

  elements.get('memory-tag-filter').value = 'new';
  vm.runInContext('renderMemoryList();', context);
  assert.equal(elements.get('memory-list').children.length, 1);
  vm.runInContext("syncCachedFactTags('edited', ['other'], 'other');", context);
  assert.equal(elements.get('memory-list').children.length, 0);
  assert.match(elements.get('memory-list').innerHTML, /No facts match/);
  assert.deepEqual(elements.get('memory-tag-options').children.map(option => option.value), ['other']);
});

test('verification filter lists due facts by recall count and hides when nothing is due', () => {
  const fact = (id, recalls, days) => ({ id, text: id, namespace: 'work', tags: [], created_at: '2026-01-01', recall_count: recalls,
    ...(days ? { needs_verification: true, days_since_confirmed: days } : {}) });
  const { context, elements } = memoryListContext([fact('fresh', 99), fact('rare', 1, 200), fact('older', 7, 150), fact('popular', 7, 120)]);
  const shown = () => elements.get('memory-list').children.map(row => row.dataset.factId);
  assert.equal(shown().length, 4);
  assert.equal(elements.get('memory-verification-field').hidden, false);
  assert.equal(elements.get('memory-verification-due').textContent, 'Needs verification (3)');

  elements.get('memory-verification-filter').value = 'due';
  vm.runInContext('renderMemoryList();', context);
  assert.deepEqual(shown(), ['older', 'popular', 'rare']);
  assert.match(elements.get('memory-list').children[0].innerHTML, /Last confirmed 150 days ago/);

  vm.runInContext('factsData.nodes = factsData.nodes.slice(0, 1); renderMemory(factsData.nodes);', context);
  assert.equal(elements.get('memory-verification-field').hidden, true);
  assert.equal(elements.get('memory-verification-filter').value, '');
  assert.deepEqual(shown(), ['fresh']);
});
