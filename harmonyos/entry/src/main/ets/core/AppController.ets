import { bundleManager, common } from '@kit.AbilityKit';
import { deviceInfo } from '@kit.BasicServicesKit';
import { http } from '@kit.NetworkKit';
import { webview } from '@kit.ArkWeb';
import { DiagLogStore } from './DiagLogStore';
import { HostStore } from './HostStore';
import { RelayAccountStore } from './RelayAccountStore';
import { TsnetBridge } from './TsnetBridge';
import {
  APP_VERSION_NAME,
  DEFAULT_HOSTNAME,
  DEFAULT_OFFICIAL_RELAY_URL,
  DownloadRecord,
  extractHostFromUrl,
  generateSimpleId,
  getBool,
  getStr,
  GITHUB_RELEASES_API,
  GITHUB_RELEASES_PAGE,
  HostProfile,
  isLowerHex,
  isNewerSemver,
  isPrivateCleartextHost,
  isValidHttpOrHttpsUrl,
  normalizeP2PMode,
  ParsedPair,
  parseJsonRecord,
  parseQueryParams,
  ProxyAuth,
  ReleaseCheckInfo,
  RelayAccountEntry,
  sanitizeHostName,
  ServerHealthInfo,
  TsnetStatus
} from './Models';

export interface PairExecResult {
  ok: boolean;
  host: HostProfile | null;
  message: string;
}

export interface UpgradeExecResult {
  ok: boolean;
  message: string;
}

export type AppStateListener = () => void;
export type IncomingUriListener = (uri: string) => void;

interface UpgradePayload {
  manual: boolean;
}

const LOCAL_TOKEN_HEADER = 'X-TailTerm-Local-Token';

class AppControllerImpl {
  private ctx: common.UIAbilityContext | null = null;
  private initialized: boolean = false;
  private activeEpoch: number = 1;
  private proxyAuth: ProxyAuth = new ProxyAuth();
  private lastStatus: TsnetStatus = new TsnetStatus();
  private pairingBusy: boolean = false;
  private lastPairError: string = '';
  private pollTimer: number = -1;
  private tunnelChain: Promise<void> = Promise.resolve();
  private stateListeners: Set<AppStateListener> = new Set<AppStateListener>();
  private incomingUriListeners: Set<IncomingUriListener> = new Set<IncomingUriListener>();
  private pendingIncomingUri: string = '';
  private downloads: DownloadRecord[] = [];
  private appVersionName: string = APP_VERSION_NAME;

  init(ctx: common.UIAbilityContext): void {
    this.ctx = ctx;
    if (this.initialized) {
      return;
    }
    this.initialized = true;
    try {
      const info = bundleManager.getBundleInfoForSelfSync(bundleManager.BundleFlag.GET_BUNDLE_INFO_DEFAULT);
      if (info && info.versionName && info.versionName.trim().length > 0) {
        this.appVersionName = info.versionName.trim();
      }
    } catch (_) {
    }
    HostStore.init(ctx);
    RelayAccountStore.init(ctx.filesDir);
    TsnetBridge.registerNetworkWatcher();
    TsnetBridge.setP2PMode(normalizeP2PMode(HostStore.getP2PMode()));
    TsnetBridge.setForeground(true);

    const active = HostStore.getActiveHost();
    DiagLogStore.log('App', `init hosts=${HostStore.listHosts().length} active=${active ? active.name : '(none)'}`);

    if (active && active.hasServerConfigured()) {
      this.enqueueTunnelTask(() => this.startTunnelForHost(active, this.activeEpoch, ''));
    }
    this.syncRelayDirectoryAsync();
    this.startStatusPolling();
  }

  private enqueueTunnelTask(task: () => Promise<void>): Promise<void> {
    const next = this.tunnelChain.then(task, task);
    this.tunnelChain = next.catch((e: Object) => {
      DiagLogStore.log('Tunnel', `serial task error: ${String(e)}`);
    });
    return next;
  }

  getContext(): common.UIAbilityContext | null {
    return this.ctx;
  }

  addStateListener(fn: AppStateListener): void {
    this.stateListeners.add(fn);
  }

  removeStateListener(fn: AppStateListener): void {
    this.stateListeners.delete(fn);
  }

  private notifyStateChanged(): void {
    this.stateListeners.forEach((fn: AppStateListener) => {
      try {
        fn();
      } catch (_) {
      }
    });
  }

  addIncomingUriListener(fn: IncomingUriListener): void {
    this.incomingUriListeners.add(fn);
    if (this.pendingIncomingUri.length > 0) {
      const uri = this.pendingIncomingUri;
      this.pendingIncomingUri = '';
      fn(uri);
    }
  }

  removeIncomingUriListener(fn: IncomingUriListener): void {
    this.incomingUriListeners.delete(fn);
  }

  dispatchIncomingUri(rawUri: string): void {
    const trimmed = rawUri.trim();
    if (trimmed.length === 0) {
      return;
    }
    DiagLogStore.log('DeepLink', `incoming uri received`);
    if (this.incomingUriListeners.size === 0) {
      this.pendingIncomingUri = trimmed;
      return;
    }
    this.incomingUriListeners.forEach((fn: IncomingUriListener) => {
      try {
        fn(trimmed);
      } catch (_) {
      }
    });
  }

  onForeground(): void {
    TsnetBridge.setForeground(true);
    TsnetBridge.syncSystemInterfaces();
    TsnetBridge.notifyNetworkChangeEx('foreground');
    this.startStatusPolling();
    this.refreshStatusNow();
  }

  onBackground(): void {
    TsnetBridge.setForeground(false);
    this.stopStatusPolling();
  }

  getAppVersionName(): string {
    return this.appVersionName;
  }

  destroy(): void {
    this.stopStatusPolling();
    TsnetBridge.setForeground(false);
    TsnetBridge.unregisterNetworkWatcher();
    this.stateListeners.clear();
    this.incomingUriListeners.clear();
    TsnetBridge.stop().catch((_: Object) => {});
  }

  getCurrentEpoch(): number {
    return this.activeEpoch;
  }

  getStatus(): TsnetStatus {
    return this.lastStatus;
  }

  getProxyAuth(): ProxyAuth {
    return this.proxyAuth;
  }

  isPairingBusy(): boolean {
    return this.pairingBusy;
  }

  getLastPairError(): string {
    return this.lastPairError;
  }

  listDownloads(): DownloadRecord[] {
    return this.downloads.slice();
  }

  addOrUpdateDownload(record: DownloadRecord): void {
    const copy = new DownloadRecord();
    copy.id = record.id;
    copy.fileName = record.fileName;
    copy.url = record.url;
    copy.localPath = record.localPath;
    copy.state = record.state;
    copy.receivedBytes = record.receivedBytes;
    copy.totalBytes = record.totalBytes;
    copy.createdAt = record.createdAt;
    copy.error = record.error;

    const nextList: DownloadRecord[] = [];
    let replaced = false;
    for (let i = 0; i < this.downloads.length; i++) {
      if (this.downloads[i].id === copy.id) {
        nextList.push(copy);
        replaced = true;
      } else {
        nextList.push(this.downloads[i]);
      }
    }
    if (!replaced) {
      nextList.unshift(copy);
    }
    this.downloads = nextList;
    this.notifyStateChanged();
  }

  private startStatusPolling(): void {
    if (this.pollTimer >= 0) {
      return;
    }
    this.pollTimer = setInterval(() => {
      this.refreshStatusNow();
    }, 1500);
  }

  private stopStatusPolling(): void {
    if (this.pollTimer >= 0) {
      clearInterval(this.pollTimer);
      this.pollTimer = -1;
    }
  }

  refreshStatusNow(): void {
    try {
      const st = TsnetBridge.getStatus();
      this.lastStatus = st;
      this.notifyStateChanged();
    } catch (_) {
    }
  }

  private syncRelayDirectoryAsync(): void {
    const dir = HostStore.getRelayStateDir();
    TsnetBridge.syncRelayDirectory(dir, '').then((res) => {
      if (res.ok) {
        RelayAccountStore.clearOfficialUrlCache();
      }
      DiagLogStore.log('RelayDir', `sync ok=${res.ok} serial=${res.serial} nodes=${res.nodeCount} err=${res.error}`);
    }).catch((e: Object) => {
      DiagLogStore.log('RelayDir', `sync err=${String(e)}`);
    });
  }

  parsePairUri(raw: string): ParsedPair | null {
    const text = raw.trim();
    if (text.length === 0) {
      return null;
    }
    const lower = text.toLowerCase();
    if (!lower.startsWith('iflyterm://') &&
      !lower.startsWith('tailterm://') &&
      !lower.startsWith('agychat://')) {
      return null;
    }
    const params = parseQueryParams(text);
    const modeParam = (params.get('mode') || '').trim().toLowerCase();

    if (modeParam === 'relay') {
      const relayUrl = (params.get('relay') || '').trim();
      const nodeId = (params.get('node') || '').trim().toLowerCase();
      const pcFp = (params.get('fp') || '').trim().toLowerCase();
      const code = (params.get('code') || '').trim().toLowerCase();
      const pt = (params.get('pt') || '').trim();
      const rt = (params.get('rt') || '').trim();
      const name = sanitizeHostName(params.get('name') || '', 64);

      if (!relayUrl.toLowerCase().startsWith('wss://')) {
        return null;
      }
      if (!isLowerHex(nodeId, 32) || !isLowerHex(pcFp, 64)) {
        return null;
      }
      if (code.length > 0 && !isLowerHex(code, 32)) {
        return null;
      }
      // Security: never accept ift1 passport via rt=
      if (pt.length === 0 && rt.toLowerCase().startsWith('ift1.')) {
        return null;
      }
      const p = new ParsedPair();
      p.mode = 'relay';
      p.relayUrl = relayUrl;
      p.nodeId = nodeId;
      p.pcFp = pcFp;
      p.pairCode = code;
      p.pairTicket = pt;
      p.relayToken = pt.length > 0 ? '' : rt;
      p.pcName = name;
      return p;
    }

    const addr = (params.get('addr') || '').trim();
    const host = (params.get('host') || '').trim();
    const direct = (params.get('direct') || '').trim();
    if (addr.length === 0 && direct.length === 0) {
      return null;
    }
    if (direct.length > 0 && !isValidHttpOrHttpsUrl(direct)) {
      return null;
    }
    if (addr.indexOf('://') >= 0 && !isValidHttpOrHttpsUrl(addr)) {
      return null;
    }
    let cleanAddr = addr;
    if (cleanAddr.toLowerCase().startsWith('http://')) {
      cleanAddr = cleanAddr.slice(7);
    } else if (cleanAddr.toLowerCase().startsWith('https://')) {
      cleanAddr = cleanAddr.slice(8);
    }
    let resolvedDirect = direct;
    if (resolvedDirect.length === 0) {
      if (addr.toLowerCase().startsWith('http://') || addr.toLowerCase().startsWith('https://')) {
        resolvedDirect = addr;
      } else if (host.length > 0) {
        const colonIdx = cleanAddr.indexOf(':');
        const portPart = colonIdx >= 0 ? cleanAddr.slice(colonIdx + 1) : '7681';
        resolvedDirect = `https://${host}:${portPart}`;
      } else {
        resolvedDirect = `http://${cleanAddr}`;
      }
    }
    if (!isValidHttpOrHttpsUrl(resolvedDirect)) {
      return null;
    }
    const p = new ParsedPair();
    p.mode = addr.length > 0 ? 'tsnet' : 'direct';
    p.targetAddr = addr;
    p.targetHost = host;
    p.directUrl = resolvedDirect;
    return p;
  }

  private clearWebStateForSwitch(): void {
    try {
      webview.WebCookieManager.clearAllCookiesSync();
    } catch (_) {
    }
  }

  async switchActiveHost(targetHostId: string, forceRestart: boolean = false, tsAuthKey: string = ''): Promise<void> {
    const prevId = HostStore.getActiveHostId();
    const target = targetHostId.trim().length > 0 ? HostStore.setActiveHostId(targetHostId) : null;
    const effectiveId = target ? target.id : '';
    if (!forceRestart && prevId === effectiveId && effectiveId.length > 0 && this.activeEpoch > 1) {
      return;
    }
    this.activeEpoch += 1;
    const epoch = this.activeEpoch;
    this.proxyAuth = new ProxyAuth();
    this.lastPairError = '';
    this.clearWebStateForSwitch();
    DiagLogStore.log('HostSwitch', `epoch=${epoch} from=${prevId} to=${effectiveId}`);
    this.notifyStateChanged();

    if (target && target.hasServerConfigured()) {
      await this.enqueueTunnelTask(() => this.startTunnelForHost(target, epoch, tsAuthKey));
    } else {
      await this.enqueueTunnelTask(async () => {
        if (epoch !== this.activeEpoch) {
          return;
        }
        await TsnetBridge.stop();
        this.refreshStatusNow();
      });
    }
  }

  private resolveEffectiveRelayToken(host: HostProfile): string {
    const stateDir = HostStore.getRelayStateDir();
    if (host.relaySub.trim().length > 0 && RelayAccountStore.isOfficialRelayUrl(stateDir, host.relayUrl)) {
      const acc = RelayAccountStore.getAccount(host.relaySub);
      if (acc && !acc.isExpired()) {
        return acc.passport;
      }
    }
    const savedTok = HostStore.getRelayToken(host.id);
    if (savedTok.length > 0) {
      return savedTok;
    }
    if (RelayAccountStore.isOfficialRelayUrl(stateDir, host.relayUrl)) {
      const primary = RelayAccountStore.getPrimaryAccount();
      if (primary && !primary.isExpired()) {
        return primary.passport;
      }
    }
    return '';
  }

  private async startTunnelForHost(host: HostProfile, epoch: number, tsAuthKey: string): Promise<void> {
    if (epoch !== this.activeEpoch) {
      return;
    }
    if (host.mode === 'direct') {
      await TsnetBridge.stop();
      this.refreshStatusNow();
      return;
    }

    let port = -1;
    if (host.mode === 'relay') {
      const stateDir = HostStore.getRelayStateDir();
      const token = this.resolveEffectiveRelayToken(host);
      port = await TsnetBridge.startRelay(
        stateDir,
        host.relayUrl,
        host.relayNodeId,
        host.relayPcFp,
        token,
        host.relayDeviceId,
        epoch
      );
    } else if (host.mode === 'tsnet') {
      const stateDir = HostStore.getTsnetStateDir();
      const hostname = host.tsHostname.trim().length > 0 ? host.tsHostname.trim() : DEFAULT_HOSTNAME;
      port = await TsnetBridge.startTsnet(
        stateDir,
        hostname,
        host.tsTargetAddr,
        host.tsTargetHost,
        tsAuthKey,
        epoch
      );
    }

    if (epoch !== this.activeEpoch) {
      return;
    }
    if (port > 0) {
      const tok = TsnetBridge.getLocalProxyToken();
      const auth = new ProxyAuth();
      auth.hostId = host.id;
      auth.epoch = epoch;
      auth.port = port;
      auth.token = tok;
      this.proxyAuth = auth;
      DiagLogStore.log('Tunnel', `started mode=${host.mode} port=${port} epoch=${epoch}`);
    } else {
      DiagLogStore.log('Tunnel', `start failed mode=${host.mode} epoch=${epoch}`);
    }
    this.refreshStatusNow();
  }

  async pairWithParsed(parsed: ParsedPair, customName: string = ''): Promise<PairExecResult> {
    if (this.pairingBusy) {
      return { ok: false, host: null, message: '已有配对任务正在进行，请稍候' };
    }
    if (parsed.mode === 'direct') {
      const targetUrl = parsed.directUrl.trim().replace(/\/+$/, '');
      const hostName = extractHostFromUrl(targetUrl);
      if (targetUrl.toLowerCase().startsWith('http://') && !isPrivateCleartextHost(hostName)) {
        return { ok: false, host: null, message: '安全策略禁止通过明文 HTTP 连接公网地址，请改用 HTTPS 或公网中转' };
      }
      const profile = new HostProfile();
      profile.mode = 'direct';
      profile.directUrl = targetUrl;
      profile.name = sanitizeHostName(customName.length > 0 ? customName : (hostName || '直连电脑'));
      const saved = HostStore.upsertHost(profile);
      await this.switchActiveHost(saved.id, true);
      return { ok: true, host: saved, message: `已添加直连主机：${saved.name}` };
    }

    if (parsed.mode === 'tsnet') {
      const profile = new HostProfile();
      profile.mode = 'tsnet';
      profile.tsTargetAddr = parsed.targetAddr;
      profile.tsTargetHost = parsed.targetHost;
      profile.tsHostname = DEFAULT_HOSTNAME;
      profile.name = sanitizeHostName(customName.length > 0 ? customName : (parsed.targetHost || parsed.targetAddr));
      const saved = HostStore.upsertHost(profile);
      await this.switchActiveHost(saved.id, true);
      return { ok: true, host: saved, message: `已添加 Tailscale 主机：${saved.name}` };
    }

    // RELAY E2EE pairing
    this.pairingBusy = true;
    this.lastPairError = '';
    this.notifyStateChanged();
    try {
      const stateDir = HostStore.getRelayStateDir();
      const isOfficial = RelayAccountStore.isOfficialRelayUrl(stateDir, parsed.relayUrl);
      const existing = HostStore.findMatchingRelayHost(parsed.relayUrl, parsed.nodeId);
      const primaryAcc = RelayAccountStore.getPrimaryAccount();
      const needPassport = isOfficial && parsed.pairTicket.length > 0;
      const effectivePairToken = parsed.pairTicket.length > 0
        ? parsed.pairTicket
        : (parsed.relayToken.length > 0 ? parsed.relayToken : (isOfficial && primaryAcc ? primaryAcc.passport : ''));

      const devName = deviceInfo.marketName || deviceInfo.productModel || 'HarmonyOS';
      const devModel = deviceInfo.productModel || 'HarmonyOS NEXT';

      const pairRes = await TsnetBridge.pairRelay(
        stateDir,
        parsed.relayUrl,
        parsed.nodeId,
        parsed.pcFp,
        effectivePairToken,
        parsed.pairCode,
        devName,
        devModel,
        this.appVersionName,
        needPassport
      );

      if (!pairRes.ok) {
        this.lastPairError = pairRes.error || '中转配对失败';
        return { ok: false, host: null, message: this.lastPairError };
      }

      let boundSub = '';
      if (pairRes.relayPassport.startsWith('ift1.') && isOfficial) {
        let meta = TsnetBridge.parsePassport(pairRes.relayPassport, stateDir, parsed.relayUrl, parsed.nodeId);
        if (!meta.trustEnforced || (!meta.ok && !meta.sigVerified && meta.isPassport)) {
          await TsnetBridge.syncRelayDirectory(stateDir, '');
          meta = TsnetBridge.parsePassport(pairRes.relayPassport, stateDir, parsed.relayUrl, parsed.nodeId);
        }
        if (meta.ok && meta.sigVerified && meta.sub.length > 0) {
          const entry = new RelayAccountEntry();
          entry.sub = meta.sub;
          entry.passport = pairRes.relayPassport;
          entry.tier = meta.tier;
          entry.maxHosts = meta.maxHosts;
          entry.iat = meta.iat;
          entry.exp = meta.exp;
          entry.jti = meta.jti;
          RelayAccountStore.upsertAccount(entry);
          boundSub = meta.sub;
        }
      } else if (isOfficial && primaryAcc) {
        boundSub = primaryAcc.sub;
      }

      const profile = existing ? existing : new HostProfile();
      profile.mode = 'relay';
      profile.relayUrl = parsed.relayUrl;
      profile.relayNodeId = parsed.nodeId;
      profile.relayPcFp = parsed.pcFp;
      profile.relayDeviceId = pairRes.deviceId;
      profile.relaySub = boundSub;
      const finalName = customName.trim().length > 0
        ? customName.trim()
        : (pairRes.pcName.trim().length > 0 ? pairRes.pcName.trim() : (parsed.pcName || `电脑 ${parsed.nodeId.slice(0, 6)}`));
      profile.name = sanitizeHostName(finalName);

      // Persist legacy/self-hosted rt= only (never persist pt= or ift1 passport in host secret.json)
      const tokenToSave = boundSub.length > 0 ? '' : parsed.relayToken;
      const saved = HostStore.upsertHost(profile, tokenToSave);
      await this.switchActiveHost(saved.id, true);
      return { ok: true, host: saved, message: `配对成功：${saved.name}` };
    } catch (e) {
      this.lastPairError = String(e);
      return { ok: false, host: null, message: `配对异常：${this.lastPairError}` };
    } finally {
      this.pairingBusy = false;
      this.notifyStateChanged();
    }
  }

  async deleteHost(hostId: string, unbindCloud: boolean = false): Promise<string> {
    const target = HostStore.getHostById(hostId);
    let notice = '已删除主机';
    if (target && unbindCloud && target.mode === 'relay') {
      const tok = this.resolveEffectiveRelayToken(target);
      if (tok.length > 0) {
        const res = await TsnetBridge.unbindRelay(target.relayUrl, tok, target.relayNodeId);
        if (res.ok) {
          notice = '已解绑云端配额并删除主机';
        } else {
          notice = `本地已删除（云端解绑提示：${res.error || res.status}）`;
        }
      }
    }
    const nextId = HostStore.deleteHost(hostId);
    await this.switchActiveHost(nextId, true);
    return notice;
  }

  usesLocalTunnel(): boolean {
    const h = HostStore.getActiveHost();
    return h !== null && (h.mode === 'relay' || h.mode === 'tsnet');
  }

  resolveBaseUrl(): string {
    const h = HostStore.getActiveHost();
    if (!h) {
      return '';
    }
    if (h.mode === 'direct') {
      return h.directUrl.trim().replace(/\/+$/, '');
    }
    if (this.proxyAuth.hostId === h.id &&
      this.proxyAuth.epoch === this.activeEpoch &&
      this.proxyAuth.port > 0 &&
      this.proxyAuth.token.length > 0) {
      return `http://127.0.0.1:${this.proxyAuth.port}`;
    }
    return '';
  }

  prepareWebCookieForCurrentTunnel(): boolean {
    const h = HostStore.getActiveHost();
    if (!h || h.mode === 'direct') {
      return true;
    }
    const base = this.resolveBaseUrl();
    const tok = this.proxyAuth.token;
    if (base.length === 0 || tok.length === 0) {
      return false;
    }
    try {
      webview.WebCookieManager.configCookieSync(
        base,
        `tt_local_token=${tok}; Path=/; HttpOnly; SameSite=Strict`
      );
      webview.WebCookieManager.saveCookieAsync().catch((_: Object) => {});
      return true;
    } catch (e) {
      DiagLogStore.log('WebCookie', `configCookieSync failed: ${String(e)}`);
      return false;
    }
  }

  resolveWebEntryUrl(terminalMode: boolean): string {
    const h = HostStore.getActiveHost();
    const base = this.resolveBaseUrl();
    if (!h || base.length === 0) {
      return '';
    }
    if (h.mode === 'direct') {
      const host = extractHostFromUrl(base);
      if (base.toLowerCase().startsWith('http://') && !isPrivateCleartextHost(host)) {
        return '';
      }
      return terminalMode ? `${base}/terminal` : `${base}/`;
    }
    if (this.proxyAuth.token.length === 0) {
      return '';
    }
    // SECURITY: Never place local_token in URL query string; auth is carried via HttpOnly Cookie.
    return terminalMode ? `${base}/?mode=terminal` : `${base}/`;
  }

  async fetchServerHealth(): Promise<ServerHealthInfo> {
    const out = new ServerHealthInfo();
    const base = this.resolveBaseUrl();
    if (base.length === 0) {
      out.error = '隧道尚未就绪';
      return out;
    }
    const headers: Record<string, string> = {};
    if (this.usesLocalTunnel() && this.proxyAuth.token.length > 0) {
      headers[LOCAL_TOKEN_HEADER] = this.proxyAuth.token;
    }
    const client = http.createHttp();
    try {
      const resp = await client.request(`${base}/api/agy/conversations`, {
        method: http.RequestMethod.GET,
        header: headers,
        connectTimeout: 6000,
        readTimeout: 8000,
        expectDataType: http.HttpDataType.STRING
      });
      if (resp.responseCode >= 200 && resp.responseCode < 300) {
        const rec = parseJsonRecord(typeof resp.result === 'string' ? resp.result : '');
        out.ok = true;
        out.version = getStr(rec, 'server_version', '');
        out.os = getStr(rec, 'host_os', '');
        out.hostname = getStr(rec, 'host_name', '');
        const active = HostStore.getActiveHost();
        if (active && out.os.length > 0 && active.osHint !== out.os) {
          active.osHint = out.os;
          HostStore.upsertHost(active);
          this.notifyStateChanged();
        }
      } else {
        out.error = `HTTP ${resp.responseCode}`;
      }
    } catch (e) {
      out.error = String(e);
    } finally {
      client.destroy();
    }
    return out;
  }

  async triggerServerUpgrade(): Promise<UpgradeExecResult> {
    const base = this.resolveBaseUrl();
    if (base.length === 0) {
      return { ok: false, message: '隧道尚未就绪，无法触发电脑端升级' };
    }
    const headers: Record<string, string> = {
      'Content-Type': 'application/json; charset=utf-8'
    };
    if (this.usesLocalTunnel() && this.proxyAuth.token.length > 0) {
      headers[LOCAL_TOKEN_HEADER] = this.proxyAuth.token;
    }
    const bodyObj: UpgradePayload = { manual: true };
    const client = http.createHttp();
    try {
      const resp = await client.request(`${base}/api/server/upgrade`, {
        method: http.RequestMethod.POST,
        header: headers,
        extraData: JSON.stringify(bodyObj),
        connectTimeout: 10000,
        readTimeout: 30000,
        expectDataType: http.HttpDataType.STRING
      });
      const txt = typeof resp.result === 'string' ? resp.result : '';
      const rec = parseJsonRecord(txt);
      if (resp.responseCode >= 200 && resp.responseCode < 300) {
        const okFlag = getBool(rec, 'ok', true);
        const st = getStr(rec, 'status', '');
        const curVer = getStr(rec, 'current_version', '');
        const tgtVer = getStr(rec, 'target_version', '');
        if (!okFlag) {
          return { ok: false, message: getStr(rec, 'error', '电脑端升级失败') };
        }
        if (st === 'up_to_date') {
          return { ok: true, message: `电脑端已是最新版本 (${curVer || 'current'})` };
        }
        const verHint = tgtVer.length > 0 ? ` (${curVer} -> ${tgtVer})` : '';
        return { ok: true, message: `已触发电脑端安全自升级${verHint}，稍后自动重连` };
      }
      return { ok: false, message: getStr(rec, 'error', `升级失败 (HTTP ${resp.responseCode})`) };
    } catch (e) {
      return { ok: false, message: `请求失败：${String(e)}` };
    } finally {
      client.destroy();
    }
  }

  async checkHarmonyReleaseUpdate(): Promise<ReleaseCheckInfo> {
    const out = new ReleaseCheckInfo();
    const client = http.createHttp();
    const headers: Record<string, string> = {
      'Accept': 'application/vnd.github+json',
      'User-Agent': `iFlyTerm-Harmony/${this.appVersionName}`
    };
    try {
      const resp = await client.request(GITHUB_RELEASES_API, {
        method: http.RequestMethod.GET,
        header: headers,
        connectTimeout: 8000,
        readTimeout: 10000,
        expectDataType: http.HttpDataType.STRING
      });
      if (resp.responseCode < 200 || resp.responseCode >= 300) {
        out.error = `检查失败 (HTTP ${resp.responseCode})`;
        return out;
      }
      const rec = parseJsonRecord(typeof resp.result === 'string' ? resp.result : '');
      const tag = getStr(rec, 'tag_name', '').trim();
      out.ok = true;
      out.latestTag = tag;
      out.releaseUrl = getStr(rec, 'html_url', GITHUB_RELEASES_PAGE);
      out.notes = getStr(rec, 'body', '').slice(0, 600);
      out.hasUpdate = isNewerSemver(tag, this.appVersionName);
      if (rec) {
        const assetsVal: Object | undefined = rec['assets'];
        if (Array.isArray(assetsVal)) {
          const list = assetsVal as Object[];
          for (let i = 0; i < list.length; i++) {
            const item = list[i];
            if (item !== null && typeof item === 'object' && !Array.isArray(item)) {
              const aRec = item as Record<string, Object>;
              const name = getStr(aRec, 'name', '').toLowerCase();
              if (name.endsWith('.hap')) {
                out.hapDownloadUrl = getStr(aRec, 'browser_download_url', '');
                break;
              }
            }
          }
        }
      }
      return out;
    } catch (e) {
      out.error = String(e);
      return out;
    } finally {
      client.destroy();
    }
  }

  getCombinedDiagLogs(): string {
    const appLogs = DiagLogStore.getAppLogsText();
    const goLogs = TsnetBridge.getLogsText();
    return `=== App Logs ===\n${appLogs}\n\n=== Transport Bridge Logs ===\n${goLogs}`;
  }

  clearAllDiagLogs(): void {
    DiagLogStore.clear();
    TsnetBridge.clearLogs();
  }

  setP2PMode(mode: string): void {
    const norm = normalizeP2PMode(mode);
    HostStore.setP2PMode(norm);
    TsnetBridge.setP2PMode(norm);
    DiagLogStore.log('Config', `p2pMode=${norm}`);
    this.notifyStateChanged();
  }

  async openExternalUrl(url: string): Promise<boolean> {
    if (!this.ctx) {
      return false;
    }
    try {
      await this.ctx.startAbility({
        action: 'ohos.want.action.viewData',
        entities: ['entity.system.browsable'],
        uri: url
      });
      return true;
    } catch (e) {
      DiagLogStore.log('Browser', `openExternalUrl failed: ${String(e)}`);
      return false;
    }
  }

  getDefaultOfficialRelayUrl(): string {
    return DEFAULT_OFFICIAL_RELAY_URL;
  }

  createDownloadId(): string {
    return generateSimpleId('dl');
  }
}

export const AppController = new AppControllerImpl();
