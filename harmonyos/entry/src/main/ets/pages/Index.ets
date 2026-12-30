import { pasteboard } from '@kit.BasicServicesKit';
import { fileIo as fs, picker } from '@kit.CoreFileKit';
import { scanBarcode, scanCore } from '@kit.ScanKit';
import { webview } from '@kit.ArkWeb';
import { AppController } from '../core/AppController';
import { DiagLogStore } from '../core/DiagLogStore';
import { HostStore } from '../core/HostStore';
import {
  APP_VERSION_NAME,
  connectionModeDisplayName,
  DownloadRecord,
  extractHostFromUrl,
  GITHUB_RELEASES_PAGE,
  HostProfile,
  isPrivateCleartextHost,
  isValidHttpOrHttpsUrl,
  ParsedPair,
  parseQueryParams,
  ReleaseCheckInfo,
  RelayAccountEntry,
  RelayBindingEntry,
  RelayBindingsResult,
  ServerHealthInfo,
  TsnetStatus
} from '../core/Models';
import { RelayAccountStore } from '../core/RelayAccountStore';
import { TsnetBridge } from '../core/TsnetBridge';

type ActiveModalType = 'none' | 'hosts' | 'pair_input' | 'manual_host' | 'more' | 'account' | 'diag' | 'downloads' | 'update';

@Entry
@Component
struct Index {
  @State hosts: HostProfile[] = [];
  @State activeHost: HostProfile | null = null;
  @State tunnelStatus: TsnetStatus = new TsnetStatus();
  @State terminalMode: boolean = false;
  @State showShortcutBar: boolean = true;
  @State webLoadingProgress: number = 0;
  @State webErrorText: string = '';
  @State currentLoadedKey: string = '';
  @State currentLoadedUrl: string = '';

  @State activeModal: ActiveModalType = 'none';
  @State pairInputText: string = '';
  @State pairCustomName: string = '';
  @State pairingBusy: boolean = false;

  // Manual host form
  @State manualMode: string = 'direct'; // direct | tsnet
  @State manualName: string = '';
  @State manualDirectUrl: string = '';
  @State manualTsAddr: string = '';
  @State manualTsHost: string = '';
  @State manualTsAuthKey: string = '';

  // Account & tools states
  @State accounts: RelayAccountEntry[] = [];
  @State inviteCodeInput: string = '';
  @State accountOpText: string = '';
  @State bindingsResult: RelayBindingsResult | null = null;
  @State bindingsAccountSub: string = '';
  @State confirmDeleteHost: HostProfile | null = null;
  @State p2pMode: string = 'auto';
  @State serverHealth: ServerHealthInfo | null = null;
  @State upgradeTip: string = '';
  @State releaseInfo: ReleaseCheckInfo | null = null;
  @State diagText: string = '';
  @State downloads: DownloadRecord[] = [];

  private webController: webview.WebviewController = new webview.WebviewController();
  private downloadDelegate: webview.WebDownloadDelegate = new webview.WebDownloadDelegate();
  private downloadCallbacksInitialized: boolean = false;
  private downloadIdByPath: Map<string, string> = new Map<string, string>();
  private stateListener: () => void = () => {
    this.syncFromController();
  };
  private uriListener: (uri: string) => void = (uri: string) => {
    this.handleIncomingUri(uri);
  };

  aboutToAppear(): void {
    this.showShortcutBar = HostStore.getTermShortcutBarVisible();
    this.p2pMode = HostStore.getP2PMode();
    AppController.addStateListener(this.stateListener);
    AppController.addIncomingUriListener(this.uriListener);
    this.syncFromController();
  }

  aboutToDisappear(): void {
    AppController.removeStateListener(this.stateListener);
    AppController.removeIncomingUriListener(this.uriListener);
  }

  private showToast(msg: string): void {
    try {
      this.getUIContext().getPromptAction().showToast({ message: msg, duration: 2500 });
    } catch (_) {
    }
  }

  private syncFromController(): void {
    this.hosts = HostStore.listHosts();
    this.activeHost = HostStore.getActiveHost();
    this.tunnelStatus = AppController.getStatus();
    this.pairingBusy = AppController.isPairingBusy();
    this.accounts = RelayAccountStore.listAccounts();
    this.p2pMode = HostStore.getP2PMode();
    this.downloads = AppController.listDownloads();

    this.maybeLoadWebEntry(false);
  }

  private isTunnelReadyForWeb(): boolean {
    if (!this.activeHost) {
      return false;
    }
    if (this.activeHost.mode === 'direct') {
      return AppController.resolveWebEntryUrl(this.terminalMode).length > 0;
    }
    const auth = AppController.getProxyAuth();
    if (auth.hostId !== this.activeHost.id || auth.epoch !== AppController.getCurrentEpoch() ||
      auth.port <= 0 || auth.token.length === 0) {
      return false;
    }
    const st = this.tunnelStatus.state;
    return st === 'running';
  }

  private maybeLoadWebEntry(forceReload: boolean): void {
    if (!this.activeHost || !this.isTunnelReadyForWeb()) {
      return;
    }
    const targetUrl = AppController.resolveWebEntryUrl(this.terminalMode);
    if (targetUrl.length === 0) {
      return;
    }
    const key = `${this.activeHost.id}::${AppController.getCurrentEpoch()}::${this.terminalMode ? 'term' : 'chat'}::${targetUrl}`;
    if (!forceReload && this.currentLoadedKey === key) {
      return;
    }
    if (AppController.usesLocalTunnel() && !AppController.prepareWebCookieForCurrentTunnel()) {
      this.webErrorText = '本地代理安全 Cookie 初始化失败，请点击刷新重试';
      return;
    }
    this.currentLoadedKey = key;
    this.currentLoadedUrl = targetUrl;
    this.webErrorText = '';
    try {
      this.webController.loadUrl(targetUrl);
    } catch (_) {
      // Web component will load currentLoadedUrl once attached via src
    }
  }

  private sanitizeDownloadFileName(raw: string): string {
    let name = raw.replace(/[\x00-\x1f\x7f]/g, '').replace(/[\\/:*?"<>|]/g, '_').trim();
    while (name.startsWith('.')) {
      name = name.slice(1).trim();
    }
    name = name.replace(/\.\.+/g, '.');
    if (name.length === 0) {
      name = `download_${Date.now()}`;
    }
    if (name.length > 120) {
      const dotIdx = name.lastIndexOf('.');
      if (dotIdx > 0 && name.length - dotIdx <= 16) {
        const ext = name.slice(dotIdx);
        name = `${name.slice(0, 120 - ext.length)}${ext}`;
      } else {
        name = name.slice(0, 120);
      }
    }
    return name;
  }

  private findDownloadRecord(item: webview.WebDownloadItem): DownloadRecord | undefined {
    const guid = item.getGuid();
    if (guid && guid.length > 0) {
      const byGuid = this.downloads.find((d: DownloadRecord) => d.id === guid);
      if (byGuid) {
        return byGuid;
      }
    }
    const fullPath = item.getFullPath();
    if (fullPath && fullPath.length > 0) {
      const mappedId = this.downloadIdByPath.get(fullPath);
      if (mappedId) {
        return this.downloads.find((d: DownloadRecord) => d.id === mappedId);
      }
    }
    return undefined;
  }

  private bindDownloadDelegateIfNeeded(): void {
    try {
      if (!this.downloadCallbacksInitialized) {
        this.downloadCallbacksInitialized = true;
        this.downloadDelegate.onBeforeDownload((item: webview.WebDownloadItem) => {
          const rawName = item.getSuggestedFileName() || `download_${Date.now()}`;
          const safeName = this.sanitizeDownloadFileName(rawName);
          const savePath = `${HostStore.getDownloadsDir()}/${Date.now()}_${safeName}`;
          const rec = new DownloadRecord();
          const guid = item.getGuid();
          rec.id = guid && guid.length > 0 ? guid : AppController.createDownloadId();
          rec.fileName = safeName;
          rec.url = item.getUrl();
          rec.localPath = savePath;
          rec.state = 'running';
          rec.createdAt = Date.now();
          this.downloadIdByPath.set(savePath, rec.id);
          AppController.addOrUpdateDownload(rec);
          item.start(savePath);
          this.showToast(`开始下载：${safeName}`);
        });
        this.downloadDelegate.onDownloadUpdated((item: webview.WebDownloadItem) => {
          const existing = this.findDownloadRecord(item);
          if (existing) {
            const updated = new DownloadRecord();
            updated.id = existing.id;
            updated.fileName = existing.fileName;
            updated.url = existing.url;
            updated.localPath = existing.localPath;
            updated.state = existing.state;
            updated.receivedBytes = item.getReceivedBytes();
            updated.totalBytes = item.getTotalBytes();
            updated.createdAt = existing.createdAt;
            updated.error = existing.error;
            AppController.addOrUpdateDownload(updated);
          }
        });
        this.downloadDelegate.onDownloadFinish((item: webview.WebDownloadItem) => {
          const existing = this.findDownloadRecord(item);
          if (existing) {
            const updated = new DownloadRecord();
            updated.id = existing.id;
            updated.fileName = existing.fileName;
            updated.url = existing.url;
            updated.localPath = existing.localPath;
            updated.state = 'done';
            updated.receivedBytes = item.getReceivedBytes();
            updated.totalBytes = item.getTotalBytes();
            updated.createdAt = existing.createdAt;
            updated.error = '';
            AppController.addOrUpdateDownload(updated);
            this.showToast(`下载完成：${updated.fileName}`);
          }
        });
        this.downloadDelegate.onDownloadFailed((item: webview.WebDownloadItem) => {
          const existing = this.findDownloadRecord(item);
          if (existing) {
            const updated = new DownloadRecord();
            updated.id = existing.id;
            updated.fileName = existing.fileName;
            updated.url = existing.url;
            updated.localPath = existing.localPath;
            updated.state = 'failed';
            updated.receivedBytes = existing.receivedBytes;
            updated.totalBytes = existing.totalBytes;
            updated.createdAt = existing.createdAt;
            updated.error = `code=${item.getLastErrorCode()}`;
            AppController.addOrUpdateDownload(updated);
            this.showToast(`下载失败：${updated.fileName}`);
          }
        });
      }
      this.webController.setDownloadDelegate(this.downloadDelegate);
    } catch (e) {
      DiagLogStore.log('Download', `delegate bind err: ${String(e)}`);
    }
  }

  private async handleIncomingUri(rawUri: string): Promise<void> {
    const trimmed = rawUri.trim();
    if (trimmed.length === 0) {
      return;
    }

    // 1. Official Relay OAuth PKCE callback: iflyterm://auth?exchange=...&mobile_nonce=...
    if (trimmed.toLowerCase().startsWith('iflyterm://auth')) {
      const params = parseQueryParams(trimmed);
      const exchange = (params.get('exchange') || '').trim();
      const nonce = (params.get('mobile_nonce') || '').trim();
      const errParam = (params.get('error') || '').trim();
      if (errParam.length > 0) {
        this.showToast(`登录取消或失败：${errParam}`);
        return;
      }
      if (exchange.length === 0 || nonce.length === 0) {
        this.showToast('登录回调参数不完整');
        return;
      }
      const verifier = RelayAccountStore.consumePendingPkceForNonce(nonce);
      if (!verifier) {
        this.showToast('登录回调已过期或无效，请重新发起登录');
        return;
      }
      this.showToast('正在校验通行证...');
      const res = await RelayAccountStore.exchangeMobilePkce(
        HostStore.getRelayStateDir(),
        exchange,
        verifier,
        nonce
      );
      if (res.ok && res.account) {
        this.showToast(`账号登录成功：${res.account.sub}`);
        this.syncFromController();
      } else {
        this.showToast(`登录失败：${res.error}`);
      }
      return;
    }

    // 2. App QR approval for 2nd/3rd PC: https://auth.ifly.qzz.io/authorize?code=XXXX-YYYY
    const approveCode = RelayAccountStore.parseAuthorizeQrCode(trimmed);
    if (approveCode) {
      const primary = RelayAccountStore.getPrimaryAccount();
      if (!primary) {
        this.showToast('请先登录官方中转账号，再扫码批准新电脑');
        this.activeModal = 'account';
        return;
      }
      this.showToast(`正在批准授权码 ${approveCode}...`);
      const res = await RelayAccountStore.approveDeviceByApp(primary.sub, approveCode);
      if (res.ok) {
        this.showToast(`已批准新电脑授权 (${approveCode})`);
      } else {
        this.showToast(`批准失败：${res.error}`);
      }
      return;
    }

    // 3. Pair URI: iflyterm://pair?...
    const parsed = AppController.parsePairUri(trimmed);
    if (parsed) {
      this.pairInputText = trimmed;
      this.pairCustomName = parsed.pcName;
      this.activeModal = 'pair_input';
      return;
    }

    // 4. Plain http(s) direct URL
    if (isValidHttpOrHttpsUrl(trimmed)) {
      this.manualMode = 'direct';
      this.manualDirectUrl = trimmed;
      this.manualName = extractHostFromUrl(trimmed);
      this.activeModal = 'manual_host';
      return;
    }

    this.showToast('未识别的链接格式');
  }

  private async startQrScan(): Promise<void> {
    const ctx = AppController.getContext();
    if (!ctx) {
      return;
    }
    try {
      const options: scanBarcode.ScanOptions = {
        scanTypes: [scanCore.ScanType.ALL],
        enableMultiMode: false,
        enableAlbum: true
      };
      const result: scanBarcode.ScanResult = await scanBarcode.startScanForResult(ctx, options);
      const val = (result.originalValue || '').trim();
      if (val.length > 0) {
        await this.handleIncomingUri(val);
      }
    } catch (e) {
      DiagLogStore.log('Scan', `scan aborted or failed: ${String(e)}`);
    }
  }

  private readClipboardAndHandle(forTerminal: boolean): void {
    try {
      const pb = pasteboard.getSystemPasteboard();
      pb.getData().then((data: pasteboard.PasteData) => {
        const text = (data.getPrimaryText() || '').trim();
        if (text.length === 0) {
          this.showToast('剪贴板为空');
          return;
        }
        if (forTerminal) {
          this.sendTerminalInput(text);
          this.showToast('已粘贴到终端');
        } else {
          this.handleIncomingUri(text);
        }
      }).catch((e: Object) => {
        DiagLogStore.log('Clipboard', `read err: ${String(e)}`);
        this.showToast('读取剪贴板失败');
      });
    } catch (e) {
      this.showToast(`剪贴板不可用：${String(e)}`);
    }
  }

  private copyToClipboard(text: string, toastMsg: string): void {
    try {
      const pb = pasteboard.getSystemPasteboard();
      const data = pasteboard.createData(pasteboard.MIMETYPE_TEXT_PLAIN, text);
      pb.setDataSync(data);
      this.showToast(toastMsg);
    } catch (e) {
      this.showToast(`复制失败：${String(e)}`);
    }
  }

  private sendTerminalInput(raw: string): void {
    const escaped = JSON.stringify(raw);
    const script = `(function(){try{if(window.wtMirrorSendInput){window.wtMirrorSendInput(${escaped});return;}if(window.term&&window.term.paste){window.term.paste(${escaped});return;}var ws=window.__wtTermWs;if(ws&&ws.readyState===1){ws.send(${escaped});}}catch(e){}})();`;
    try {
      this.webController.runJavaScript(script);
    } catch (e) {
      DiagLogStore.log('Term', `sendTerminalInput err: ${String(e)}`);
    }
  }

  private async submitPairFromDialog(): Promise<void> {
    const parsed: ParsedPair | null = AppController.parsePairUri(this.pairInputText);
    if (!parsed) {
      this.showToast('配对链接格式无效，请检查是否完整复制');
      return;
    }
    const res = await AppController.pairWithParsed(parsed, this.pairCustomName);
    this.showToast(res.message);
    if (res.ok) {
      this.pairInputText = '';
      this.pairCustomName = '';
      this.activeModal = 'none';
      this.syncFromController();
    }
  }

  private async submitManualHost(): Promise<void> {
    if (this.manualMode === 'direct') {
      const url = this.manualDirectUrl.trim().replace(/\/+$/, '');
      if (!isValidHttpOrHttpsUrl(url)) {
        this.showToast('请输入合法的 http:// 或 https:// 地址');
        return;
      }
      const host = extractHostFromUrl(url);
      if (url.toLowerCase().startsWith('http://') && !isPrivateCleartextHost(host)) {
        this.showToast('安全策略禁止公网明文 HTTP，请使用 HTTPS 或公网中转');
        return;
      }
      const p = new HostProfile();
      p.mode = 'direct';
      p.directUrl = url;
      p.name = this.manualName.trim().length > 0 ? this.manualName.trim() : (host || '直连电脑');
      const saved = HostStore.upsertHost(p);
      await AppController.switchActiveHost(saved.id, true);
      this.activeModal = 'none';
      this.showToast(`已保存：${saved.name}`);
      return;
    }

    const addr = this.manualTsAddr.trim();
    if (addr.length === 0) {
      this.showToast('请填写目标电脑 Tailscale IP 或域名');
      return;
    }
    const p = new HostProfile();
    p.mode = 'tsnet';
    p.tsTargetAddr = addr;
    p.tsTargetHost = this.manualTsHost.trim();
    p.name = this.manualName.trim().length > 0 ? this.manualName.trim() : (p.tsTargetHost || addr);
    const saved = HostStore.upsertHost(p);
    await AppController.switchActiveHost(saved.id, true, this.manualTsAuthKey.trim());
    this.manualTsAuthKey = '';
    this.activeModal = 'none';
    this.showToast(`已保存：${saved.name}`);
  }

  private async exportDownloadRecord(rec: DownloadRecord): Promise<void> {
    const ctx = AppController.getContext();
    if (!ctx || rec.localPath.length === 0) {
      return;
    }
    try {
      const docPicker = new picker.DocumentViewPicker(ctx);
      const saveOpts = new picker.DocumentSaveOptions();
      saveOpts.newFileNames = [rec.fileName];
      const uris: string[] = await docPicker.save(saveOpts);
      if (uris.length === 0) {
        return;
      }
      const srcFd = fs.openSync(rec.localPath, fs.OpenMode.READ_ONLY);
      const dstFd = fs.openSync(uris[0], fs.OpenMode.READ_WRITE | fs.OpenMode.TRUNC);
      try {
        const buf = new ArrayBuffer(65536);
        let readLen = fs.readSync(srcFd.fd, buf);
        while (readLen > 0) {
          fs.writeSync(dstFd.fd, buf, { length: readLen });
          readLen = fs.readSync(srcFd.fd, buf);
        }
      } finally {
        fs.closeSync(srcFd.fd);
        fs.closeSync(dstFd.fd);
      }
      this.showToast(`已导出：${rec.fileName}`);
    } catch (e) {
      this.showToast(`导出失败：${String(e)}`);
    }
  }

  private statusDotColor(): string {
    if (!this.activeHost) {
      return '#64748B';
    }
    if (this.activeHost.mode === 'direct') {
      return '#22C55E';
    }
    const st = this.tunnelStatus.state;
    if (st === 'running') {
      return '#22C55E';
    }
    if (st === 'starting' || st === 'pairing' || st === 'needs_login') {
      return '#F59E0B';
    }
    return '#EF4444';
  }

  private statusBadgeText(): string {
    if (!this.activeHost) {
      return '未连接';
    }
    if (this.activeHost.mode === 'direct') {
      return '直连';
    }
    const st = this.tunnelStatus;
    if (st.state === 'running') {
      if (st.mode === 'relay') {
        if (st.transportPath === 'lan_p2p') {
          return st.p2pRttMs > 0 ? `LAN P2P · ${st.p2pRttMs}ms` : 'LAN P2P';
        }
        if (st.transportPath === 'wan_p2p') {
          return st.p2pRttMs > 0 ? `WAN P2P · ${st.p2pRttMs}ms` : 'WAN P2P';
        }
        return st.rttMs > 0 ? `中转 · ${st.rttMs}ms` : '中转已连接';
      }
      return st.tailscaleIp.length > 0 ? `TS · ${st.tailscaleIp}` : 'TS 已连接';
    }
    if (st.state === 'starting') {
      return '正在建连...';
    }
    if (st.state === 'needs_login') {
      return '需登录 Tailscale';
    }
    if (st.state === 'pc_offline') {
      return '电脑离线';
    }
    if (st.state === 'revoked') {
      return '设备已撤销';
    }
    if (st.state === 'error') {
      return '连接异常';
    }
    return '已停止';
  }

  @Builder
  private TopBar() {
    Row() {
      // Host selector pill
      Row() {
        Row()
          .width(9)
          .height(9)
          .borderRadius(5)
          .backgroundColor(this.statusDotColor())
          .margin({ right: 8 })
        Column() {
          Text(this.activeHost ? this.activeHost.name : 'iFlyTerm')
            .fontColor('#F8FAFC')
            .fontSize(15)
            .fontWeight(FontWeight.Medium)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
          Text(this.statusBadgeText())
            .fontColor('#94A3B8')
            .fontSize(11)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
        }
        .alignItems(HorizontalAlign.Start)
        .layoutWeight(1)
      }
      .layoutWeight(1)
      .padding({ left: 10, right: 10, top: 6, bottom: 6 })
      .backgroundColor('#1E293B')
      .borderRadius(10)
      .onClick(() => {
        this.activeModal = 'hosts';
      })

      // Chat / Terminal mode toggle
      if (this.activeHost) {
        Button(this.terminalMode ? '对话' : '终端')
          .height(34)
          .fontSize(12)
          .fontColor('#E2E8F0')
          .backgroundColor(this.terminalMode ? '#0284C7' : '#1E293B')
          .borderRadius(8)
          .margin({ left: 8 })
          .padding({ left: 10, right: 10 })
          .onClick(() => {
            this.terminalMode = !this.terminalMode;
            this.maybeLoadWebEntry(true);
          })
      }

      // QR Scan
      Button('扫码')
        .height(34)
        .fontSize(12)
        .fontColor('#E2E8F0')
        .backgroundColor('#1E293B')
        .borderRadius(8)
        .margin({ left: 6 })
        .padding({ left: 10, right: 10 })
        .onClick(() => {
          this.startQrScan();
        })

      // More menu
      Button('更多')
        .height(34)
        .fontSize(12)
        .fontColor('#E2E8F0')
        .backgroundColor('#1E293B')
        .borderRadius(8)
        .margin({ left: 6 })
        .padding({ left: 10, right: 10 })
        .onClick(() => {
          this.activeModal = 'more';
          AppController.fetchServerHealth().then((info: ServerHealthInfo) => {
            this.serverHealth = info;
          });
        })
    }
    .width('100%')
    .padding({ left: 12, right: 12, top: 8, bottom: 8 })
    .backgroundColor('#0F172A')
  }

  @Builder
  private WelcomeView() {
    Column() {
      Text('iFlyTerm for HarmonyOS')
        .fontColor('#F8FAFC')
        .fontSize(22)
        .fontWeight(FontWeight.Bold)
        .margin({ bottom: 8 })
      Text('随身接续桌面端 AI CLI（agy / claude / codex / pi）与实时终端')
        .fontColor('#94A3B8')
        .fontSize(13)
        .textAlign(TextAlign.Center)
        .margin({ bottom: 24 })

      Button('扫码配对电脑')
        .width('100%')
        .height(44)
        .fontSize(15)
        .fontColor('#FFFFFF')
        .backgroundColor('#0284C7')
        .borderRadius(10)
        .margin({ bottom: 12 })
        .onClick(() => {
          this.startQrScan();
        })

      Row() {
        Row() {
          PasteButton({ text: PasteDescription.PASTE })
            .width('100%')
            .height(42)
            .backgroundColor('#1E293B')
            .fontColor('#E2E8F0')
            .borderRadius(10)
            .onClick((_event: ClickEvent, result: PasteButtonOnClickResult) => {
              if (result === PasteButtonOnClickResult.SUCCESS) {
                this.readClipboardAndHandle(false);
              } else {
                this.activeModal = 'pair_input';
              }
            })
        }
        .layoutWeight(1)

        Button('手动输入链接')
          .height(42)
          .layoutWeight(1)
          .fontSize(14)
          .fontColor('#E2E8F0')
          .backgroundColor('#1E293B')
          .borderRadius(10)
          .margin({ left: 10 })
          .onClick(() => {
            this.activeModal = 'pair_input';
          })
      }
      .width('100%')
      .margin({ bottom: 12 })

      Row() {
        Button('手动配置直连 / TS')
          .height(40)
          .layoutWeight(1)
          .fontSize(13)
          .fontColor('#CBD5E1')
          .backgroundColor('#172033')
          .borderRadius(10)
          .onClick(() => {
            this.activeModal = 'manual_host';
          })

        Button('官方中转账号')
          .height(40)
          .layoutWeight(1)
          .fontSize(13)
          .fontColor('#CBD5E1')
          .backgroundColor('#172033')
          .borderRadius(10)
          .margin({ left: 10 })
          .onClick(() => {
            this.activeModal = 'account';
          })
      }
      .width('100%')
    }
    .width('100%')
    .layoutWeight(1)
    .justifyContent(FlexAlign.Center)
    .padding(24)
    .backgroundColor('#0B1120')
  }

  @Builder
  private TunnelWaitOrErrorView() {
    Column() {
      Text(this.activeHost ? this.activeHost.name : '')
        .fontColor('#F8FAFC')
        .fontSize(18)
        .fontWeight(FontWeight.Bold)
        .margin({ bottom: 6 })
      Text(this.statusBadgeText())
        .fontColor('#38BDF8')
        .fontSize(14)
        .margin({ bottom: 10 })

      if (this.tunnelStatus.lastError.length > 0) {
        Text(this.tunnelStatus.lastError)
          .fontColor('#FCA5A5')
          .fontSize(12)
          .textAlign(TextAlign.Center)
          .padding(12)
          .backgroundColor('#2A1215')
          .borderRadius(8)
          .width('100%')
          .margin({ bottom: 14 })
      } else if (this.tunnelStatus.lastLog.length > 0) {
        Text(this.tunnelStatus.lastLog)
          .fontColor('#94A3B8')
          .fontSize(12)
          .textAlign(TextAlign.Center)
          .margin({ bottom: 14 })
      }

      if (this.tunnelStatus.state === 'needs_login' && this.tunnelStatus.authUrl.length > 0) {
        Button('打开 Tailscale 授权登录页')
          .width('100%')
          .height(42)
          .backgroundColor('#0284C7')
          .fontColor('#FFFFFF')
          .borderRadius(10)
          .margin({ bottom: 10 })
          .onClick(() => {
            AppController.openExternalUrl(this.tunnelStatus.authUrl);
          })
      }

      Row() {
        Button('重连 / 唤醒网络')
          .height(40)
          .layoutWeight(1)
          .backgroundColor('#1E293B')
          .fontColor('#F8FAFC')
          .borderRadius(8)
          .onClick(() => {
            TsnetBridge.syncSystemInterfaces();
            TsnetBridge.notifyNetworkChangeEx('manual_retry');
            if (this.activeHost) {
              AppController.switchActiveHost(this.activeHost.id, true);
            }
          })

        Button('诊断日志')
          .height(40)
          .layoutWeight(1)
          .backgroundColor('#1E293B')
          .fontColor('#CBD5E1')
          .borderRadius(8)
          .margin({ left: 10 })
          .onClick(() => {
            this.diagText = AppController.getCombinedDiagLogs();
            this.activeModal = 'diag';
          })
      }
      .width('100%')
    }
    .width('100%')
    .layoutWeight(1)
    .justifyContent(FlexAlign.Center)
    .padding(24)
    .backgroundColor('#0B1120')
  }

  @Builder
  private ShortcutKeyButton(label: string, payload: string) {
    Button(label)
      .height(32)
      .fontSize(12)
      .fontColor('#E2E8F0')
      .backgroundColor('#1E293B')
      .borderRadius(6)
      .padding({ left: 10, right: 10 })
      .margin({ right: 6 })
      .onClick(() => {
        this.sendTerminalInput(payload);
      })
  }

  @Builder
  private TerminalShortcutBar() {
    Scroll() {
      Row() {
        this.ShortcutKeyButton('Esc', '\u001b')
        this.ShortcutKeyButton('Tab', '\t')
        this.ShortcutKeyButton('Ctrl+C', '\u0003')
        this.ShortcutKeyButton('Alt+M', '\u001bm')
        this.ShortcutKeyButton('↑', '\u001b[A')
        this.ShortcutKeyButton('↓', '\u001b[B')
        this.ShortcutKeyButton('←', '\u001b[D')
        this.ShortcutKeyButton('→', '\u001b[C')
        this.ShortcutKeyButton('Enter', '\r')
        PasteButton({ text: PasteDescription.PASTE })
          .height(32)
          .backgroundColor('#0284C7')
          .fontColor('#FFFFFF')
          .borderRadius(6)
          .onClick((_event: ClickEvent, result: PasteButtonOnClickResult) => {
            if (result === PasteButtonOnClickResult.SUCCESS) {
              this.readClipboardAndHandle(true);
            }
          })
      }
      .padding({ left: 10, right: 10, top: 6, bottom: 6 })
    }
    .scrollable(ScrollDirection.Horizontal)
    .scrollBar(BarState.Off)
    .width('100%')
    .backgroundColor('#0F172A')
  }

  @Builder
  private WebWorkspace() {
    Column() {
      if (this.webLoadingProgress > 0 && this.webLoadingProgress < 100) {
        Progress({ value: this.webLoadingProgress, total: 100, type: ProgressType.Linear })
          .width('100%')
          .height(2)
          .color('#38BDF8')
      }

      if (this.webErrorText.length > 0) {
        Row() {
          Text(this.webErrorText)
            .fontColor('#FCA5A5')
            .fontSize(12)
            .layoutWeight(1)
            .maxLines(2)
          Button('刷新')
            .height(28)
            .fontSize(11)
            .backgroundColor('#334155')
            .fontColor('#F8FAFC')
            .onClick(() => {
              this.webErrorText = '';
              TsnetBridge.notifyNetworkChangeEx('web_reload');
              this.maybeLoadWebEntry(true);
            })
        }
        .width('100%')
        .padding({ left: 12, right: 12, top: 6, bottom: 6 })
        .backgroundColor('#2A1215')
      }

      Web({
        src: this.currentLoadedUrl.length > 0
          ? this.currentLoadedUrl
          : AppController.resolveWebEntryUrl(this.terminalMode),
        controller: this.webController
      })
        .layoutWeight(1)
        .width('100%')
        .backgroundColor('#0B1120')
        .javaScriptAccess(true)
        .domStorageAccess(true)
        .imageAccess(true)
        .onlineImageAccess(true)
        .fileAccess(false)
        .mixedMode(MixedMode.None)
        .onControllerAttached(() => {
          this.bindDownloadDelegateIfNeeded();
          const cookieReady = AppController.prepareWebCookieForCurrentTunnel();
          if (cookieReady && (this.currentLoadedUrl.length === 0 || this.webErrorText.length > 0)) {
            this.maybeLoadWebEntry(true);
          }
        })
        .onProgressChange((event) => {
          if (event) {
            this.webLoadingProgress = event.newProgress;
          }
        })
        .onErrorReceive((event) => {
          if (event && event.request && event.request.isMainFrame()) {
            const info = event.error ? event.error.getErrorInfo() : '连接中断';
            this.webErrorText = `页面加载异常：${info}`;
            TsnetBridge.notifyNetworkChangeEx('web_error');
          }
        })
        .onHttpErrorReceive((event) => {
          if (event && event.request && event.request.isMainFrame()) {
            const code = event.response ? event.response.getResponseCode() : 0;
            if (code >= 400) {
              this.webErrorText = `服务端返回 HTTP ${code}，请点击刷新或检查电脑端状态`;
            }
          }
        })
        .onPermissionRequest((event) => {
          if (!event || !event.request) {
            return;
          }
          const origin = (event.request.getOrigin() || '').toLowerCase().replace(/\/+$/, '');
          const base = AppController.resolveBaseUrl().toLowerCase().replace(/\/+$/, '');
          if (base.length > 0 && origin === base) {
            event.request.grant(event.request.getAccessibleResource());
          } else {
            event.request.deny();
          }
        })
        .onLoadIntercept((event) => {
          if (!event || !event.data) {
            return false;
          }
          const reqUrl = event.data.getRequestUrl();
          if (!reqUrl) {
            return false;
          }
          const lower = reqUrl.toLowerCase();
          if (lower.startsWith('blob:') || lower.startsWith('data:') || lower === 'about:blank') {
            return false;
          }
          if (!lower.startsWith('http://') && !lower.startsWith('https://')) {
            if (lower.startsWith('iflyterm://') || lower.startsWith('tailterm://') || lower.startsWith('agychat://')) {
              this.handleIncomingUri(reqUrl);
            }
            return true;
          }
          const base = AppController.resolveBaseUrl().toLowerCase().replace(/\/+$/, '');
          const isSameOrigin = base.length > 0 && (
            lower === base ||
            lower.startsWith(`${base}/`) ||
            lower.startsWith(`${base}?`) ||
            lower.startsWith(`${base}#`)
          );
          if (isSameOrigin) {
            return false;
          }
          if (event.data.isMainFrame()) {
            AppController.openExternalUrl(reqUrl);
          }
          return true;
        })

      if (this.terminalMode && this.showShortcutBar) {
        this.TerminalShortcutBar()
      }
    }
    .width('100%')
    .layoutWeight(1)
  }

  @Builder
  private ModalOverlay() {
    Column() {
      // Dim backdrop
      Blank()
        .layoutWeight(1)
        .width('100%')
        .onClick(() => {
          this.activeModal = 'none';
        })

      // Bottom sheet container
      Column() {
        Row() {
          Text(this.modalTitle())
            .fontColor('#F8FAFC')
            .fontSize(16)
            .fontWeight(FontWeight.Bold)
            .layoutWeight(1)
          Button('关闭')
            .height(30)
            .fontSize(12)
            .fontColor('#CBD5E1')
            .backgroundColor('#334155')
            .borderRadius(6)
            .onClick(() => {
              this.activeModal = 'none';
            })
        }
        .width('100%')
        .margin({ bottom: 12 })

        Scroll() {
          Column() {
            if (this.activeModal === 'hosts') {
              this.HostsSheetBody()
            } else if (this.activeModal === 'pair_input') {
              this.PairInputSheetBody()
            } else if (this.activeModal === 'manual_host') {
              this.ManualHostSheetBody()
            } else if (this.activeModal === 'more') {
              this.MoreSheetBody()
            } else if (this.activeModal === 'account') {
              this.AccountSheetBody()
            } else if (this.activeModal === 'diag') {
              this.DiagSheetBody()
            } else if (this.activeModal === 'downloads') {
              this.DownloadsSheetBody()
            } else if (this.activeModal === 'update') {
              this.UpdateSheetBody()
            }
          }
          .width('100%')
        }
        .constraintSize({ maxHeight: '72%' })
        .width('100%')
      }
      .width('100%')
      .padding(16)
      .backgroundColor('#111827')
      .borderRadius({ topLeft: 18, topRight: 18 })
    }
    .width('100%')
    .height('100%')
    .backgroundColor('#80000000')
  }

  private modalTitle(): string {
    if (this.activeModal === 'hosts') {
      return '主机管理';
    }
    if (this.activeModal === 'pair_input') {
      return '配对新电脑';
    }
    if (this.activeModal === 'manual_host') {
      return '手动添加主机';
    }
    if (this.activeModal === 'more') {
      return '设置与工具';
    }
    if (this.activeModal === 'account') {
      return '官方中转账号';
    }
    if (this.activeModal === 'diag') {
      return '诊断日志';
    }
    if (this.activeModal === 'downloads') {
      return '下载管理';
    }
    if (this.activeModal === 'update') {
      return '版本检查（鸿蒙侧载）';
    }
    return '';
  }

  @Builder
  private HostsSheetBody() {
    Column() {
      if (this.hosts.length === 0) {
        Text('暂未添加任何电脑主机')
          .fontColor('#94A3B8')
          .fontSize(13)
          .margin({ bottom: 12 })
      } else {
        ForEach(this.hosts, (h: HostProfile) => {
          Row() {
            Column() {
              Row() {
                Text(h.osBadge())
                  .fontColor('#38BDF8')
                  .fontSize(10)
                  .padding({ left: 6, right: 6, top: 2, bottom: 2 })
                  .backgroundColor('#1E293B')
                  .borderRadius(4)
                  .margin({ right: 6 })
                Text(h.name)
                  .fontColor('#F8FAFC')
                  .fontSize(14)
                  .fontWeight(FontWeight.Medium)
              }
              Text(`${connectionModeDisplayName(h.mode)} · ${h.shortSummary()}`)
                .fontColor('#94A3B8')
                .fontSize(11)
                .margin({ top: 4 })
                .maxLines(1)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
            }
            .alignItems(HorizontalAlign.Start)
            .layoutWeight(1)
            .onClick(() => {
              this.activeModal = 'none';
              AppController.switchActiveHost(h.id, false);
            })

            if (this.activeHost && this.activeHost.id === h.id) {
              Text('当前')
                .fontColor('#22C55E')
                .fontSize(11)
                .margin({ right: 8 })
            }

            Button('删除')
              .height(28)
              .fontSize(11)
              .fontColor('#FCA5A5')
              .backgroundColor('#2A1215')
              .borderRadius(6)
              .onClick(() => {
                this.confirmDeleteHost = h;
              })
          }
          .width('100%')
          .padding(12)
          .backgroundColor(this.activeHost && this.activeHost.id === h.id ? '#1E293B' : '#0F172A')
          .borderRadius(10)
          .margin({ bottom: 8 })
        }, (h: HostProfile) => `${h.id}_${h.name}_${h.mode}`)
      }

      if (this.confirmDeleteHost) {
        Column() {
          Text(`确认删除「${this.confirmDeleteHost.name}」？${this.confirmDeleteHost.mode === 'relay' ? '（将同时尝试解绑云端中转配额）' : ''}`)
            .fontColor('#FCA5A5')
            .fontSize(12)
            .width('100%')
            .margin({ bottom: 8 })
          Row() {
            Button('取消')
              .height(32)
              .layoutWeight(1)
              .fontSize(12)
              .backgroundColor('#1E293B')
              .fontColor('#E2E8F0')
              .onClick(() => {
                this.confirmDeleteHost = null;
              })
            Button('确认删除')
              .height(32)
              .layoutWeight(1)
              .fontSize(12)
              .backgroundColor('#991B1B')
              .fontColor('#FFFFFF')
              .margin({ left: 8 })
              .onClick(() => {
                const target = this.confirmDeleteHost;
                this.confirmDeleteHost = null;
                if (target) {
                  AppController.deleteHost(target.id, target.mode === 'relay').then((msg: string) => {
                    this.showToast(msg);
                    this.syncFromController();
                  });
                }
              })
          }
          .width('100%')
        }
        .width('100%')
        .padding(10)
        .backgroundColor('#2A1215')
        .borderRadius(8)
        .margin({ bottom: 10 })
      }

      Row() {
        Button('扫码配对')
          .height(38)
          .layoutWeight(1)
          .fontSize(13)
          .backgroundColor('#0284C7')
          .fontColor('#FFFFFF')
          .borderRadius(8)
          .onClick(() => {
            this.activeModal = 'none';
            this.startQrScan();
          })

        Button('粘贴链接')
          .height(38)
          .layoutWeight(1)
          .fontSize(13)
          .backgroundColor('#1E293B')
          .fontColor('#E2E8F0')
          .borderRadius(8)
          .margin({ left: 8 })
          .onClick(() => {
            this.activeModal = 'pair_input';
          })

        Button('手动添加')
          .height(38)
          .layoutWeight(1)
          .fontSize(13)
          .backgroundColor('#1E293B')
          .fontColor('#E2E8F0')
          .borderRadius(8)
          .margin({ left: 8 })
          .onClick(() => {
            this.activeModal = 'manual_host';
          })
      }
      .width('100%')
      .margin({ top: 6 })
    }
    .width('100%')
  }

  private getNonOfficialRelayWarning(): string {
    const parsed = AppController.parsePairUri(this.pairInputText);
    if (!parsed || parsed.mode !== 'relay' || parsed.relayUrl.length === 0) {
      return '';
    }
    const isOfficial = RelayAccountStore.isOfficialRelayUrl(HostStore.getRelayStateDir(), parsed.relayUrl);
    if (isOfficial) {
      return '';
    }
    const host = extractHostFromUrl(parsed.relayUrl) || parsed.relayUrl;
    return `注意：该配对链接指向非官方自建中转 (${host})，请确认该服务器由您本人信任并部署。`;
  }

  @Builder
  private PairInputSheetBody() {
    Column() {
      Text('粘贴电脑端生成的 iflyterm://pair?... 配对链接')
        .fontColor('#94A3B8')
        .fontSize(12)
        .width('100%')
        .margin({ bottom: 8 })

      if (this.getNonOfficialRelayWarning().length > 0) {
        Text(this.getNonOfficialRelayWarning())
          .fontColor('#FDE68A')
          .fontSize(12)
          .width('100%')
          .padding(10)
          .backgroundColor('#451A03')
          .borderRadius(8)
          .margin({ bottom: 8 })
      }

      TextArea({ placeholder: 'iflyterm://pair?mode=relay&...', text: this.pairInputText })
        .height(92)
        .width('100%')
        .fontColor('#F8FAFC')
        .backgroundColor('#0F172A')
        .borderRadius(8)
        .onChange((val: string) => {
          this.pairInputText = val;
        })
        .margin({ bottom: 10 })

      TextInput({ placeholder: '主机备注名（可选）', text: this.pairCustomName })
        .height(40)
        .width('100%')
        .fontColor('#F8FAFC')
        .backgroundColor('#0F172A')
        .borderRadius(8)
        .onChange((val: string) => {
          this.pairCustomName = val;
        })
        .margin({ bottom: 12 })

      Row() {
        PasteButton({ text: PasteDescription.PASTE })
          .height(40)
          .backgroundColor('#1E293B')
          .fontColor('#E2E8F0')
          .borderRadius(8)
          .onClick((_event: ClickEvent, result: PasteButtonOnClickResult) => {
            if (result === PasteButtonOnClickResult.SUCCESS) {
              try {
                const pb = pasteboard.getSystemPasteboard();
                pb.getData().then((data: pasteboard.PasteData) => {
                  const t = (data.getPrimaryText() || '').trim();
                  if (t.length > 0) {
                    this.pairInputText = t;
                  }
                });
              } catch (_) {
              }
            }
          })

        Button(this.pairingBusy ? '配对中...' : '确认配对并连接')
          .height(40)
          .layoutWeight(1)
          .backgroundColor('#0284C7')
          .fontColor('#FFFFFF')
          .borderRadius(8)
          .margin({ left: 10 })
          .enabled(!this.pairingBusy)
          .onClick(() => {
            this.submitPairFromDialog();
          })
      }
      .width('100%')
    }
    .width('100%')
  }

  @Builder
  private ManualHostSheetBody() {
    Column() {
      Row() {
        Button('局域网 / HTTPS 直连')
          .height(34)
          .layoutWeight(1)
          .fontSize(12)
          .backgroundColor(this.manualMode === 'direct' ? '#0284C7' : '#1E293B')
          .fontColor('#FFFFFF')
          .borderRadius(8)
          .onClick(() => {
            this.manualMode = 'direct';
          })
        Button('内置 Tailscale')
          .height(34)
          .layoutWeight(1)
          .fontSize(12)
          .backgroundColor(this.manualMode === 'tsnet' ? '#0284C7' : '#1E293B')
          .fontColor('#FFFFFF')
          .borderRadius(8)
          .margin({ left: 8 })
          .onClick(() => {
            this.manualMode = 'tsnet';
          })
      }
      .width('100%')
      .margin({ bottom: 12 })

      TextInput({ placeholder: '主机名称（如 Office-Win）', text: this.manualName })
        .height(40)
        .width('100%')
        .fontColor('#F8FAFC')
        .backgroundColor('#0F172A')
        .borderRadius(8)
        .onChange((v: string) => {
          this.manualName = v;
        })
        .margin({ bottom: 10 })

      if (this.manualMode === 'direct') {
        TextInput({ placeholder: 'http://192.168.1.10:7681 或 https://term.example.com', text: this.manualDirectUrl })
          .height(40)
          .width('100%')
          .fontColor('#F8FAFC')
          .backgroundColor('#0F172A')
          .borderRadius(8)
          .onChange((v: string) => {
            this.manualDirectUrl = v;
          })
          .margin({ bottom: 12 })
      } else {
        TextInput({ placeholder: 'Tailscale 目标地址（如 100.x.y.z:7681）', text: this.manualTsAddr })
          .height(40)
          .width('100%')
          .fontColor('#F8FAFC')
          .backgroundColor('#0F172A')
          .borderRadius(8)
          .onChange((v: string) => {
            this.manualTsAddr = v;
          })
          .margin({ bottom: 10 })
        TextInput({ placeholder: '目标主机名（可选）', text: this.manualTsHost })
          .height(40)
          .width('100%')
          .fontColor('#F8FAFC')
          .backgroundColor('#0F172A')
          .borderRadius(8)
          .onChange((v: string) => {
            this.manualTsHost = v;
          })
          .margin({ bottom: 10 })
        TextInput({ placeholder: 'Tailscale AuthKey（可选，留空走浏览器登录）', text: this.manualTsAuthKey })
          .height(40)
          .width('100%')
          .type(InputType.Password)
          .fontColor('#F8FAFC')
          .backgroundColor('#0F172A')
          .borderRadius(8)
          .onChange((v: string) => {
            this.manualTsAuthKey = v;
          })
          .margin({ bottom: 12 })
      }

      Button('保存并连接')
        .width('100%')
        .height(42)
        .backgroundColor('#0284C7')
        .fontColor('#FFFFFF')
        .borderRadius(8)
        .onClick(() => {
          this.submitManualHost();
        })
    }
    .width('100%')
  }

  @Builder
  private MoreSheetBody() {
    Column() {
      // Reload & poke
      Button('刷新页面并唤醒隧道连接')
        .width('100%')
        .height(40)
        .backgroundColor('#1E293B')
        .fontColor('#F8FAFC')
        .borderRadius(8)
        .margin({ bottom: 8 })
        .onClick(() => {
          TsnetBridge.syncSystemInterfaces();
          TsnetBridge.notifyNetworkChangeEx('manual_refresh');
          this.maybeLoadWebEntry(true);
          this.activeModal = 'none';
        })

      // P2P mode selector
      Text('P2P 直连加速模式（中转自动升级）')
        .fontColor('#94A3B8')
        .fontSize(12)
        .width('100%')
        .margin({ top: 4, bottom: 6 })

      Row() {
        Button('自动')
          .height(34)
          .layoutWeight(1)
          .fontSize(12)
          .backgroundColor(this.p2pMode === 'auto' ? '#0284C7' : '#1E293B')
          .fontColor('#FFFFFF')
          .borderRadius(8)
          .onClick(() => {
            AppController.setP2PMode('auto');
          })
        Button('仅局域网')
          .height(34)
          .layoutWeight(1)
          .fontSize(12)
          .backgroundColor(this.p2pMode === 'lan_only' ? '#0284C7' : '#1E293B')
          .fontColor('#FFFFFF')
          .borderRadius(8)
          .margin({ left: 6 })
          .onClick(() => {
            AppController.setP2PMode('lan_only');
          })
        Button('关闭')
          .height(34)
          .layoutWeight(1)
          .fontSize(12)
          .backgroundColor(this.p2pMode === 'off' ? '#0284C7' : '#1E293B')
          .fontColor('#FFFFFF')
          .borderRadius(8)
          .margin({ left: 6 })
          .onClick(() => {
            AppController.setP2PMode('off');
          })
      }
      .width('100%')
      .margin({ bottom: 10 })

      // Terminal shortcut bar toggle
      Row() {
        Text('终端底部虚拟快捷键栏')
          .fontColor('#E2E8F0')
          .fontSize(13)
          .layoutWeight(1)
        Toggle({ type: ToggleType.Switch, isOn: this.showShortcutBar })
          .onChange((isOn: boolean) => {
            this.showShortcutBar = isOn;
            HostStore.setTermShortcutBarVisible(isOn);
          })
      }
      .width('100%')
      .padding({ left: 10, right: 10, top: 8, bottom: 8 })
      .backgroundColor('#0F172A')
      .borderRadius(8)
      .margin({ bottom: 10 })

      // Remote server health & upgrade
      if (this.activeHost) {
        Column() {
          Text(this.serverHealth && this.serverHealth.ok
            ? `电脑端版本：${this.serverHealth.version || '未知'} (${this.serverHealth.os || 'PC'}${this.serverHealth.hostname.length > 0 ? ' · ' + this.serverHealth.hostname : ''})`
            : `电脑端健康检查：${this.serverHealth ? this.serverHealth.error : '检测中...'}`)
            .fontColor('#CBD5E1')
            .fontSize(12)
            .width('100%')
            .margin({ bottom: 8 })

          Button('触发电脑端一键安全自升级')
            .width('100%')
            .height(36)
            .fontSize(12)
            .backgroundColor('#1E293B')
            .fontColor('#38BDF8')
            .borderRadius(8)
            .onClick(() => {
              this.upgradeTip = '正在触发...';
              AppController.triggerServerUpgrade().then((res) => {
                this.upgradeTip = res.message;
                this.showToast(res.message);
              });
            })

          if (this.upgradeTip.length > 0) {
            Text(this.upgradeTip)
              .fontColor('#94A3B8')
              .fontSize(11)
              .width('100%')
              .margin({ top: 6 })
          }
        }
        .width('100%')
        .padding(10)
        .backgroundColor('#0F172A')
        .borderRadius(8)
        .margin({ bottom: 10 })
      }

      Row() {
        Button('官方中转账号')
          .height(38)
          .layoutWeight(1)
          .fontSize(12)
          .backgroundColor('#1E293B')
          .fontColor('#E2E8F0')
          .borderRadius(8)
          .onClick(() => {
            this.activeModal = 'account';
          })
        Button('下载管理')
          .height(38)
          .layoutWeight(1)
          .fontSize(12)
          .backgroundColor('#1E293B')
          .fontColor('#E2E8F0')
          .borderRadius(8)
          .margin({ left: 8 })
          .onClick(() => {
            this.activeModal = 'downloads';
          })
      }
      .width('100%')
      .margin({ bottom: 8 })

      Row() {
        Button('诊断日志')
          .height(38)
          .layoutWeight(1)
          .fontSize(12)
          .backgroundColor('#1E293B')
          .fontColor('#E2E8F0')
          .borderRadius(8)
          .onClick(() => {
            this.diagText = AppController.getCombinedDiagLogs();
            this.activeModal = 'diag';
          })
        Button(`检查新版 (v${AppController.getAppVersionName()})`)
          .height(38)
          .layoutWeight(1)
          .fontSize(12)
          .backgroundColor('#1E293B')
          .fontColor('#E2E8F0')
          .borderRadius(8)
          .margin({ left: 8 })
          .onClick(() => {
            this.activeModal = 'update';
            this.releaseInfo = null;
            AppController.checkHarmonyReleaseUpdate().then((info: ReleaseCheckInfo) => {
              this.releaseInfo = info;
            });
          })
      }
      .width('100%')
    }
    .width('100%')
  }

  @Builder
  private AccountSheetBody() {
    Column() {
      if (this.accounts.length === 0) {
        Text('尚未登录官方公网中转账号。通过 GitHub Star 或邀请码可免费解锁 3 台主机配额。')
          .fontColor('#94A3B8')
          .fontSize(12)
          .width('100%')
          .margin({ bottom: 12 })
      } else {
        ForEach(this.accounts, (acc: RelayAccountEntry) => {
          Column() {
            Row() {
              Text(`${acc.sub} · ${acc.tier}`)
                .fontColor('#F8FAFC')
                .fontSize(14)
                .fontWeight(FontWeight.Medium)
                .layoutWeight(1)
              Text(acc.isExpired() ? '已过期' : `剩余 ${acc.remainingDays()} 天`)
                .fontColor(acc.isExpired() ? '#EF4444' : '#22C55E')
                .fontSize(11)
            }
            .width('100%')
            Text(`配额上限：${acc.maxHosts} 台主机`)
              .fontColor('#94A3B8')
              .fontSize(11)
              .width('100%')
              .margin({ top: 4, bottom: 8 })

            Row() {
              Button('刷新续期')
                .height(30)
                .fontSize(11)
                .backgroundColor('#1E293B')
                .fontColor('#38BDF8')
                .borderRadius(6)
                .onClick(() => {
                  this.accountOpText = '正在刷新通行证...';
                  RelayAccountStore.refreshAccount(HostStore.getRelayStateDir(), acc.sub).then((res) => {
                    this.accountOpText = res.ok ? '通行证刷新成功' : `刷新失败：${res.error}`;
                    this.syncFromController();
                  });
                })
              Button('云端绑定列表')
                .height(30)
                .fontSize(11)
                .backgroundColor('#1E293B')
                .fontColor('#E2E8F0')
                .borderRadius(6)
                .margin({ left: 6 })
                .onClick(() => {
                  this.accountOpText = '正在查询云端主机...';
                  this.bindingsAccountSub = acc.sub;
                  TsnetBridge.listRelayBindings(AppController.getDefaultOfficialRelayUrl(), acc.passport)
                    .then((res: RelayBindingsResult) => {
                      this.bindingsResult = res;
                      this.accountOpText = res.ok
                        ? `已绑定 ${res.bindings.length}/${res.maxHosts} 台`
                        : `查询失败：${res.error}`;
                    });
                })
              Button('退出')
                .height(30)
                .fontSize(11)
                .backgroundColor('#2A1215')
                .fontColor('#FCA5A5')
                .borderRadius(6)
                .margin({ left: 6 })
                .onClick(() => {
                  RelayAccountStore.removeAccount(acc.sub);
                  this.syncFromController();
                })
            }
            .width('100%')
          }
          .width('100%')
          .padding(10)
          .backgroundColor('#0F172A')
          .borderRadius(8)
          .margin({ bottom: 8 })
        }, (acc: RelayAccountEntry) => `${acc.sub}_${acc.exp}_${acc.maxHosts}`)
      }

      if (this.bindingsResult && this.bindingsResult.ok && this.bindingsResult.bindings.length > 0) {
        Column() {
          Text('云端已绑定电脑：')
            .fontColor('#CBD5E1')
            .fontSize(12)
            .width('100%')
            .margin({ bottom: 6 })
          ForEach(this.bindingsResult.bindings, (b: RelayBindingEntry) => {
            Row() {
              Text(`${b.hostLabel || b.nodeId.slice(0, 10)} (${b.online ? '在线' : '离线'})`)
                .fontColor('#E2E8F0')
                .fontSize(12)
                .layoutWeight(1)
              Button('解绑')
                .height(26)
                .fontSize(11)
                .backgroundColor('#2A1215')
                .fontColor('#FCA5A5')
                .onClick(() => {
                  const targetAcc = this.bindingsAccountSub.length > 0
                    ? RelayAccountStore.getAccount(this.bindingsAccountSub)
                    : RelayAccountStore.getPrimaryAccount();
                  if (!targetAcc) {
                    return;
                  }
                  TsnetBridge.unbindRelay(AppController.getDefaultOfficialRelayUrl(), targetAcc.passport, b.nodeId)
                    .then((res) => {
                      this.showToast(res.ok ? '已解绑' : `解绑失败：${res.error}`);
                    });
                })
            }
            .width('100%')
            .margin({ bottom: 4 })
          }, (b: RelayBindingEntry) => `${b.nodeId}_${b.online ? '1' : '0'}`)
        }
        .width('100%')
        .padding(10)
        .backgroundColor('#0F172A')
        .borderRadius(8)
        .margin({ bottom: 10 })
      }

      Button('使用 GitHub 登录官方中转')
        .width('100%')
        .height(40)
        .backgroundColor('#0284C7')
        .fontColor('#FFFFFF')
        .borderRadius(8)
        .margin({ bottom: 10 })
        .onClick(() => {
          RelayAccountStore.createMobilePkceLoginUrl().then((url: string) => {
            AppController.openExternalUrl(url);
          });
        })

      Row() {
        TextInput({ placeholder: '输入邀请码兑换通行证', text: this.inviteCodeInput })
          .height(38)
          .layoutWeight(1)
          .fontColor('#F8FAFC')
          .backgroundColor('#0F172A')
          .borderRadius(8)
          .onChange((v: string) => {
            this.inviteCodeInput = v;
          })
        Button('兑换')
          .height(38)
          .fontSize(12)
          .backgroundColor('#1E293B')
          .fontColor('#38BDF8')
          .borderRadius(8)
          .margin({ left: 8 })
          .onClick(() => {
            if (this.inviteCodeInput.trim().length === 0) {
              return;
            }
            this.accountOpText = '正在兑换...';
            RelayAccountStore.redeemInviteCode(HostStore.getRelayStateDir(), this.inviteCodeInput).then((res) => {
              this.accountOpText = res.ok ? '兑换成功' : `兑换失败：${res.error}`;
              if (res.ok) {
                this.inviteCodeInput = '';
                this.syncFromController();
              }
            });
          })
      }
      .width('100%')

      if (this.accountOpText.length > 0) {
        Text(this.accountOpText)
          .fontColor('#94A3B8')
          .fontSize(12)
          .width('100%')
          .margin({ top: 8 })
      }
    }
    .width('100%')
  }

  @Builder
  private DiagSheetBody() {
    Column() {
      Row() {
        Button('刷新')
          .height(32)
          .fontSize(12)
          .backgroundColor('#1E293B')
          .fontColor('#E2E8F0')
          .onClick(() => {
            this.diagText = AppController.getCombinedDiagLogs();
          })
        Button('复制全部')
          .height(32)
          .fontSize(12)
          .backgroundColor('#0284C7')
          .fontColor('#FFFFFF')
          .margin({ left: 8 })
          .onClick(() => {
            this.copyToClipboard(this.diagText, '已复制诊断日志');
          })
        Button('清空')
          .height(32)
          .fontSize(12)
          .backgroundColor('#2A1215')
          .fontColor('#FCA5A5')
          .margin({ left: 8 })
          .onClick(() => {
            AppController.clearAllDiagLogs();
            this.diagText = AppController.getCombinedDiagLogs();
          })
      }
      .width('100%')
      .margin({ bottom: 10 })

      Text(this.diagText.length > 0 ? this.diagText : '(暂无日志)')
        .fontColor('#CBD5E1')
        .fontSize(11)
        .fontFamily('monospace')
        .width('100%')
        .padding(10)
        .backgroundColor('#0B1120')
        .borderRadius(8)
    }
    .width('100%')
  }

  @Builder
  private DownloadsSheetBody() {
    Column() {
      if (this.downloads.length === 0) {
        Text('暂无下载记录。在对话或文件预览中点击下载即可在此导出到公共目录。')
          .fontColor('#94A3B8')
          .fontSize(12)
          .width('100%')
      } else {
        ForEach(this.downloads, (rec: DownloadRecord) => {
          Row() {
            Column() {
              Text(rec.fileName)
                .fontColor('#F8FAFC')
                .fontSize(13)
                .maxLines(1)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
              Text(`${rec.state} · ${Math.floor(rec.receivedBytes / 1024)} KB`)
                .fontColor('#94A3B8')
                .fontSize(11)
                .margin({ top: 2 })
            }
            .alignItems(HorizontalAlign.Start)
            .layoutWeight(1)

            if (rec.state === 'done') {
              Button('导出保存')
                .height(30)
                .fontSize(11)
                .backgroundColor('#0284C7')
                .fontColor('#FFFFFF')
                .onClick(() => {
                  this.exportDownloadRecord(rec);
                })
            }
          }
          .width('100%')
          .padding(10)
          .backgroundColor('#0F172A')
          .borderRadius(8)
          .margin({ bottom: 8 })
        }, (rec: DownloadRecord) => `${rec.id}_${rec.state}_${rec.receivedBytes}`)
      }
    }
    .width('100%')
  }

  @Builder
  private UpdateSheetBody() {
    Column() {
      Text(`当前安装版本：v${AppController.getAppVersionName()}`)
        .fontColor('#E2E8F0')
        .fontSize(13)
        .width('100%')
        .margin({ bottom: 8 })

      Text('鸿蒙 NEXT 侧载应用无法在手机端直接拉起安装未签名 .hap，请下载新版 unsigned.hap 后使用小白调试助手 (auto-installer) 覆盖重签，本地主机与登录数据会保留。')
        .fontColor('#94A3B8')
        .fontSize(12)
        .width('100%')
        .margin({ bottom: 12 })

      if (!this.releaseInfo) {
        Text('正在检查 GitHub Release 最新版本...')
          .fontColor('#38BDF8')
          .fontSize(13)
      } else if (!this.releaseInfo.ok) {
        Text(`检查失败：${this.releaseInfo.error}`)
          .fontColor('#FCA5A5')
          .fontSize(12)
      } else {
        Text(this.releaseInfo.hasUpdate
          ? `发现新版：${this.releaseInfo.latestTag}`
          : `已是最新版本（${this.releaseInfo.latestTag}）`)
          .fontColor(this.releaseInfo.hasUpdate ? '#22C55E' : '#38BDF8')
          .fontSize(14)
          .fontWeight(FontWeight.Medium)
          .width('100%')
          .margin({ bottom: 8 })

        if (this.releaseInfo.notes.length > 0) {
          Text(this.releaseInfo.notes)
            .fontColor('#CBD5E1')
            .fontSize(11)
            .width('100%')
            .padding(10)
            .backgroundColor('#0F172A')
            .borderRadius(8)
            .margin({ bottom: 10 })
        }

        Row() {
          Button('复制下载链接')
            .height(38)
            .layoutWeight(1)
            .fontSize(12)
            .backgroundColor('#1E293B')
            .fontColor('#E2E8F0')
            .onClick(() => {
              const target = this.releaseInfo && this.releaseInfo.hapDownloadUrl.length > 0
                ? this.releaseInfo.hapDownloadUrl
                : GITHUB_RELEASES_PAGE;
              this.copyToClipboard(target, '已复制新版下载链接');
            })
          Button('打开 Release 页面')
            .height(38)
            .layoutWeight(1)
            .fontSize(12)
            .backgroundColor('#0284C7')
            .fontColor('#FFFFFF')
            .margin({ left: 8 })
            .onClick(() => {
              AppController.openExternalUrl(this.releaseInfo ? this.releaseInfo.releaseUrl : GITHUB_RELEASES_PAGE);
            })
        }
        .width('100%')
      }
    }
    .width('100%')
  }

  build() {
    Stack() {
      Column() {
        this.TopBar()
        if (!this.activeHost) {
          this.WelcomeView()
        } else if (this.isTunnelReadyForWeb()) {
          this.WebWorkspace()
        } else {
          this.TunnelWaitOrErrorView()
        }
      }
      .width('100%')
      .height('100%')
      .backgroundColor('#0B1120')

      if (this.activeModal !== 'none') {
        this.ModalOverlay()
      }
    }
    .width('100%')
    .height('100%')
  }
}
