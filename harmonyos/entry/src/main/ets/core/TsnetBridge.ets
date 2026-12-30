import { connection } from '@kit.NetworkKit';
import { BusinessError } from '@kit.BasicServicesKit';
import tsnetNapi from 'libtsnetnapi.so';
import { DiagLogStore } from './DiagLogStore';
import {
  getBool,
  getNum,
  getStr,
  parseJsonRecord,
  PassportMetaResult,
  RelayBindingEntry,
  RelayBindingsResult,
  RelayDirectorySyncResult,
  RelayPairResult,
  RelayUnbindResult,
  SignedAuthPostResult,
  TsnetStatus
} from './Models';

interface IfaceDto {
  name: string;
  index: number;
  mtu: number;
  up: boolean;
  loop: boolean;
  active: boolean;
  addrs: string[];
  dns: string[];
}

class TsnetBridgeImpl {
  private netConn: connection.NetConnection | null = null;
  private watcherRegistered: boolean = false;

  registerNetworkWatcher(): void {
    if (this.watcherRegistered) {
      return;
    }
    this.watcherRegistered = true;
    this.syncSystemInterfaces();
    try {
      const nc = connection.createNetConnection();
      this.netConn = nc;
      nc.on('netAvailable', () => {
        DiagLogStore.log('Net', 'netAvailable');
        this.syncSystemInterfaces();
        this.notifyNetworkChangeEx('available');
      });
      nc.on('netConnectionPropertiesChange', () => {
        this.syncSystemInterfaces();
        this.notifyNetworkChangeEx('properties');
      });
      nc.on('netLost', () => {
        DiagLogStore.log('Net', 'netLost');
        this.syncSystemInterfaces();
        this.notifyNetworkChangeEx('lost');
      });
      nc.on('netUnavailable', () => {
        DiagLogStore.log('Net', 'netUnavailable');
      });
      nc.register((err: BusinessError) => {
        if (err) {
          DiagLogStore.log('Net', `register watcher failed: ${err.code} ${err.message}`);
        } else {
          DiagLogStore.log('Net', 'network watcher registered');
        }
      });
    } catch (e) {
      DiagLogStore.log('Net', `watcher init error: ${String(e)}`);
    }
  }

  unregisterNetworkWatcher(): void {
    if (this.netConn) {
      try {
        this.netConn.unregister(() => {});
      } catch (_) {
      }
      this.netConn = null;
    }
    this.watcherRegistered = false;
  }

  syncSystemInterfaces(): void {
    try {
      const defaultNet = connection.getDefaultNetSync();
      const dtos: IfaceDto[] = [];
      if (defaultNet && defaultNet.netId > 0) {
        const props = connection.getConnectionPropertiesSync(defaultNet);
        const addrs: string[] = [];
        const dnsList: string[] = [];
        if (props.linkAddresses) {
          for (let i = 0; i < props.linkAddresses.length; i++) {
            const la = props.linkAddresses[i];
            if (la && la.address && la.address.address) {
              const prefix = la.prefixLength > 0 ? `/${la.prefixLength}` : '';
              addrs.push(`${la.address.address}${prefix}`);
            }
          }
        }
        if (props.dnses) {
          for (let i = 0; i < props.dnses.length; i++) {
            const dnsEntry = props.dnses[i];
            if (dnsEntry && dnsEntry.address && dnsEntry.address.trim().length > 0) {
              dnsList.push(dnsEntry.address.trim());
            }
          }
        }
        const name = props.interfaceName ? props.interfaceName.trim() : '';
        const mtu = props.mtu > 0 ? props.mtu : 1500;
        dtos.push({
          name: name,
          index: defaultNet.netId,
          mtu: mtu,
          up: true,
          loop: false,
          active: true,
          addrs: addrs,
          dns: dnsList
        });
      }
      dtos.push({
        name: 'lo',
        index: 1,
        mtu: 65536,
        up: true,
        loop: true,
        active: false,
        addrs: ['127.0.0.1/8'],
        dns: []
      });
      tsnetNapi.tsnetUpdateInterfaces(JSON.stringify(dtos));
    } catch (e) {
      DiagLogStore.log('Net', `syncSystemInterfaces error: ${String(e)}`);
    }
  }

  async startTsnet(
    stateDir: string,
    hostname: string,
    targetAddr: string,
    targetHost: string,
    authKey: string,
    epoch: number
  ): Promise<number> {
    this.syncSystemInterfaces();
    return await tsnetNapi.tsnetStart(stateDir, hostname, targetAddr, targetHost, authKey, epoch);
  }

  async startRelay(
    stateDir: string,
    relayUrl: string,
    nodeId: string,
    pcFp: string,
    relayToken: string,
    deviceId: string,
    epoch: number
  ): Promise<number> {
    this.syncSystemInterfaces();
    return await tsnetNapi.relayStart(stateDir, relayUrl, nodeId, pcFp, relayToken, deviceId, epoch);
  }

  async pairRelay(
    stateDir: string,
    relayUrl: string,
    nodeId: string,
    pcFp: string,
    relayToken: string,
    pairCode: string,
    devName: string,
    devModel: string,
    appVer: string,
    needPassport: boolean
  ): Promise<RelayPairResult> {
    const raw = await tsnetNapi.relayPair(
      stateDir, relayUrl, nodeId, pcFp, relayToken,
      pairCode, devName, devModel, appVer, needPassport
    );
    const rec = parseJsonRecord(raw);
    const out = new RelayPairResult();
    out.ok = getBool(rec, 'ok', false);
    out.deviceId = getStr(rec, 'device_id', '');
    out.pcName = getStr(rec, 'pc_name', '');
    out.deviceFp = getStr(rec, 'device_fp', '');
    out.relayPassport = getStr(rec, 'relay_passport', '');
    out.errorCode = getStr(rec, 'error_code', '');
    out.error = getStr(rec, 'error', out.ok ? '' : '配对失败');
    return out;
  }

  async updateRelayToken(relayToken: string, nodeId: string, stateDir: string, epoch: number): Promise<boolean> {
    return await tsnetNapi.relayUpdateToken(relayToken, nodeId, stateDir, epoch);
  }

  async syncRelayDirectory(stateDir: string, dirUrl: string = ''): Promise<RelayDirectorySyncResult> {
    const raw = await tsnetNapi.relaySyncDirectory(stateDir, dirUrl);
    const rec = parseJsonRecord(raw);
    const out = new RelayDirectorySyncResult();
    out.ok = getBool(rec, 'ok', false);
    out.status = getNum(rec, 'status', 0);
    out.serial = getNum(rec, 'serial', 0);
    out.expiresAt = getNum(rec, 'expires_at', 0);
    out.issuerCount = getNum(rec, 'issuer_count', 0);
    out.nodeCount = getNum(rec, 'node_count', 0);
    out.error = getStr(rec, 'error', '');
    return out;
  }

  async unbindRelay(relayUrl: string, relayToken: string, nodeId: string): Promise<RelayUnbindResult> {
    const raw = await tsnetNapi.relayUnbind(relayUrl, relayToken, nodeId);
    const rec = parseJsonRecord(raw);
    const out = new RelayUnbindResult();
    out.ok = getBool(rec, 'ok', false);
    out.status = getNum(rec, 'status', 0);
    out.wasBound = getBool(rec, 'was_bound', false);
    out.kickedSessions = getNum(rec, 'kicked_sessions', 0);
    out.error = getStr(rec, 'error', '');
    return out;
  }

  async listRelayBindings(relayUrl: string, relayToken: string): Promise<RelayBindingsResult> {
    const raw = await tsnetNapi.relayListBindings(relayUrl, relayToken);
    const rec = parseJsonRecord(raw);
    const out = new RelayBindingsResult();
    out.ok = getBool(rec, 'ok', false);
    out.status = getNum(rec, 'status', 0);
    out.sub = getStr(rec, 'sub', '');
    out.tier = getStr(rec, 'tier', '');
    out.maxHosts = getNum(rec, 'max_hosts', 0);
    out.error = getStr(rec, 'error', '');
    if (rec) {
      const arrVal: Object | undefined = rec['bindings'];
      if (Array.isArray(arrVal)) {
        const list = arrVal as Object[];
        for (let i = 0; i < list.length; i++) {
          const item = list[i];
          if (item !== null && typeof item === 'object' && !Array.isArray(item)) {
            const bRec = item as Record<string, Object>;
            const entry = new RelayBindingEntry();
            entry.nodeId = getStr(bRec, 'node_id', '');
            entry.hostLabel = getStr(bRec, 'host_label', '');
            entry.online = getBool(bRec, 'online', false);
            entry.boundAt = getNum(bRec, 'bound_at', 0);
            entry.lastSeen = getNum(bRec, 'last_seen', 0);
            out.bindings.push(entry);
          }
        }
      }
    }
    return out;
  }

  async signedAuthPost(
    authBaseUrl: string,
    path: string,
    bodyJson: string,
    passport: string
  ): Promise<SignedAuthPostResult> {
    const raw = await tsnetNapi.relaySignedAuthPost(authBaseUrl, path, bodyJson, passport);
    const rec = parseJsonRecord(raw);
    const out = new SignedAuthPostResult();
    out.ok = getBool(rec, 'ok', false);
    out.status = getNum(rec, 'status', 0);
    out.body = getStr(rec, 'body', '');
    out.code = getStr(rec, 'code', '');
    out.error = getStr(rec, 'error', '');
    return out;
  }

  parsePassport(token: string, stateDir: string, relayUrl: string, nodeId: string): PassportMetaResult {
    const raw = tsnetNapi.relayParsePassport(token, stateDir, relayUrl, nodeId);
    const rec = parseJsonRecord(raw);
    const out = new PassportMetaResult();
    out.ok = getBool(rec, 'ok', false);
    out.isPassport = getBool(rec, 'is_passport', false);
    out.isOfficial = getBool(rec, 'is_official', false);
    out.sub = getStr(rec, 'sub', '');
    out.tier = getStr(rec, 'tier', '');
    out.scope = getStr(rec, 'scope', '');
    out.bindNode = getStr(rec, 'bind_node', '');
    out.maxHosts = getNum(rec, 'max_hosts', 0);
    out.iat = getNum(rec, 'iat', 0);
    out.exp = getNum(rec, 'exp', 0);
    out.jti = getStr(rec, 'jti', '');
    out.expired = getBool(rec, 'expired', false);
    out.sigVerified = getBool(rec, 'sig_verified', false);
    out.trustEnforced = getBool(rec, 'trust_enforced', false);
    out.error = getStr(rec, 'error', '');
    return out;
  }

  cancelPair(): void {
    tsnetNapi.relayCancelPair();
  }

  async resetRelayIdentity(stateDir: string): Promise<void> {
    await tsnetNapi.relayResetIdentity(stateDir);
  }

  async stop(): Promise<void> {
    await tsnetNapi.tsnetStop();
  }

  async logout(): Promise<void> {
    await tsnetNapi.tsnetLogout();
  }

  getStatus(): TsnetStatus {
    const raw = tsnetNapi.tsnetStatusJson();
    const rec = parseJsonRecord(raw);
    const s = new TsnetStatus();
    s.epoch = getNum(rec, 'epoch', 0);
    s.mode = getStr(rec, 'mode', '');
    s.state = getStr(rec, 'state', 'stopped');
    s.authUrl = getStr(rec, 'auth_url', '');
    s.tailscaleIp = getStr(rec, 'tailscale_ip', '');
    s.hostname = getStr(rec, 'hostname', '');
    s.proxyPort = getNum(rec, 'proxy_port', 0);
    s.targetAddr = getStr(rec, 'target_addr', '');
    s.targetHost = getStr(rec, 'target_host', '');
    s.scheme = getStr(rec, 'scheme', '');
    s.dialAddr = getStr(rec, 'dial_addr', '');
    s.relayUrl = getStr(rec, 'relay_url', '');
    s.nodeId = getStr(rec, 'node_id', '');
    s.deviceId = getStr(rec, 'device_id', '');
    s.deviceFp = getStr(rec, 'device_fp', '');
    s.pcFp = getStr(rec, 'pc_fp', '');
    s.rttMs = getNum(rec, 'rtt_ms', 0);
    s.transportPath = getStr(rec, 'transport_path', '');
    s.p2pRttMs = getNum(rec, 'p2p_rtt_ms', 0);
    s.p2pNatType = getStr(rec, 'p2p_nat_type', '');
    s.p2pStunServer = getStr(rec, 'p2p_stun_server', '');
    s.p2pMode = getStr(rec, 'p2p_mode', '');
    s.lastError = getStr(rec, 'last_error', '');
    s.lastLog = getStr(rec, 'last_log', '');
    return s;
  }

  getLocalProxyToken(): string {
    return tsnetNapi.tsnetLocalProxyToken();
  }

  getLogsText(): string {
    return tsnetNapi.tsnetLogsText();
  }

  clearLogs(): void {
    tsnetNapi.tsnetClearLogs();
  }

  notifyNetworkChange(): void {
    tsnetNapi.tsnetNotifyNetworkChange();
  }

  notifyNetworkChangeEx(reason: string): void {
    tsnetNapi.tsnetNotifyNetworkChangeEx(reason);
  }

  setP2PMode(mode: string): number {
    return tsnetNapi.tsnetSetP2pMode(mode);
  }

  setForeground(fg: boolean): void {
    tsnetNapi.tsnetSetForeground(fg);
  }
}

export const TsnetBridge = new TsnetBridgeImpl();
