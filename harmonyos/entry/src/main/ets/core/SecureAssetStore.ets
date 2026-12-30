import { asset } from '@kit.AssetStoreKit';
import { util } from '@kit.ArkTS';
import { DiagLogStore } from './DiagLogStore';

// TEE-backed hardware-encrypted secret store (AES-256-GCM via Asset Store Kit).
// Secrets are never synced to cloud backup (SYNC_TYPE = NEVER) and require first unlock.
class SecureAssetStoreImpl {
  private encodeUtf8(s: string): Uint8Array {
    const encoder = new util.TextEncoder();
    return encoder.encodeInto(s);
  }

  private decodeUtf8(bytes: Uint8Array): string {
    const decoder = util.TextDecoder.create('utf-8', { ignoreBOM: true });
    return decoder.decodeToString(bytes);
  }

  putSecret(alias: string, secret: string): boolean {
    const cleanAlias = alias.trim();
    const cleanSecret = secret.trim();
    if (cleanAlias.length === 0) {
      return false;
    }
    if (cleanSecret.length === 0) {
      this.removeSecret(cleanAlias);
      return true;
    }
    const secretBytes = this.encodeUtf8(cleanSecret);
    if (secretBytes.byteLength > 1024) {
      DiagLogStore.log('AssetStore', `secret too large (${secretBytes.byteLength}B > 1024B) for ${cleanAlias}`);
      return false;
    }
    try {
      const query: asset.AssetMap = new Map();
      query.set(asset.Tag.ALIAS, this.encodeUtf8(cleanAlias));

      const attrs: asset.AssetMap = new Map();
      attrs.set(asset.Tag.SECRET, secretBytes);

      try {
        asset.updateSync(query, attrs);
        return true;
      } catch (_) {
        const addAttr: asset.AssetMap = new Map();
        addAttr.set(asset.Tag.ALIAS, this.encodeUtf8(cleanAlias));
        addAttr.set(asset.Tag.SECRET, secretBytes);
        addAttr.set(asset.Tag.ACCESSIBILITY, asset.Accessibility.DEVICE_FIRST_UNLOCKED);
        addAttr.set(asset.Tag.SYNC_TYPE, asset.SyncType.NEVER);
        addAttr.set(asset.Tag.CONFLICT_RESOLUTION, asset.ConflictResolution.OVERWRITE);
        asset.addSync(addAttr);
        return true;
      }
    } catch (e) {
      DiagLogStore.log('AssetStore', `putSecret failed for ${cleanAlias}: ${String(e)}`);
      return false;
    }
  }

  getSecret(alias: string): string {
    const cleanAlias = alias.trim();
    if (cleanAlias.length === 0) {
      return '';
    }
    try {
      const query: asset.AssetMap = new Map();
      query.set(asset.Tag.ALIAS, this.encodeUtf8(cleanAlias));
      query.set(asset.Tag.RETURN_TYPE, asset.ReturnType.ALL);
      const list: Array<asset.AssetMap> = asset.querySync(query);
      if (list && list.length > 0) {
        const secretVal: asset.Value | undefined = list[0].get(asset.Tag.SECRET);
        if (secretVal instanceof Uint8Array) {
          return this.decodeUtf8(secretVal).trim();
        }
      }
    } catch (_) {
      // Asset not found or unavailable
    }
    return '';
  }

  removeSecret(alias: string): void {
    const cleanAlias = alias.trim();
    if (cleanAlias.length === 0) {
      return;
    }
    try {
      const query: asset.AssetMap = new Map();
      query.set(asset.Tag.ALIAS, this.encodeUtf8(cleanAlias));
      asset.removeSync(query);
    } catch (_) {
    }
  }
}

export const SecureAssetStore = new SecureAssetStoreImpl();
