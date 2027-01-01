package io.qzz.ifly.agychat.voice

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * Pure-JVM unit tests verifying default voice engine mode (`light_http`) normalization,
 * UI labels, and structured voice error classification.
 */
class VoiceEngineAndErrorTest {

    @Test
    fun engineModeDefaultsToLightHttp() {
        assertEquals(VoiceModelPluginStore.ENGINE_LIGHT_HTTP, VoiceModelPluginStore.normalizeEngineMode(null))
        assertEquals(VoiceModelPluginStore.ENGINE_LIGHT_HTTP, VoiceModelPluginStore.normalizeEngineMode(""))
        assertEquals(VoiceModelPluginStore.ENGINE_LIGHT_HTTP, VoiceModelPluginStore.normalizeEngineMode("   "))
        assertEquals(VoiceModelPluginStore.ENGINE_LIGHT_HTTP, VoiceModelPluginStore.normalizeEngineMode("unknown_mode"))
        assertEquals(VoiceModelPluginStore.ENGINE_LIGHT_HTTP, VoiceModelPluginStore.normalizeEngineMode("LIGHT_HTTP"))
    }

    @Test
    fun engineModePreservesExplicitModesAndLabels() {
        assertEquals(VoiceModelPluginStore.ENGINE_DIRECT_MAIN, VoiceModelPluginStore.normalizeEngineMode("direct_main"))
        assertEquals(VoiceModelPluginStore.ENGINE_DIRECT_MAIN, VoiceModelPluginStore.normalizeEngineMode("DIRECT_MAIN"))
        assertEquals(VoiceModelPluginStore.ENGINE_AGY_SUBAGENT, VoiceModelPluginStore.normalizeEngineMode("agy_subagent"))

        assertEquals("轻量助手（默认）", VoiceModelPluginStore.engineModeShortLabel(VoiceModelPluginStore.ENGINE_LIGHT_HTTP))
        assertEquals("轻量助手（默认）", VoiceModelPluginStore.engineModeShortLabel(""))
        assertEquals("主会话直通", VoiceModelPluginStore.engineModeShortLabel(VoiceModelPluginStore.ENGINE_DIRECT_MAIN))
        assertEquals("agy 子代理", VoiceModelPluginStore.engineModeShortLabel(VoiceModelPluginStore.ENGINE_AGY_SUBAGENT))
    }

    @Test
    fun errorClassificationDistinguishesGatewayDownAndNetworkError() {
        val gwDown = VoiceTurnController.classifyVoiceTurnError(
            message = "电脑端本地模型网关未启动或拒绝连接，请先启动本地模型代理服务",
            errorCode = "upstream_gateway_down"
        )
        assertEquals("upstream", gwDown.perfStage)
        assertEquals("upstream_gateway_down", gwDown.perfKind)
        assertFalse(gwDown.retryableTransport)
        assertTrue(gwDown.spokenPrompt.contains("模型网关未启动"))
        assertFalse(gwDown.spokenPrompt.contains("波动"))

        val transportNetErr = VoiceTurnController.classifyVoiceTurnError(
            message = "SSE 连接中断: 网络错误",
            errorCode = "transport_error"
        )
        assertEquals("network", transportNetErr.perfStage)
        assertEquals("network_error", transportNetErr.perfKind)
        assertTrue(transportNetErr.retryableTransport)
        assertTrue(transportNetErr.spokenPrompt.contains("网络错误"))
        assertFalse(transportNetErr.spokenPrompt.contains("波动"))

        // adb reverse local transport drop must NOT be misclassified as PC model gateway down.
        val adbReverseDrop = VoiceTurnController.classifyVoiceTurnError(
            message = "Failed to connect to /127.0.0.1:7681: Connection refused",
            errorCode = "transport_error"
        )
        assertEquals("network", adbReverseDrop.perfStage)
        assertEquals("network_error", adbReverseDrop.perfKind)
        assertTrue(adbReverseDrop.retryableTransport)
        assertTrue(adbReverseDrop.spokenPrompt.contains("网络错误"))

        // OkHttp Read timed out must classify as timeout, not retryable transport error.
        val readTimedOut = VoiceTurnController.classifyVoiceTurnError(
            message = "Read timed out",
            errorCode = "transport_error"
        )
        assertEquals("network", readTimedOut.perfStage)
        assertEquals("net_timeout", readTimedOut.perfKind)
        assertFalse(readTimedOut.retryableTransport)
        assertTrue(readTimedOut.spokenPrompt.contains("超时"))

        val authErr = VoiceTurnController.classifyVoiceTurnError(
            message = "模型鉴权失败（HTTP 401/403）",
            errorCode = "upstream_auth"
        )
        assertEquals("upstream", authErr.perfStage)
        assertEquals("upstream_auth", authErr.perfKind)
        assertFalse(authErr.retryableTransport)
        assertTrue(authErr.spokenPrompt.contains("鉴权"))
    }
}
