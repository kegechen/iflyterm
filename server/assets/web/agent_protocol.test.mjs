import test from 'node:test';
import assert from 'node:assert/strict';

import {
  AGENT_PROTOCOL_THEMES,
  CHAT_NAV_SVG_ICONS,
  NAV_DOCK_STORAGE_KEY,
  NAV_JUMP_TOP_OFFSET_PX,
  parseAgentProtocolMessage,
  renderAgentProtocolCardHtml,
  bindAgentProtocolCard,
  stripRoundtableProtocolNoise,
  isRoundtableProtocolItem,
  collectRealUserMessageIndices,
  isNextUserJumpBlockedByBottom,
  evaluateChatScrollVisibility,
  shouldShowFloatingUserNavPill,
  pickOlderUserOffsetTarget,
  computeUserMessageNavState,
  resolveUserJumpByAnchorIndex,
  formatUserJumpBadge,
  normalizeDockSide,
  loadNavDockSide,
  saveNavDockSide,
  shouldHandleNavShortcut,
  renderFloatingNavDockHtml
} from './agent_protocol.js';
import { readFileSync } from 'node:fs';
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
  assert.equal(multi.badgeLabel, '通过');

  const rework = parseAgentProtocolMessage({
    role: 'user',
    text: '[DONE REQ-3e11-314] 复核结论 REWORK，发现 2 项 P0 需要修复'
  }, ctx);
  assert.ok(rework);
  assert.equal(rework.themeKey, 'done_rework');
  assert.equal(rework.badgeLabel, '需修改');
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
  assert.equal(donePassFailClosed.badgeLabel, '通过');

  // DONE BLOCKED must map to done_rework (coral), not done_pass (emerald)
  const doneBlocked = parseAgentProtocolMessage({
    role: 'user',
    text: '[DONE REQ-3e11-318] 状态 BLOCKED，等待远端构建机恢复'
  }, ctx);
  assert.ok(doneBlocked);
  assert.equal(doneBlocked.themeKey, 'done_rework');
  assert.equal(doneBlocked.verdict, 'BLOCKED');
  assert.equal(doneBlocked.badgeLabel, '已阻塞');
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
  assert.ok(CHAT_NAV_SVG_ICONS.ic_roundtable.includes('<svg'));
  const dockHtml = renderFloatingNavDockHtml('left');
  assert.ok(dockHtml.includes('dock-left'));
  assert.ok(dockHtml.includes('Alt+↑'));
  assert.equal(Object.keys(AGENT_PROTOCOL_THEMES).length, 7);
  assert.equal(AGENT_PROTOCOL_THEMES.roundtable.light.badgeFg, '#4338CA');
  assert.equal(AGENT_PROTOCOL_THEMES.roundtable.dark.badgeFg, '#C4B5FD');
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

test('Roundtable 3.0 Path 1: explicit roundtable_meta matches both user and assistant (object & string signatures)', () => {
  const userMeta = {
    roundtable_id: 'rt_8398f71f',
    topic: '手机端聊天字体档位方案',
    round: 2,
    max_rounds: 3,
    phase_label: '互评表态',
    seat_id: 's1',
    kind: 'prompt',
    summary: '请对第 1 轮观点逐一表态并给出最终想法',
    collapsed_by_default: true
  };

  // Object signature (existing callers)
  const parsedUserObj = parseAgentProtocolMessage({
    role: 'user',
    content: '[RT-8398F71F-R2-S1] 请逐一表态并给出最终想法\n回复首行请携带 [DONE RT-8398F71F-R2-S1] 以便圆桌自动归集。',
    roundtable_meta: userMeta
  });
  assert.ok(parsedUserObj);
  assert.equal(parsedUserObj.kind, 'ROUNDTABLE');
  assert.equal(parsedUserObj.theme, 'roundtable');
  assert.equal(parsedUserObj.themeKey, 'roundtable');
  assert.equal(parsedUserObj.roundtableId, 'rt_8398f71f');
  assert.equal(parsedUserObj.round, 2);
  assert.equal(parsedUserObj.maxRounds, 3);
  assert.equal(parsedUserObj.phaseLabel, '互评表态');
  assert.equal(parsedUserObj.direction, 'prompt');
  assert.equal(parsedUserObj.directionLabel, '收到派发');
  assert.equal(parsedUserObj.title, '圆桌会议 · 第 2 轮 · 手机端聊天字体档位方案');
  assert.equal(parsedUserObj.summary, '请对第 1 轮观点逐一表态并给出最终想法');
  assert.equal(parsedUserObj.bodyText.includes('RT-8398F71F'), false);
  assert.equal(parsedUserObj.bodyText.includes('自动归集'), false);

  // String + opts signature for assistant reply (already server-stripped clean text)
  const parsedAssistantStr = parseAgentProtocolMessage(
    '我支持 @架构师 的三档方案，建议默认中号。',
    {
      role: 'assistant',
      roundtableMeta: {
        roundtable_id: 'rt_8398f71f',
        topic: '手机端聊天字体档位方案',
        round: 2,
        max_rounds: 3,
        phase_label: '互评表态',
        seat_id: 's2',
        kind: 'reply'
      }
    }
  );
  assert.ok(parsedAssistantStr);
  assert.equal(parsedAssistantStr.kind, 'ROUNDTABLE');
  assert.equal(parsedAssistantStr.theme, 'roundtable');
  assert.equal(parsedAssistantStr.direction, 'reply');
  assert.equal(parsedAssistantStr.directionLabel, '我的发言');
  assert.equal(parsedAssistantStr.title, '圆桌会议 · 第 2 轮 · 手机端聊天字体档位方案');
  assert.ok(parsedAssistantStr.summary.includes('我支持 @架构师'));

  // Without round -> fallback title `圆桌会议 · <议题>`
  const noRound = parseAgentProtocolMessage('先讨论整体目标', {
    role: 'assistant',
    roundtableMeta: {
      roundtable_id: 'rt_noround1',
      topic: '日志分级规范',
      kind: 'reply'
    }
  });
  assert.ok(noRound);
  assert.equal(noRound.round, 0);
  assert.equal(noRound.title, '圆桌会议 · 日志分级规范');
});

test('Roundtable 3.0 Path 2: legacy first-line anchored fallback & zero false positives on human mid-body mentions', () => {
  // [REQ RT-...]
  const reqRt = parseAgentProtocolMessage(
    '[REQ RT-8398F71F-R1-S2] 【iFlyTerm 多模型圆桌 · 第 1/3 轮 · 独立观点】\n【议题】多端同步策略\n【只读约束】严禁改代码\n请给出你的独立方案。\n回复首行请携带 [DONE RT-8398F71F-R1-S2] 以便圆桌自动归集。\n[iFlyTerm 别名映射: @架构师 => #7693 (wt_pid=100)]',
    { role: 'user' }
  );
  assert.ok(reqRt);
  assert.equal(reqRt.kind, 'ROUNDTABLE');
  assert.equal(reqRt.theme, 'roundtable');
  assert.equal(reqRt.roundtableId, 'rt_8398f71f');
  assert.equal(reqRt.round, 1);
  assert.equal(reqRt.maxRounds, 3);
  assert.equal(reqRt.topic, '多端同步策略');
  assert.equal(reqRt.title, '圆桌会议 · 第 1 轮 · 多端同步策略');
  assert.equal(reqRt.direction, 'prompt');
  assert.ok(reqRt.summary.includes('请给出你的独立方案'));
  assert.equal(reqRt.bodyText.includes('RT-8398F71F'), false);
  assert.equal(reqRt.bodyText.includes('别名映射'), false);

  // [DONE RT-...] on assistant reply
  const doneRt = parseAgentProtocolMessage({
    role: 'assistant',
    content: '[DONE RT-8398F71F-R3-S1] 赞成议案 1，支持采用增量同步。'
  });
  assert.ok(doneRt);
  assert.equal(doneRt.kind, 'ROUNDTABLE');
  assert.equal(doneRt.theme, 'roundtable');
  assert.equal(doneRt.roundtableId, 'rt_8398f71f');
  assert.equal(doneRt.round, 3);
  assert.equal(doneRt.direction, 'reply');
  assert.equal(doneRt.title, '圆桌会议 · 第 3 轮');
  assert.equal(doneRt.bodyText, '赞成议案 1，支持采用增量同步。');

  // [RT-...]
  const bareBracketRt = parseAgentProtocolMessage({
    role: 'user',
    text: '[RT-ABCD1234-R2-S3]\n【议题】灰度策略\n请针对上轮观点表态。'
  });
  assert.ok(bareBracketRt);
  assert.equal(bareBracketRt.roundtableId, 'rt_abcd1234');
  assert.equal(bareBracketRt.round, 2);
  assert.equal(bareBracketRt.title, '圆桌会议 · 第 2 轮 · 灰度策略');

  // RTFF first-line
  const rtff = parseAgentProtocolMessage('RTFF-9A8B7C 补充一条高优建议\n【议题】热更新方案', { role: 'assistant' });
  assert.ok(rtff);
  assert.equal(rtff.theme, 'roundtable');
  assert.equal(rtff.roundtableId, 'rtff-9a8b7c');
  assert.equal(rtff.title, '圆桌会议 · 热更新方案');
  assert.equal(rtff.bodyText.includes('RTFF'), false);

  // <!-- RT:... --> first-line
  const htmlCommentRt = parseAgentProtocolMessage(
    '<!-- RT:rt_cmt001:R2:S1 -->\n【议题】缓存一致性\n我倾向采用写穿策略。',
    { role: 'assistant' }
  );
  assert.ok(htmlCommentRt);
  assert.equal(htmlCommentRt.theme, 'roundtable');
  assert.equal(htmlCommentRt.roundtableId, 'rt_cmt001');
  assert.equal(htmlCommentRt.round, 2);
  assert.equal(htmlCommentRt.title, '圆桌会议 · 第 2 轮 · 缓存一致性');
  assert.equal(htmlCommentRt.bodyText.includes('<!-- RT:'), false);

  // Zero false positives: ordinary human chat mentioning RT- / RTFF / <!-- RT:... --> mid-body or on line 2
  assert.equal(parseAgentProtocolMessage({ role: 'user', text: '刚才看日志里有 RT-8398F71F-R1-S2 和 RTFF-9A8B7C，帮我解释下' }), null);
  assert.equal(parseAgentProtocolMessage({ role: 'assistant', text: '你提到的 [DONE RT-8398F71F-R1-S2] 是旧版标记。' }), null);
  assert.equal(parseAgentProtocolMessage({ role: 'user', text: '第一行普通聊天\n[REQ RT-8398F71F-R1-S2] 这是第二行' }), null);
  assert.equal(parseAgentProtocolMessage({ role: 'user', text: '请问 <!-- RT:rt_123 --> 注释有什么用？' }), null);
  assert.equal(parseAgentProtocolMessage({ role: 'user', text: 'RTFF = true 这段配置对不对？' }), null);
  assert.equal(parseAgentProtocolMessage({ role: 'user', text: '[RT-8398F71F-R1-S2] 附图', meta: { images: ['/tmp/1.png'] } }), null);
  assert.equal(parseAgentProtocolMessage({ role: 'user', text: '[引用消息]\n[RT-8398F71F-R1-S2] 议题\n[/引用消息]\n收到' }), null);
});

test('stripRoundtableProtocolNoise strips all machine tags while strictly preserving fenced code blocks', () => {
  const input = [
    '[REQ RT-8398F71F-R2-S3] 【iFlyTerm 多模型圆桌 · 第 2/3 轮 · 互评表态】',
    '<!-- RT:rt_8398f71f:R2:S3 -->',
    '[DONE RT-8398F71F-R2-S3] 核心观点：移除正文里的 RT-8398F71F-R2-S3 与 RTFF9A8B7C 以及 RTFF 标记。',
    '',
    '```js',
    '// Code block must stay 100% untouched!',
    'const sample1 = "[REQ RT-8398F71F-R2-S3]";',
    'const sample2 = "[DONE RT-8398F71F-R2-S3]";',
    'const sample3 = "RTFF-9A8B7C";',
    'const sample4 = "<!-- RT:rt_8398f71f:R2:S3 -->";',
    '```',
    '',
    '~~~txt',
    'RT-11223344-R1-S1 同样受波浪线代码块保护',
    '~~~',
    '',
    '回复首行请携带 [DONE RT-8398F71F-R2-S3] 以便圆桌自动归集。',
    '[iFlyTerm 别名映射: @架构师 => #7693 (wt_pid=100)]',
    '[iFlyTerm 协同回信指引] 本消息由兄弟会话 #7693 发来'
  ].join('\n');

  const cleaned = stripRoundtableProtocolNoise(input);

  // Split out fenced code blocks to verify outside has ZERO machine tokens
  const outsideCode = cleaned
    .replace(/```[\s\S]*?```/g, '')
    .replace(/~~~[\s\S]*?~~~/g, '');

  assert.equal(/RT-8398F71F/i.test(outsideCode), false);
  assert.equal(/RTFF/i.test(outsideCode), false);
  assert.equal(/<!--\s*RT:/i.test(outsideCode), false);
  assert.equal(outsideCode.includes('以便圆桌自动归集'), false);
  assert.equal(outsideCode.includes('别名映射'), false);
  assert.equal(outsideCode.includes('协同回信指引'), false);
  assert.equal(outsideCode.includes('iFlyTerm 多模型圆桌'), false);
  assert.ok(outsideCode.includes('核心观点：移除正文里的'));

  // Inside fenced code blocks: 100% verbatim preserved!
  assert.ok(cleaned.includes('const sample1 = "[REQ RT-8398F71F-R2-S3]";'));
  assert.ok(cleaned.includes('const sample2 = "[DONE RT-8398F71F-R2-S3]";'));
  assert.ok(cleaned.includes('const sample3 = "RTFF-9A8B7C";'));
  assert.ok(cleaned.includes('const sample4 = "<!-- RT:rt_8398f71f:R2:S3 -->";'));
  assert.ok(cleaned.includes('RT-11223344-R1-S1 同样受波浪线代码块保护'));
});

test('Roundtable 3.0 card renderer: Morandi indigo-violet, zero raw emoji, XSS-safe, data-open-roundtable-id & toggle binding', () => {
  const parsed = parseAgentProtocolMessage(
    '[DONE RT-8398F71F-R2-S1] 支持 <script>alert(1)</script> 方案\n```html\n<img src=x onerror=alert(2)>\n```',
    {
      role: 'assistant',
      roundtableMeta: {
        roundtable_id: 'rt_xss" onclick="evil()',
        topic: 'XSS <img src=x> 防护议题',
        round: 2,
        max_rounds: 3,
        phase_label: '互评表态',
        kind: 'reply',
        summary: '摘要 <b>加粗注入</b>'
      }
    }
  );
  assert.ok(parsed);
  assert.equal(parsed.theme, 'roundtable');

  // Collapsed state (default ~70px compact card)
  const htmlCollapsed = renderAgentProtocolCardHtml(parsed, { isDark: false, expanded: false });
  assert.ok(htmlCollapsed.includes('peer-proto-card theme-roundtable'));
  assert.ok(htmlCollapsed.includes('#F5F4FC'));
  assert.ok(htmlCollapsed.includes('#6366F1'));
  assert.ok(htmlCollapsed.includes('#4338CA'));
  assert.ok(htmlCollapsed.includes(CHAT_NAV_SVG_ICONS.ic_roundtable));
  assert.ok(htmlCollapsed.includes('圆桌会议'));
  assert.ok(htmlCollapsed.includes('第 2/3 轮 · 互评表态'));
  assert.ok(htmlCollapsed.includes('data-proto-toggle="1"'));
  assert.ok(htmlCollapsed.includes('data-proto-peek="1"'));
  assert.ok(htmlCollapsed.includes('▾\uFE0E'));
  assert.ok(htmlCollapsed.includes('进入圆桌 →'));
  assert.ok(htmlCollapsed.includes('data-open-roundtable-id="rt_xss&quot; onclick=&quot;evil()"'));

  // Zero raw XSS or machine tokens in rendered HTML
  assert.equal(htmlCollapsed.includes('<script>'), false);
  assert.equal(htmlCollapsed.includes('<img src=x'), false);
  assert.equal(htmlCollapsed.includes('<b>加粗注入</b>'), false);
  assert.ok(htmlCollapsed.includes('&lt;script&gt;alert(1)&lt;/script&gt;'));
  assert.ok(htmlCollapsed.includes('&lt;img src=x onerror=alert(2)&gt;'));
  assert.equal(htmlCollapsed.includes('RT-8398F71F'), false);

  // Dark mode + expanded state
  const htmlDarkExpanded = renderAgentProtocolCardHtml(parsed, { isDark: true, expanded: true });
  assert.ok(htmlDarkExpanded.includes('is-expanded'));
  assert.ok(htmlDarkExpanded.includes('#1A1B2E'));
  assert.ok(htmlDarkExpanded.includes('#818CF8'));
  assert.ok(htmlDarkExpanded.includes('#C4B5FD'));
  assert.ok(htmlDarkExpanded.includes('▴\uFE0E'));
  assert.ok(htmlDarkExpanded.includes('peer-proto-rt-peek" data-proto-toggle="1" data-proto-peek="1" role="button" tabindex="0" hidden'));

  // Zero bare color emoji check (no surrogate-pair emoji codepoints)
  assert.equal(/[\u{1F300}-\u{1FAFF}]/u.test(htmlCollapsed), false);
  assert.equal(/[\u{1F300}-\u{1FAFF}]/u.test(htmlDarkExpanded), false);

  // Verify bindAgentProtocolCard interactions: peek expand, footer blank collapse, open-roundtable non-bubbling
  const makeMockNode = (selectorTag, attrs = {}) => {
    const listeners = new Map();
    return {
      selectorTag,
      attrs: { ...attrs },
      hidden: false,
      textContent: '',
      classList: {
        set: new Set(String(attrs.class || '').split(/\s+/).filter(Boolean)),
        contains(c) { return this.set.has(c); },
        toggle(c, force) {
          if (force) this.set.add(c);
          else this.set.delete(c);
        }
      },
      getAttribute(k) { return this.attrs[k] != null ? this.attrs[k] : null; },
      setAttribute(k, v) { this.attrs[k] = String(v); },
      addEventListener(type, fn) { listeners.set(type, fn); },
      removeEventListener(type) { listeners.delete(type); },
      trigger(type, ev = {}) { const fn = listeners.get(type); if (fn) fn(ev); }
    };
  };

  const cardEl = makeMockNode('div', { class: 'peer-proto-card theme-roundtable' });
  const headerBtn = makeMockNode('button', { class: 'peer-proto-header' });
  const peekEl = makeMockNode('div', { class: 'peer-proto-rt-peek' });
  const bodyEl = makeMockNode('div', { class: 'peer-proto-body' });
  const chevronEl = makeMockNode('span', { class: 'peer-proto-chevron' });
  const footerEl = makeMockNode('div', { class: 'peer-proto-footer' });
  const collapseBtn = makeMockNode('button', { class: 'peer-proto-collapse-btn' });
  const openRtBtn = makeMockNode('button', { class: 'peer-proto-open-rt-btn', 'data-open-roundtable-id': 'rt_8398f71f' });
  bodyEl.hidden = true;

  cardEl.querySelector = sel => {
    if (sel === '.peer-proto-header') return headerBtn;
    if (sel === '.peer-proto-rt-peek[data-proto-peek]') return peekEl;
    if (sel === '.peer-proto-body') return bodyEl;
    if (sel === '.peer-proto-chevron') return chevronEl;
    if (sel === '.peer-proto-footer') return footerEl;
    if (sel === '.peer-proto-collapse-btn') return collapseBtn;
    if (sel === '.peer-proto-open-rt-btn[data-open-roundtable-id]') return openRtBtn;
    return null;
  };
  cardEl.querySelectorAll = () => [];

  const toggleHistory = [];
  const openedIds = [];
  const unbind = bindAgentProtocolCard(cardEl, '', {
    onToggle: next => toggleHistory.push(next),
    onOpenRoundtable: id => openedIds.push(id)
  });

  // 1. Click peek -> expands
  peekEl.trigger('click');
  assert.equal(cardEl.classList.contains('is-expanded'), true);
  assert.equal(peekEl.hidden, true);
  assert.equal(bodyEl.hidden, false);
  assert.equal(chevronEl.textContent, '▴\uFE0E');

  // 2. Click "进入圆桌 →" -> calls onOpenRoundtable, stops propagation, does NOT collapse!
  let stopped = false;
  openRtBtn.trigger('click', { stopPropagation() { stopped = true; } });
  assert.equal(stopped, true);
  assert.deepEqual(openedIds, ['rt_8398f71f']);
  assert.equal(cardEl.classList.contains('is-expanded'), true);
  assert.deepEqual(toggleHistory, [true]);

  // 3. Click footer blank area -> collapses
  footerEl.trigger('click', { target: { closest: () => null } });
  assert.equal(cardEl.classList.contains('is-expanded'), false);
  assert.equal(peekEl.hidden, false);
  assert.equal(bodyEl.hidden, true);
  assert.equal(chevronEl.textContent, '▾\uFE0E');
  assert.deepEqual(toggleHistory, [true, false]);

  unbind();
});

test('Roundtable 3.0 navigation exclusion: isRoundtableProtocolItem, collectRealUserMessageIndices & computeUserMessageNavState', () => {
  const items = [
    { role: 'user', content: '第一条真实提问' },
    { role: 'assistant', content: '普通回复' },
    {
      role: 'user',
      content: '服务端已清洗的圆桌派发正文',
      roundtable_meta: { roundtable_id: 'rt_1', topic: '架构评审', round: 1, kind: 'prompt', collapsed_by_default: true }
    },
    {
      role: 'assistant',
      content: '圆桌回复',
      roundtable_meta: { roundtable_id: 'rt_1', topic: '架构评审', round: 1, kind: 'reply', collapsed_by_default: true }
    },
    { role: 'user', content: '[REQ RT-8398F71F-R2-S1] 旧服务端未带 meta 的圆桌派发' },
    { role: 'user', content: 'RTFF-001 旧服务端 RTFF 派发' },
    { role: 'user', content: '<!-- RT:rt_999:R1:S1 --> 旧服务端注释派发' },
    { role: 'user', content: '第二条真实提问，顺便聊聊 RT-8398F71F-R2-S1 和 RTFF 的格式' },
    { role: 'user', content: '第三条真实提问' }
  ];

  // isRoundtableProtocolItem accuracy
  assert.equal(isRoundtableProtocolItem(items[0]), false);
  assert.equal(isRoundtableProtocolItem(items[2]), true);
  assert.equal(isRoundtableProtocolItem(items[3]), true);
  assert.equal(isRoundtableProtocolItem(items[4]), true);
  assert.equal(isRoundtableProtocolItem(items[5]), true);
  assert.equal(isRoundtableProtocolItem(items[6]), true);
  assert.equal(isRoundtableProtocolItem(items[7]), false);

  // collectRealUserMessageIndices strictly excludes all roundtable user prompts, keeps real human prompts
  const realIndices = collectRealUserMessageIndices(items);
  assert.deepEqual(realIndices, [0, 7, 8]);

  // computeUserMessageNavState with raw items array
  const navFromRaw = computeUserMessageNavState(items);
  assert.equal(navFromRaw.total, 3);
  assert.equal(navFromRaw.showUserNav, true);
  assert.equal(navFromRaw.currentOrdinal, 1);
  assert.equal(navFromRaw.nextTarget.index, 7);

  // computeUserMessageNavState with pixel offsets carrying embedded items / roundtable_meta
  const offsetsWithRt = [
    { index: 0, top: 100, item: items[0] },
    { index: 2, top: 300, item: items[2] },
    { index: 4, top: 450, role: 'user', content: items[4].content },
    { index: 5, top: 520, roundtable_meta: { roundtable_id: 'rt_x' } },
    { index: 7, top: 800, item: items[7] },
    { index: 8, top: 1200, item: items[8] }
  ];
  const navFromOffsets = computeUserMessageNavState(offsetsWithRt, 100 - NAV_JUMP_TOP_OFFSET_PX);
  assert.equal(navFromOffsets.total, 3);
  assert.equal(navFromOffsets.currentOrdinal, 1);
  assert.equal(navFromOffsets.nextTarget.index, 7);
  assert.equal(navFromOffsets.prevTarget, null);
});

test('Roundtable 3.0 linear-time performance on 64KB adversarial inputs (< 50ms)', () => {
  const payloads = [
    '[REQ RT-8398F71F-R1-S1] ' + 'RT-8398F71F-R1-S1 '.repeat(3200),
    '<!-- RT:' + 'x'.repeat(60000),
    'RTFF-1 ' + '<!-- RT:abc --> '.repeat(3500)
  ];
  for (const text of payloads) {
    const t0 = performance.now();
    parseAgentProtocolMessage(text, { role: 'user' });
    stripRoundtableProtocolNoise(text);
    const dt = performance.now() - t0;
    assert.ok(dt < 50, `64KB roundtable input took too long: ${dt.toFixed(1)}ms`);
  }
});

test('REQ-3e11-635: Assistant outbound procedural receipts (ACK/PROGRESS/PROG/PING/NOTE) match Path A & Path B with shell-stripping and alias resolution', () => {
  const ctx = {
    selfShortCode: '60b8',
    aliasMap: { '3e11': '@老A', '1827': '@架构师', '60b8': '@我自己' }
  };

  // Case 1: Real screenshot sentence with inline backticks & bold shell
  const c1 = parseAgentProtocolMessage({
    role: 'assistant',
    text: '已向 `@老A` (`#3e11`) 发出 `[ACK REQ-3e11-633]`，并已派发子代理完成修复：\n1. 修复 `app.js`\n2. 补齐单测'
  }, ctx);
  assert.ok(c1);
  assert.equal(c1.isOutboundReceipt, true);
  assert.equal(c1.direction, 'outbound');
  assert.equal(c1.kind, 'ACK');
  assert.equal(c1.themeKey, 'ack');
  assert.equal(c1.reqId, 'REQ-3e11-633');
  assert.equal(c1.peerAlias, '@老A');
  assert.equal(c1.title, '已向 @老A 回复确认');
  assert.equal(c1.badgeLabel, '已回执');
  assert.ok(c1.rawText.includes('`@老A`'), 'must preserve raw Markdown intact for expansion');

  // Bold shell (**@老A** & **[ACK REQ-3e11-633]**) also matches
  const c1Bold = parseAgentProtocolMessage({
    role: 'assistant',
    text: '已向 **@老A** 发出 **[ACK REQ-3e11-633]**，正在处理'
  }, ctx);
  assert.ok(c1Bold);
  assert.equal(c1Bold.kind, 'ACK');
  assert.equal(c1Bold.peerAlias, '@老A');
  assert.equal(c1Bold.title, '已向 @老A 回复确认');

  // Case 2: Natural language without backticks (PROGRESS)
  const c2 = parseAgentProtocolMessage({
    role: 'assistant',
    text: '已给 @小二 同步 [PROGRESS REQ-3e11-635] 当前进度 50%'
  }, ctx);
  assert.ok(c2);
  assert.equal(c2.kind, 'PROGRESS');
  assert.equal(c2.themeKey, 'progress');
  assert.equal(c2.peerAlias, '@小二');
  assert.equal(c2.title, '已向 @小二 同步进展');
  assert.equal(c2.badgeLabel, '进展');

  // Case 3: PROG abbreviation normalized to PROGRESS
  const c3 = parseAgentProtocolMessage({
    role: 'assistant',
    text: '已回复 @老A [PROG REQ-3e11-635] 正在测试'
  }, ctx);
  assert.ok(c3);
  assert.equal(c3.kind, 'PROGRESS');
  assert.equal(c3.themeKey, 'progress');
  assert.equal(c3.title, '已向 @老A 同步进展');
  assert.equal(c3.badgeLabel, '进展');

  // Case 4: Strict head tag (Path A) resolves peer alias via REQ short code in aliasMap
  const c4 = parseAgentProtocolMessage({
    role: 'assistant',
    text: '[ACK REQ-3e11-633] 收到，立即排查'
  }, ctx);
  assert.ok(c4);
  assert.equal(c4.kind, 'ACK');
  assert.equal(c4.reqId, 'REQ-3e11-633');
  assert.equal(c4.peerAlias, '@老A');
  assert.equal(c4.title, '已向 @老A 回复确认');

  // Fallback generic title when REQ short code matches selfShortCode or is unknown
  const c4Self = parseAgentProtocolMessage({
    role: 'assistant',
    text: '[ACK REQ-60b8-09] 收到'
  }, ctx);
  assert.ok(c4Self);
  assert.equal(c4Self.peerAlias, '');
  assert.equal(c4Self.title, '已发出协同回执');

  // Short code in parentheses `(#3e11)` resolves via aliasMap when no `@alias`
  const c4Paren = parseAgentProtocolMessage({
    role: 'assistant',
    text: '已向 (#3e11) 发出 [ACK REQ-9999-01] 确认收到'
  }, ctx);
  assert.ok(c4Paren);
  assert.equal(c4Paren.peerAlias, '@老A');
  assert.equal(c4Paren.title, '已向 @老A 回复确认');

  // Case 5: PING & NOTE
  const c5Ping = parseAgentProtocolMessage({
    role: 'assistant',
    text: '已向 @架构师 发送 [PING REQ-1827-01] 确认是否收到？'
  }, ctx);
  assert.ok(c5Ping);
  assert.equal(c5Ping.kind, 'PING');
  assert.equal(c5Ping.themeKey, 'ping');
  assert.equal(c5Ping.title, '已向 @架构师 发送催办');
  assert.equal(c5Ping.badgeLabel, '催办');

  const c5Note = parseAgentProtocolMessage({
    role: 'assistant',
    text: '已向 @架构师 发送 [NOTE REQ-1827-02] 补充约束说明'
  }, ctx);
  assert.ok(c5Note);
  assert.equal(c5Note.kind, 'NOTE');
  assert.equal(c5Note.themeKey, 'progress');
  assert.equal(c5Note.title, '已向 @架构师 发送协同说明');
  assert.equal(c5Note.badgeLabel, '说明');

  // Intent B (`已收到...并已向...发出`)
  const cIntentB = parseAgentProtocolMessage({
    role: 'assistant',
    text: '已收到需求并已向 @老A 发出 [ACK REQ-3e11-640]，马上开始'
  }, ctx);
  assert.ok(cIntentB);
  assert.equal(cIntentB.kind, 'ACK');
  assert.equal(cIntentB.peerAlias, '@老A');

  // Linear-time 64KB performance check on assistant outbound path
  const t0 = performance.now();
  parseAgentProtocolMessage({ role: 'assistant', text: '已向 @老A 发出 [ACK REQ-3e11-633] ' + 'x'.repeat(64000) }, ctx);
  assert.ok(performance.now() - t0 < 50);
});

test('REQ-3e11-635: Hard redlines NEVER fold DONE, REQ, bare REQ-xxx, line-2/after-120-char, code/quote blocks, placeholders, attachments, or streaming', () => {
  const ctx = { selfShortCode: '60b8', aliasMap: { '3e11': '@老A' } };

  // Case 6: DONE final reply & REQ dispatch must NEVER fold
  assert.equal(parseAgentProtocolMessage({
    role: 'assistant',
    text: '已向 `@老A` 回传 `[DONE REQ-3e11-633]`，全部修复结论如下：'
  }, ctx), null);
  assert.equal(parseAgentProtocolMessage({
    role: 'assistant',
    text: '[DONE REQ-3e11-633] 全部修复已完成并通过验证'
  }, ctx), null);
  assert.equal(parseAgentProtocolMessage({
    role: 'assistant',
    text: '[REQ-3e11-633] 请帮我排查此问题'
  }, ctx), null);
  assert.equal(parseAgentProtocolMessage({
    role: 'assistant',
    text: '已向 @老A 发出 [REQ-3e11-633] 请评审'
  }, ctx), null);
  // Co-occurring DONE + ACK in head sentence must still NOT fold
  assert.equal(parseAgentProtocolMessage({
    role: 'assistant',
    text: '已向 @老A 回复 [ACK REQ-3e11-633] 并同时回传 [DONE REQ-3e11-633] 最终结论'
  }, ctx), null);

  // Case 7: Bare REQ-xxx without action verb
  assert.equal(parseAgentProtocolMessage({
    role: 'assistant',
    text: '关于 REQ-3e11-633 的问题排查报告如下：'
  }, ctx), null);

  // Case 8: Line 2 or beyond 120 chars
  assert.equal(parseAgentProtocolMessage({
    role: 'assistant',
    text: '本次排查已完成，以下是详细说明：\n第 2 步我们此前发出过 [ACK REQ-3e11-633]'
  }, ctx), null);
  assert.equal(parseAgentProtocolMessage({
    role: 'assistant',
    text: '已向 @老A 汇报如下非常长的前置上下文描述说明信息以便复核' + '补充说明内容'.repeat(20) + '发出 [ACK REQ-3e11-633]'
  }, ctx), null);

  // Case 9: Fenced code blocks, tilde code blocks, blockquotes, quoted reply, placeholder REQ IDs
  assert.equal(parseAgentProtocolMessage({
    role: 'assistant',
    text: '```\n[ACK REQ-3e11-633]\n```'
  }, ctx), null);
  assert.equal(parseAgentProtocolMessage({
    role: 'assistant',
    text: '~~~\n[ACK REQ-3e11-633]\n~~~'
  }, ctx), null);
  assert.equal(parseAgentProtocolMessage({
    role: 'assistant',
    text: '> 已向 @老A 发出 [ACK REQ-3e11-633]'
  }, ctx), null);
  assert.equal(parseAgentProtocolMessage({
    role: 'assistant',
    text: '[引用消息]\n[ACK REQ-3e11-633]\n[/引用消息]\n好的'
  }, ctx), null);
  assert.equal(parseAgentProtocolMessage({
    role: 'assistant',
    text: '已向 @老A 发出 [ACK REQ-XXXX-01]'
  }, ctx), null);
  assert.equal(parseAgentProtocolMessage({
    role: 'assistant',
    text: '已向 @老A 发出 [ACK REQ-0000-00]'
  }, ctx), null);

  // Streaming & attachments guard
  assert.equal(parseAgentProtocolMessage({
    role: 'assistant',
    status: 'streaming',
    text: '已向 `@老A` (`#3e11`) 发出 `[ACK REQ-3e11-633]`，正在输出…'
  }, ctx), null);
  assert.equal(parseAgentProtocolMessage({
    role: 'assistant',
    images: ['/tmp/shot.png'],
    text: '已向 @老A 发出 [ACK REQ-3e11-633]'
  }, ctx), null);
  assert.equal(parseAgentProtocolMessage({
    role: 'assistant',
    attachments: [{ name: 'a.txt' }],
    text: '已向 @老A 发出 [ACK REQ-3e11-633]'
  }, ctx), null);
});

test('REQ-3e11-635 Case 10: components.js streaming guard, thinking preservation above fold card, full Markdown expansion, and XSS escaping', () => {
  const baseStore = {
    conversations: [
      { conversation_id: '3e11242d-77f2-4f42-8af6-cd1377bcfdd3', alias: '老A' },
      { conversation_id: '60b8af96-249c-4ff6-930c-5b7bd7cda477', alias: '小喽喽' }
    ],
    tabs: [],
    ui: {
      expandedProtocols: new Set(),
      expandedRoundtableMsgs: new Set(),
      expandedTools: new Set(),
      expandedThinkings: new Set()
    },
    active: {
      conversationId: '60b8af96-249c-4ff6-930c-5b7bd7cda477',
      boundPid: 14232,
      initialized: true,
      hasMore: false,
      loadingMore: false,
      runState: 'idle',
      optimistic: [],
      items: [
        // 1. Streaming ACK -> must stay regular .msg-row.assistant (NOT folded while streaming)
        {
          seq: 10,
          role: 'assistant',
          status: 'streaming',
          content: '已向 `@老A` (`#3e11`) 发出 `[ACK REQ-3e11-633]`，正在流式输出'
        },
        // 2. Settled ACK with thinking -> folds body into .peer-proto-card AND preserves .thinking-box ABOVE card
        {
          seq: 11,
          role: 'assistant',
          status: 'done',
          thinking: '先核对请求编号再回执 <script>alert(1)</script>',
          thinking_ms: 4200,
          content: '已向 `@老A` (`#3e11`) 发出 `[ACK REQ-3e11-633]`，并已派发子代理：\n- 修改 `agent_protocol.js`\n- XSS <img src=x onerror=alert(2)>'
        },
        // 3. Settled DONE reply -> must NOT fold
        {
          seq: 12,
          role: 'assistant',
          status: 'done',
          content: '已向 `@老A` 回传 `[DONE REQ-3e11-633]`，全部修复结论如下：'
        }
      ]
    }
  };

  const specCollapsed = buildMessageNodeSpecs(baseStore, new Map());
  const htmlByKey = new Map(specCollapsed.nodes.map(n => [n.key, n.renderHtml()]));

  // Streaming assistant ACK stays normal assistant bubble
  const streamingHtml = htmlByKey.get('seq_10');
  assert.ok(streamingHtml.includes('class="msg-row assistant"'), 'streaming assistant ACK must NOT fold');
  assert.equal(streamingHtml.includes('peer-proto-card'), false);

  // Settled DONE reply stays normal assistant bubble
  const doneHtml = htmlByKey.get('seq_12');
  assert.ok(doneHtml.includes('class="msg-row assistant"'), 'DONE reply must NEVER fold');
  assert.equal(doneHtml.includes('peer-proto-card'), false);

  // Settled ACK with thinking folds body AND keeps thinking-box ABOVE .peer-proto-card
  const ackHtml = htmlByKey.get('seq_11');
  assert.ok(ackHtml.includes('class="msg-row peer-proto-row is-assistant-outbound"'));
  assert.ok(ackHtml.includes('data-proto-key="proto_11"'));
  assert.ok(ackHtml.includes('data-proto-dir="outbound"'));
  assert.ok(ackHtml.includes('已向 @老A 回复确认'));
  assert.ok(ackHtml.includes('REQ-3e11-633'));
  assert.ok(ackHtml.includes('已回执'));
  assert.ok(ackHtml.includes('class="thinking-box is-done"'), 'thinking-box must be preserved');
  assert.ok(ackHtml.includes('已思考 4s'), 'thinking duration header must render');
  assert.ok(
    ackHtml.indexOf('class="thinking-box') < ackHtml.indexOf('class="peer-proto-card'),
    'thinking-box must render strictly ABOVE .peer-proto-card'
  );
  assert.equal(ackHtml.includes('is-expanded'), false, 'default state must be collapsed');
  // XSS escaping across both thinking & card body
  assert.equal(ackHtml.includes('<script>alert(1)'), false);
  assert.equal(ackHtml.includes('<img src=x'), false);

  // Expanded state renders full Markdown (inline code & list preserved) + zero bare color emojis
  baseStore.ui.expandedProtocols.add('proto_11');
  baseStore.ui.expandedThinkings.add('th_11');
  const specExpanded = buildMessageNodeSpecs(baseStore, new Map());
  const ackExpandedHtml = specExpanded.nodes.find(n => n.key === 'seq_11').renderHtml();
  assert.ok(ackExpandedHtml.includes('is-expanded'));
  assert.ok(ackExpandedHtml.includes('aria-expanded="true"'));
  assert.ok(ackExpandedHtml.includes('class="md-body"'), 'expanded assistant receipt must render full Markdown');
  assert.ok(/<code\b[^>]*>\[ACK REQ-3e11-633\]<\/code>/.test(ackExpandedHtml), 'inline code in Markdown must be preserved');
  assert.ok(ackExpandedHtml.includes('<li') && ackExpandedHtml.includes('agent_protocol.js'), 'Markdown list items must be preserved');
  assert.ok(ackExpandedHtml.includes('复制原文'));
  assert.ok(ackExpandedHtml.includes('收起 ▴\uFE0E'));
  assert.ok(ackExpandedHtml.includes('&lt;script&gt;alert(1)&lt;/script&gt;'), 'expanded thinking must escape XSS');
  assert.equal(ackExpandedHtml.includes('<img src=x'), false, 'expanded Markdown body must escape XSS');
  assert.equal(/[\u{1F300}-\u{1FAFF}]/u.test(ackExpandedHtml), false, 'rendered card must contain zero bare color emojis');
});

test('Floating nav bugfix: evaluateChatScrollVisibility guards hidden (clientHeight=0) containers from polluting followBottom & snapshot cache', () => {
  // Hidden container (mobile list view display:none -> clientHeight=0, scrollHeight=0, scrollTop=0)
  // User was previously scrolled away from bottom (followBottom=false): must NOT report nearBottom=true or canSnapshot=true
  const hiddenAway = evaluateChatScrollVisibility({
    clientHeight: 0,
    scrollHeight: 0,
    scrollTop: 0,
    followBottom: false
  });
  assert.equal(hiddenAway.visible, false);
  assert.equal(hiddenAway.canSnapshot, false);
  assert.equal(hiddenAway.nearBottom, false);
  assert.equal(hiddenAway.scrollable, false);

  const hiddenAtBottom = evaluateChatScrollVisibility({
    clientHeight: 0,
    scrollHeight: 0,
    scrollTop: 0,
    followBottom: true
  });
  assert.equal(hiddenAtBottom.visible, false);
  assert.equal(hiddenAtBottom.canSnapshot, false);
  assert.equal(hiddenAtBottom.nearBottom, true);

  // Visible scrollable container scrolled away from bottom
  const visAway = evaluateChatScrollVisibility({
    clientHeight: 600,
    scrollHeight: 2000,
    scrollTop: 900,
    followBottom: true
  });
  assert.equal(visAway.visible, true);
  assert.equal(visAway.canSnapshot, true);
  assert.equal(visAway.nearBottom, false);
  assert.equal(visAway.maxScrollTop, 1400);
  assert.equal(visAway.scrollable, true);

  // Visible container within 64px bottom threshold
  const visNear = evaluateChatScrollVisibility({
    clientHeight: 600,
    scrollHeight: 2000,
    scrollTop: 1336,
    followBottom: false
  });
  assert.equal(visNear.nearBottom, true);
});

test('Floating nav bugfix: hasMore keeps pill alive for 1 user msg, enables load-older prev, and eliminates dead pills at bottom', () => {
  // 1. Single real user message in 25-item tail window
  const singleOffset = [{ index: 0, seq: 100, top: 750 }];
  const singleNoMore = computeUserMessageNavState(singleOffset, 600, NAV_JUMP_TOP_OFFSET_PX, {
    hasMore: false,
    maxScrollTop: 600
  });
  assert.equal(singleNoMore.showUserNav, false);
  assert.equal(singleNoMore.canJumpPrev, false);
  assert.equal(singleNoMore.canLoadOlderPrev, false);
  assert.equal(shouldShowFloatingUserNavPill(singleNoMore, { scrollable: true, hasMore: false }), false);

  const singleWithMore = computeUserMessageNavState(singleOffset, 600, NAV_JUMP_TOP_OFFSET_PX, {
    hasMore: true,
    maxScrollTop: 600
  });
  assert.equal(singleWithMore.showUserNav, true);
  assert.equal(singleWithMore.canJumpPrev, true);
  assert.equal(singleWithMore.canLoadOlderPrev, true);
  assert.equal(singleWithMore.prevTarget, null);
  assert.equal(singleWithMore.canJumpNext, false);
  assert.equal(shouldShowFloatingUserNavPill(singleWithMore, { scrollable: true, hasMore: true }), true);
  // Even if tail window is short (not scrollable yet), hasMore + canLoadOlderPrev still allows prev jump
  assert.equal(shouldShowFloatingUserNavPill(singleWithMore, { scrollable: false, hasMore: true }), true);

  // 2. Dead-pill guard: user at bottom (scrollTop=600, maxScrollTop=600), both visible user msgs below refY + eps
  const bottomCluster = [
    { index: 0, seq: 10, top: 750 },
    { index: 1, seq: 12, top: 1050 }
  ];
  assert.equal(isNextUserJumpBlockedByBottom(750, 600, 600), true);

  const deadPillPrevented = computeUserMessageNavState(bottomCluster, 600, NAV_JUMP_TOP_OFFSET_PX, {
    hasMore: false,
    maxScrollTop: 600
  });
  assert.equal(deadPillPrevented.nextBlockedByBottom, true);
  assert.equal(deadPillPrevented.prevTarget, null);
  assert.equal(deadPillPrevented.nextTarget, null);
  assert.equal(deadPillPrevented.canJumpPrev, false);
  assert.equal(deadPillPrevented.canJumpNext, false);
  assert.equal(deadPillPrevented.showUserNav, false, 'must suppress dead pill when both prev & next are unusable and hasMore=false');
  assert.equal(shouldShowFloatingUserNavPill(deadPillPrevented, { scrollable: true, hasMore: false }), false);

  // Same bottom cluster WITH hasMore=true -> prev is enabled to load older messages!
  const bottomClusterHasMore = computeUserMessageNavState(bottomCluster, 600, NAV_JUMP_TOP_OFFSET_PX, {
    hasMore: true,
    maxScrollTop: 600
  });
  assert.equal(bottomClusterHasMore.nextBlockedByBottom, true);
  assert.equal(bottomClusterHasMore.canJumpNext, false);
  assert.equal(bottomClusterHasMore.canJumpPrev, true);
  assert.equal(bottomClusterHasMore.canLoadOlderPrev, true);
  assert.equal(bottomClusterHasMore.showUserNav, true);
  assert.equal(shouldShowFloatingUserNavPill(bottomClusterHasMore, { scrollable: true, hasMore: true }), true);

  // 3. Top-clamp no-op loop guard: first user message sits at top=4 when scrollTop=0
  const topEdge = [
    { index: 0, seq: 1, top: 4 },
    { index: 1, seq: 5, top: 420 }
  ];
  const atTopNoMore = computeUserMessageNavState(topEdge, 0, NAV_JUMP_TOP_OFFSET_PX, {
    hasMore: false,
    maxScrollTop: 400
  });
  assert.equal(atTopNoMore.prevTarget, null, 'must not loop back to top=4 message when already clamped at scrollTop=0');
  assert.equal(atTopNoMore.canJumpPrev, false);
  assert.equal(atTopNoMore.canJumpNext, true);
  assert.equal(atTopNoMore.nextTarget.index, 1);

  const atTopWithMore = computeUserMessageNavState(topEdge, 0, NAV_JUMP_TOP_OFFSET_PX, {
    hasMore: true,
    maxScrollTop: 400
  });
  assert.equal(atTopWithMore.prevTarget, null);
  assert.equal(atTopWithMore.canLoadOlderPrev, true);
  assert.equal(atTopWithMore.canJumpPrev, true);
  assert.equal(atTopWithMore.canJumpNext, true);
});

test('Floating nav bugfix: pickOlderUserOffsetTarget picks the newest prepended real user message', () => {
  const nextOffsets = [
    { index: 0, seq: 60, top: 120 },
    { index: 1, seq: 85, top: 480 },
    { index: 2, seq: 100, top: 960 },
    { index: 3, seq: 120, top: 1400 }
  ];
  const pickedBySeq = pickOlderUserOffsetTarget(nextOffsets, { prevFirstSeq: 100, prevCount: 2 });
  assert.ok(pickedBySeq);
  assert.equal(pickedBySeq.seq, 85);
  assert.equal(pickedBySeq.ordinal, 2);

  // When loaded page contains no real user messages older than prevFirstSeq
  const noOlderBySeq = pickOlderUserOffsetTarget(nextOffsets.slice(2), { prevFirstSeq: 100, prevCount: 2 });
  assert.equal(noOlderBySeq, null);

  // Fallback by count when seq is absent
  const noSeqOffsets = [
    { index: 0, top: 100 },
    { index: 1, top: 300 },
    { index: 2, top: 700 }
  ];
  const pickedByCount = pickOlderUserOffsetTarget(noSeqOffsets, { prevFirstSeq: 0, prevCount: 1 });
  assert.ok(pickedByCount);
  assert.equal(pickedByCount.index, 1);
  assert.equal(pickedByCount.ordinal, 2);
});

test('Floating nav bugfix: app.js wires mobile snapshot order, preserveScroll navJumpTargetTop shift, pending expiry/cancel, visibility/roundtable/ResizeObserver/img-load sync', () => {
  const appSrc = readFileSync(new URL('./app.js', import.meta.url), 'utf8');

  // 1. Mobile back stashes snapshot BEFORE removing mobile-chat-open
  const backMatch = /btnMobileBack\.onclick\s*=\s*\(\)\s*=>\s*\{([\s\S]*?)\};/.exec(appSrc);
  assert.ok(backMatch, 'btnMobileBack.onclick handler must exist');
  const stashIdx = backMatch[1].indexOf('stashActiveChatSnapshot()');
  const removeIdx = backMatch[1].indexOf("classList.remove('mobile-chat-open')");
  assert.ok(stashIdx >= 0 && removeIdx > stashIdx, 'btnMobileBack must stashActiveChatSnapshot() before removing mobile-chat-open');

  // 2. preserveScroll shifts navJumpTargetTop += delta when delta > 0
  assert.ok(appSrc.includes('navJumpTargetTop += delta'), 'renderMessages preserveScroll must shift navJumpTargetTop on positive delta');

  // 3. Pending jump expiry timer (460ms) & user input interruption (wheel / touchstart / pointerdown)
  assert.ok(appSrc.includes('navJumpPendingTimer = setTimeout(') && appSrc.includes('460'), 'must expire navJumpPendingUntil via 460ms timer');
  assert.ok(appSrc.includes("chatMessages.addEventListener('wheel', cancelPendingNavJumpOnUserInput"));
  assert.ok(appSrc.includes("chatMessages.addEventListener('touchstart', cancelPendingNavJumpOnUserInput"));
  assert.ok(appSrc.includes("chatMessages.addEventListener('pointerdown', cancelPendingNavJumpOnUserInput"));

  // 4. ResizeObserver + capture-phase img load + visibilitychange rAF + roundtable non-keepBottom sync
  assert.ok(appSrc.includes('new ResizeObserver('), 'must attach ResizeObserver to #chatMessages');
  assert.ok(appSrc.includes("chatMessages.addEventListener('load',") && appSrc.includes("target.tagName !== 'IMG'"), 'must capture img load events on #chatMessages');
  assert.ok(appSrc.includes('renderRoundtableStreamDom()') && appSrc.includes('chatMessages.scrollTop = prevTop;\n      updateScrollFab(!isNearBottom());'));

  // 5. P1-1 / P1-2 / P1-3 / P2-1 / P2-2 regression guards
  assert.ok(appSrc.includes('reqToken = ++navJumpLoadOlderSeq') && appSrc.includes('reqJumpId = jumpMessageReqGen'), 'jumpUserMessage(-1) must track generation token and jumpMessageReqGen');
  assert.ok(appSrc.includes('if (reqToken === navJumpLoadOlderSeq)'), 'finally block must only release navJumpLoadingOlder for active generation');
  assert.ok(appSrc.includes('if (!loadOk || added <= 0) break;'), 'must stop retrying immediately when loadOlderMessages fails or adds 0 items');
  assert.ok(appSrc.includes("if (!hasActiveChatOrRoundtable() || (chatMessages && chatMessages.dataset.mode === 'empty'))"), 'updateScrollFab must force-hide dock on empty dashboard');
  assert.ok(appSrc.includes("chatNavUserPill.classList.toggle('hidden', !showAfter)"), 'scrollToUserNavTarget must sync pill visibility for reduced-motion mode');
  const stashMatch = /function stashActiveChatSnapshot\(\)\s*\{([\s\S]*?)\n\}/.exec(appSrc);
  assert.ok(stashMatch && stashMatch[1].includes('store.activeRoundtable && store.activeRoundtable.roundtable_id'), 'stashActiveChatSnapshot must skip active roundtable view');
});

test('P0-1 regression: every agent_protocol.js exported symbol referenced in app.js must be explicitly imported from ./agent_protocol.js', async () => {
  const protoMod = await import('./agent_protocol.js');
  const exportedNames = Object.keys(protoMod);
  assert.ok(exportedNames.includes('NAV_ANCHOR_REF_OFFSET_PX'));

  const appSrc = readFileSync(new URL('./app.js', import.meta.url), 'utf8');
  const importBlockRe = /import\s*\{([^}]*)\}\s*from\s*['"]\.\/agent_protocol\.js['"]\s*;/;
  const importMatch = importBlockRe.exec(appSrc);
  assert.ok(importMatch, 'app.js must import from ./agent_protocol.js');

  const importedNames = new Set(
    importMatch[1]
      .split(',')
      .map(s => s.trim())
      .filter(Boolean)
      .map(s => s.split(/\s+as\s+/)[0].trim())
  );

  // Collect identifiers imported from OTHER modules or declared locally in app.js (e.g. escapeHtml)
  const otherImportedNames = new Set();
  const anyImportRe = /import\s*\{([^}]*)\}\s*from\s*['"]([^'"]+)['"]\s*;/g;
  let m;
  while ((m = anyImportRe.exec(appSrc)) !== null) {
    if (m[2] === './agent_protocol.js') continue;
    for (const part of m[1].split(',')) {
      const t = part.trim();
      if (!t) continue;
      const localName = t.includes(' as ') ? t.split(/\s+as\s+/)[1].trim() : t;
      otherImportedNames.add(localName);
    }
  }

  // Strip import statements, comments, and quoted string literals so only code references remain
  const codeOnly = appSrc
    .replace(/import\s*\{[^}]*\}\s*from\s*['"][^'"]+['"]\s*;/g, ' ')
    .replace(/\/\*[\s\S]*?\*\//g, ' ')
    .replace(/\/\/[^\n]*/g, ' ')
    .replace(/'(?:\\.|[^'\\])*'|"(?:\\.|[^"\\])*"|`(?:\\.|[^`\\])*`/g, ' ');

  const missing = [];
  for (const sym of exportedNames) {
    if (importedNames.has(sym) || otherImportedNames.has(sym)) continue;
    const localDeclRe = new RegExp(`\\b(?:function|const|let|var|class)\\s+${sym}\\b`);
    if (localDeclRe.test(codeOnly)) continue;
    // Match standalone identifier reference (not property access `.sym` and not object key `sym:`)
    const refRe = new RegExp(`(?<![.$\\w])${sym}(?![$\\w])(?!\\s*:)`);
    if (refRe.test(codeOnly)) {
      missing.push(sym);
    }
  }

  assert.deepEqual(missing, [], `Missing imports from ./agent_protocol.js in app.js: ${missing.join(', ')}`);
  assert.ok(importedNames.has('NAV_ANCHOR_REF_OFFSET_PX'), 'NAV_ANCHOR_REF_OFFSET_PX must be imported in app.js');
});
