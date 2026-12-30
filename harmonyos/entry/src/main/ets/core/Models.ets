export type ConnectionModeValue = 'relay' | 'tsnet' | 'direct';
export type P2PModeValue = 'auto' | 'lan_only' | 'off';

export const DEFAULT_OFFICIAL_RELAY_URL: string = 'wss://relay-term.ifly.qzz.io:18445/v1';
export const AUTH_BASE_URL: string = 'https://auth.ifly.qzz.io';
export const DEFAULT_HOSTNAME: string = 'iflyterm-harmony';
export const DEFAULT_LAUNCH_CMD: string = 'agy';
export const APP_VERSION_NAME: string = '0.9.0';
export const GITHUB_RELEASES_API: string = 'https://api.github.com/repos/kegechen/iflyterm/releases/latest';
export const GITHUB_RELEASES_PAGE: string = 'https://github.com/kegechen/iflyterm/releases/latest';

export function normalizeConnectionMode(raw: string): ConnectionModeValue {
  const v = raw.trim().toLowerCase();
  if (v === 'relay') {
    return 'relay';
  }
  if (v === 'direct') {
    return 'direct';
  }
  return 'tsnet';
}

export function connectionModeDisplayName(mode: ConnectionModeValue): string {
  if (mode === 'relay') {
    return '公网加密中转 (E2EE)';
  }
  if (mode === 'direct') {
    return '直连模式';
  }
  return '内置 Tailscale SDK';
}

export function normalizeP2PMode(raw: string): P2PModeValue {
  const v = raw.trim().toLowerCase();
  if (v === 'lan_only') {
    return 'lan_only';
  }
  if (v === 'off') {
    return 'off';
  }
  return 'auto';
}

export class HostProfile {
  id: string = '';
  name: string = '';
  osHint: string = '';
  mode: ConnectionModeValue = 'relay';
  relayUrl: string = '';
  relayNodeId: string = '';
  relayPcFp: string = '';
  relayDeviceId: string = '';
  relaySub: string = '';
  tsTargetAddr: string = '';
  tsTargetHost: string = '';
  tsHostname: string = DEFAULT_HOSTNAME;
  directUrl: string = '';
  launchCmd: string = DEFAULT_LAUNCH_CMD;
  launchArgs: string = '';
  launchCwd: string = '';
  lastUsedAt: number = 0;

  hasRelayConfigured(): boolean {
    return this.relayUrl.trim().length > 0 &&
      this.relayNodeId.trim().length === 32 &&
      this.relayPcFp.trim().length === 64;
  }

  hasServerConfigured(): boolean {
    if (this.mode === 'relay') {
      return this.hasRelayConfigured();
    }
    if (this.mode === 'tsnet') {
      return this.tsTargetAddr.trim().length > 0;
    }
    return this.directUrl.trim().length > 0;
  }

  osBadge(): string {
    const h = this.osHint.trim().toLowerCase();
    if (h === 'windows') {
      return 'Win';
    }
    if (h === 'darwin' || h === 'macos' || h === 'mac') {
      return 'Mac';
    }
    if (h === 'linux') {
      return 'Linux';
    }
    return 'PC';
  }

  shortSummary(): string {
    if (this.mode === 'relay') {
      const host = extractHostFromUrl(this.relayUrl);
      const label = host.length > 0 ? host : this.relayNodeId.slice(0, 10);
      return `中转 · ${label}`;
    }
    if (this.mode === 'tsnet') {
      const target = this.tsTargetHost.trim().length > 0 ? this.tsTargetHost : this.tsTargetAddr;
      return `TS · ${target}`;
    }
    return `直连 · ${this.directUrl}`;
  }
}

export class ParsedPair {
  mode: ConnectionModeValue = 'relay';
  targetAddr: string = '';
  targetHost: string = '';
  directUrl: string = '';
  relayUrl: string = '';
  nodeId: string = '';
  pcFp: string = '';
  pairCode: string = '';
  pairTicket: string = '';
  relayToken: string = '';
  pcName: string = '';
}

export class TsnetStatus {
  epoch: number = 0;
  mode: string = '';
  state: string = 'stopped';
  authUrl: string = '';
  tailscaleIp: string = '';
  hostname: string = '';
  proxyPort: number = 0;
  targetAddr: string = '';
  targetHost: string = '';
  scheme: string = '';
  dialAddr: string = '';
  relayUrl: string = '';
  nodeId: string = '';
  deviceId: string = '';
  deviceFp: string = '';
  pcFp: string = '';
  rttMs: number = 0;
  transportPath: string = '';
  p2pRttMs: number = 0;
  p2pNatType: string = '';
  p2pStunServer: string = '';
  p2pMode: string = '';
  lastError: string = '';
  lastLog: string = '';
}

export class RelayPairResult {
  ok: boolean = false;
  deviceId: string = '';
  pcName: string = '';
  deviceFp: string = '';
  relayPassport: string = '';
  errorCode: string = '';
  error: string = '';
}

export class RelayUnbindResult {
  ok: boolean = false;
  status: number = 0;
  wasBound: boolean = false;
  kickedSessions: number = 0;
  error: string = '';
}

export class RelayBindingEntry {
  nodeId: string = '';
  hostLabel: string = '';
  online: boolean = false;
  boundAt: number = 0;
  lastSeen: number = 0;
}

export class RelayBindingsResult {
  ok: boolean = false;
  status: number = 0;
  sub: string = '';
  tier: string = '';
  maxHosts: number = 0;
  bindings: RelayBindingEntry[] = [];
  error: string = '';
}

export class SignedAuthPostResult {
  ok: boolean = false;
  status: number = 0;
  body: string = '';
  code: string = '';
  error: string = '';
}

export class PassportMetaResult {
  ok: boolean = false;
  isPassport: boolean = false;
  isOfficial: boolean = false;
  sub: string = '';
  tier: string = '';
  scope: string = '';
  bindNode: string = '';
  maxHosts: number = 0;
  iat: number = 0;
  exp: number = 0;
  jti: string = '';
  expired: boolean = false;
  sigVerified: boolean = false;
  trustEnforced: boolean = false;
  error: string = '';
}

export class RelayDirectorySyncResult {
  ok: boolean = false;
  status: number = 0;
  serial: number = 0;
  expiresAt: number = 0;
  issuerCount: number = 0;
  nodeCount: number = 0;
  error: string = '';
}

export class RelayAccountEntry {
  sub: string = '';
  passport: string = '';
  tier: string = 'free';
  maxHosts: number = 3;
  iat: number = 0;
  exp: number = 0;
  jti: string = '';

  isExpired(nowSec: number = Math.floor(Date.now() / 1000)): boolean {
    return this.exp <= nowSec;
  }

  remainingDays(nowSec: number = Math.floor(Date.now() / 1000)): number {
    const diff = this.exp - nowSec;
    return diff > 0 ? Math.floor(diff / 86400) : 0;
  }
}

export class AuthOpResult {
  ok: boolean = false;
  account: RelayAccountEntry | null = null;
  code: string = '';
  error: string = '';
}

export class ProxyAuth {
  hostId: string = '';
  epoch: number = 0;
  port: number = 0;
  token: string = '';
}

export class ServerHealthInfo {
  ok: boolean = false;
  version: string = '';
  os: string = '';
  arch: string = '';
  hostname: string = '';
  error: string = '';
}

export class ReleaseCheckInfo {
  ok: boolean = false;
  latestTag: string = '';
  hasUpdate: boolean = false;
  releaseUrl: string = GITHUB_RELEASES_PAGE;
  hapDownloadUrl: string = '';
  notes: string = '';
  error: string = '';
}

export class DownloadRecord {
  id: string = '';
  fileName: string = '';
  url: string = '';
  localPath: string = '';
  state: string = 'running'; // running | done | failed
  receivedBytes: number = 0;
  totalBytes: number = 0;
  createdAt: number = 0;
  error: string = '';
}

// --- Safe ArkTS JSON parsing helpers ---

export function parseJsonRecord(raw: string): Record<string, Object> | null {
  try {
    const parsed: Object = JSON.parse(raw) as Object;
    if (parsed !== null && typeof parsed === 'object' && !Array.isArray(parsed)) {
      return parsed as Record<string, Object>;
    }
  } catch (_) {
  }
  return null;
}

export function getStr(rec: Record<string, Object> | null, key: string, fallback: string = ''): string {
  if (!rec) {
    return fallback;
  }
  const val: Object | undefined = rec[key];
  if (typeof val === 'string') {
    return val;
  }
  return fallback;
}

export function getNum(rec: Record<string, Object> | null, key: string, fallback: number = 0): number {
  if (!rec) {
    return fallback;
  }
  const val: Object | undefined = rec[key];
  if (typeof val === 'number' && !Number.isNaN(val)) {
    return val;
  }
  return fallback;
}

export function getBool(rec: Record<string, Object> | null, key: string, fallback: boolean = false): boolean {
  if (!rec) {
    return fallback;
  }
  const val: Object | undefined = rec[key];
  if (typeof val === 'boolean') {
    return val;
  }
  return fallback;
}

function extractAuthority(rawUrl: string): string {
  const trimmed = rawUrl.trim();
  const schemeIdx = trimmed.indexOf('://');
  if (schemeIdx <= 0) {
    return '';
  }
  const rest = trimmed.slice(schemeIdx + 3);
  let end = rest.length;
  for (let i = 0; i < rest.length; i++) {
    const ch = rest.charAt(i);
    if (ch === '/' || ch === '?' || ch === '#') {
      end = i;
      break;
    }
  }
  return rest.slice(0, end);
}

export function extractHostFromUrl(rawUrl: string): string {
  const authority = extractAuthority(rawUrl);
  if (authority.length === 0 || authority.indexOf('@') >= 0) {
    return '';
  }
  if (authority.startsWith('[')) {
    const closeIdx = authority.indexOf(']');
    if (closeIdx <= 1) {
      return '';
    }
    return authority.slice(1, closeIdx);
  }
  const colonIdx = authority.indexOf(':');
  return colonIdx >= 0 ? authority.slice(0, colonIdx) : authority;
}

export function isLowerHex(s: string, expectedLen: number): boolean {
  if (s.length !== expectedLen) {
    return false;
  }
  for (let i = 0; i < s.length; i++) {
    const ch = s.charCodeAt(i);
    const isDigit = ch >= 48 && ch <= 57;
    const isHexLower = ch >= 97 && ch <= 102;
    if (!isDigit && !isHexLower) {
      return false;
    }
  }
  return true;
}

export function sanitizeHostName(raw: string, maxLen: number = 48): string {
  let clean = raw.replace(/[\r\n\t]/g, ' ').trim();
  if (clean.length > maxLen) {
    clean = clean.slice(0, maxLen).trim();
  }
  return clean;
}

export function isValidHttpOrHttpsUrl(raw: string): boolean {
  const trimmed = raw.trim();
  if (!/^https?:\/\//i.test(trimmed) || /\s/.test(trimmed)) {
    return false;
  }
  const authority = extractAuthority(trimmed);
  if (authority.length === 0 || authority.indexOf('@') >= 0) {
    return false;
  }
  if (authority.startsWith('[')) {
    const closeIdx = authority.indexOf(']');
    if (closeIdx <= 1) {
      return false;
    }
    const after = authority.slice(closeIdx + 1);
    if (after.length > 0 && !/^:\d{1,5}$/.test(after)) {
      return false;
    }
    return true;
  }
  const colonIdx = authority.indexOf(':');
  if (colonIdx >= 0) {
    const hostPart = authority.slice(0, colonIdx);
    const portPart = authority.slice(colonIdx + 1);
    if (hostPart.length === 0 || !/^\d{1,5}$/.test(portPart)) {
      return false;
    }
    const portNum = Number.parseInt(portPart, 10);
    return portNum >= 1 && portNum <= 65535;
  }
  return authority.length > 0;
}

export function isPrivateCleartextHost(host: string): boolean {
  let h = host.trim().toLowerCase();
  if (h.startsWith('[') && h.endsWith(']')) {
    h = h.slice(1, h.length - 1);
  }
  if (h === 'localhost' || h === '127.0.0.1' || h === '::1' ||
    h.endsWith('.local') || h.endsWith('.ts.net')) {
    return true;
  }
  const parts = h.split('.');
  if (parts.length === 4) {
    const a = Number.parseInt(parts[0], 10);
    const b = Number.parseInt(parts[1], 10);
    const c = Number.parseInt(parts[2], 10);
    const d = Number.parseInt(parts[3], 10);
    if (Number.isNaN(a) || Number.isNaN(b) || Number.isNaN(c) || Number.isNaN(d)) {
      return false;
    }
    if (a < 0 || a > 255 || b < 0 || b > 255 || c < 0 || c > 255 || d < 0 || d > 255) {
      return false;
    }
    if (a === 10 || a === 127) {
      return true;
    }
    if (a === 192 && b === 168) {
      return true;
    }
    if (a === 172 && b >= 16 && b <= 31) {
      return true;
    }
    if (a === 100 && b >= 64 && b <= 127) {
      return true;
    }
  }
  return false;
}

export function generateSimpleId(prefix: string = 'h'): string {
  const ts = Date.now().toString(36);
  const rand = Math.floor(Math.random() * 0x7fffffff).toString(36);
  const rand2 = Math.floor(Math.random() * 0x7fffffff).toString(36);
  return `${prefix}_${ts}_${rand}${rand2}`.slice(0, 32);
}

export function isNewerSemver(latestTag: string, currentVersion: string): boolean {
  const parseCore = (raw: string): number[] | null => {
    let s = raw.trim();
    if (s.startsWith('v') || s.startsWith('V')) {
      s = s.slice(1);
    }
    const plusIdx = s.indexOf('+');
    if (plusIdx >= 0) {
      s = s.slice(0, plusIdx);
    }
    const dashIdx = s.indexOf('-');
    if (dashIdx >= 0) {
      s = s.slice(0, dashIdx);
    }
    const parts = s.split('.');
    if (parts.length !== 3) {
      return null;
    }
    const nums: number[] = [];
    for (let i = 0; i < 3; i++) {
      if (!/^\d+$/.test(parts[i])) {
        return null;
      }
      nums.push(Number.parseInt(parts[i], 10));
    }
    return nums;
  };

  const latestClean = latestTag.trim();
  const hasPrerelease = latestClean.indexOf('-') >= 0;
  if (hasPrerelease) {
    return false;
  }
  const latestNums = parseCore(latestClean);
  const curNums = parseCore(currentVersion);
  if (!latestNums || !curNums) {
    return false;
  }
  for (let i = 0; i < 3; i++) {
    if (latestNums[i] > curNums[i]) {
      return true;
    }
    if (latestNums[i] < curNums[i]) {
      return false;
    }
  }
  return false;
}

export function parseQueryParams(rawUri: string): Map<string, string> {
  const out = new Map<string, string>();
  const qIdx = rawUri.indexOf('?');
  if (qIdx < 0) {
    return out;
  }
  let query = rawUri.slice(qIdx + 1);
  const hashIdx = query.indexOf('#');
  if (hashIdx >= 0) {
    query = query.slice(0, hashIdx);
  }
  const pairs = query.split('&');
  for (let i = 0; i < pairs.length; i++) {
    const pair = pairs[i];
    if (pair.length === 0) {
      continue;
    }
    const eq = pair.indexOf('=');
    const rawKey = eq >= 0 ? pair.slice(0, eq) : pair;
    const rawVal = eq >= 0 ? pair.slice(eq + 1) : '';
    try {
      const k = decodeURIComponent(rawKey.replace(/\+/g, ' '));
      const v = decodeURIComponent(rawVal.replace(/\+/g, ' '));
      if (!out.has(k)) {
        out.set(k, v);
      }
    } catch (_) {
      if (!out.has(rawKey)) {
        out.set(rawKey, rawVal);
      }
    }
  }
  return out;
}
