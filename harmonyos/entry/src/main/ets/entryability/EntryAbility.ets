import { AbilityConstant, UIAbility, Want } from '@kit.AbilityKit';
import { window } from '@kit.ArkUI';
import { webview } from '@kit.ArkWeb';
import { AppController } from '../core/AppController';
import { DiagLogStore } from '../core/DiagLogStore';

export default class EntryAbility extends UIAbility {
  private handleWantUri(want: Want | undefined): void {
    if (!want) {
      return;
    }
    const uri = want.uri;
    if (uri && uri.trim().length > 0) {
      AppController.dispatchIncomingUri(uri.trim());
    }
  }

  onCreate(want: Want, _launchParam: AbilityConstant.LaunchParam): void {
    try {
      webview.WebviewController.initializeWebEngine();
    } catch (e) {
      DiagLogStore.log('Web', `initializeWebEngine err: ${String(e)}`);
    }
    AppController.init(this.context);
    this.handleWantUri(want);
  }

  onNewWant(want: Want, _launchParam: AbilityConstant.LaunchParam): void {
    this.handleWantUri(want);
  }

  onWindowStageCreate(windowStage: window.WindowStage): void {
    try {
      const mainWin = windowStage.getMainWindowSync();
      mainWin.setWindowSystemBarProperties({
        statusBarColor: '#0F172A',
        statusBarContentColor: '#F8FAFC',
        navigationBarColor: '#0F172A',
        navigationBarContentColor: '#F8FAFC'
      });
    } catch (e) {
      DiagLogStore.log('Window', `setWindowSystemBarProperties err: ${String(e)}`);
    }

    windowStage.loadContent('pages/Index', (err) => {
      if (err && err.code) {
        DiagLogStore.log('Window', `loadContent failed: ${err.code} ${err.message}`);
      }
    });
  }

  onForeground(): void {
    AppController.onForeground();
  }

  onBackground(): void {
    AppController.onBackground();
  }

  onDestroy(): void {
    AppController.destroy();
    DiagLogStore.log('Ability', 'EntryAbility destroyed');
  }
}
