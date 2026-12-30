import { fileIo as fs } from '@kit.CoreFileKit';
import { http } from '@kit.NetworkKit';
import { cryptoFramework } from '@kit.CryptoArchitectureKit';
import { util } from '@kit.ArkTS';
import { DiagLogStore } from './DiagLogStore';
import { SecureAssetStore } from './SecureAssetStore';
import {
  AUTH_BASE_URL,
  AuthOpResult,
  DEFAULT_OFFICIAL_RELAY_URL,
  getNum,
  getStr,
  parseJsonRecord,
  parseQueryParams,
  RelayAccountEntry
} from './Models';
import { TsnetBridge } from './TsnetBridge';

interface PendingPkceSession {
  codeVerifier: string;
  codeChallenge: string;
  mobileNonce: string;
  expiresAtMs: number;
}

interface StoredAccountItem {
  tier: string;
  max_hosts: number;
  iat: number;
  exp: number;
  jti: string;
}

interface PassportsRoot {
  primary_sub: string;
  accounts: Record<string, StoredAccountItem>;
}

const PKCE_TTL_MS = 5 * 60 * 1000;
const USER_CODE_RE = /^[A-Z2-9]{4}-[A-Z2-9]{4}$/;

class RelayAccountStoreImpl {
  private filesDir: string = '';
  private primarySub: string = '';
  private accounts: Map<string, RelayAccountEntry> = new Map<string, RelayAccountEntry>();
  private pendingPkce: PendingPkceSession | null = null;
  private officialUrlCache: Map<string, boolean> = new Map<string, boolean>();

  private passportAlias(sub: string): string {
    return `iflyterm_acct_pp_${sub}`;
  }

  init(filesDir: string): void {
    this.filesDir = filesDir;
    this.load();
  }

  private storePath(): string {
    const dir = `${this.filesDir}/relay-account`;
    try {
      if (!fs.accessSync(dir)) {
        fs.mkdirSync(dir, true);
      }
    } catch (_) {
      try {
        fs.mkdirSync(dir, true);
      } catch (_) {
      }
    }
    return `${dir}/passports.json`;
  }

  private load(): void {
    this.accounts.clear();
    this.primarySub = '';
    const path = this.storePath();
    try {
      if (!fs.accessSync(path)) {
        return;
      }
      const txt = fs.readTextSync(path);
      const root = parseJsonRecord(txt);
      if (!root) {
        return;
      }
      this.primarySub = getStr(root, 'primary_sub', '').trim();
      let migratedLegacyPlaintext = false;
      const accVal: Object | undefined = root['accounts'];
      if (accVal && typeof accVal === 'object' && !Array.isArray(accVal)) {
        const accRec = accVal as Record<string, Object>;
        const keys = Object.keys(accRec);
        for (let i = 0; i < keys.length; i++) {
          const sub = keys[i].trim();
          const itemObj: Object | undefined = accRec[sub];
          if (itemObj && typeof itemObj === 'object' && !Array.isArray(itemObj)) {
            const itemRec = itemObj as Record<string, Object>;
            let passport = SecureAssetStore.getSecret(this.passportAlias(sub));
            const legacyPassport = getStr(itemRec, 'passport', '').trim();
            if (legacyPassport.startsWith('ift1.')) {
              if (passport.length === 0) {
                passport = legacyPassport;
                if (SecureAssetStore.putSecret(this.passportAlias(sub), passport)) {
                  migratedLegacyPlaintext = true;
                }
              } else {
                migratedLegacyPlaintext = true;
              }
            }
            if (sub.length > 0 && passport.startsWith('ift1.')) {
              const entry = new RelayAccountEntry();
              entry.sub = sub;
              entry.passport = passport;
              entry.tier = getStr(itemRec, 'tier', 'free');
              entry.maxHosts = getNum(itemRec, 'max_hosts', 3);
              entry.iat = getNum(itemRec, 'iat', 0);
              entry.exp = getNum(itemRec, 'exp', 0);
              entry.jti = getStr(itemRec, 'jti', '');
              this.accounts.set(sub, entry);
            }
          }
        }
      }
      if (this.primarySub.length === 0 || !this.accounts.has(this.primarySub)) {
        const first = this.accounts.keys().next();
        this.primarySub = first.done ? '' : first.value;
      }
      if (migratedLegacyPlaintext) {
        this.persist();
      }
    } catch (e) {
      DiagLogStore.log('RelayAccount', `load failed: ${String(e)}`);
    }
  }

  private persist(): void {
    const dst = this.storePath();
    const tmp = `${dst}.tmp.${Date.now()}`;
    let fd: fs.File | null = null;
    try {
      const accObj: Record<string, StoredAccountItem> = {};
      this.accounts.forEach((entry: RelayAccountEntry, sub: string) => {
        SecureAssetStore.putSecret(this.passportAlias(sub), entry.passport);
        accObj[sub] = {
          tier: entry.tier,
          max_hosts: entry.maxHosts,
          iat: entry.iat,
          exp: entry.exp,
          jti: entry.jti
        };
      });
      const root: PassportsRoot = {
        primary_sub: this.primarySub,
        accounts: accObj
      };
      fd = fs.openSync(tmp, fs.OpenMode.CREATE | fs.OpenMode.WRITE_ONLY | fs.OpenMode.TRUNC);
      fs.writeSync(fd.fd, JSON.stringify(root));
      fs.fsyncSync(fd.fd);
      fs.closeSync(fd.fd);
      fd = null;
      fs.renameSync(tmp, dst);
    } catch (e) {
      DiagLogStore.log('RelayAccount', `persist failed: ${String(e)}`);
      if (fd !== null) {
        try {
          fs.closeSync(fd.fd);
        } catch (_) {
        }
      }
      try {
        if (fs.accessSync(tmp)) {
          fs.unlinkSync(tmp);
        }
      } catch (_) {
      }
    }
  }

  isOfficialRelayUrl(stateDir: string, relayUrl: string): boolean {
    const trimmed = relayUrl.trim();
    if (trimmed.length === 0) {
      return false;
    }
    const cacheKey = `${stateDir}|${trimmed.toLowerCase()}`;
    const cached = this.officialUrlCache.get(cacheKey);
    if (cached !== undefined) {
      return cached;
    }
    let result = false;
    try {
      result = TsnetBridge.parsePassport('', stateDir, trimmed, '').isOfficial;
    } catch (_) {
      result = trimmed.toLowerCase() === DEFAULT_OFFICIAL_RELAY_URL;
    }
    this.officialUrlCache.set(cacheKey, result);
    return result;
  }

  clearOfficialUrlCache(): void {
    this.officialUrlCache.clear();
  }

  getAccount(sub: string): RelayAccountEntry | null {
    const found = this.accounts.get(sub.trim());
    return found ? found : null;
  }

  getPrimaryAccount(): RelayAccountEntry | null {
    if (this.primarySub.length > 0) {
      const found = this.accounts.get(this.primarySub);
      if (found) {
        return found;
      }
    }
    const first = this.accounts.values().next();
    return first.done ? null : first.value;
  }

  listAccounts(): RelayAccountEntry[] {
    const out: RelayAccountEntry[] = [];
    this.accounts.forEach((entry: RelayAccountEntry) => {
      out.push(entry);
    });
    return out;
  }

  upsertAccount(entry: RelayAccountEntry): RelayAccountEntry {
    this.accounts.set(entry.sub, entry);
    if (this.primarySub.length === 0) {
      this.primarySub = entry.sub;
    }
    this.persist();
    return entry;
  }

  removeAccount(sub: string): void {
    SecureAssetStore.removeSecret(this.passportAlias(sub));
    this.accounts.delete(sub);
    if (this.primarySub === sub) {
      const first = this.accounts.keys().next();
      this.primarySub = first.done ? '' : first.value;
    }
    this.persist();
  }

  /**
   * Strictly validates https://auth.ifly.qzz.io/authorize?code=XXXX-YYYY
   */
  parseAuthorizeQrCode(raw: string): string | null {
    const trimmed = raw.trim();
    if (!/^https:\/\/auth\.ifly\.qzz\.io(?::443)?\/authorize\?code=[A-Za-z0-9-]+$/i.test(trimmed)) {
      return null;
    }
    const params = parseQueryParams(trimmed);
    const code = (params.get('code') || '').trim().toUpperCase();
    return USER_CODE_RE.test(code) ? code : null;
  }

  private toBase64Url(bytes: Uint8Array): string {
    const helper = new util.Base64Helper();
    const b64 = helper.encodeToStringSync(bytes);
    return b64.replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/g, '');
  }

  private toHex(bytes: Uint8Array): string {
    let out = '';
    for (let i = 0; i < bytes.length; i++) {
      out += bytes[i].toString(16).padStart(2, '0');
    }
    return out;
  }

  async createMobilePkceLoginUrl(): Promise<string> {
    const rand = cryptoFramework.createRandom();
    const verifierBlob = await rand.generateRandom(32);
    const nonceBlob = await rand.generateRandom(16);
    const verifier = this.toBase64Url(verifierBlob.data);
    const mobileNonce = this.toHex(nonceBlob.data);

    const md = cryptoFramework.createMd('SHA256');
    const encoder = new util.TextEncoder();
    const verifierBytes = encoder.encodeInto(verifier);
    await md.update({ data: verifierBytes });
    const digest = await md.digest();
    const challenge = this.toBase64Url(digest.data);

    this.pendingPkce = {
      codeVerifier: verifier,
      codeChallenge: challenge,
      mobileNonce: mobileNonce,
      expiresAtMs: Date.now() + PKCE_TTL_MS
    };
    return `${AUTH_BASE_URL}/mobile/start?code_challenge=${encodeURIComponent(challenge)}&mobile_nonce=${mobileNonce}`;
  }

  consumePendingPkceForNonce(receivedNonce: string): string | null {
    const cur = this.pendingPkce;
    if (!cur) {
      return null;
    }
    if (Date.now() > cur.expiresAtMs) {
      this.pendingPkce = null;
      return null;
    }
    const a = cur.mobileNonce;
    const b = receivedNonce.trim().toLowerCase();
    if (a.length === 0 || a.length !== b.length) {
      return null;
    }
    let diff = 0;
    for (let i = 0; i < a.length; i++) {
      diff = diff | (a.charCodeAt(i) ^ b.charCodeAt(i));
    }
    if (diff !== 0) {
      return null;
    }
    this.pendingPkce = null;
    return cur.codeVerifier;
  }

  private async verifyIssuedPassport(bodyText: string, stateDir: string): Promise<RelayAccountEntry | null> {
    const rec = parseJsonRecord(bodyText);
    const passport = getStr(rec, 'passport', '').trim();
    if (!passport.startsWith('ift1.')) {
      return null;
    }
    let meta = TsnetBridge.parsePassport(passport, stateDir, DEFAULT_OFFICIAL_RELAY_URL, '');
    if (!meta.trustEnforced || (!meta.ok && !meta.sigVerified && meta.isPassport)) {
      await TsnetBridge.syncRelayDirectory(stateDir, '');
      meta = TsnetBridge.parsePassport(passport, stateDir, DEFAULT_OFFICIAL_RELAY_URL, '');
    }
    if (!meta.ok || !meta.trustEnforced || !meta.sigVerified ||
      meta.scope !== 'full' || meta.expired || meta.sub.trim().length === 0) {
      return null;
    }
    const entry = new RelayAccountEntry();
    entry.sub = meta.sub;
    entry.passport = passport;
    entry.tier = meta.tier;
    entry.maxHosts = meta.maxHosts;
    entry.iat = meta.iat;
    entry.exp = meta.exp;
    entry.jti = meta.jti;
    return entry;
  }

  private async postJson(url: string, bodyJson: string): Promise<HttpPostResult> {
    const client = http.createHttp();
    const headers: Record<string, string> = {
      'Content-Type': 'application/json; charset=utf-8'
    };
    try {
      const resp = await client.request(url, {
        method: http.RequestMethod.POST,
        header: headers,
        extraData: bodyJson,
        connectTimeout: 8000,
        readTimeout: 12000,
        expectDataType: http.HttpDataType.STRING
      });
      const text = typeof resp.result === 'string' ? resp.result : '';
      return { ok: resp.responseCode >= 200 && resp.responseCode < 300, status: resp.responseCode, body: text, error: '' };
    } catch (e) {
      return { ok: false, status: 0, body: '', error: String(e) };
    } finally {
      client.destroy();
    }
  }

  async exchangeMobilePkce(
    stateDir: string,
    exchange: string,
    codeVerifier: string,
    mobileNonce: string
  ): Promise<AuthOpResult> {
    const payloadObj: PkceExchangePayload = {
      exchange: exchange,
      code_verifier: codeVerifier,
      mobile_nonce: mobileNonce
    };
    const payload = JSON.stringify(payloadObj);
    const res = await this.postJson(`${AUTH_BASE_URL}/v1/auth/mobile/exchange`, payload);
    const out = new AuthOpResult();
    if (!res.ok) {
      const errRec = parseJsonRecord(res.body);
      out.code = getStr(errRec, 'code', '');
      out.error = getStr(errRec, 'error', res.error.length > 0 ? res.error : `登录交换失败 (HTTP ${res.status})`);
      return out;
    }
    const entry = await this.verifyIssuedPassport(res.body, stateDir);
    if (!entry) {
      out.error = '服务端返回通行证校验失败';
      return out;
    }
    this.upsertAccount(entry);
    out.ok = true;
    out.account = entry;
    return out;
  }

  async redeemInviteCode(stateDir: string, code: string): Promise<AuthOpResult> {
    const payloadObj: InviteRedeemPayload = { code: code.trim() };
    const payload = JSON.stringify(payloadObj);
    const res = await this.postJson(`${AUTH_BASE_URL}/v1/auth/invite/redeem`, payload);
    const out = new AuthOpResult();
    if (!res.ok) {
      const errRec = parseJsonRecord(res.body);
      out.code = getStr(errRec, 'code', '');
      out.error = getStr(errRec, 'error', res.error.length > 0 ? res.error : `邀请码兑换失败 (HTTP ${res.status})`);
      return out;
    }
    const entry = await this.verifyIssuedPassport(res.body, stateDir);
    if (!entry) {
      out.error = '服务端返回通行证校验失败';
      return out;
    }
    this.upsertAccount(entry);
    out.ok = true;
    out.account = entry;
    return out;
  }

  async approveDeviceByApp(sub: string, userCode: string): Promise<AuthOpResult> {
    const out = new AuthOpResult();
    const acc = this.getAccount(sub);
    if (!acc) {
      out.error = `未找到账号 ${sub}`;
      return out;
    }
    if (acc.isExpired()) {
      out.error = '通行证已过期，请先刷新续期';
      return out;
    }
    const bodyObj: ApproveDevicePayload = { user_code: userCode };
    const body = JSON.stringify(bodyObj);
    const res = await TsnetBridge.signedAuthPost(AUTH_BASE_URL, '/v1/auth/device/approve-by-app', body, acc.passport);
    if (res.ok) {
      out.ok = true;
      out.account = acc;
      return out;
    }
    out.code = res.code;
    out.error = res.error.length > 0 ? res.error : `批准失败 (HTTP ${res.status})`;
    return out;
  }

  async refreshAccount(stateDir: string, sub: string): Promise<AuthOpResult> {
    const out = new AuthOpResult();
    const acc = this.getAccount(sub);
    if (!acc) {
      out.error = `未找到账号 ${sub}`;
      return out;
    }
    let res = await TsnetBridge.signedAuthPost(AUTH_BASE_URL, '/v1/auth/refresh', '{}', acc.passport);
    if (!res.ok) {
      const ar = await TsnetBridge.signedAuthPost(AUTH_BASE_URL, '/v1/auth/auto-renew', '{}', acc.passport);
      if (ar.ok) {
        res = ar;
      }
    }
    if (!res.ok) {
      out.code = res.code;
      out.error = res.error.length > 0 ? res.error : `刷新失败 (HTTP ${res.status})`;
      return out;
    }
    const entry = await this.verifyIssuedPassport(res.body, stateDir);
    if (!entry || entry.sub !== acc.sub) {
      out.error = '刷新返回的通行证校验失败';
      return out;
    }
    this.upsertAccount(entry);
    out.ok = true;
    out.account = entry;
    return out;
  }
}

interface PkceExchangePayload {
  exchange: string;
  code_verifier: string;
  mobile_nonce: string;
}

interface InviteRedeemPayload {
  code: string;
}

interface ApproveDevicePayload {
  user_code: string;
}

interface HttpPostResult {
  ok: boolean;
  status: number;
  body: string;
  error: string;
}

export const RelayAccountStore = new RelayAccountStoreImpl();
