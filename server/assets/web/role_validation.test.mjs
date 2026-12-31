import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';

import {
  ROLE_PROMPT_MAX_RUNES,
  ROLE_EXTRA_MAX_RUNES,
  sanitizeRoleMultiline,
  countRoleRunes,
  evaluateRoleFieldLimit,
  validateRoleTextLimits,
  formatRoleLimitExceededMessage
} from './role_validation.js';

test('counts Unicode runes consistently with Go utf8.RuneCountInString(sanitizeRoleMultiline)', () => {
  // Surrogate-pair emoji / CJK ext-B counts as 1 rune, CRLF normalized to LF, Go unicode.IsSpace trimmed
  assert.equal(countRoleRunes('  你好\r\n世界🚀  '), 6);
  assert.equal(countRoleRunes('𠮷'), 1); // CJK Extension B (U+20BB7) = 1 rune
  assert.equal(countRoleRunes('👨‍👩‍👧‍👦'), 7); // ZWJ family emoji = 7 Unicode code points (matches Go utf8.RuneCountInString)
  assert.equal(sanitizeRoleMultiline('\x1b[31m红线\x1b[0m\r\n\t约束\x00'), '红线\n\t约束');
  assert.equal(countRoleRunes('a'.repeat(1200) + '   \r\n'), 1200);

  // Blocking #2 regression: OSC -> CSI -> ESC order matches Go stripANSISequences
  // Nested CSI inside OSC breaks the OSC pattern ([^\x07\x1b]*), leaving '0;' + 1200*'a' after stripping CSI & \x07.
  const oscNestedCsi = '\x1b]0;' + 'a'.repeat(1200) + '\x1b[0m\x07';
  assert.equal(countRoleRunes(oscNestedCsi), 1202);
  assert.equal(evaluateRoleFieldLimit('prompt', oscNestedCsi, 1200).over, true);

  // Blocking #3 regression: Go strings.TrimSpace does NOT trim U+FEFF BOM
  const bomPayload = '\x00\uFEFF' + 'a'.repeat(1200);
  assert.equal(countRoleRunes(bomPayload), 1201);
  assert.equal(evaluateRoleFieldLimit('prompt', bomPayload, 1200).over, true);

  // Pure ANSI / control chars collapse to 0 runes
  assert.equal(countRoleRunes('\x1b[31m\x1b[0m\x00\x07  '), 0);
});

test('evaluates prompt (1200) and extra_constraints (800) limits without truncating user input', () => {
  const exactPrompt = '测'.repeat(ROLE_PROMPT_MAX_RUNES);
  const exactExtra = '约'.repeat(ROLE_EXTRA_MAX_RUNES);
  const okRes = validateRoleTextLimits(exactPrompt, exactExtra);
  assert.equal(okRes.ok, true);
  assert.equal(okRes.prompt.over, false);
  assert.equal(okRes.prompt.counterText, '1200/1200');
  assert.equal(okRes.prompt.errorText, '');
  assert.equal(okRes.extra.over, false);
  assert.equal(okRes.extra.counterText, '800/800');
  assert.equal(okRes.firstViolation, null);

  const overPrompt = '测'.repeat(1235);
  const overExtra = '约'.repeat(812);
  const failBoth = validateRoleTextLimits(overPrompt, overExtra);
  assert.equal(failBoth.ok, false);
  assert.equal(failBoth.prompt.over, true);
  assert.equal(failBoth.prompt.overflow, 35);
  assert.equal(failBoth.prompt.counterText, '1235/1200（超出 35 字）');
  assert.ok(failBoth.prompt.errorText.includes('角色提示词超出字数上限（1235/1200，超出 35 字）'));
  assert.equal(failBoth.extra.over, true);
  assert.equal(failBoth.extra.overflow, 12);
  assert.equal(failBoth.extra.counterText, '812/800（超出 12 字）');
  assert.equal(failBoth.firstViolation.field, 'prompt');

  const failExtraOnly = validateRoleTextLimits('合法提示词', overExtra);
  assert.equal(failExtraOnly.ok, false);
  assert.equal(failExtraOnly.firstViolation.field, 'extra');
  assert.ok(failExtraOnly.firstViolation.errorText.includes('附加临时约束超出字数上限（812/800，超出 12 字）'));
});

test('formats backend role_limit_exceeded structured error payload cleanly', () => {
  assert.equal(formatRoleLimitExceededMessage(null), '');
  assert.equal(formatRoleLimitExceededMessage({ code: 'other_err', error: 'ignored' }), '');

  const msgWithServerText = formatRoleLimitExceededMessage({
    code: 'role_limit_exceeded',
    field: 'prompt',
    max_runes: 1200,
    attempted_runes: 1250,
    overflow_runes: 50,
    error: '角色提示词超出字数上限（1250/1200，超出 50 字）'
  });
  assert.equal(msgWithServerText, '角色提示词超出字数上限（1250/1200，超出 50 字），请精简后再保存');

  const msgFallback = formatRoleLimitExceededMessage({
    code: 'role_limit_exceeded',
    field: 'extra',
    max_runes: 800,
    attempted_runes: 805,
    overflow_runes: 5
  });
  assert.equal(msgFallback, '附加临时约束超出字数上限（805/800，超出 5 字），请精简后再保存');
});

test('app.js role editor removes maxlength & silent truncateRunes for prompt(1200) and extra_constraints(800)', () => {
  const appSrc = fs.readFileSync(new URL('./app.js', import.meta.url), 'utf8');
  assert.equal(appSrc.includes('id="rolePromptInput" maxlength='), false);
  assert.equal(appSrc.includes('id="roleExtraInput" maxlength='), false);
  assert.equal(/truncateRunes\([^)]*,\s*(?:1200|800)\s*\)/.test(appSrc), false);
  assert.ok(appSrc.includes('validateRoleTextLimits'));
  assert.ok(appSrc.includes('role_limit_exceeded'));

  // Blocking #1 regression: server/web.go embed + explicit allowlist must register role_validation.js
  const webGoSrc = fs.readFileSync(new URL('../../web.go', import.meta.url), 'utf8');
  assert.ok(webGoSrc.includes('assets/web/role_validation.js'));
  assert.ok(webGoSrc.includes('"role_validation.js"'));
});

test('sanitizeRoleMultiline & validateRoleTextLimits stay linear (< 50ms) on 64KB adversarial inputs', () => {
  const payloads = [
    '\x1b]'.repeat(16000) + '红线',
    '\x1b['.repeat(16000) + 'm约束',
    '测'.repeat(65536)
  ];
  for (const s of payloads) {
    const t0 = performance.now();
    const res = validateRoleTextLimits(s, s);
    const dt = performance.now() - t0;
    assert.ok(dt < 50, `64KB input took too long: ${dt.toFixed(1)}ms`);
    assert.equal(res.prompt.count >= 0, true);
  }
});
