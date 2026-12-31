package io.qzz.ifly.agychat

import io.qzz.ifly.agychat.data.HostProfile
import io.qzz.ifly.agychat.tsnet.WebGatewayPostResult
import io.qzz.ifly.agychat.tsnet.WebPCRequestResult
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * Pure-JVM unit tests for [WebLoginLogic]:
 * - QR URI strict parsing & injection rejection
 * - Anti-phishing gateway domain whitelist & official ift1 passport isolation
 * - Same-relay host filtering & active-host priority sorting
 * - Scan gw_fp verification, PC grant receipt verification, and mode ("trust"|"trusted"|cookie) compatibility
 * - Mandatory automatic PC revoke rollback when Step 3A succeeds and Step 3B fails
 */
class WebLoginHelperTest {

    private val validLid = "0123456789abcdef0123456789abcdef"
    private val validGfp = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
    private val validNodeId = "abcdef0123456789abcdef0123456789"
    private val validPcFp = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
    private val validSid = "11223344556677889900aabbccddeeff"
    private val validSig = "a".repeat(128)

    private fun officialHost(id: String, name: String, lastUsed: Long = 100L) = HostProfile(
        id = id,
        name = name,
        osHint = "windows",
        mode = ConnectionMode.RELAY,
        relayUrl = "wss://relay-term.ifly.qzz.io:18445/v1",
        relayNodeId = validNodeId,
        relayPcFp = validPcFp,
        relaySub = "sub-alice",
        lastUsedAt = lastUsed
    )

    private fun selfHostedRelay(id: String, name: String, relayUrl: String, lastUsed: Long = 50L) = HostProfile(
        id = id,
        name = name,
        osHint = "linux",
        mode = ConnectionMode.RELAY,
        relayUrl = relayUrl,
        relayNodeId = validNodeId,
        relayPcFp = validPcFp,
        lastUsedAt = lastUsed
    )

    @Test
    fun parsesValidOfficialAndSelfHostedQrUrisAndRejectsMalformedOrInjectedInputs() {
        val officialUri = "iflyterm://web-login?v=1&gw=https%3A%2F%2Fapp.ifly.qzz.io&lid=$validLid&gfp=$validGfp"
        val parsed = WebLoginLogic.parseWebLoginQrUri(officialUri)
        assertNotNull(parsed)
        assertEquals(1, parsed!!.version)
        assertEquals("https://app.ifly.qzz.io", parsed.gatewayBaseUrl)
        assertEquals("app.ifly.qzz.io", parsed.gatewayHost)
        assertTrue(parsed.isOfficialGateway)
        assertEquals(validLid, parsed.loginId)
        assertEquals(validGfp, parsed.gwFp)

        // Port 443 normalized away, non-443 preserved
        val customPortUri = "iflyterm://web-login?v=1&gw=https%3A%2F%2Fgw.mycorp.example%3A8443&lid=$validLid&gfp=$validGfp"
        val custom = WebLoginLogic.parseWebLoginQrUri(customPortUri)
        assertNotNull(custom)
        assertEquals("gw.mycorp.example:8443", custom!!.gatewayHost)
        assertEquals("gw.mycorp.example", custom.gatewayHostname)
        assertFalse(custom.isOfficialGateway)

        // Reject http://, extra params, duplicate params, bad hex lengths, wrong version, custom path/userinfo
        assertNull(WebLoginLogic.parseWebLoginQrUri("iflyterm://web-login?v=1&gw=http%3A%2F%2Fapp.ifly.qzz.io&lid=$validLid&gfp=$validGfp"))
        assertNull(WebLoginLogic.parseWebLoginQrUri("iflyterm://web-login?v=2&gw=https%3A%2F%2Fapp.ifly.qzz.io&lid=$validLid&gfp=$validGfp"))
        assertNull(WebLoginLogic.parseWebLoginQrUri("iflyterm://web-login?v=1&gw=https%3A%2F%2Fapp.ifly.qzz.io&lid=short&gfp=$validGfp"))
        assertNull(WebLoginLogic.parseWebLoginQrUri("iflyterm://web-login?v=1&gw=https%3A%2F%2Fapp.ifly.qzz.io&lid=$validLid&gfp=bad"))
        assertNull(WebLoginLogic.parseWebLoginQrUri("iflyterm://web-login?v=1&gw=https%3A%2F%2Fapp.ifly.qzz.io&lid=$validLid&gfp=$validGfp&extra=1"))
        assertNull(WebLoginLogic.parseWebLoginQrUri("iflyterm://web-login?v=1&gw=https%3A%2F%2Fapp.ifly.qzz.io&gw=https%3A%2F%2Fevil.com&lid=$validLid&gfp=$validGfp"))
        assertNull(WebLoginLogic.parseWebLoginQrUri("iflyterm://web-login?v=1&gw=https%3A%2F%2Fuser%40app.ifly.qzz.io&lid=$validLid&gfp=$validGfp"))
        assertNull(WebLoginLogic.parseWebLoginQrUri("iflyterm://web-login?v=1&gw=https%3A%2F%2Fapp.ifly.qzz.io%2Fevil&lid=$validLid&gfp=$validGfp"))
    }

    @Test
    fun whitelistBlocksUnknownPhishingGatewayAndFiltersHostsByRelayInstanceWithActiveFirst() {
        val hOff1 = officialHost("host_off_1", "办公室-1", lastUsed = 100L)
        val hOff2 = officialHost("host_off_2", "办公室-2", lastUsed = 300L)
        val hSelf = selfHostedRelay("host_self_1", "私有云PC", "wss://relay.mycorp.example:18445/v1")
        val hDirect = HostProfile("host_direct_1", "局域网PC", mode = ConnectionMode.DIRECT, directUrl = "http://192.168.1.10:7681")
        val allHosts = listOf(hOff1, hOff2, hSelf, hDirect)

        // Unknown phishing domain -> hard blocked (allowed == false)
        val phishingQr = WebLoginLogic.parseWebLoginQrUri(
            "iflyterm://web-login?v=1&gw=https%3A%2F%2Fapp.ifly.qzz.io.evil.com&lid=$validLid&gfp=$validGfp"
        )!!
        val phishRes = WebLoginLogic.validateGatewayWhitelist(phishingQr, allHosts, activeHostId = "host_off_1")
        assertFalse(phishRes.allowed)
        assertTrue(phishRes.matchingHosts.isEmpty())

        // Official gateway -> returns only official RELAY hosts, active host pinned first
        val offQr = WebLoginLogic.parseWebLoginQrUri(
            "iflyterm://web-login?v=1&gw=https%3A%2F%2Fapp.ifly.qzz.io&lid=$validLid&gfp=$validGfp"
        )!!
        val offRes = WebLoginLogic.validateGatewayWhitelist(offQr, allHosts, activeHostId = "host_off_1")
        assertTrue(offRes.allowed)
        assertEquals(listOf("host_off_1", "host_off_2"), offRes.matchingHosts.map { it.id })

        // Self-hosted gateway matching host.relayUrl hostname -> allowed & scoped only to that self-hosted PC
        val selfQr = WebLoginLogic.parseWebLoginQrUri(
            "iflyterm://web-login?v=1&gw=https%3A%2F%2Frelay.mycorp.example&lid=$validLid&gfp=$validGfp"
        )!!
        val selfRes = WebLoginLogic.validateGatewayWhitelist(selfQr, allHosts)
        assertTrue(selfRes.allowed)
        assertEquals(listOf("host_self_1"), selfRes.matchingHosts.map { it.id })

        // Extra custom webGatewayUrl mapping also works
        val customGwQr = WebLoginLogic.parseWebLoginQrUri(
            "iflyterm://web-login?v=1&gw=https%3A%2F%2Fweb.mycorp.example&lid=$validLid&gfp=$validGfp"
        )!!
        assertFalse(WebLoginLogic.validateGatewayWhitelist(customGwQr, allHosts).allowed)
        val customRes = WebLoginLogic.validateGatewayWhitelist(
            customGwQr,
            allHosts,
            extraWebGatewayUrls = mapOf("host_self_1" to "https://web.mycorp.example")
        )
        assertTrue(customRes.allowed)
        assertEquals(listOf("host_self_1"), customRes.matchingHosts.map { it.id })
    }

    @Test
    fun officialPassportIsNeverLeakedToNonOfficialGateway() {
        val hSelf = selfHostedRelay("host_self_1", "私有云PC", "wss://relay.mycorp.example:18445/v1")
        val selfQr = WebLoginLogic.parseWebLoginQrUri(
            "iflyterm://web-login?v=1&gw=https%3A%2F%2Frelay.mycorp.example&lid=$validLid&gfp=$validGfp"
        )!!
        // Even if token resolver accidentally returned an ift1.* passport, non-official gateway strips it
        val leaked = WebLoginLogic.resolveGatewayToken(
            qr = selfQr,
            preferredHost = hSelf,
            matchingHosts = listOf(hSelf),
            tokenForHost = { "ift1.header.payload.sig" },
            primaryOfficialPassport = { "ift1.primary.passport" }
        )
        assertEquals("", leaked)

        val staticTok = WebLoginLogic.resolveGatewayToken(
            qr = selfQr,
            preferredHost = hSelf,
            matchingHosts = listOf(hSelf),
            tokenForHost = { "vip_static_secret_123" },
            primaryOfficialPassport = { "ift1.primary.passport" }
        )
        assertEquals("vip_static_secret_123", staticTok)
    }

    @Test
    fun scanResponseEnforcesStrictGwFpPinningAndThreeDistinctChoices() {
        val okResp = WebGatewayPostResult(
            ok = true,
            status = 200,
            body = """{"ok":true,"ua":"Chrome · Windows","ip_masked":"221.130.*.*","region":"CN","gw_fp":"$validGfp","confirm_choices":["19","42","73"],"expires_at":1900000120}"""
        )
        val parsed = WebLoginLogic.parseScanResponse(okResp, validGfp)
        assertTrue(parsed.ok)
        assertEquals("Chrome · Windows", parsed.ua)
        assertEquals(listOf("19", "42", "73"), parsed.confirmChoices)
        assertEquals(1900000120L, parsed.expiresAt)

        // Mismatched gw_fp must fail closed
        val spoofed = WebLoginLogic.parseScanResponse(okResp, "f".repeat(64))
        assertFalse(spoofed.ok)
        assertEquals("gw_fp_mismatch", spoofed.code)
    }

    @Test
    fun approveFlowTriggersAutomaticPcRevokeRollbackWhenGatewayRejectsAfterPcGrant() {
        val qr = WebLoginLogic.parseWebLoginQrUri(
            "iflyterm://web-login?v=1&gw=https%3A%2F%2Fapp.ifly.qzz.io&lid=$validLid&gfp=$validGfp"
        )!!
        val host = officialHost("host_off_1", "办公室-Win")
        val scan = WebLoginScanResponse(
            ok = true,
            ua = "Edge · Windows",
            ipMasked = "221.130.*.*",
            gwFp = validGfp,
            confirmChoices = listOf("12", "42", "88"),
            expiresAt = 1900000120L
        )

        var rollbackCallbackFired = false
        var revokedBody = ""
        var capturedApproveJson = ""

        val res = WebLoginLogic.executeApproveWithRollback(
            qr = qr,
            host = host,
            preset = WebLoginModePreset.TEMP_2H,
            selectedCode = "12",
            scanResp = scan,
            grantPc = {
                WebPCRequestResult(
                    ok = true,
                    status = 200,
                    reusedActive = true,
                    transport = "active_relay",
                    body = """{"ok":true,"web_session_id":"$validSid","node_id":"$validNodeId","pc_name":"办公室-Win","pc_fp":"$validPcFp","expires_at":1900007200,"idle_timeout_sec":1800,"session_cookie_only":true,"mode":"temp","pc_grant_sig":"$validSig"}"""
                )
            },
            approveGateway = { body ->
                capturedApproveJson = body
                WebGatewayPostResult(
                    ok = false,
                    status = 403,
                    code = "invalid_confirm_code",
                    body = """{"ok":false,"code":"invalid_confirm_code"}"""
                )
            },
            revokePc = { body ->
                revokedBody = body
                WebPCRequestResult(ok = true, status = 200, body = """{"ok":true,"revoked_count":1}""")
            },
            onCompensatingRollback = { rollbackCallbackFired = true }
        )

        assertFalse(res.ok)
        assertEquals("invalid_confirm_code", res.code)
        assertTrue(res.pcGrantSucceeded)
        assertTrue(res.rollbackAttempted)
        assertTrue(res.rollbackSucceeded)
        assertTrue(rollbackCallbackFired)
        assertTrue(revokedBody.contains(validSid))
        assertTrue(capturedApproveJson.contains("\"selected_code\":\"12\""))
        assertTrue(capturedApproveJson.contains("\"pc_grant_sig\":\"$validSig\""))
        assertTrue(res.userMessage.contains("作废"))

        // Happy path: 3A + 3B succeed -> no rollback triggered
        var rollbackOnOk = false
        val okFlow = WebLoginLogic.executeApproveWithRollback(
            qr = qr,
            host = host,
            preset = WebLoginModePreset.TRUST_24H,
            selectedCode = "42",
            scanResp = scan,
            grantPc = {
                WebPCRequestResult(
                    ok = true,
                    status = 200,
                    body = """{"ok":true,"web_session_id":"$validSid","node_id":"$validNodeId","pc_name":"办公室-Win","pc_fp":"$validPcFp","expires_at":1900086400,"idle_timeout_sec":7200,"session_cookie_only":false,"mode":"trust","pc_grant_sig":"$validSig"}"""
                )
            },
            approveGateway = { WebGatewayPostResult(ok = true, status = 200, body = """{"ok":true}""") },
            revokePc = {
                rollbackOnOk = true
                WebPCRequestResult(ok = true, status = 200)
            }
        )
        assertTrue(okFlow.ok)
        assertFalse(okFlow.rollbackAttempted)
        assertFalse(rollbackOnOk)

        // 3A PC offline -> fails immediately without calling gateway or rollback
        var gatewayCalledOnPcFail = false
        val pcFail = WebLoginLogic.executeApproveWithRollback(
            qr = qr,
            host = host,
            preset = WebLoginModePreset.TEMP_2H,
            selectedCode = "42",
            scanResp = scan,
            grantPc = { WebPCRequestResult(ok = false, code = "pc_offline", error = "offline") },
            approveGateway = {
                gatewayCalledOnPcFail = true
                WebGatewayPostResult(ok = true, status = 200)
            },
            revokePc = { WebPCRequestResult(ok = true, status = 200) }
        )
        assertFalse(pcFail.ok)
        assertFalse(pcFail.pcGrantSucceeded)
        assertFalse(pcFail.rollbackAttempted)
        assertFalse(gatewayCalledOnPcFail)

        // Step 3B throws runtime exception after Step 3A succeeded -> MUST still trigger PC revoke rollback!
        var rollbackOnException = false
        var revokedPayloadOnEx = ""
        val exFlow = WebLoginLogic.executeApproveWithRollback(
            qr = qr,
            host = host,
            preset = WebLoginModePreset.TEMP_2H,
            selectedCode = "42",
            scanResp = scan,
            grantPc = {
                WebPCRequestResult(
                    ok = true,
                    status = 200,
                    body = """{"ok":true,"web_session_id":"$validSid","node_id":"$validNodeId","pc_name":"办公室-Win","pc_fp":"$validPcFp","expires_at":1900007200,"idle_timeout_sec":1800,"session_cookie_only":true,"mode":"temp","pc_grant_sig":"$validSig"}"""
                )
            },
            approveGateway = {
                throw IllegalStateException("simulated JNI network crash")
            },
            revokePc = { body ->
                revokedPayloadOnEx = body
                WebPCRequestResult(ok = true, status = 200, body = """{"ok":true,"revoked_count":1}""")
            },
            onCompensatingRollback = { rollbackOnException = true }
        )
        assertFalse(exFlow.ok)
        assertEquals("approve_exception", exFlow.code)
        assertTrue(exFlow.pcGrantSucceeded)
        assertTrue(exFlow.rollbackAttempted)
        assertTrue(exFlow.rollbackSucceeded)
        assertTrue(rollbackOnException)
        assertTrue(revokedPayloadOnEx.contains(validSid))
    }

    @Test
    fun parsesSessionListWithBothTrustAndTrustedModesAndRfc3339Timestamps() {
        val listBody = """
            {
              "ok": true,
              "sessions": [
                {
                  "web_session_id": "$validSid",
                  "gateway_host": "app.ifly.qzz.io",
                  "gw_fp_short": "0123456789...89abcdef",
                  "mode": "temp",
                  "session_cookie_only": true,
                  "idle_timeout_sec": 1800,
                  "browser_summary": "Chrome · Windows",
                  "client_ip_masked": "221.130.*.*",
                  "created_at": "2026-12-31T12:00:00Z",
                  "expires_at": "2026-12-31T14:00:00Z",
                  "revoked": false,
                  "connected": true
                },
                {
                  "web_session_id": "223344556677889900aabbccddeeff11",
                  "gateway_host": "app.ifly.qzz.io",
                  "mode": "trust",
                  "session_cookie_only": false,
                  "idle_timeout_sec": 7200,
                  "browser_summary": "Safari · macOS",
                  "client_ip_masked": "101.20.*.*",
                  "created_at": "2026-12-31T10:00:00+08:00",
                  "expires_at": "2027-01-01T10:00:00+08:00",
                  "revoked": false,
                  "connected": false
                },
                {
                  "web_session_id": "3344556677889900aabbccddeeff1122",
                  "gateway_host": "app.ifly.qzz.io",
                  "mode": "trusted",
                  "session_cookie_only": false,
                  "idle_timeout_sec": 7200,
                  "browser_summary": "Firefox · Linux",
                  "created_at": 1798718400,
                  "expires_at": 1798804800,
                  "revoked": false
                },
                {
                  "web_session_id": "44556677889900aabbccddeeff112233",
                  "mode": "temp",
                  "revoked": true
                }
              ]
            }
        """.trimIndent()

        val (items, err) = WebLoginLogic.parseWebSessionListResponse(
            WebPCRequestResult(ok = true, status = 200, body = listBody)
        )
        assertNull(err)
        // Revoked item filtered out -> 3 active sessions
        assertEquals(3, items.size)
        assertTrue(items[0].isTemporary)
        assertTrue(items[0].connected)
        assertFalse(items[1].isTemporary) // PC "trust"
        assertFalse(items[2].isTemporary) // Gateway "trusted"
        assertTrue(items[0].expiresAtSec > items[0].createdAtSec)
        assertEquals(7200L, items[0].expiresAtSec - items[0].createdAtSec)
        assertEquals(86400L, items[1].expiresAtSec - items[1].createdAtSec)

        // Mode fallback uses session_cookie_only when mode string is unknown/empty
        assertTrue(WebLoginLogic.isTemporarySessionMode("", true))
        assertFalse(WebLoginLogic.isTemporarySessionMode("", false))

        // Expiring soon (<15m) vs normal
        val (soonLabel, isSoon) = WebLoginLogic.formatSessionRemaining(1000L + 600L, 1000L)
        assertTrue(isSoon)
        assertTrue(soonLabel.contains("10 分钟"))
        val (normalLabel, isNormalSoon) = WebLoginLogic.formatSessionRemaining(1000L + 5400L, 1000L)
        assertFalse(isNormalSoon)
        assertTrue(normalLabel.contains("1h 30m"))
    }
}
