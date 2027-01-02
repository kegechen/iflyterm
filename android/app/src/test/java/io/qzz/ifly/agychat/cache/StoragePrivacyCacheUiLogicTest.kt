package io.qzz.ifly.agychat.cache

import io.qzz.ifly.agychat.StoragePrivacyCacheUiLogic
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * Pure-JVM unit tests for Storage & Privacy Cache settings UI logic.
 * Strictly zero `org.json.*` or Android runtime dependencies.
 */
class StoragePrivacyCacheUiLogicTest {

    private fun sampleStats(
        configuredMode: CachePrivacyMode = CachePrivacyMode.ENCRYPTED_DISK,
        effectiveMode: CachePrivacyMode = configuredMode,
        configuredQuotaBytes: Long = CachePrivacyConfig.QUOTA_150_MB,
        effectiveBudgetBytes: Long = configuredQuotaBytes,
        isClamped: Boolean = false,
        hotPreviewBytes: Long = 0L,
        largeMediaBytes: Long = 0L,
        snapshotBytes: Long = 0L,
        auxBytes: Long = 0L,
        ramBytes: Long = 0L,
        degraded: Boolean = false,
        degradedReason: String = ""
    ): CacheStorageStats = CacheStorageStats(
        configuredMode = configuredMode,
        effectiveMode = effectiveMode,
        configuredQuotaBytes = configuredQuotaBytes,
        effectiveBudgetBytes = effectiveBudgetBytes,
        isClampedByDeviceSpace = isClamped,
        hotPreviewBucketBytes = hotPreviewBytes,
        largeMediaBucketBytes = largeMediaBytes,
        hotPreviewBucketBudgetBytes = (effectiveBudgetBytes * 2L) / 3L,
        largeMediaBucketBudgetBytes = effectiveBudgetBytes - (effectiveBudgetBytes * 2L) / 3L,
        previewEntryCount = if (hotPreviewBytes + largeMediaBytes > 0L) 3 else 0,
        snapshotBytes = snapshotBytes,
        snapshotEntryCount = if (snapshotBytes > 0L) 2 else 0,
        auxiliaryTempBytes = auxBytes,
        memoryRamBytes = ramBytes,
        memoryEntryCount = if (ramBytes > 0L) 1 else 0,
        availableDeviceBytes = 20L * 1024L * 1024L * 1024L,
        freeSpaceLimitBytes = 1024L * 1024L * 1024L,
        degradedToMemoryOnly = degraded,
        degradedReason = degradedReason
    )

    @Test
    fun formatBytes_coversZeroBytesKbMbGbAndNegative() {
        assertEquals("0 B", StoragePrivacyCacheUiLogic.formatBytes(-100L))
        assertEquals("0 B", StoragePrivacyCacheUiLogic.formatBytes(0L))
        assertEquals("512 B", StoragePrivacyCacheUiLogic.formatBytes(512L))
        assertEquals("1.5 KB", StoragePrivacyCacheUiLogic.formatBytes(1536L))
        assertEquals("38.4 MB", StoragePrivacyCacheUiLogic.formatBytes((38.4 * 1024 * 1024).toLong()))
        assertEquals("1.50 GB", StoragePrivacyCacheUiLogic.formatBytes((1.5 * 1024 * 1024 * 1024).toLong()))
    }

    @Test
    fun formatBudgetBytes_formatsWholeMbTiersAndFractionalClampedValues() {
        assertEquals("0 MB", StoragePrivacyCacheUiLogic.formatBudgetBytes(0L))
        assertEquals("50 MB", StoragePrivacyCacheUiLogic.formatBudgetBytes(CachePrivacyConfig.QUOTA_50_MB))
        assertEquals("150 MB", StoragePrivacyCacheUiLogic.formatBudgetBytes(CachePrivacyConfig.QUOTA_150_MB))
        assertEquals("300 MB", StoragePrivacyCacheUiLogic.formatBudgetBytes(CachePrivacyConfig.QUOTA_300_MB))
        assertEquals("42.5 MB", StoragePrivacyCacheUiLogic.formatBudgetBytes((42.5 * 1024 * 1024).toLong()))
    }

    @Test
    fun formatMoreMenuSummary_matchesAllUiSpecStates() {
        assertEquals(
            "加密缓存 · 38.4 MB",
            StoragePrivacyCacheUiLogic.formatMoreMenuSummary(
                effectiveMode = CachePrivacyMode.ENCRYPTED_DISK,
                activeHostNoLocalCache = false,
                totalDiskBytes = (38.4 * 1024 * 1024).toLong()
            )
        )
        assertEquals(
            "已开启 · 0 B",
            StoragePrivacyCacheUiLogic.formatMoreMenuSummary(
                effectiveMode = CachePrivacyMode.ENCRYPTED_DISK,
                activeHostNoLocalCache = false,
                totalDiskBytes = 0L
            )
        )
        assertEquals(
            "已开启",
            StoragePrivacyCacheUiLogic.formatMoreMenuSummary(
                effectiveMode = CachePrivacyMode.ENCRYPTED_DISK,
                activeHostNoLocalCache = false,
                totalDiskBytes = null
            )
        )
        assertEquals(
            "当前主机已禁用",
            StoragePrivacyCacheUiLogic.formatMoreMenuSummary(
                effectiveMode = CachePrivacyMode.ENCRYPTED_DISK,
                activeHostNoLocalCache = true,
                totalDiskBytes = 10L * 1024L * 1024L
            )
        )
        assertEquals(
            "仅内存模式",
            StoragePrivacyCacheUiLogic.formatMoreMenuSummary(
                effectiveMode = CachePrivacyMode.MEMORY_ONLY,
                activeHostNoLocalCache = false,
                totalDiskBytes = 0L
            )
        )
        assertEquals(
            "已关闭",
            StoragePrivacyCacheUiLogic.formatMoreMenuSummary(
                effectiveMode = CachePrivacyMode.DISABLED,
                activeHostNoLocalCache = false,
                totalDiskBytes = 0L
            )
        )
    }

    @Test
    fun quotaVisibilityAndInteraction_respectsModeDegradationAndBusyState() {
        assertTrue(StoragePrivacyCacheUiLogic.shouldShowQuotaSection(CachePrivacyMode.ENCRYPTED_DISK))
        assertFalse(StoragePrivacyCacheUiLogic.shouldShowQuotaSection(CachePrivacyMode.MEMORY_ONLY))
        assertFalse(StoragePrivacyCacheUiLogic.shouldShowQuotaSection(CachePrivacyMode.DISABLED))

        assertTrue(
            StoragePrivacyCacheUiLogic.isQuotaInteractionEnabled(
                configuredMode = CachePrivacyMode.ENCRYPTED_DISK,
                effectiveMode = CachePrivacyMode.ENCRYPTED_DISK,
                busy = false
            )
        )
        assertFalse(
            StoragePrivacyCacheUiLogic.isQuotaInteractionEnabled(
                configuredMode = CachePrivacyMode.ENCRYPTED_DISK,
                effectiveMode = CachePrivacyMode.MEMORY_ONLY,
                busy = false
            )
        )
        assertFalse(
            StoragePrivacyCacheUiLogic.isQuotaInteractionEnabled(
                configuredMode = CachePrivacyMode.ENCRYPTED_DISK,
                effectiveMode = CachePrivacyMode.ENCRYPTED_DISK,
                busy = true
            )
        )
        assertFalse(
            StoragePrivacyCacheUiLogic.isQuotaInteractionEnabled(
                configuredMode = CachePrivacyMode.MEMORY_ONLY,
                effectiveMode = CachePrivacyMode.MEMORY_ONLY,
                busy = false
            )
        )
    }

    @Test
    fun computeBarSegments_handlesEmptyPartialTinyAndOverflowUsage() {
        val empty = StoragePrivacyCacheUiLogic.computeBarSegments(sampleStats())
        assertEquals(0f, empty.previewWeight, 1e-5f)
        assertEquals(0f, empty.snapshotWeight, 1e-5f)
        assertEquals(0f, empty.auxWeight, 1e-5f)
        assertEquals(1f, empty.freeWeight, 1e-5f)

        val partial = StoragePrivacyCacheUiLogic.computeBarSegments(
            sampleStats(
                hotPreviewBytes = 24L * 1024L * 1024L,
                largeMediaBytes = 6L * 1024L * 1024L,
                snapshotBytes = 6L * 1024L * 1024L,
                auxBytes = 3L * 1024L * 1024L
            )
        )
        assertTrue(partial.previewWeight > partial.snapshotWeight)
        assertTrue(partial.snapshotWeight > partial.auxWeight)
        assertTrue(partial.freeWeight > 0.5f)
        assertEquals(
            1f,
            partial.previewWeight + partial.snapshotWeight + partial.auxWeight + partial.freeWeight,
            1e-4f
        )

        // Tiny non-zero segment still gets minimum visible floor while total stays <= 1.0
        val tiny = StoragePrivacyCacheUiLogic.computeBarSegments(
            sampleStats(
                hotPreviewBytes = 1024L,
                snapshotBytes = 1024L,
                auxBytes = 1024L
            )
        )
        assertTrue(tiny.previewWeight >= 0.015f)
        assertTrue(tiny.snapshotWeight >= 0.015f)
        assertTrue(tiny.auxWeight >= 0.015f)
        assertEquals(
            1f,
            tiny.previewWeight + tiny.snapshotWeight + tiny.auxWeight + tiny.freeWeight,
            1e-4f
        )

        // Overflow usage normalizes cleanly without exceeding 1.0
        val overflow = StoragePrivacyCacheUiLogic.computeBarSegments(
            sampleStats(
                effectiveBudgetBytes = CachePrivacyConfig.QUOTA_50_MB,
                hotPreviewBytes = 60L * 1024L * 1024L,
                snapshotBytes = 20L * 1024L * 1024L,
                auxBytes = 10L * 1024L * 1024L
            )
        )
        assertEquals(
            1f,
            overflow.previewWeight + overflow.snapshotWeight + overflow.auxWeight + overflow.freeWeight,
            1e-4f
        )
        assertEquals(0f, overflow.freeWeight, 1e-4f)
    }

    @Test
    fun modeDowngradeToast_triggersOnlyWhenLeavingEncryptedDiskWithFreedBytes() {
        val wipeNonEmpty = CacheWipeReport(2, 1024L, 1, 0, 0, 3L)
        val wipeEmpty = CacheWipeReport(2, 0L, 0, 0, 0, 1L)

        assertTrue(
            StoragePrivacyCacheUiLogic.shouldToastModeDowngradeWipe(
                CachePrivacyMode.ENCRYPTED_DISK,
                CachePrivacyMode.MEMORY_ONLY,
                wipeNonEmpty
            )
        )
        assertTrue(
            StoragePrivacyCacheUiLogic.shouldToastModeDowngradeWipe(
                CachePrivacyMode.ENCRYPTED_DISK,
                CachePrivacyMode.DISABLED,
                wipeNonEmpty
            )
        )
        assertFalse(
            StoragePrivacyCacheUiLogic.shouldToastModeDowngradeWipe(
                CachePrivacyMode.ENCRYPTED_DISK,
                CachePrivacyMode.MEMORY_ONLY,
                wipeEmpty
            )
        )
        assertFalse(
            StoragePrivacyCacheUiLogic.shouldToastModeDowngradeWipe(
                CachePrivacyMode.MEMORY_ONLY,
                CachePrivacyMode.DISABLED,
                wipeNonEmpty
            )
        )
        assertFalse(
            StoragePrivacyCacheUiLogic.shouldToastModeDowngradeWipe(
                CachePrivacyMode.DISABLED,
                CachePrivacyMode.ENCRYPTED_DISK,
                null
            )
        )
    }

    @Test
    fun degradedBannerAndUsageHeader_formatCorrectly() {
        assertTrue(StoragePrivacyCacheUiLogic.formatDegradedBannerText("").contains("仅内存缓存"))
        assertTrue(StoragePrivacyCacheUiLogic.formatDegradedBannerText("KeystoreUnavailable").contains("KeystoreUnavailable"))

        val diskStats = sampleStats(
            hotPreviewBytes = 25L * 1024L * 1024L,
            snapshotBytes = 5L * 1024L * 1024L
        )
        assertEquals("30.0 MB / 150 MB", StoragePrivacyCacheUiLogic.formatUsageHeaderValue(diskStats))

        val memStats = sampleStats(
            configuredMode = CachePrivacyMode.MEMORY_ONLY,
            effectiveMode = CachePrivacyMode.MEMORY_ONLY,
            effectiveBudgetBytes = 0L,
            ramBytes = 4L * 1024L * 1024L
        )
        assertEquals("0 B / 0 MB", StoragePrivacyCacheUiLogic.formatUsageHeaderValue(memStats))
    }

    @Test
    fun formatHostPrivacySubtitle_handlesBlankAndToggleState() {
        assertEquals(
            "我的开发机 · 已禁用本地缓存",
            StoragePrivacyCacheUiLogic.formatHostPrivacySubtitle("我的开发机", "公网加密中转", true)
        )
        assertEquals(
            "我的开发机 · 公网加密中转",
            StoragePrivacyCacheUiLogic.formatHostPrivacySubtitle("我的开发机", "公网加密中转", false)
        )
        assertEquals(
            "未命名主机 · 允许加密缓存",
            StoragePrivacyCacheUiLogic.formatHostPrivacySubtitle("   ", "", false)
        )
    }
}
