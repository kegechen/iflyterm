// Pure validation & rune-counting helpers for session role editor fields,
// strictly aligned with server/agy_role.go (maxRolePromptRunes=1200, maxRoleExtraRunes=800, role_limit_exceeded).

export const ROLE_PROMPT_MAX_RUNES = 1200;
export const ROLE_EXTRA_MAX_RUNES = 800;

// Mirror server/agy_role.go stripANSISequences + sanitizeRoleMultiline so frontend rune counts
// match backend utf8.RuneCountInString(sanitizeRoleMultiline(...)) 1:1.
const ANSI_CSI_RE = /\x1b\[[0-?]*[ -/]*[@-~]/g;
const ANSI_OSC_RE = /\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)/g;
const ANSI_ESC_RE = /\x1b[@-Z\\-_]/g;
const ROLE_CTRL_RE = /[\x00-\x08\x0b\x0c\x0e-\x1f\x7f-\x9f]+/g;
// Exact Go unicode.IsSpace set (intentionally excludes U+FEFF BOM to match strings.TrimSpace 1:1).
const GO_SPACE_CLASS = '\\t\\n\\v\\f\\r \\u0085\\u00a0\\u1680\\u2000-\\u200a\\u2028\\u2029\\u202f\\u205f\\u3000';
const GO_TRIM_START_RE = new RegExp('^[' + GO_SPACE_CLASS + ']+');
const GO_TRIM_END_RE = new RegExp('[' + GO_SPACE_CLASS + ']+$');

export function trimGoSpace(s) {
  return String(s == null ? '' : s).replace(GO_TRIM_START_RE, '').replace(GO_TRIM_END_RE, '');
}

export function sanitizeRoleMultiline(raw) {
  let s = String(raw == null ? '' : raw);
  if (s.indexOf('\x1b') >= 0) {
    // Strictly match server/agy_role.go stripANSISequences order: OSC -> CSI -> ESC.
    s = s.replace(ANSI_OSC_RE, '').replace(ANSI_CSI_RE, '').replace(ANSI_ESC_RE, '');
  }
  if (s.indexOf('\r') >= 0) {
    s = s.replace(/\r\n/g, '\n').replace(/\r/g, '\n');
  }
  if (ROLE_CTRL_RE.test(s)) {
    ROLE_CTRL_RE.lastIndex = 0;
    s = s.replace(ROLE_CTRL_RE, '');
  }
  return trimGoSpace(s);
}

export function countRoleRunes(raw) {
  const s = sanitizeRoleMultiline(raw);
  let count = 0;
  for (let i = 0; i < s.length; i++) {
    const code = s.charCodeAt(i);
    if (code >= 0xd800 && code <= 0xdbff && i + 1 < s.length) {
      const next = s.charCodeAt(i + 1);
      if (next >= 0xdc00 && next <= 0xdfff) i++;
    }
    count++;
  }
  return count;
}

export function evaluateRoleFieldLimit(field, raw, maxRunes) {
  const limit = Number(maxRunes) || (field === 'prompt' ? ROLE_PROMPT_MAX_RUNES : ROLE_EXTRA_MAX_RUNES);
  const label = field === 'prompt' ? '角色提示词' : '附加临时约束';
  const count = countRoleRunes(raw);
  const overflow = Math.max(0, count - limit);
  const over = overflow > 0;
  const counterText = over
    ? (count + '/' + limit + '（超出 ' + overflow + ' 字）')
    : (count + '/' + limit);
  const errorText = over
    ? (label + '超出字数上限（' + count + '/' + limit + '，超出 ' + overflow + ' 字），请精简后再保存')
    : '';
  return {
    field,
    label,
    count,
    maxRunes: limit,
    overflow,
    over,
    counterText,
    errorText
  };
}

export function validateRoleTextLimits(promptRaw, extraRaw) {
  const prompt = evaluateRoleFieldLimit('prompt', promptRaw, ROLE_PROMPT_MAX_RUNES);
  const extra = evaluateRoleFieldLimit('extra', extraRaw, ROLE_EXTRA_MAX_RUNES);
  const firstViolation = prompt.over ? prompt : (extra.over ? extra : null);
  return {
    ok: !firstViolation,
    prompt,
    extra,
    firstViolation
  };
}

export function formatRoleLimitExceededMessage(errData) {
  if (!errData || errData.code !== 'role_limit_exceeded') return '';
  if (typeof errData.error === 'string' && errData.error.trim()) {
    return errData.error.trim() + '，请精简后再保存';
  }
  const field = errData.field === 'prompt' ? 'prompt' : 'extra';
  const label = field === 'prompt' ? '角色提示词' : '附加临时约束';
  const maxRunes = Number(errData.max_runes || (field === 'prompt' ? ROLE_PROMPT_MAX_RUNES : ROLE_EXTRA_MAX_RUNES));
  const att = Number(errData.attempted_runes || 0);
  const ov = Number(errData.overflow_runes || Math.max(0, att - maxRunes));
  return label + '超出字数上限（' + att + '/' + maxRunes + '，超出 ' + ov + ' 字），请精简后再保存';
}
