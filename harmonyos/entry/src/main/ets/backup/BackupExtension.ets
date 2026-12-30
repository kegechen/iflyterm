import { BackupExtensionAbility, BundleVersion } from '@kit.CoreFileKit';

// Explicitly declares backup exclusion policy via $profile:backup_config
// (allowToBackupRestore: false) to prevent sensitive tokens and device keys
// from being exported during cloud backup or device cloning.
export default class BackupExtension extends BackupExtensionAbility {
  async onBackup(): Promise<void> {
  }

  async onRestore(_bundleVersion: BundleVersion): Promise<void> {
  }
}
