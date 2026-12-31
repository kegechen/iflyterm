import test from 'node:test';
import assert from 'node:assert/strict';

import {
  AGENT_PROTOCOL_THEMES,
  CHAT_NAV_SVG_ICONS,
  NAV_DOCK_STORAGE_KEY,
  NAV_JUMP_TOP_OFFSET_PX,
  parseAgentProtocolMessage,
  renderAgentProtocolCardHtml,
  collectRealUserMessageIndices,
  computeUserMessageNavState,
  resolveUserJumpByAnchorIndex,
  formatUserJumpBadge,
  normalizeDockSide,
  loadNavDockSide,
  saveNavDockSide,
  shouldHandleNavShortcut,
  renderFloatingNavDockHtml
} from './agent_protocol.js';
import { SELECTION_NOISE_SELECTOR, extractSelectionMarkdown } from './markdown.js';
import { buildMessageNodeSpecs } from './components.js';
import { createInitialStore } from './store.js';

test('strictly identifies first-line anchored Agent protocol messages and never mis-folds human chat', () => {
  const ctx = {
    selfShortCode: '60b8',
    aliasMap: { '3e11': '@老A', '1827': '@UI' }
  };

  const req = parseAgentProtocolMessage({
    role: 'user',
    text: '[REQ-3e11-318] 请完成聊天阅读优化\n【核心目标】\n1. 默认折叠\n2. 左右换边\n[iFlyTerm 别名映射: @老A => #3e11 (wt_pid=36860)]'
  }, ctx);
  assert.ok(req);
  assert.equal(req.kind, 'REQ');
  assert.equal(req.themeKey, 'req');
  assert.equal(req.reqId, 'REQ-3e11-318');
  assert.equal(req.senderAlias, '@老A');
  assert.equal(req.title, '收到来自 @老A 的请求');
  assert.equal(req.hasFootnotes, true);
  assert.equal(req.footnoteSummary, '技术附注：别名映射 (1)');

  // Never fold: assistant message
  assert.equal(parseAgentProtocolMessage({ role: 'assistant', text: '[REQ-3e11-318] hi' }, ctx), null);

  // Never fold: normal human message mentioning [REQ-...] in the middle
  assert.equal(parseAgentProtocolMessage({ role: 'user', text: '帮我查一下 [REQ-3e11-318] 这个单子的进度' }, ctx), null);

  // Never fold: human message with only alias mapping footer
  assert.equal(parseAgentProtocolMessage({
    role: 'user',
    text: '找 @老A 帮我看一下方案\n[iFlyTerm 别名映射: @老A => #3e11 (wt_pid=36860)]'
  }, ctx), null);

  // Never fold: voice message or message with images or quoted reply
  assert.equal(parseAgentProtocolMessage({ role: 'user', text: '[REQ-3e11-318] hi', meta: { isVoice: true } }, ctx), null);
  assert.equal(parseAgentProtocolMessage({ role: 'user', text: '[REQ-3e11-318] hi', meta: { images: ['/tmp/a.png'] } }, ctx), null);
  assert.equal(parseAgentProtocolMessage({ role: 'user', text: '[引用消息]\n[REQ-3e11-318] hi\n[/引用消息]\n好的' }, ctx), null);

  // Never fold: placeholder REQ-XXXX / REQ-0000-00
  assert.equal(parseAgentProtocolMessage({ role: 'user', text: '[REQ-XXXX-01] 模板示例' }, ctx), null);
  assert.equal(parseAgentProtocolMessage({ role: 'user', text: '[DONE REQ-0000-00] 示例' }, ctx), null);
});

test('multi-tag precedence (DONE > PROGRESS > ACK > PING > REQ > NOTE) and REWORK vs PASS themes', () => {
  const ctx = { selfShortCode: '60b8', aliasMap: { '3e11': '@老A' } };

  const multi = parseAgentProtocolMessage({
    role: 'user',
    text: '[ACK REQ-3e11-314] [DONE REQ-3e11-314] 评审结论 PASS，已通过验证'
  }, ctx);
  assert.ok(multi);
  assert.equal(multi.kind, 'DONE');
  assert.equal(multi.themeKey, 'done_pass');
  assert.equal(multi.badgeLabel, 'PASS');

  const rework = parseAgentProtocolMessage({
    role: 'user',
    text: '[DONE REQ-3e11-314] 复核结论 REWORK，发现 2 项 P0 需要修复'
  }, ctx);
  assert.ok(rework);
  assert.equal(rework.themeKey, 'done_rework');
  assert.equal(rework.badgeLabel, 'REWORK');
  assert.equal(rework.title, '收到来自 @老A 的退回意见');

  const ping = parseAgentProtocolMessage({
    role: 'user',
    text: '[PING REQ-3e11-314] 当前进展如何？'
  }, ctx);
  assert.ok(ping);
  assert.equal(ping.themeKey, 'ping');
  assert.equal(ping.theme.light.badgeFg, '#92400E'); // calibrated WCAG AA color

  const prog = parseAgentProtocolMessage({
    role: 'user',
    text: '[PROGRESS REQ-3e11-314] 远端构建中'
  }, ctx);
  assert.ok(prog);
  assert.equal(prog.themeKey, 'progress');

  // P1-2 regressions: non-DONE cards must NEVER have verdict overwrite their fixed status badge
  const reqWithPassRework = parseAgentProtocolMessage({
    role: 'user',
    text: '[REQ-3e11-318] 请复审 PASS 与 REWORK 分支逻辑'
  }, ctx);
  assert.ok(reqWithPassRework);
  assert.equal(reqWithPassRework.themeKey, 'req');
  assert.equal(reqWithPassRework.verdict, '');
  assert.equal(reqWithPassRework.badgeLabel, '请求');

  const ackWithFail = parseAgentProtocolMessage({
    role: 'user',
    text: '[ACK REQ-3e11-318] 已收到，排查 fail-closed 问题'
  }, ctx);
  assert.ok(ackWithFail);
  assert.equal(ackWithFail.themeKey, 'ack');
  assert.equal(ackWithFail.verdict, '');
  assert.equal(ackWithFail.badgeLabel, '已回执');

  // DONE PASS must NOT be hijacked by hyphenated fail-closed or later prose
  const donePassFailClosed = parseAgentProtocolMessage({
    role: 'user',
    text: '[DONE REQ-3e11-318] 复审结论 PASS，已补 fail-closed 防护并消除 fail 隐患'
  }, ctx);
  assert.ok(donePassFailClosed);
  assert.equal(donePassFailClosed.themeKey, 'done_pass');
  assert.equal(donePassFailClosed.verdict, 'PASS');
  assert.equal(donePassFailClosed.badgeLabel, 'PASS');

  // DONE BLOCKED must map to done_rework (coral), not done_pass (emerald)
  const doneBlocked = parseAgentProtocolMessage({
    role: 'user',
    text: '[DONE REQ-3e11-318] 状态 BLOCKED，等待远端构建机恢复'
  }, ctx);
  assert.ok(doneBlocked);
  assert.equal(doneBlocked.themeKey, 'done_rework');
  assert.equal(doneBlocked.verdict, 'BLOCKED');
  assert.equal(doneBlocked.badgeLabel, 'BLOCKED');
});

test('sender alias resolution never mislabels reply to own REQ as "from self"', () => {
  // We are #3e11 (@老A), receiving [DONE REQ-3e11-311] from #1827 (@UI)
  const selfCtx = {
    selfShortCode: '3e11',
    aliasMap: { '3e11': '@老A', '1827': '@UI', '60b8': '@小喽喽' }
  };

  // Case 1: explicit reply guide footer takes highest priority
  const withGuide = parseAgentProtocolMessage({
    role: 'user',
    text: '[DONE REQ-3e11-311] 设计已完成 PASS\n[iFlyTerm 协同回信指引] 本消息由 iFlyTerm 兄弟会话 #1827 发来'
  }, selfCtx);
  assert.equal(withGuide.senderAlias, '@UI');
  assert.equal(withGuide.title, '收到来自 @UI 的答复');

  // Case 2: unique non-self entry in alias mapping footer
  const withUniqueAlias = parseAgentProtocolMessage({
    role: 'user',
    text: '[DONE REQ-3e11-311] 完成\n[iFlyTerm 别名映射: @老A => #3e11 (wt_pid=1); @UI => #1827 (wt_pid=2)]'
  }, selfCtx);
  assert.equal(withUniqueAlias.senderAlias, '@UI');

  // Case 3: multiple non-self aliases and no guide -> conservatively empty (never "from @老A")
  const ambiguous = parseAgentProtocolMessage({
    role: 'user',
    text: '[DONE REQ-3e11-311] 已完成\n[iFlyTerm 别名映射: @老A => #3e11 (wt_pid=1); @UI => #1827 (wt_pid=2); @小喽喽 => #60b8 (wt_pid=3)]'
  }, selfCtx);
  assert.equal(ambiguous.senderAlias, '');
  assert.equal(ambiguous.title, '收到 Agent 协同答复');
  assert.equal(ambiguous.title.includes('@老A'), false);
});

test('structured body parser extracts headings, lists, clickable file paths, footnotes, and XSS-escapes HTML', () => {
  const src = [
    '[REQ-3e11-318] <script>alert(1)</script> 需求说明',
    '【必读文档】',
    '1. 设计稿 D:\\src\\iflyterm\\server\\assets\\web\\agent_protocol.js',
    '2. 源码 server/assets/web/app.js:42 与 https://example.com/a/b.js',
    '### 补充要求',
    '- 支持 "引号" & <img src=x>',
    '[iFlyTerm 别名映射: @老A => #3e11 (wt_pid=1)]',
    '[iFlyTerm 协同回信指引] 本消息由 iFlyTerm 兄弟会话 #3e11 发来'
  ].join('\n');

  const parsed = parseAgentProtocolMessage({ role: 'user', text: src }, { selfShortCode: '60b8' });
  assert.ok(parsed);
  assert.ok(parsed.blocks.some(b => b.type === 'heading' && b.text === '必读文档'));
  assert.ok(parsed.blocks.some(b => b.type === 'heading' && b.text === '补充要求'));
  const ordered = parsed.blocks.find(b => b.type === 'list' && b.ordered);
  assert.ok(ordered && ordered.items.length === 2);
  assert.ok(ordered.items[0].tokens.some(t => t.type === 'path' && t.path.includes('agent_protocol.js')));
  assert.ok(ordered.items[1].tokens.some(t => t.type === 'path' && t.path === 'server/assets/web/app.js:42'));
  assert.equal(ordered.items[1].tokens.some(t => t.type === 'path' && t.path.includes('https://')), false);
  assert.equal(parsed.footnoteSummary, '技术附注：别名映射 (1) · 协同指引');

  const html = renderAgentProtocolCardHtml(parsed, { isDark: false, expanded: true });
  assert.equal(html.includes('<script>'), false);
  assert.equal(html.includes('<img '), false);
  assert.ok(html.includes('&lt;script&gt;alert(1)&lt;/script&gt;'));
  assert.ok(html.includes('peer-proto-path-pill'));
  assert.ok(html.includes('#F4F8FB'));
});

test('linear-time performance on 64KB adversarial inputs (< 50ms)', () => {
  const payloads = [
    '[REQ-3e11-01] ' + 'a'.repeat(60000),
    '['.repeat(60000),
    '[REQ-3e11-01] ' + '【'.repeat(30000) + 'x',
    '[REQ-3e11-01] ' + '/a/b/c'.repeat(10000)
  ];
  for (const text of payloads) {
    const t0 = performance.now();
    parseAgentProtocolMessage({ role: 'user', text }, { selfShortCode: '60b8' });
    const dt = performance.now() - t0;
    assert.ok(dt < 50, `64KB input took too long: ${dt.toFixed(1)}ms`);
  }
});

test('user message navigation skips folded protocol cards, calculates counts/bounds, and persists dock side', () => {
  const messages = [
    { role: 'user', text: '第一条真实提问' },
    { role: 'assistant', text: '回复 1' },
    { role: 'user', text: '[REQ-3e11-01] Agent 派单' },
    { role: 'assistant', text: 'Agent 回复' },
    { role: 'user', text: '第二条真实提问，中间顺便提到 [REQ-3e11-01]' },
    { role: 'user', text: '[DONE REQ-3e11-01] 已完成' },
    { role: 'user', text: '第三条真实提问' }
  ];

  const userIndices = collectRealUserMessageIndices(messages, { selfShortCode: '60b8' });
  assert.deepEqual(userIndices, [0, 4, 6]);

  const offsets = [{ index: 0, top: 100 }, { index: 4, top: 600 }, { index: 6, top: 1200 }];
  // P0-1 regression: continuous "previous user message" jumps landing at top - NAV_JUMP_TOP_OFFSET_PX (16)
  const atMsg2 = computeUserMessageNavState(offsets, offsets[2].top - NAV_JUMP_TOP_OFFSET_PX);
  assert.equal(atMsg2.currentOrdinal, 3);
  assert.equal(atMsg2.prevTarget.index, 4);
  assert.equal(atMsg2.canJumpNext, false);

  const atMsg1 = computeUserMessageNavState(offsets, offsets[1].top - NAV_JUMP_TOP_OFFSET_PX);
  assert.equal(atMsg1.currentOrdinal, 2);
  assert.equal(atMsg1.prevTarget.index, 0); // must step back to msg 0, never loop back to msg 1
  assert.equal(atMsg1.nextTarget.index, 6);

  const navTop = computeUserMessageNavState(offsets, offsets[0].top - NAV_JUMP_TOP_OFFSET_PX);
  assert.equal(navTop.showUserNav, true);
  assert.equal(navTop.currentOrdinal, 1);
  assert.equal(navTop.canJumpPrev, false);
  assert.equal(navTop.prevTarget, null);
  assert.equal(navTop.canJumpNext, true);
  assert.equal(navTop.nextTarget.index, 4);
  assert.equal(formatUserJumpBadge(navTop.nextTarget.ordinal, navTop.total), '我 2 / 3');

  const jumpPrev = resolveUserJumpByAnchorIndex(userIndices, 6, -1);
  assert.equal(jumpPrev.found, true);
  assert.equal(jumpPrev.targetIndex, 4);
  assert.equal(jumpPrev.ordinal, 2);
  assert.equal(jumpPrev.canJumpPrev, true);
  assert.equal(jumpPrev.canJumpNext, true);

  const memStore = new Map();
  const mockStorage = {
    getItem: k => (memStore.has(k) ? memStore.get(k) : null),
    setItem: (k, v) => memStore.set(k, v)
  };
  assert.equal(loadNavDockSide(mockStorage), 'right');
  saveNavDockSide('left', mockStorage);
  assert.equal(memStore.get(NAV_DOCK_STORAGE_KEY), 'left');
  assert.equal(loadNavDockSide(mockStorage), 'left');
  assert.equal(normalizeDockSide('invalid'), 'right');

  // Keyboard shortcut guards
  assert.equal(shouldHandleNavShortcut({ altKey: true, key: 'ArrowUp' }), true);
  assert.equal(shouldHandleNavShortcut({ altKey: true, key: 'ArrowUp', isComposing: true }), false);
  assert.equal(shouldHandleNavShortcut({ altKey: true, key: 'ArrowDown' }, { inTerminal: true }), false);

  // Vector icons & dock HTML contain exact SVGs and zero raw emojis
  assert.ok(CHAT_NAV_SVG_ICONS.ic_nav_to_bottom.includes('M6 19.5h12'));
  const dockHtml = renderFloatingNavDockHtml('left');
  assert.ok(dockHtml.includes('dock-left'));
  assert.ok(dockHtml.includes('Alt+↑'));
  assert.equal(Object.keys(AGENT_PROTOCOL_THEMES).length, 6);
});

test('Stage 2B integration: SELECTION_NOISE_SELECTOR and buildMessageNodeSpecs protocol folding', () => {
  assert.ok(SELECTION_NOISE_SELECTOR.includes('.peer-proto-header'));
  assert.ok(SELECTION_NOISE_SELECTOR.includes('.peer-proto-footer'));
  assert.ok(SELECTION_NOISE_SELECTOR.includes('.peer-proto-footnotes summary'));
  assert.ok(SELECTION_NOISE_SELECTOR.includes('button:not(.file-link):not(.peer-proto-path-pill)'));

  // P2-W1: store.ui initializes expandedProtocols as a Set
  const initStore = createInitialStore();
  assert.ok(initStore.ui.expandedProtocols instanceof Set);

  const baseStore = {
    conversations: [
      { conversation_id: '3e11242d-77f2-4f42-8af6-cd1377bcfdd3', alias: '老A' },
      { conversation_id: '60b8af96-249c-4ff6-930c-5b7bd7cda477', alias: '小喽喽' }
    ],
    tabs: [],
    ui: {
      expandedProtocols: new Set(),
      expandedTools: new Set(),
      expandedThinking: new Set()
    },
    active: {
      conversationId: '60b8af96-249c-4ff6-930c-5b7bd7cda477',
      boundPid: 14232,
      initialized: true,
      hasMore: false,
      loadingMore: false,
      team: {
        members: [{ conversation_id: '99ab0000-0000-0000-0000-000000000001', alias: '评审官' }]
      },
      optimistic: [],
      items: [
        { seq: 1, role: 'user', content: '请帮我排查样式问题' },
        {
          seq: 2,
          role: 'user',
          content: '[REQ-3e11-331] 请接入聊天阅读与导航 3 合 1。\n[iFlyTerm 别名映射: @老A => #3e11 (wt_pid=36860)]'
        },
        {
          seq: 3,
          role: 'user',
          content: '我刚才看了 [REQ-3e11-331]，顺便问下需求细节\n[iFlyTerm 别名映射: @老A => #3e11]'
        },
        {
          seq: 4,
          role: 'user',
          content: '[DONE REQ-3e11-331] 复审结论 PASS\n【验证结果】\n1. 全绿'
        },
        {
          seq: 5,
          role: 'user',
          content: '[本地路径: /workspace/demo/app.js]\n[REQ-3e11-999] 带附件不折叠'
        },
        {
          seq: 6,
          role: 'user',
          content: '[DONE REQ-60b8-01] 复审结论 PASS\n1. 已核验 server/assets/web/markdown.js:1106\n[iFlyTerm 别名映射: @小喽喽 => #60b8 (wt_pid=14232); @评审官 => #99ab (wt_pid=9999)]'
        }
      ]
    }
  };

  const specCollapsed = buildMessageNodeSpecs(baseStore, new Map());
  const htmlByKey = new Map(specCollapsed.nodes.map(n => [n.key, n.renderHtml()]));

  // seq 1, 3, 5 must stay regular .msg-row.user bubbles (never mis-folded; seq 5 verifies localPaths > 0 guard)
  assert.ok(htmlByKey.get('seq_1').includes('class="msg-row user"'));
  assert.ok(htmlByKey.get('seq_3').includes('class="msg-row user"'));
  assert.ok(htmlByKey.get('seq_5').includes('class="msg-row user"'));
  assert.ok(htmlByKey.get('seq_5').includes('user-local-path-pill'));

  // seq 2 ([REQ-3e11-331]) & seq 4 ([DONE REQ-3e11-331]) fold into .msg-row.peer-proto-row (NOT .msg-row.user)
  const reqHtml = htmlByKey.get('seq_2');
  assert.ok(reqHtml.includes('class="msg-row peer-proto-row"'));
  assert.equal(reqHtml.includes('class="msg-row user"'), false);
  assert.ok(reqHtml.includes('data-proto-key="proto_2"'));
  assert.ok(reqHtml.includes('收到来自 @老A 的请求'));
  assert.ok(reqHtml.includes('#F4F8FB'));
  assert.equal(reqHtml.includes('is-expanded'), false);
  // P1-W1 regression: raw [iFlyTerm 别名映射: ...] preserved -> footnotes rendered
  assert.ok(reqHtml.includes('peer-proto-footnotes'));
  assert.ok(reqHtml.includes('技术附注：别名映射'));

  const doneHtml = htmlByKey.get('seq_4');
  assert.ok(doneHtml.includes('class="msg-row peer-proto-row"'));
  assert.ok(doneHtml.includes('PASS'));
  assert.ok(doneHtml.includes('#F3FAF7'));

  // P1-W1 regression: reply to own REQ (reqShort === selfShort === '60b8') resolves peer alias '@评审官' from footer & renders footnotes
  const ownReqReplyHtml = htmlByKey.get('seq_6');
  assert.ok(ownReqReplyHtml.includes('class="msg-row peer-proto-row"'));
  assert.ok(ownReqReplyHtml.includes('收到来自 @评审官 的答复'));
  assert.equal(ownReqReplyHtml.includes('收到来自 @小喽喽'), false);
  assert.ok(ownReqReplyHtml.includes('peer-proto-footnotes'));
  assert.ok(ownReqReplyHtml.includes('技术附注：别名映射 (2)'));

  // Persisting user expansion across incremental WS re-renders
  baseStore.ui.expandedProtocols.add('proto_2');
  const specExpanded = buildMessageNodeSpecs(baseStore, new Map());
  const reqNode2 = specExpanded.nodes.find(n => n.key === 'seq_2');
  const reqHtmlExpanded = reqNode2.renderHtml();
  assert.ok(reqHtmlExpanded.includes('is-expanded'));
  assert.ok(reqHtmlExpanded.includes('aria-expanded="true"'));
});

test('P1-W3 regression: extractSelectionMarkdown preserves .peer-proto-path-pill full path while stripping noise chrome', () => {
  const makeText = val => ({ nodeType: 3, nodeValue: val, textContent: val, childNodes: [] });
  const makeEl = (tag, attrs = {}, children = []) => {
    const el = {
      nodeType: 1,
      tagName: tag.toUpperCase(),
      attrs: { ...attrs },
      childNodes: [],
      parentNode: null,
      parentElement: null,
      getAttribute(k) { return Object.prototype.hasOwnProperty.call(this.attrs, k) ? this.attrs[k] : null; },
      hasAttribute(k) { return Object.prototype.hasOwnProperty.call(this.attrs, k); },
      setAttribute(k, v) { this.attrs[k] = String(v); },
      appendChild(c) {
        c.parentNode = this;
        c.parentElement = this;
        this.childNodes.push(c);
        return c;
      },
      remove() {
        if (this.parentNode && Array.isArray(this.parentNode.childNodes)) {
          const i = this.parentNode.childNodes.indexOf(this);
          if (i >= 0) this.parentNode.childNodes.splice(i, 1);
        }
        this.parentNode = null;
        this.parentElement = null;
      },
      closest() { return null; },
      contains(n) {
        if (n === this) return true;
        return this.childNodes.some(c => c === n || (c.contains && c.contains(n)));
      },
      get textContent() {
        return this.childNodes.map(c => c.textContent || c.nodeValue || '').join('');
      },
      querySelectorAll(sel) {
        const res = [];
        const walk = node => {
          for (const c of (node.childNodes || [])) {
            if (c.nodeType !== 1) continue;
            const cls = ' ' + (c.attrs.class || '') + ' ';
            if (sel === '.md-code-card') {
              if (cls.includes(' md-code-card ')) res.push(c);
            } else if (sel === SELECTION_NOISE_SELECTOR) {
              const isNoiseHeader = cls.includes(' peer-proto-header ') || cls.includes(' peer-proto-footer ');
              const isNoiseBtn = c.tagName === 'BUTTON' && !cls.includes(' file-link ') && !cls.includes(' peer-proto-path-pill ');
              if (isNoiseHeader || isNoiseBtn) res.push(c);
            }
            walk(c);
          }
        };
        walk(this);
        return res;
      }
    };
    for (const ch of children) el.appendChild(ch);
    return el;
  };

  const frag = makeEl('div', {}, [
    makeEl('button', { class: 'peer-proto-header' }, [makeText('收到来自 @老A 的请求')]),
    makeEl('p', { class: 'peer-proto-para' }, [
      makeText('请检查 '),
      makeEl('button', {
        class: 'peer-proto-path-pill',
        'data-copy-path': 'server/assets/web/markdown.js:1106'
      }, [makeText('server/…/markdown.js:1106')]),
      makeText(' 的选区逻辑')
    ]),
    makeEl('div', { class: 'peer-proto-footer' }, [
      makeEl('button', { class: 'peer-proto-copy-raw' }, [makeText('复制原文')])
    ])
  ]);

  const doc = { createElement: tag => makeEl(tag) };
  frag.ownerDocument = doc;
  const range = {
    commonAncestorContainer: frag,
    startContainer: frag,
    endContainer: frag,
    cloneContents: () => frag,
    toString: () => '请检查 server/…/markdown.js:1106 的选区逻辑'
  };
  const rootEl = { nodeType: 1, ownerDocument: doc, contains: () => true };

  const md = extractSelectionMarkdown(range, rootEl);
  assert.equal(md.includes('收到来自'), false);
  assert.equal(md.includes('复制原文'), false);
  assert.ok(md.includes('`server/assets/web/markdown.js:1106`'));
  assert.ok(md.includes('请检查'));
  assert.ok(md.includes('的选区逻辑'));
});
