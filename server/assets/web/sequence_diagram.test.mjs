import test from 'node:test';
import assert from 'node:assert/strict';
import { renderMarkdown, SELECTION_NOISE_SELECTOR } from './markdown.js';

import {
  SEQ_LIMITS,
  SEQ_PALETTE_LIGHT,
  SEQ_PALETTE_DARK,
  SEQ_THEME_LIGHT,
  SEQ_THEME_DARK,
  isSequenceDiagramBlock,
  parseSequenceDiagram,
  layoutSequenceDiagram,
  renderSequenceDiagramSvg,
  renderSequenceCardHtml,
  computeShareLayout,
  computeSafeExportDimensions,
  drawSequenceDiagramToCanvas,
  exportSequenceSvgString,
  parseRectColor
} from './sequence_diagram.js';

test('isSequenceDiagramBlock detects mermaid and bare fenced sequenceDiagram blocks', () => {
  assert.equal(isSequenceDiagramBlock('mermaid', 'sequenceDiagram\nA->>B: hi'), true);
  assert.equal(isSequenceDiagramBlock('MERMAID', '\n%% comment\n  sequenceDiagram\nA->>B: hi'), true);
  assert.equal(isSequenceDiagramBlock('', 'sequenceDiagram\nA->>B: hi'), true);
  assert.equal(isSequenceDiagramBlock('mmd', 'sequenceDiagram\nA->B: ok'), true);

  assert.equal(isSequenceDiagramBlock('mermaid', 'flowchart TD\nA-->B'), false);
  assert.equal(isSequenceDiagramBlock('javascript', 'sequenceDiagram\nA->>B: hi'), false);
  assert.equal(isSequenceDiagramBlock('', 'const x = 1;'), false);
  assert.equal(isSequenceDiagramBlock('mermaid', ''), false);
});

test('parses participants, actors, aliases, <br/>, autonumber, all 7 arrow families, <<->>/<<-->>, self-calls, and %% in body', () => {
  const src = `
    %% protocol handshake
    sequenceDiagram
      title: iFlyTerm 建连时序
      autonumber
      actor U as 用户<br/>终端
      participant API Gateway as 中转网关
      participant PC as 办公室PC

      U->>+API Gateway: 扫码登录 100%%20ok<br/>携带一次性 Token
      API Gateway-->>PC: 校验会话
      PC-)API Gateway: 异步心跳
      API Gateway--)U: 异步状态通知
      U->API Gateway: 普通实线
      API Gateway-->U: 普通虚线
      API Gateway<<->>PC: 双向实线
      API Gateway<<-->>PC: 双向虚线
      API Gateway->>API Gateway: 本地签名校验
      PC-xAPI Gateway: 鉴权失败
      API Gateway--xU: 拒绝连接
      API Gateway-->>-U: 返回结果
  `;

  const res = parseSequenceDiagram(src);
  assert.equal(res.ok, true, res.errorMessage);
  const d = res.diagram;
  assert.equal(d.title, 'iFlyTerm 建连时序');
  assert.equal(d.autonumber, true);
  assert.equal(d.participantCount, 3);
  assert.equal(d.participants[0].kind, 'actor');
  assert.deepEqual(d.participants[0].labelLines, ['用户', '终端']);
  assert.equal(d.participants[1].id, 'API Gateway');
  assert.equal(d.participants[1].label, '中转网关');

  const msgs = d.events.filter(e => e.kind === 'message');
  assert.equal(msgs.length, 12);
  assert.equal(msgs[0].number, 1);
  assert.equal(msgs[0].head, 'filled');
  assert.equal(msgs[0].dashed, false);
  assert.deepEqual(msgs[0].lines, ['扫码登录 100%%20ok', '携带一次性 Token']);

  assert.equal(msgs[6].bidirectional, true);
  assert.equal(msgs[6].dashed, false);
  assert.equal(msgs[7].bidirectional, true);
  assert.equal(msgs[7].dashed, true);
  assert.equal(msgs[8].isSelf, true);
  assert.equal(msgs[9].head, 'cross');
  assert.equal(msgs[10].head, 'cross');
  assert.equal(msgs[10].dashed, true);
});

test('P1-4: hyphenated participant IDs like linux-x64->>win-x64 never mis-split on -x', () => {
  const src = `
    sequenceDiagram
      participant linux-x64
      participant win-x64
      linux-x64->>win-x64: connect
      win-x64-->>linux-x64: ack
      linux-x64 -x win-x64: reset
      linux-x64-xwin-x64: hard fail
  `;
  const res = parseSequenceDiagram(src);
  assert.equal(res.ok, true, res.errorMessage);
  const msgs = res.diagram.events.filter(e => e.kind === 'message');
  assert.equal(msgs.length, 4);
  assert.equal(msgs[0].from, 'linux-x64');
  assert.equal(msgs[0].to, 'win-x64');
  assert.equal(msgs[0].head, 'filled');

  assert.equal(msgs[1].from, 'win-x64');
  assert.equal(msgs[1].to, 'linux-x64');
  assert.equal(msgs[1].dashed, true);

  assert.equal(msgs[2].from, 'linux-x64');
  assert.equal(msgs[2].to, 'win-x64');
  assert.equal(msgs[2].head, 'cross');

  assert.equal(msgs[3].from, 'linux-x64');
  assert.equal(msgs[3].to, 'win-x64');
  assert.equal(msgs[3].head, 'cross');
});

test('P1-5 & P1-6: classic activate/deactivate anchors to preceding message and fails closed beyond MAX_ACTIVATION_DEPTH', () => {
  const src = `
    sequenceDiagram
      A->>B: req
      activate B
      B-->>A: resp
      deactivate B
  `;
  const res = parseSequenceDiagram(src);
  assert.equal(res.ok, true, res.errorMessage);
  assert.equal(res.diagram.activations.length, 1);
  assert.equal(res.diagram.activations[0].startEventIndex, 0);
  assert.equal(res.diagram.activations[0].endEventIndex, 1);

  // Exceed MAX_ACTIVATION_DEPTH -> fail-closed with limit_exceeded and exact lineNo
  let tooDeep = 'sequenceDiagram\nA->>B: start\n';
  for (let i = 0; i <= SEQ_LIMITS.MAX_ACTIVATION_DEPTH; i++) {
    tooDeep += 'activate B\n';
  }
  const failAct = parseSequenceDiagram(tooDeep);
  assert.equal(failAct.ok, false);
  assert.equal(failAct.reason, 'limit_exceeded');
  assert.equal(failAct.errorLine, 3 + SEQ_LIMITS.MAX_ACTIVATION_DEPTH);

  // Exceed MAX_NESTING_DEPTH -> fail-closed
  let deepGroup = 'sequenceDiagram\n';
  for (let i = 0; i <= SEQ_LIMITS.MAX_NESTING_DEPTH; i++) deepGroup += `loop L${i}\n`;
  deepGroup += 'A->>B: x\n';
  for (let i = 0; i <= SEQ_LIMITS.MAX_NESTING_DEPTH; i++) deepGroup += 'end\n';
  const failGrp = parseSequenceDiagram(deepGroup);
  assert.equal(failGrp.ok, false);
  assert.equal(failGrp.reason, 'limit_exceeded');
  assert.equal(failGrp.errorLine, 2 + SEQ_LIMITS.MAX_NESTING_DEPTH);
});

test('parses Note left/right/over and all group kinds including break + rect + nested groups', () => {
  const src = `
    sequenceDiagram
      participant A
      participant B
      participant C
      Note left of A: 左侧非常宽的说明文本不会压到生命线
      Note right of C: 右侧非常宽的说明文本也不会被裁切
      Note over A,C: 跨列提示<br/>第二行
      rect rgba(37, 99, 235, 0.8)
        loop 每 5 秒
          A->>B: ping
          alt 在线
            B-->>A: pong
          else 离线
            break 超时中断
              B--xA: timeout
            end
          end
        end
      end
      opt 仅调试模式
        B->>C: trace
      end
      par 并行推送
        A->>B: push 1
      and 推送 2
        A->>C: push 2
      end
      critical 建立加密通道
        A->>B: ECDH
      option 证书过期
        B--xA: reject
      end
  `;

  const res = parseSequenceDiagram(src);
  assert.equal(res.ok, true, res.errorMessage);
  const d = res.diagram;
  const notes = d.events.filter(e => e.kind === 'note');
  assert.equal(notes.length, 3);
  assert.equal(notes[0].position, 'left');
  assert.equal(notes[1].position, 'right');
  assert.equal(notes[2].position, 'over');

  const kinds = d.groups.map(g => g.kind);
  assert.deepEqual(kinds, ['rect', 'loop', 'alt', 'break', 'opt', 'par', 'critical']);
  assert.equal(d.groups[3].depth, 3);

  // Verify left/right outer notes do not overlap first/last lifelines
  const layout = layoutSequenceDiagram(d);
  const leftNote = layout.events.find(e => e.kind === 'note' && e.position === 'left');
  const rightNote = layout.events.find(e => e.kind === 'note' && e.position === 'right');
  assert.ok(leftNote.x + leftNote.w <= layout.participants[0].cx - 10);
  assert.ok(rightNote.x >= layout.participants[2].cx + 10);
  assert.ok(rightNote.x + rightNote.w <= layout.width - layout.padding + 1);

  assert.equal(parseRectColor('rgba(37, 99, 235, 0.8)', false), 'rgba(37,99,235,0.1)');
  assert.equal(parseRectColor('rgba(37, 99, 235, 0.8)', true), 'rgba(37,99,235,0.16)');
});

test('P0-1: 64KB adversarial ReDoS payloads complete in < 50ms', () => {
  const pad60k = ' '.repeat(60000);
  const payloads = [
    `sequenceDiagram\nrect rgba(1,2,3,${'0'.repeat(60000)}x)\nA->>B: hi\nend`,
    `sequenceDiagram\nNote over A${pad60k}no_colon_here`,
    `sequenceDiagram\n${'-'.repeat(60000)}: bad`
  ];
  for (const p of payloads) {
    const t0 = performance.now();
    const r = parseSequenceDiagram(p);
    const dt = performance.now() - t0;
    assert.ok(dt < 50, `ReDoS check exceeded 50ms: ${dt.toFixed(1)}ms`);
    assert.equal(typeof r.ok, 'boolean');
  }
});

test('P0-2: computeSafeExportDimensions strictly bounds edge and total pixels without OOM floor override', () => {
  const giant = computeSafeExportDimensions(20000, 10000, 2);
  assert.ok(giant.width <= SEQ_LIMITS.MAX_EXPORT_EDGE_PX);
  assert.ok(giant.height <= SEQ_LIMITS.MAX_EXPORT_EDGE_PX);
  assert.ok(giant.width * giant.height <= SEQ_LIMITS.MAX_EXPORT_PIXELS);
  assert.ok(giant.scale < 0.5);

  const tall = computeSafeExportDimensions(800, 40000, 2);
  assert.ok(tall.height <= SEQ_LIMITS.MAX_EXPORT_EDGE_PX);
  assert.ok(tall.width * tall.height <= SEQ_LIMITS.MAX_EXPORT_PIXELS);
});

test('handles unclosed streaming state, syntax errors with line numbers, and safety hard limits', () => {
  const unclosed = parseSequenceDiagram('sequenceDiagram\nA->>B: hi', { closed: false });
  assert.equal(unclosed.ok, false);
  assert.equal(unclosed.reason, 'unclosed');

  const empty = parseSequenceDiagram('sequenceDiagram\nparticipant A\nparticipant B');
  assert.equal(empty.ok, false);
  assert.equal(empty.reason, 'empty');

  const extraEnd = parseSequenceDiagram('sequenceDiagram\nA->>B: hi\nend');
  assert.equal(extraEnd.ok, false);
  assert.equal(extraEnd.reason, 'syntax_error');
  assert.equal(extraEnd.errorLine, 3);

  const unclosedGroup = parseSequenceDiagram('sequenceDiagram\nloop retry\nA->>B: hi');
  assert.equal(unclosedGroup.ok, false);
  assert.equal(unclosedGroup.reason, 'syntax_error');
  assert.equal(unclosedGroup.errorLine, 2);

  const strayElse = parseSequenceDiagram('sequenceDiagram\nloop retry\nelse bad\nend');
  assert.equal(strayElse.ok, false);
  assert.equal(strayElse.reason, 'syntax_error');
  assert.equal(strayElse.errorLine, 3);

  const badLine = parseSequenceDiagram('sequenceDiagram\nA->>B: ok\nthis is invalid syntax');
  assert.equal(badLine.ok, false);
  assert.equal(badLine.reason, 'syntax_error');
  assert.equal(badLine.errorLine, 3);

  const huge = 'sequenceDiagram\n' + 'A->>B: ' + 'x'.repeat(SEQ_LIMITS.MAX_SOURCE_BYTES + 10);
  assert.equal(parseSequenceDiagram(huge).reason, 'limit_exceeded');

  let manyP = 'sequenceDiagram\n';
  for (let i = 0; i < 65; i++) manyP += `participant P${i}\n`;
  manyP += 'P0->>P1: hi\n';
  assert.equal(parseSequenceDiagram(manyP).reason, 'limit_exceeded');

  let manySteps = 'sequenceDiagram\n';
  for (let i = 0; i < 405; i++) manySteps += `A->>B: step ${i}\n`;
  assert.equal(parseSequenceDiagram(manySteps).reason, 'limit_exceeded');
});

test('SVG output is pure vector (no <foreignObject>), XSS-escapes title/note/group/messages, unique clipIds, and bottom mirror rule', () => {
  const shortSrc = `
    sequenceDiagram
      title: <svg/onload=1> ]]> "quoted" & 's'
      participant svc-x as <x>&"y"
      participant B as "Bob" & 'Eve'
      Note over svc-x,B: ]]> <script>alert(1)</script>
      alt a < b && c > d ]]> "x"
        svc-x->>B: <img src=x onerror=alert(1)>
      else fallback --> ]]>
        B-->>svc-x: ok
      end
  `;
  const parsedShort = parseSequenceDiagram(shortSrc);
  assert.equal(parsedShort.ok, true, parsedShort.errorMessage);
  const layoutShort = layoutSequenceDiagram(parsedShort.diagram);

  const svg1 = renderSequenceDiagramSvg(layoutShort, { isDark: false });
  const svg2 = renderSequenceDiagramSvg(layoutShort, { isDark: false });
  assert.ok(svg1.startsWith('<svg '));
  assert.ok(svg1.endsWith('</svg>'));
  assert.equal(svg1.includes('foreignObject'), false);
  assert.equal(svg1.includes('<script>'), false);
  assert.equal(svg1.includes('<img '), false);
  assert.equal(svg1.includes(']]>'), false);
  assert.ok(svg1.includes('&lt;x&gt;&amp;&quot;y&quot;'));
  assert.ok(svg1.includes(']]&gt;'));
  assert.notEqual(svg1, svg2);

  let longSrc = 'sequenceDiagram\nparticipant A\nparticipant B\n';
  for (let i = 1; i <= 7; i++) longSrc += `A->>B: step ${i}\n`;
  const layoutLong = layoutSequenceDiagram(parseSequenceDiagram(longSrc).diagram);
  assert.equal(layoutLong.showBottomBoxes, true);

  const standalone = exportSequenceSvgString(longSrc, { isDark: true });
  assert.ok(standalone.startsWith('<?xml version="1.0"'));
  assert.ok(standalone.includes('#0E1525'));
  assert.equal(standalone.includes('foreignObject'), false);
});

test('chat card HTML handles streaming, fallback, ready, collapse and noise isolation attributes', () => {
  const streamingHtml = renderSequenceCardHtml('sequenceDiagram\nA->>B: part', { closed: false });
  assert.ok(streamingHtml.includes('生成时序图中…'));
  assert.ok(streamingHtml.includes('data-seq-state="streaming"'));
  assert.ok(streamingHtml.includes('disabled>图表</button>'));

  const fallbackHtml = renderSequenceCardHtml('sequenceDiagram\nbad syntax line', { closed: true });
  assert.ok(fallbackHtml.includes('已回退源码'));
  assert.ok(fallbackHtml.includes('data-seq-state="fallback"'));

  let tallSrc = 'sequenceDiagram\nparticipant A\nparticipant B\n';
  for (let i = 1; i <= 16; i++) tallSrc += `A->>B: message ${i}\n`;
  const readyHtml = renderSequenceCardHtml(tallSrc, { closed: true, isDark: false, maxInlineHeight: 460 });
  assert.ok(readyHtml.includes('data-seq-state="ready"'));
  assert.ok(readyHtml.includes('md-seq-header'));
  assert.ok(readyHtml.includes('md-seq-expand-bar'));
  assert.ok(readyHtml.includes('展开完整时序图（共 16 步）'));
  assert.ok(readyHtml.includes('data-mermaid-src="'));
  assert.equal(readyHtml.includes('foreignObject'), false);
});

test('computeShareLayout adapts to 452u width, computes strictly monotonic safeCuts, and handles 7+ wide diagrams', () => {
  let wideSrc = 'sequenceDiagram\n';
  for (let i = 1; i <= 8; i++) wideSrc += `participant Service${i}\n`;
  for (let i = 1; i <= 7; i++) wideSrc += `Service${i}->>Service${i + 1}: call ${i}\n`;

  const share = computeShareLayout(wideSrc, { targetWidth: 452 });
  assert.equal(share.ok, true);
  assert.equal(share.compact, true);
  assert.ok(share.diagramWidth <= 453);
  assert.equal(share.showScaleHint, true);
  assert.ok(share.safeCuts.length >= 6);
  for (let i = 1; i < share.safeCuts.length; i++) {
    assert.ok(share.safeCuts[i] > share.safeCuts[i - 1], 'safeCuts must be strictly monotonic');
  }
});

test('drawSequenceDiagramToCanvas executes cleanly against mock Canvas 2D context', () => {
  const src = `
    sequenceDiagram
      autonumber
      actor Client
      participant Server
      Note over Client,Server: Handshake
      alt TLS 1.3
        Client->>+Server: ClientHello
        Server-->>-Client: ServerHello
      else Fallback
        Client-xServer: Abort
      end
      Server->>Server: Cleanup
  `;
  const parsed = parseSequenceDiagram(src);
  assert.equal(parsed.ok, true);

  let ops = 0;
  const noop = () => { ops++; };
  const mockCtx = {
    save: noop, restore: noop, translate: noop, scale: noop,
    beginPath: noop, closePath: noop, moveTo: noop, lineTo: noop,
    quadraticCurveTo: noop, arc: noop, fill: noop, stroke: noop,
    fillRect: noop, clip: noop, setLineDash: noop, fillText: noop
  };
  const layout = drawSequenceDiagramToCanvas(mockCtx, parsed.diagram, { isDark: true, shareMode: true });
  assert.ok(layout.width > 0 && layout.height > 0);
  assert.ok(ops > 80);
});

test('theme tokens match 12-color Morandi spec in both Light and Dark themes', () => {
  assert.equal(SEQ_PALETTE_LIGHT.length, 12);
  assert.equal(SEQ_PALETTE_DARK.length, 12);
  const expectedOrder = ['sky', 'emerald', 'indigo', 'amber', 'coral', 'teal', 'violet', 'sage', 'plum', 'rose', 'stone', 'slate'];
  assert.deepEqual(SEQ_PALETTE_LIGHT.map(p => p.key), expectedOrder);
  assert.deepEqual(SEQ_PALETTE_DARK.map(p => p.key), expectedOrder);
  assert.equal(SEQ_THEME_LIGHT.canvasBg, '#FAFCFF');
  assert.equal(SEQ_THEME_DARK.canvasBg, '#0E1525');
  assert.equal(SEQ_THEME_LIGHT.autonumberBg, '#2563EB');
  assert.equal(SEQ_THEME_DARK.autonumberBg, '#60A5FA');
});

test('Stage 2A markdown integration: closed SVG, streaming fallback, error fallback, theme cache isolation & selection noise', () => {
  const closedMd = '```mermaid\nsequenceDiagram\n  A->>B: Hello\n  B-->>A: World\n```';
  const lightHtml = renderMarkdown(closedMd, { isDark: false });
  const darkHtml = renderMarkdown(closedMd, { isDark: true });
  assert.ok(lightHtml.includes('class="md-seq-card"'));
  assert.ok(lightHtml.includes('data-seq-state="ready"'));
  assert.ok(lightHtml.includes('<svg '));
  assert.ok(lightHtml.includes('#FAFCFF'));
  assert.ok(darkHtml.includes('#0E1525'));
  assert.notEqual(lightHtml, darkHtml);

  // Streaming unclosed fence degrades silently without red error
  const streamingMd = '```mermaid\nsequenceDiagram\n  A->>B: Partial';
  const streamHtml = renderMarkdown(streamingMd, { isDark: false });
  assert.ok(streamHtml.includes('data-seq-state="streaming"'));
  assert.ok(streamHtml.includes('生成时序图中…'));

  // Invalid syntax degrades silently to source fallback
  const badMd = '```mermaid\nsequenceDiagram\n  loop Broken\n```';
  const badHtml = renderMarkdown(badMd, { isDark: false });
  assert.ok(badHtml.includes('data-seq-state="fallback"'));
  assert.ok(badHtml.includes('已回退源码'));

  // Non-sequence mermaid remains regular md-code-card
  const graphMd = '```mermaid\ngraph TD\n  A-->B\n```';
  const graphHtml = renderMarkdown(graphMd, { isDark: false });
  assert.ok(graphHtml.includes('class="md-code-card"'));

  // Noise selector includes sequence header and expand bar
  assert.ok(SELECTION_NOISE_SELECTOR.includes('.md-seq-header'));
  assert.ok(SELECTION_NOISE_SELECTOR.includes('.md-seq-expand-bar'));
});
