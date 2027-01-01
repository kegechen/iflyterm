import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import {
  SF_SVG_SESSION_FILES,
  SF_SVG_FILE_DOC,
  SF_SVG_FILE_CODE,
  SF_SVG_LOCATE_MSG,
  SF_SVG_IMAGE,
  SF_SVG_BROKEN_IMAGE,
  SF_SVG_SEARCH,
  SF_SVG_REFRESH,
  isMarkdownFileItem,
  middleTruncateFilename,
  highlightFilenameHtml,
  classifyTimeBucket,
  groupSessionFilesByTime,
  formatSessionFileTime,
  getSourceKindBadge,
  mergeSessionFilesPage,
  normalizeSessionFilesCounts,
  isSessionFilesUnsupportedError,
  computeAroundSeqBannerState,
  renderSessionFilesTabsHtml,
  renderSessionFilesGridHtml,
  renderSessionFilesListHtml,
  renderSessionFilesFooterHtml,
  renderSessionFilesEmptyOrErrorHtml,
  SessionFilesController
} from './session_files.js';
import { createInitialStore, mergeChatFrame } from './store.js';

const __dirname = path.dirname(fileURLToPath(import.meta.url));

test('middleTruncateFilename preserves full extension for long filenames and handles edge cases', () => {
  assert.equal(middleTruncateFilename('short.md', 30), 'short.md');
  const longMd = 'voice_barge_in_voiceprint_architecture_design_final.md';
  const truncMd = middleTruncateFilename(longMd, 28);
  assert.ok(truncMd.length <= 28, 'must fit maxLen: ' + truncMd);
  assert.ok(truncMd.endsWith('.md'), 'must strictly preserve .md extension: ' + truncMd);
  assert.ok(truncMd.includes('…'), 'must insert middle ellipsis');

  const longKt = 'SessionFilesBottomSheetGalleryRecyclerAdapter.kt';
  const truncKt = middleTruncateFilename(longKt, 24);
  assert.ok(truncKt.endsWith('.kt'), 'must strictly preserve .kt extension: ' + truncKt);

  const noExt = middleTruncateFilename('very_long_filename_without_extension_here', 20);
  assert.ok(noExt.length <= 20 && noExt.includes('…'));
});

test('highlightFilenameHtml highlights exact, multi-token, dotless ext, and fuzzy subsequence safely against XSS', () => {
  const xssName = '<img src=x onerror=alert(1)>_arch.md';
  const html = highlightFilenameHtml(xssName, 'arch .md', { maxLen: 60 });
  assert.ok(!html.includes('<img'), 'must escape raw HTML tags');
  assert.ok(!html.includes('onerror=alert(1)>'), 'must escape closing angle brackets');
  // Adjacent ranges ("arch" + ".md") merge cleanly into a single <mark>
  assert.match(html, /<mark class="sf-hl">arch\.md<\/mark>/);

  // Separated multi-token highlights produce distinct <mark> spans
  const sep = highlightFilenameHtml('voice_arch_v2.md', 'voice .md', { maxLen: 40 });
  assert.match(sep, /<mark class="sf-hl">voice<\/mark>/);
  assert.match(sep, /<mark class="sf-hl">\.md<\/mark>/);

  // Dotless extension token "md" highlights "md" in ".md"
  const dotless = highlightFilenameHtml('design.md', 'md');
  assert.match(dotless, /\.<mark class="sf-hl">md<\/mark>/);

  // Compact fuzzy subsequence "vbi" highlights ordered chars in voice_barge_in.md
  const fuzzy = highlightFilenameHtml('voice_barge_in.md', 'vbi', { maxLen: 40 });
  assert.match(fuzzy, /<mark class="sf-hl">v<\/mark>/);
  assert.match(fuzzy, /<mark class="sf-hl">b<\/mark>/);
  assert.match(fuzzy, /<mark class="sf-hl">i<\/mark>/);
});

test('groupSessionFilesByTime buckets today/week/earlier and disables grouping when query is active', () => {
  const now = new Date(2027, 0, 10, 15, 30, 0).getTime(); // 2027-01-10 15:30 local
  const todayItem = { id: 'sf_1', name: 'a.md', latest_at: new Date(2027, 0, 10, 9, 0, 0).toISOString() };
  const weekItem = { id: 'sf_2', name: 'b.go', latest_at: new Date(2027, 0, 7, 12, 0, 0).toISOString() };
  const oldItem = { id: 'sf_3', name: 'c.png', mtime_ms: new Date(2026, 11, 20, 10, 0, 0).getTime() };

  assert.equal(classifyTimeBucket(todayItem, now), 'today');
  assert.equal(classifyTimeBucket(weekItem, now), 'week');
  assert.equal(classifyTimeBucket(oldItem, now), 'earlier');
  assert.equal(formatSessionFileTime(todayItem, now), '09:00');
  assert.equal(formatSessionFileTime(weekItem, now), '01-07');
  assert.equal(formatSessionFileTime(oldItem, now), '2026-12-20');

  const grouped = groupSessionFilesByTime([todayItem, weekItem, oldItem], { query: '', nowMs: now });
  assert.deepEqual(grouped.map(g => g.label), ['今天', '近 7 天', '更早']);

  // Search active: preserve relevance order with no time headers
  const searched = groupSessionFilesByTime([oldItem, todayItem], { query: '.md', nowMs: now });
  assert.equal(searched.length, 1);
  assert.equal(searched[0].label, '');
  assert.deepEqual(searched[0].items.map(i => i.id), ['sf_3', 'sf_1']);
});

test('mergeSessionFilesPage deduplicates across pages on offset drift and supports reset', () => {
  const p1 = [
    { id: 'sf_1', path: '/a/1.md', latest_seq: 100 },
    { id: 'sf_2', path: '/a/2.go', latest_seq: 90 }
  ];
  const p2 = [
    { id: 'sf_2', path: '/a/2.go', latest_seq: 90 }, // duplicate due to new message shifting offset
    { id: 'sf_3', path: '/a/3.png', latest_seq: 80 }
  ];
  const merged = mergeSessionFilesPage(p1, p2, { reset: false });
  assert.deepEqual(merged.map(x => x.id), ['sf_1', 'sf_2', 'sf_3']);

  const resetMerged = mergeSessionFilesPage(merged, [{ id: 'sf_9', path: '/z.md', latest_seq: 200 }], { reset: true });
  assert.deepEqual(resetMerged.map(x => x.id), ['sf_9']);
});

test('Session Files HTML renderers cover MD badge, unavailable states, image grid, cross-tab search hint, and 404 fallback', () => {
  assert.equal(isMarkdownFileItem({ ext: '.md', name: 'README.md' }), true);
  assert.equal(isMarkdownFileItem({ ext: '.mdx', name: 'doc.mdx' }), true);
  assert.equal(isMarkdownFileItem({ ext: '.go', name: 'main.go' }), false);

  assert.equal(getSourceKindBadge({ source_kind: 'user_upload' }).label, '发送');
  assert.equal(getSourceKindBadge({ source_kind: 'tool_write' }).label, '生成');
  assert.equal(getSourceKindBadge({ source_kind: 'astudio_attachment' }).label, '云端附件');
  assert.equal(getSourceKindBadge({ source_kind: 'message_ref' }).label, '提及');

  const tabsHtml = renderSessionFilesTabsHtml({ all: 42, image: 14, doc: 12, code: 11, other: 5 }, 'doc');
  assert.match(tabsHtml, /data-sf-cat="doc"[^>]*aria-selected="true"|aria-selected="true"[^>]*data-sf-cat="doc"/);
  assert.match(tabsHtml, />12</);

  const items = [
    {
      id: 'sf_md',
      path: '/repo/docs/arch.md',
      display_path: 'docs/arch.md',
      name: 'arch.md',
      ext: '.md',
      category: 'doc',
      size_bytes: 18420,
      exists: true,
      downloadable: true,
      source_kind: 'tool_write',
      latest_seq: 412,
      occurrence_count: 3
    },
    {
      id: 'sf_del',
      path: '/repo/tmp/gone.go',
      display_path: 'tmp/<script>x</script>.go',
      name: 'gone.go',
      ext: '.go',
      category: 'code',
      exists: false,
      downloadable: false,
      source_kind: 'tool_read',
      latest_seq: 88
    }
  ];
  const listHtml = renderSessionFilesListHtml(items, { query: '' });
  assert.match(listHtml, /sf-md-badge[^>]*>MD</);
  assert.match(listHtml, /出现 3 次/);
  assert.match(listHtml, /is-unavailable/);
  assert.match(listHtml, /原文件已移除/);
  assert.ok(!listHtml.includes('<script>x</script>'), 'must XSS-escape display_path');
  assert.match(listHtml, /data-sf-act="locate" data-sf-seq="412"/);

  const gridHtml = renderSessionFilesGridHtml([
    { id: 'sf_img1', path: '/repo/a.png', name: 'a.png', ext: '.png', category: 'image', exists: true, downloadable: true, latest_seq: 50 },
    { id: 'sf_img2', path: '/repo/b.png', name: 'b.png', ext: '.png', category: 'image', exists: false, downloadable: false, latest_seq: 40 }
  ]);
  assert.match(gridHtml, /sf-img-grid/);
  assert.match(gridHtml, /sf-img-missing/);
  assert.match(gridHtml, /data-sf-act="locate" data-sf-seq="50"/);

  // Cross-tab match guidance
  const crossHtml = renderSessionFilesEmptyOrErrorHtml({
    query: '.md',
    category: 'image',
    counts: { all: 6, image: 0, doc: 6, code: 0, other: 0 }
  });
  assert.match(crossHtml, /全部文件中有 6 个匹配项/);
  assert.match(crossHtml, /data-sf-act="switch-all"/);

  // 404 unsupported fallback
  const unsupHtml = renderSessionFilesEmptyOrErrorHtml({ unsupported: true });
  assert.match(unsupHtml, /暂不支持会话文件汇总/);

  // Footer remaining count
  const footMore = renderSessionFilesFooterHtml({ hasMore: true, total: 42, loadedCount: 30 });
  assert.match(footMore, /显示更多（剩余 12 项）/);
  const footEnd = renderSessionFilesFooterHtml({ hasMore: false, total: 12, loadedCount: 12 });
  assert.match(footEnd, /已展示全部 12 个文件/);
});

test('SessionFilesController generation guard prevents stale cross-session response overwrite', async () => {
  const origFetch = globalThis.fetch;
  let resolveFirst;
  let fetchCount = 0;
  globalThis.fetch = (url, opts) => {
    fetchCount++;
    if (fetchCount === 1) {
      return new Promise(resolve => {
        resolveFirst = () => resolve({
          ok: true,
          status: 200,
          text: async () => JSON.stringify({
            ok: true,
            counts: { all: 1, image: 0, doc: 1, code: 0, other: 0 },
            total: 1,
            has_more: false,
            items: [{ id: 'stale_from_sess_A', name: 'stale_A.md', category: 'doc', latest_seq: 10 }]
          })
        });
      });
    }
    return Promise.resolve({
      ok: true,
      status: 200,
      text: async () => JSON.stringify({
        ok: true,
        counts: { all: 1, image: 0, doc: 0, code: 1, other: 0 },
        total: 1,
        has_more: false,
        items: [{ id: 'fresh_from_sess_B', name: 'fresh_B.go', category: 'code', latest_seq: 99 }]
      })
    });
  };

  try {
    let sessGen = 1;
    let curTarget = { conversationId: 'conv-A', boundPid: 100 };
    const ctrl = new SessionFilesController({
      mountEl: null,
      getSessionGen: () => sessGen
    });
    ctrl.active = true;
    ctrl.getTarget = () => curTarget;
    ctrl.lastSessionKey = 'conv-A|100';

    const pA = ctrl._loadPage({ reset: true, showSkeleton: true });
    // User switches to conv-B before conv-A responds
    sessGen = 2;
    curTarget = { conversationId: 'conv-B', boundPid: 200 };
    ctrl.resetForSessionChange();
    await new Promise(r => setTimeout(r, 20));
    // Now resolve stale conv-A response
    if (resolveFirst) resolveFirst();
    await pA;

    assert.deepEqual(ctrl.items.map(i => i.id), ['fresh_from_sess_B']);
    assert.equal(ctrl.counts.code, 1);
    assert.equal(ctrl.counts.doc, 0);
  } finally {
    globalThis.fetch = origFetch;
  }
});

test('P1-3: SessionFilesController.stop() resets loading flags so restarting same session reloads cleanly', async () => {
  const origFetch = globalThis.fetch;
  let calls = 0;
  globalThis.fetch = (url, opts) => {
    calls++;
    if (calls === 1) {
      return new Promise((resolve, reject) => {
        if (opts && opts.signal) {
          opts.signal.addEventListener('abort', () => {
            const err = new Error('aborted');
            err.name = 'AbortError';
            reject(err);
          }, { once: true });
        }
      });
    }
    return Promise.resolve({
      ok: true,
      status: 200,
      text: async () => JSON.stringify({
        ok: true,
        counts: { all: 2, image: 0, doc: 2, code: 0, other: 0 },
        total: 2,
        has_more: false,
        items: [
          { id: 'sf_r1', name: 'reloaded_1.md', category: 'doc', latest_seq: 20 },
          { id: 'sf_r2', name: 'reloaded_2.md', category: 'doc', latest_seq: 18 }
        ]
      })
    });
  };

  try {
    const target = () => ({ conversationId: 'conv-same', boundPid: 300 });
    const ctrl = new SessionFilesController({
      mountEl: null,
      getSessionGen: () => 1
    });
    ctrl.start(target);
    assert.equal(ctrl.loading, true);

    // User switches away to another workbench tab mid-load
    ctrl.stop();
    assert.equal(ctrl.loading, false, 'stop() must reset loading flag');
    assert.equal(ctrl.loadingMore, false, 'stop() must reset loadingMore flag');
    assert.equal(ctrl.searching, false, 'stop() must reset searching flag');

    // User switches back to files tab for the exact same session -> must reload cleanly (not stuck on skeleton)
    ctrl.start(target);
    await new Promise(r => setTimeout(r, 30));
    assert.equal(calls, 2);
    assert.equal(ctrl.loading, false);
    assert.deepEqual(ctrl.items.map(i => i.id), ['sf_r1', 'sf_r2']);
  } finally {
    globalThis.fetch = origFetch;
  }
});

test('around_seq banner state and mergeChatFrame protect deep-history window from live WS tail pollution', () => {
  const store = createInitialStore();
  store.active.conversationId = 'conv-deep';

  assert.equal(computeAroundSeqBannerState(store.active).visible, false);

  mergeChatFrame(store.active, {
    type: 'around_seq',
    conversation_id: 'conv-deep',
    window_mode: 'around_seq',
    anchor_seq: 120,
    has_more_older: true,
    has_more_newer: true,
    items: [
      { seq: 118, role: 'user', content: 'old question' },
      { seq: 120, role: 'assistant', content: 'target answer' },
      { seq: 122, role: 'assistant', content: 'follow-up' }
    ]
  });

  const banner = computeAroundSeqBannerState(store.active);
  assert.equal(banner.visible, true);
  assert.equal(banner.anchorSeq, 120);
  assert.match(banner.text, /#120/);

  // Live WS tail arrives at seq=600 while viewing history window -> must NOT pollute items or request gap backfill
  const wsRes = mergeChatFrame(store.active, {
    type: 'tail',
    conversation_id: 'conv-deep',
    run_state: 'running',
    items: [{ seq: 600, role: 'assistant', content: 'live msg' }]
  });
  assert.equal(wsRes.needsGapBackfill, false);
  assert.deepEqual(store.active.items.map(i => i.seq), [118, 120, 122]);
  assert.equal(store.active.runState, 'running');

  // Clicking "回到最新" or jumping from around_seq to a near-tail seq (server returns window_mode="tail")
  // MUST force tail reset cleanly without leaving a gap or keeping WS live deltas frozen.
  mergeChatFrame(store.active, {
    type: 'snapshot',
    forceTailReset: true,
    conversation_id: 'conv-deep',
    window_mode: 'tail',
    has_more: true,
    has_more_newer: false,
    items: [{ seq: 599, role: 'user', content: 'latest q' }, { seq: 600, role: 'assistant', content: 'live msg' }]
  });
  assert.equal(store.active.windowMode, 'tail');
  assert.equal(store.active.hasMoreNewer, false);
  assert.equal(computeAroundSeqBannerState(store.active).visible, false);
  assert.deepEqual(store.active.items.map(i => i.seq), [599, 600]);

  // After returning to tail mode, subsequent live WS tail deltas resume merging normally.
  mergeChatFrame(store.active, {
    type: 'tail',
    conversation_id: 'conv-deep',
    items: [{ seq: 601, role: 'assistant', content: 'next live msg' }]
  });
  assert.deepEqual(store.active.items.map(i => i.seq), [599, 600, 601]);
});

test('Session Files hygiene: 4 monochrome 24x24 SVGs, zero bare color emojis, and server/web.go embed allowlist registered', () => {
  const svgs = [
    SF_SVG_SESSION_FILES,
    SF_SVG_FILE_DOC,
    SF_SVG_FILE_CODE,
    SF_SVG_LOCATE_MSG,
    SF_SVG_IMAGE,
    SF_SVG_BROKEN_IMAGE,
    SF_SVG_SEARCH,
    SF_SVG_REFRESH
  ];
  for (const svg of svgs) {
    assert.match(svg, /^<svg\b[^>]*viewBox="0 0 24 24"[^>]*aria-hidden="true">/);
  }
  const colorEmojiRe = /[\u{1F300}-\u{1FAFF}]/u;
  const sfCode = fs.readFileSync(path.join(__dirname, 'session_files.js'), 'utf8');
  assert.equal(colorEmojiRe.test(sfCode), false, 'session_files.js must not contain bare color emojis');

  // Verify server/web.go embeds & allowlists session_files.js
  const webGoPath = path.resolve(__dirname, '..', '..', 'web.go');
  const webGo = fs.readFileSync(webGoPath, 'utf8');
  assert.ok(webGo.includes('assets/web/session_files.js'), 'server/web.go //go:embed must include session_files.js');
  assert.ok(webGo.includes('"session_files.js":'), 'server/web.go webChatAssetTypes must allowlist session_files.js');
});

test('P1-5: SessionFilesController distinguishes legacy 404/501 unsupported from structured business 404 and preserves items on pagination 404', async () => {
  assert.equal(isSessionFilesUnsupportedError({ status: 501, message: 'Not Implemented' }), true);
  assert.equal(isSessionFilesUnsupportedError({ status: 404, message: '404 page not found' }), true);
  assert.equal(isSessionFilesUnsupportedError({ status: 404, message: '读取对话日志失败', data: { error: '读取对话日志失败' } }), false);
  assert.equal(isSessionFilesUnsupportedError({ status: 404, message: 'conversation not found', data: { code: 'not_found' } }), false);
  assert.equal(isSessionFilesUnsupportedError({ status: 500, message: 'internal error' }), false);

  const origFetch = globalThis.fetch;
  try {
    // Case 1: Structured business 404 on initial load -> retryable error, NOT unsupported
    globalThis.fetch = async () => ({
      ok: false,
      status: 404,
      text: async () => JSON.stringify({ error: '读取对话日志失败' })
    });
    const ctrlBiz = new SessionFilesController({ mountEl: null, getSessionGen: () => 1 });
    ctrlBiz.active = true;
    ctrlBiz.getTarget = () => ({ conversationId: 'conv-biz-404', boundPid: 10 });
    await ctrlBiz._loadPage({ reset: true, showSkeleton: true });
    assert.equal(ctrlBiz.unsupported, false, 'business JSON 404 must not mark server unsupported');
    assert.equal(ctrlBiz.error, '读取对话日志失败');

    // Case 2: Go default 404 page not found on initial load -> marks unsupported=true
    globalThis.fetch = async () => ({
      ok: false,
      status: 404,
      text: async () => '404 page not found\n'
    });
    const ctrlOld = new SessionFilesController({ mountEl: null, getSessionGen: () => 1 });
    ctrlOld.active = true;
    ctrlOld.getTarget = () => ({ conversationId: 'conv-old', boundPid: 11 });
    await ctrlOld._loadPage({ reset: true, showSkeleton: true });
    assert.equal(ctrlOld.unsupported, true, 'Go default 404 page not found on reset must set unsupported');
    assert.equal(ctrlOld.error, '');

    // Case 3: 404 on pagination (reset=false) -> must NEVER set unsupported or wipe page-1 items
    let calls = 0;
    const toasts = [];
    globalThis.fetch = async () => {
      calls++;
      if (calls === 1) {
        return {
          ok: true,
          status: 200,
          text: async () => JSON.stringify({
            ok: true,
            counts: { all: 2, image: 0, doc: 2, code: 0, other: 0 },
            total: 2,
            has_more: true,
            items: [{ id: 'sf_p1', name: 'page1.md', category: 'doc', latest_seq: 10 }]
          })
        };
      }
      return {
        ok: false,
        status: 404,
        text: async () => '404 page not found\n'
      };
    };
    const ctrlPage = new SessionFilesController({
      mountEl: null,
      getSessionGen: () => 1,
      onToast: m => toasts.push(m)
    });
    ctrlPage.active = true;
    ctrlPage.getTarget = () => ({ conversationId: 'conv-page', boundPid: 12 });
    await ctrlPage._loadPage({ reset: true, showSkeleton: true });
    assert.deepEqual(ctrlPage.items.map(i => i.id), ['sf_p1']);

    await ctrlPage._loadPage({ reset: false, showSkeleton: false });
    assert.equal(ctrlPage.unsupported, false, 'pagination 404 must not flip unsupported=true');
    assert.deepEqual(ctrlPage.items.map(i => i.id), ['sf_p1'], 'pagination 404 must preserve page-1 items');
    assert.equal(toasts.length, 1);
  } finally {
    globalThis.fetch = origFetch;
  }
});
