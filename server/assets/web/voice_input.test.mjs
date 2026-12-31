import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import {
  VOICE_STT_MAX_SEC,
  VOICE_STT_WARN_SEC,
  VOICE_STT_MAX_BYTES,
  VOICE_POLISH_MAX_RUNES,
  countUnicodeRunes,
  utf8ByteLength,
  isSecureAudioContext,
  normalizeVoiceStatus,
  computeVoiceUiAvailability,
  evaluatePolishEligibility,
  formatDictationTimer,
  validateAudioBlobForStt,
  insertTextAtCursor,
  mapVoiceApiError,
  createVoiceUndoManager,
  renderVoiceDictationBarHtml,
  renderVoicePolishPreviewHtml,
  renderVoiceUndoBarHtml
} from './voice_input.js';

const __dirname = path.dirname(fileURLToPath(import.meta.url));

test('capability detection gates mic & polish cleanly and degrades silently on missing/404 status', () => {
  assert.equal(isSecureAudioContext({ protocol: 'https:', hostname: 'app.ifly.qzz.io' }), true);
  assert.equal(isSecureAudioContext({ protocol: 'http:', hostname: '127.0.0.1' }), true);
  assert.equal(isSecureAudioContext({ protocol: 'http:', hostname: 'localhost' }), true);
  assert.equal(isSecureAudioContext({ protocol: 'http:', hostname: '192.168.1.20' }), false);

  const missingStatus = normalizeVoiceStatus(null);
  assert.deepEqual(missingStatus, { sttEnabled: false, sttProvider: '', polishEnabled: false, loaded: false });

  // Neither WebSpeech nor server STT -> mic hidden, polish still allowed if polish_enabled=true
  const availNoMic = computeVoiceUiAvailability(
    normalizeVoiceStatus({ stt_enabled: false, polish_enabled: true }),
    { isSecure: false, hasWebSpeech: false, hasMediaRecorder: false }
  );
  assert.equal(availNoMic.showDictate, false);
  assert.equal(availNoMic.dictateMode, 'none');
  assert.equal(availNoMic.showPolishBase, true);

  // WebSpeech unavailable, server stt_enabled=true + MediaRecorder on HTTPS -> media_recorder mode
  const availMedia = computeVoiceUiAvailability(
    normalizeVoiceStatus({ stt_enabled: true, stt_provider: 'openai_compatible', polish_enabled: true }),
    { isSecure: true, hasWebSpeech: false, hasMediaRecorder: true }
  );
  assert.equal(availMedia.showDictate, true);
  assert.equal(availMedia.dictateMode, 'media_recorder');

  // WebSpeech available on localhost -> webspeech mode with media_recorder fallback
  const availSpeech = computeVoiceUiAvailability(
    normalizeVoiceStatus({ stt_enabled: true, polish_enabled: false }),
    { isSecure: true, hasWebSpeech: true, hasMediaRecorder: true }
  );
  assert.equal(availSpeech.showDictate, true);
  assert.equal(availSpeech.dictateMode, 'webspeech');
  assert.equal(availSpeech.canFallbackMediaRecorder, true);
  assert.equal(availSpeech.showPolishBase, false);
});

test('polish eligibility enforces 15-rune threshold, 10-rune post-dictation threshold, and 2000-rune hard cap', () => {
  assert.equal(countUnicodeRunes('你好𠮷abc'), 6);
  assert.equal(utf8ByteLength('你好'), 6);

  // Disabled when polish_enabled is false
  assert.equal(evaluatePolishEligibility('这是一段超过十五个字的清晰需求文本描述', { polishEnabled: false }).visible, false);

  // Hidden under 15 runes during normal typing
  assert.equal(evaluatePolishEligibility('短文本不足十五个字', { polishEnabled: true }).visible, false);

  // Visible at >= 10 runes right after dictation
  const afterDict = evaluatePolishEligibility('帮我查下这个终端卡死原因', { polishEnabled: true, justDictated: true });
  assert.equal(afterDict.visible, true);
  assert.equal(afterDict.enabled, true);

  // Visible & enabled at >= 15 runes
  const normalOk = evaluatePolishEligibility('帮我看一下刚才终端卡死的问题，先跑单测确认下', { polishEnabled: true });
  assert.equal(normalOk.visible, true);
  assert.equal(normalOk.enabled, true);

  // Over 2000 runes -> visible but disabled with clear reason
  const tooLong = evaluatePolishEligibility('测'.repeat(VOICE_POLISH_MAX_RUNES + 1), { polishEnabled: true });
  assert.equal(tooLong.visible, true);
  assert.equal(tooLong.enabled, false);
  assert.equal(tooLong.tooLong, true);
  assert.ok(tooLong.reason.includes('2000'));
});

test('60s / 5MiB audio guards and 50s amber countdown timer behave strictly per contract', () => {
  assert.equal(VOICE_STT_MAX_SEC, 60);
  assert.equal(VOICE_STT_WARN_SEC, 50);
  assert.equal(VOICE_STT_MAX_BYTES, 5 * 1024 * 1024);

  const t12 = formatDictationTimer(12);
  assert.equal(t12.label, '00:12');
  assert.equal(t12.isAmberWarn, false);

  const t50 = formatDictationTimer(50);
  assert.equal(t50.label, '剩余 10s');
  assert.equal(t50.isAmberWarn, true);
  assert.equal(t50.remainingSec, 10);

  const t65 = formatDictationTimer(65);
  assert.equal(t65.label, '剩余 0s');
  assert.equal(t65.isAmberWarn, true);

  assert.equal(validateAudioBlobForStt(null).ok, false);
  assert.equal(validateAudioBlobForStt({ size: 0 }).ok, false);
  assert.equal(validateAudioBlobForStt({ size: 1024 }).ok, true);
  const big = validateAudioBlobForStt({ size: VOICE_STT_MAX_BYTES + 1 });
  assert.equal(big.ok, false);
  assert.equal(big.code, 'audio_too_large');
});

test('insertTextAtCursor inserts transcribed text without clobbering existing draft', () => {
  const res1 = insertTextAtCursor('原有前缀 后缀', 5, 5, '口述新增');
  assert.equal(res1.text, '原有前缀 口述新增后缀');
  assert.equal(res1.cursorPos, 9);

  const res2 = insertTextAtCursor('替换旧片段结束', 2, 5, '新内容');
  assert.equal(res2.text, '替换新内容结束');
  assert.equal(res2.cursorPos, 5);
});

test('mapVoiceApiError covers 422, 429, 503, 504, 400 invalid_audio_format and 404 no_undo_snapshot', () => {
  const e422 = mapVoiceApiError({ status: 422, code: 'forbidden_command' }, 'polish');
  assert.equal(e422.code, 'forbidden_command');
  assert.equal(e422.canRetry, false);
  assert.ok(e422.message.includes('拦截'));

  const e429 = mapVoiceApiError({ status: 429, code: 'rate_limited', data: { retry_after_sec: 18 } }, 'polish');
  assert.equal(e429.retryAfterSec, 18);
  assert.ok(e429.message.includes('18s'));

  const e503 = mapVoiceApiError({ status: 503, code: 'voice_llm_unavailable' }, 'polish');
  assert.equal(e503.hidePolish, true);

  const e504 = mapVoiceApiError({ status: 504, code: 'upstream_timeout' }, 'polish');
  assert.equal(e504.canRetry, true);
  assert.ok(e504.message.includes('12s'));

  const eAbort = mapVoiceApiError({ name: 'AbortError' }, 'stt');
  assert.equal(eAbort.canRetry, true);
  assert.ok(eAbort.message.includes('15s'));

  const eFmt = mapVoiceApiError({ status: 400, code: 'invalid_audio_format' }, 'stt');
  assert.equal(eFmt.canRetry, false);

  const eUndo = mapVoiceApiError({ status: 404, code: 'no_undo_snapshot' }, 'undo');
  assert.equal(eUndo.code, 'no_undo_snapshot');
});

test('renderers XSS-escape corrected_terms, raw/polished text, interim text and errors with zero bare emojis', () => {
  const dictHtml = renderVoiceDictationBarHtml({
    phase: 'recording',
    mode: 'media_recorder',
    elapsedSec: 52,
    interimText: '<img src=x onerror=alert(1)>'
  });
  assert.ok(dictHtml.includes('is-amber-warn'));
  assert.ok(dictHtml.includes('剩余 8s'));
  assert.ok(dictHtml.includes('&lt;img src=x onerror=alert(1)&gt;'));
  assert.ok(!dictHtml.includes('<img src=x'));

  const polishHtml = renderVoicePolishPreviewHtml({
    open: true,
    loading: false,
    style: 'structured',
    rawText: '原文 <script>alert(1)</script>',
    polishedText: '【目标】修复 <b>XSS</b> 漏洞',
    correctedTerms: ['winbuild', '<svg/onload=1>'],
    showRaw: true,
    canDirectSend: true
  });
  assert.ok(polishHtml.includes('&lt;script&gt;alert(1)&lt;/script&gt;'));
  assert.ok(polishHtml.includes('&lt;b&gt;XSS&lt;/b&gt;'));
  assert.ok(polishHtml.includes('&lt;svg/onload=1&gt;'));
  assert.ok(!polishHtml.includes('<script>'));
  assert.ok(polishHtml.includes('替换输入框'));
  assert.ok(polishHtml.includes('直接发送'));
  assert.ok(polishHtml.includes('保留原文'));

  // Offline/read-only mode hides direct send button
  const offlinePolishHtml = renderVoicePolishPreviewHtml({
    open: true,
    loading: false,
    style: 'concise',
    polishedText: '整理后内容',
    canDirectSend: false
  });
  assert.ok(!offlinePolishHtml.includes('data-polish-act="send"'));

  const undoHtml = renderVoiceUndoBarHtml({ label: '已替换 <tag>', busy: false });
  assert.ok(undoHtml.includes('&lt;tag&gt;'));
  assert.ok(undoHtml.includes('撤销更新'));

  const cancelPreviewHtml = renderVoiceDictationBarHtml({
    phase: 'recording',
    mode: 'webspeech',
    elapsedSec: 3,
    isPtt: true,
    cancelPreview: true
  });
  assert.ok(cancelPreviewHtml.includes('is-cancel-preview'));
  assert.ok(cancelPreviewHtml.includes('松开手指取消'));

  const emojiRe = /[\u{1F300}-\u{1FAFF}\u26A0\u26A1\u23F0\u23F3\u2728]/u;
  const voiceSrc = fs.readFileSync(path.join(__dirname, 'voice_input.js'), 'utf8');
  assert.ok(!emojiRe.test(voiceSrc), 'voice_input.js must contain zero bare color emojis');
});

test('createVoiceUndoManager handles local single-step undo, server SSE undo flag, and 10m TTL expiry', () => {
  const mgr = createVoiceUndoManager({ ttlMs: 1000 });
  const t0 = 10000;
  mgr.recordLocal('cid:abc', '原始口语草稿', { nowMs: t0 });
  assert.equal(mgr.getState('cid:abc', t0 + 500).hasLocal, true);

  // Consuming local returns previous text once, then clears
  assert.equal(mgr.consumeLocal('cid:abc', t0 + 500), '原始口语草稿');
  assert.equal(mgr.getState('cid:abc', t0 + 500), null);

  // Server SSE undo flag tracks independently and expires after TTL
  mgr.markServerUndo('cid:abc', true, { nowMs: t0 });
  assert.equal(mgr.getState('cid:abc', t0 + 999).serverAvailable, true);
  assert.equal(mgr.getState('cid:abc', t0 + 1001), null);
});
