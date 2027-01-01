package io.qzz.ifly.agychat

import io.qzz.ifly.agychat.data.AgyApiClient
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class VoiceClientEnvFieldsTest {

    @Test
    fun buildsStandardFlavorAndTrimsVersionName() {
        val fields = AgyApiClient.buildVoiceClientEnvFields(
            versionName = " 1.2.1 ",
            isVoiceBeta = false
        )
        assertEquals("android", fields["client_platform"])
        assertEquals("1.2.1", fields["client_version"])
        assertEquals("standard", fields["client_flavor"])
        assertEquals(3, fields.size)
    }

    @Test
    fun buildsVoiceBetaFlavorWithBetaVersionName() {
        val fields = AgyApiClient.buildVoiceClientEnvFields(
            versionName = "1.2.1-beta",
            isVoiceBeta = true
        )
        assertEquals("android", fields["client_platform"])
        assertEquals("1.2.1-beta", fields["client_version"])
        assertEquals("voiceBeta", fields["client_flavor"])
        assertEquals(3, fields.size)
    }

    @Test
    fun omitsBlankVersionNameWhilePreservingPlatformAndFlavor() {
        val fields = AgyApiClient.buildVoiceClientEnvFields(
            versionName = "   ",
            isVoiceBeta = true
        )
        assertEquals("android", fields["client_platform"])
        assertFalse(fields.containsKey("client_version"))
        assertEquals("voiceBeta", fields["client_flavor"])
        assertEquals(2, fields.size)
    }

    @Test
    fun defaultArgumentsMatchCurrentBuildConfig() {
        val fields = AgyApiClient.buildVoiceClientEnvFields()
        assertEquals("android", fields["client_platform"])
        val expectedFlavor = if (BuildConfig.IS_VOICE_BETA) "voiceBeta" else "standard"
        assertEquals(expectedFlavor, fields["client_flavor"])
        if (BuildConfig.VERSION_NAME.isNotBlank()) {
            assertEquals(BuildConfig.VERSION_NAME.trim(), fields["client_version"])
            assertTrue(fields["client_version"]!!.isNotEmpty())
        }
    }
}
