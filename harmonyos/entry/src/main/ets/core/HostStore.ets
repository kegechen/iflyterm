import { common } from '@kit.AbilityKit';
import { preferences } from '@kit.ArkData';
import { fileIo as fs } from '@kit.CoreFileKit';
import { DiagLogStore } from './DiagLogStore';
import { SecureAssetStore } from './SecureAssetStore';
import {
  DEFAULT_HOSTNAME,
  DEFAULT_LAUNCH_CMD,
  generateSimpleId,
  getNum,
  getStr,
  HostProfile,
  normalizeConnectionMode,
  parseJsonRecord,
  sanitizeHostName
} from './Models';

const PREF_NAME = 'iflyterm_hosts';
const KEY_HOSTS_V1 = 'hosts_v1_json';
const KEY_ACTIVE_HOST_ID = 'active_host_id';
const KEY_P2P_MODE = 'p2p_mode';
const KEY_TERM_SHORTCUT_BAR = 'term_shortcut_bar';

interface HostJsonItem {
  id: string;
  name: string;
  osHint: string;
  mode: string;
  relayUrl: string;
  relayNodeId: string;
  relayPcFp: string;
  relayDeviceId: string;
  relaySub: string;
  tsTargetAddr: string;
  tsTargetHost: string;
  tsHostname: string;
  directUrl: string;
  launchCmd: string;
  launchArgs: string;
  launchCwd: string;
  lastUsedAt: number;
}

class HostStoreImpl {
  private pref: preferences.Preferences | null = null;
  private filesDir: string = '';
  private hosts: HostProfile[] = [];
  private activeId: string = '';

  init(ctx: common.UIAbilityContext): void {
    this.filesDir = ctx.filesDir;
    this.pref = preferences.getPreferencesSync(ctx, { name: PREF_NAME });
    this.loadFromPrefs();
  }

  getFilesDir(): string {
    return this.filesDir;
  }

  getRelayStateDir(): string {
    const dir = `${this.filesDir}/relay-state`;
    this.ensureDir(dir);
    return dir;
  }

  getTsnetStateDir(): string {
    const dir = `${this.filesDir}/tsnet-state`;
    this.ensureDir(dir);
    return dir;
  }

  getDownloadsDir(): string {
    const dir = `${this.filesDir}/downloads`;
    this.ensureDir(dir);
    return dir;
  }

  private ensureDir(path: string): void {
    try {
      if (!fs.accessSync(path)) {
        fs.mkdirSync(path, true);
      }
    } catch (_) {
      try {
        fs.mkdirSync(path, true);
      } catch (_) {
      }
    }
  }

  private loadFromPrefs(): void {
    this.hosts = [];
    this.activeId = '';
    if (!this.pref) {
      return;
    }
    try {
      const raw = this.pref.getSync(KEY_HOSTS_V1, '[]') as string;
      const parsed: Object = JSON.parse(raw) as Object;
      if (Array.isArray(parsed)) {
        const list = parsed as Object[];
        for (let i = 0; i < list.length; i++) {
          const item = list[i];
          if (item !== null && typeof item === 'object' && !Array.isArray(item)) {
            const rec = item as Record<string, Object>;
            const h = new HostProfile();
            h.id = getStr(rec, 'id', '');
            h.name = sanitizeHostName(getStr(rec, 'name', '未命名电脑'));
            h.osHint = getStr(rec, 'osHint', '');
            h.mode = normalizeConnectionMode(getStr(rec, 'mode', 'relay'));
            h.relayUrl = getStr(rec, 'relayUrl', '');
            h.relayNodeId = getStr(rec, 'relayNodeId', '').toLowerCase();
            h.relayPcFp = getStr(rec, 'relayPcFp', '').toLowerCase();
            h.relayDeviceId = getStr(rec, 'relayDeviceId', '');
            h.relaySub = getStr(rec, 'relaySub', '');
            h.tsTargetAddr = getStr(rec, 'tsTargetAddr', '');
            h.tsTargetHost = getStr(rec, 'tsTargetHost', '');
            h.tsHostname = getStr(rec, 'tsHostname', DEFAULT_HOSTNAME);
            h.directUrl = getStr(rec, 'directUrl', '');
            h.launchCmd = getStr(rec, 'launchCmd', DEFAULT_LAUNCH_CMD);
            h.launchArgs = getStr(rec, 'launchArgs', '');
            h.launchCwd = getStr(rec, 'launchCwd', '');
            h.lastUsedAt = getNum(rec, 'lastUsedAt', 0);
            if (h.id.length > 0) {
              this.hosts.push(h);
            }
          }
        }
      }
      this.activeId = this.pref.getSync(KEY_ACTIVE_HOST_ID, '') as string;
      if (this.activeId.length === 0 || !this.getHostById(this.activeId)) {
        this.activeId = this.hosts.length > 0 ? this.hosts[0].id : '';
      }
    } catch (e) {
      DiagLogStore.log('HostStore', `load failed: ${String(e)}`);
    }
  }

  private persist(): void {
    if (!this.pref) {
      return;
    }
    const items: HostJsonItem[] = [];
    for (let i = 0; i < this.hosts.length; i++) {
      const h = this.hosts[i];
      items.push({
        id: h.id,
        name: h.name,
        osHint: h.osHint,
        mode: h.mode,
        relayUrl: h.relayUrl,
        relayNodeId: h.relayNodeId,
        relayPcFp: h.relayPcFp,
        relayDeviceId: h.relayDeviceId,
        relaySub: h.relaySub,
        tsTargetAddr: h.tsTargetAddr,
        tsTargetHost: h.tsTargetHost,
        tsHostname: h.tsHostname,
        directUrl: h.directUrl,
        launchCmd: h.launchCmd,
        launchArgs: h.launchArgs,
        launchCwd: h.launchCwd,
        lastUsedAt: h.lastUsedAt
      });
    }
    try {
      this.pref.putSync(KEY_HOSTS_V1, JSON.stringify(items));
      this.pref.putSync(KEY_ACTIVE_HOST_ID, this.activeId);
      this.pref.flush().catch((e: Object) => {
        DiagLogStore.log('HostStore', `flush failed: ${String(e)}`);
      });
    } catch (e) {
      DiagLogStore.log('HostStore', `persist failed: ${String(e)}`);
    }
  }

  listHosts(): HostProfile[] {
    return this.hosts.slice();
  }

  getHostById(id: string): HostProfile | null {
    for (let i = 0; i < this.hosts.length; i++) {
      if (this.hosts[i].id === id) {
        return this.hosts[i];
      }
    }
    return null;
  }

  findMatchingRelayHost(relayUrl: string, nodeId: string): HostProfile | null {
    const u = relayUrl.trim().toLowerCase();
    const n = nodeId.trim().toLowerCase();
    for (let i = 0; i < this.hosts.length; i++) {
      const h = this.hosts[i];
      if (h.mode === 'relay' &&
        h.relayUrl.trim().toLowerCase() === u &&
        h.relayNodeId.trim().toLowerCase() === n) {
        return h;
      }
    }
    return null;
  }

  getActiveHostId(): string {
    return this.activeId;
  }

  getActiveHost(): HostProfile | null {
    return this.getHostById(this.activeId);
  }

  setActiveHostId(id: string): HostProfile | null {
    const found = this.getHostById(id);
    if (!found) {
      return null;
    }
    this.activeId = found.id;
    found.lastUsedAt = Date.now();
    this.persist();
    return found;
  }

  upsertHost(profile: HostProfile, relayTokenUpdate: string | null = null): HostProfile {
    if (profile.id.trim().length === 0) {
      profile.id = generateSimpleId('host');
    }
    profile.name = sanitizeHostName(profile.name.length > 0 ? profile.name : '我的电脑');
    profile.lastUsedAt = Date.now();
    let replaced = false;
    for (let i = 0; i < this.hosts.length; i++) {
      if (this.hosts[i].id === profile.id) {
        this.hosts[i] = profile;
        replaced = true;
        break;
      }
    }
    if (!replaced) {
      this.hosts.push(profile);
    }
    if (this.activeId.length === 0) {
      this.activeId = profile.id;
    }
    if (relayTokenUpdate !== null) {
      this.saveRelayToken(profile.id, relayTokenUpdate);
    }
    this.persist();
    return profile;
  }

  deleteHost(hostId: string): string {
    this.hosts = this.hosts.filter((h: HostProfile) => h.id !== hostId);
    this.deleteHostSecret(hostId);
    if (this.activeId === hostId) {
      this.activeId = this.hosts.length > 0 ? this.hosts[0].id : '';
    }
    this.persist();
    return this.activeId;
  }

  // SECURITY: relay_token is stored exclusively in TEE-backed Asset Store Kit (AES-256-GCM),
  // never in Preferences or plaintext sandbox files. Legacy secret.json is migrated and purged.
  private hostTokenAlias(hostId: string): string {
    return `iflyterm_host_rt_${hostId}`;
  }

  saveRelayToken(hostId: string, token: string): void {
    if (hostId.trim().length === 0) {
      return;
    }
    if (SecureAssetStore.putSecret(this.hostTokenAlias(hostId), token)) {
      this.deleteLegacySecretFile(hostId);
    }
  }

  getRelayToken(hostId: string): string {
    if (hostId.trim().length === 0) {
      return '';
    }
    const fromTee = SecureAssetStore.getSecret(this.hostTokenAlias(hostId));
    if (fromTee.length > 0) {
      return fromTee;
    }
    // Migrate legacy plaintext secret.json into Asset Store Kit if present, then purge only on success.
    const legacyPath = `${this.filesDir}/hosts/${hostId}/secret.json`;
    try {
      if (fs.accessSync(legacyPath)) {
        const txt = fs.readTextSync(legacyPath);
        const rec = parseJsonRecord(txt);
        const tok = getStr(rec, 'relay_token', '').trim();
        if (tok.length === 0) {
          this.deleteLegacySecretFile(hostId);
        } else if (SecureAssetStore.putSecret(this.hostTokenAlias(hostId), tok)) {
          this.deleteLegacySecretFile(hostId);
        }
        return tok;
      }
    } catch (_) {
    }
    return '';
  }

  private deleteHostSecret(hostId: string): void {
    SecureAssetStore.removeSecret(this.hostTokenAlias(hostId));
    this.deleteLegacySecretFile(hostId);
  }

  private deleteLegacySecretFile(hostId: string): void {
    const dir = `${this.filesDir}/hosts/${hostId}`;
    try {
      if (!fs.accessSync(dir)) {
        return;
      }
      const names = fs.listFileSync(dir);
      for (let i = 0; i < names.length; i++) {
        const entryPath = `${dir}/${names[i]}`;
        try {
          fs.unlinkSync(entryPath);
        } catch (_) {
        }
      }
      fs.rmdirSync(dir);
    } catch (e) {
      DiagLogStore.log('HostStore', `deleteLegacySecretFile failed: ${String(e)}`);
    }
  }

  getP2PMode(): string {
    if (!this.pref) {
      return 'auto';
    }
    try {
      return this.pref.getSync(KEY_P2P_MODE, 'auto') as string;
    } catch (_) {
      return 'auto';
    }
  }

  setP2PMode(mode: string): void {
    if (!this.pref) {
      return;
    }
    try {
      this.pref.putSync(KEY_P2P_MODE, mode);
      this.pref.flush().catch((_: Object) => {});
    } catch (_) {
    }
  }

  getTermShortcutBarVisible(): boolean {
    if (!this.pref) {
      return true;
    }
    try {
      return this.pref.getSync(KEY_TERM_SHORTCUT_BAR, true) as boolean;
    } catch (_) {
      return true;
    }
  }

  setTermShortcutBarVisible(visible: boolean): void {
    if (!this.pref) {
      return;
    }
    try {
      this.pref.putSync(KEY_TERM_SHORTCUT_BAR, visible);
      this.pref.flush().catch((_: Object) => {});
    } catch (_) {
    }
  }
}

export const HostStore = new HostStoreImpl();
