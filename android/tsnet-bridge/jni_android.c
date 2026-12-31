#include <jni.h>
#include <stdlib.h>
#include <string.h>

extern int tsnet_start(const char* stateDir, const char* hostname, const char* targetAddr, const char* targetHost, const char* authKey, long long epoch);
extern int relay_start(const char* stateDir, const char* relayUrl, const char* nodeId, const char* pcFp, const char* relayToken, const char* deviceId, long long epoch);
extern char* relay_pair(const char* stateDir, const char* relayUrl, const char* nodeId, const char* pcFp, const char* relayToken, const char* pairCode, const char* devName, const char* devModel, const char* appVer, int needPassport);
extern int relay_update_token(const char* relayToken, const char* nodeId, const char* stateDir, long long epoch);
extern char* relay_sync_directory(const char* stateDir, const char* dirUrl);
extern char* relay_unbind(const char* relayUrl, const char* relayToken, const char* nodeId);
extern char* relay_list_bindings(const char* relayUrl, const char* relayToken);
extern char* relay_signed_auth_post(const char* authBaseUrl, const char* path, const char* bodyJson, const char* passport);
extern char* tsnet_web_gateway_post(const char* gatewayBaseUrl, const char* path, const char* bodyJson, const char* relayToken);
extern char* tsnet_web_pc_request(const char* stateDir, const char* relayUrl, const char* nodeId, const char* pcFp, const char* relayToken, const char* method, const char* path, const char* bodyJson, long long activeEpoch);
extern char* tsnet_web_grant_pc(const char* stateDir, const char* relayUrl, const char* nodeId, const char* pcFp, const char* relayToken, const char* bodyJson, long long activeEpoch);
extern void tsnet_free_string(char* s);
extern char* relay_parse_passport(const char* token, const char* stateDir, const char* relayUrl, const char* nodeId);
extern void relay_cancel_pair(void);
extern void relay_reset_identity(const char* stateDir);
extern void tsnet_stop(void);
extern void tsnet_logout(void);
extern char* tsnet_status_json(void);
extern char* tsnet_local_proxy_token(void);
extern char* tsnet_logs_text(void);
extern void tsnet_clear_logs(void);
extern void tsnet_update_interfaces(const char* ifacesJson);
extern void tsnet_notify_network_change(void);
extern void tsnet_notify_network_change_ex(const char* reason);
extern int tsnet_set_p2p_mode(const char* mode);
extern void tsnet_set_foreground(int fg);

static const char kEmptyStr[] = "";

static const char* getStr(JNIEnv* env, jstring js) {
    if (js == NULL || (*env)->ExceptionCheck(env)) return kEmptyStr;
    const char* s = (*env)->GetStringUTFChars(env, js, NULL);
    if (s == NULL) {
        return kEmptyStr;
    }
    if ((*env)->ExceptionCheck(env)) {
        (*env)->ReleaseStringUTFChars(env, js, s);
        return kEmptyStr;
    }
    return s;
}

static void relStr(JNIEnv* env, jstring js, const char* s) {
    if (js != NULL && s != NULL && s != kEmptyStr) {
        (*env)->ReleaseStringUTFChars(env, js, s);
    }
}

// Convert Go UTF-8 C-string safely into a Java byte[] (avoids ART CheckJNI crash on 4-byte UTF-8 emojis).
static jbyteArray toUtf8BytesAndFree(JNIEnv* env, char* raw, const char* fallback) {
    const char* src = (raw != NULL) ? raw : fallback;
    jsize len = (jsize)strlen(src);
    jbyteArray arr = NULL;
    if (!(*env)->ExceptionCheck(env)) {
        arr = (*env)->NewByteArray(env, len);
        if (arr != NULL && !(*env)->ExceptionCheck(env) && len > 0) {
            (*env)->SetByteArrayRegion(env, arr, 0, len, (const jbyte*)src);
        }
    }
    if (raw != NULL) {
        free(raw);
    }
    return arr;
}

JNIEXPORT jint JNICALL
Java_io_qzz_ifly_agychat_tsnet_TsnetBridge_nativeStart(
    JNIEnv* env, jobject thiz,
    jstring jStateDir, jstring jHostname, jstring jTargetAddr, jstring jTargetHost, jstring jAuthKey, jlong jEpoch) {
    const char* stateDir = getStr(env, jStateDir);
    const char* hostname = getStr(env, jHostname);
    const char* targetAddr = getStr(env, jTargetAddr);
    const char* targetHost = getStr(env, jTargetHost);
    const char* authKey = getStr(env, jAuthKey);
    int port = -1;
    if (!(*env)->ExceptionCheck(env)) {
        port = tsnet_start(stateDir, hostname, targetAddr, targetHost, authKey, (long long)jEpoch);
    }

    relStr(env, jStateDir, stateDir);
    relStr(env, jHostname, hostname);
    relStr(env, jTargetAddr, targetAddr);
    relStr(env, jTargetHost, targetHost);
    relStr(env, jAuthKey, authKey);
    return (jint)port;
}

JNIEXPORT jint JNICALL
Java_io_qzz_ifly_agychat_tsnet_TsnetBridge_nativeStartRelay(
    JNIEnv* env, jobject thiz,
    jstring jStateDir, jstring jRelayUrl, jstring jNodeId, jstring jPcFp, jstring jRelayToken, jstring jDeviceId, jlong jEpoch) {
    const char* stateDir = getStr(env, jStateDir);
    const char* relayUrl = getStr(env, jRelayUrl);
    const char* nodeId = getStr(env, jNodeId);
    const char* pcFp = getStr(env, jPcFp);
    const char* relayToken = getStr(env, jRelayToken);
    const char* deviceId = getStr(env, jDeviceId);
    int port = -1;
    if (!(*env)->ExceptionCheck(env)) {
        port = relay_start(stateDir, relayUrl, nodeId, pcFp, relayToken, deviceId, (long long)jEpoch);
    }

    relStr(env, jStateDir, stateDir);
    relStr(env, jRelayUrl, relayUrl);
    relStr(env, jNodeId, nodeId);
    relStr(env, jPcFp, pcFp);
    relStr(env, jRelayToken, relayToken);
    relStr(env, jDeviceId, deviceId);
    return (jint)port;
}

JNIEXPORT jbyteArray JNICALL
Java_io_qzz_ifly_agychat_tsnet_TsnetBridge_nativePairRelayBytes(
    JNIEnv* env, jobject thiz,
    jstring jStateDir, jstring jRelayUrl, jstring jNodeId, jstring jPcFp, jstring jRelayToken,
    jstring jPairCode, jstring jDevName, jstring jDevModel, jstring jAppVer, jboolean jNeedPassport) {
    const char* stateDir = getStr(env, jStateDir);
    const char* relayUrl = getStr(env, jRelayUrl);
    const char* nodeId = getStr(env, jNodeId);
    const char* pcFp = getStr(env, jPcFp);
    const char* relayToken = getStr(env, jRelayToken);
    const char* pairCode = getStr(env, jPairCode);
    const char* devName = getStr(env, jDevName);
    const char* devModel = getStr(env, jDevModel);
    const char* appVer = getStr(env, jAppVer);
    char* raw = NULL;
    if (!(*env)->ExceptionCheck(env)) {
        raw = relay_pair(stateDir, relayUrl, nodeId, pcFp, relayToken, pairCode, devName, devModel, appVer, jNeedPassport ? 1 : 0);
    }

    relStr(env, jStateDir, stateDir);
    relStr(env, jRelayUrl, relayUrl);
    relStr(env, jNodeId, nodeId);
    relStr(env, jPcFp, pcFp);
    relStr(env, jRelayToken, relayToken);
    relStr(env, jPairCode, pairCode);
    relStr(env, jDevName, devName);
    relStr(env, jDevModel, devModel);
    relStr(env, jAppVer, appVer);
    return toUtf8BytesAndFree(env, raw, "{\"ok\":false,\"error\":\"null response\"}");
}

JNIEXPORT jboolean JNICALL
Java_io_qzz_ifly_agychat_tsnet_TsnetBridge_nativeUpdateRelayToken(
    JNIEnv* env, jobject thiz, jstring jRelayToken, jstring jNodeId, jstring jStateDir, jlong jEpoch) {
    const char* tok = getStr(env, jRelayToken);
    const char* nodeId = getStr(env, jNodeId);
    const char* stateDir = getStr(env, jStateDir);
    int ok = 0;
    if (!(*env)->ExceptionCheck(env)) {
        ok = relay_update_token(tok, nodeId, stateDir, (long long)jEpoch);
    }
    relStr(env, jRelayToken, tok);
    relStr(env, jNodeId, nodeId);
    relStr(env, jStateDir, stateDir);
    return ok ? JNI_TRUE : JNI_FALSE;
}

JNIEXPORT jbyteArray JNICALL
Java_io_qzz_ifly_agychat_tsnet_TsnetBridge_nativeSyncRelayDirectoryBytes(
    JNIEnv* env, jobject thiz, jstring jStateDir, jstring jDirUrl) {
    const char* stateDir = getStr(env, jStateDir);
    const char* dirUrl = getStr(env, jDirUrl);
    char* raw = NULL;
    if (!(*env)->ExceptionCheck(env)) {
        raw = relay_sync_directory(stateDir, dirUrl);
    }
    relStr(env, jStateDir, stateDir);
    relStr(env, jDirUrl, dirUrl);
    return toUtf8BytesAndFree(env, raw, "{\"ok\":false,\"status\":0,\"error\":\"null response\"}");
}

JNIEXPORT jbyteArray JNICALL
Java_io_qzz_ifly_agychat_tsnet_TsnetBridge_nativeRelayUnbindBytes(
    JNIEnv* env, jobject thiz, jstring jRelayUrl, jstring jRelayToken, jstring jNodeId) {
    const char* relayUrl = getStr(env, jRelayUrl);
    const char* relayToken = getStr(env, jRelayToken);
    const char* nodeId = getStr(env, jNodeId);
    char* raw = NULL;
    if (!(*env)->ExceptionCheck(env)) {
        raw = relay_unbind(relayUrl, relayToken, nodeId);
    }
    relStr(env, jRelayUrl, relayUrl);
    relStr(env, jRelayToken, relayToken);
    relStr(env, jNodeId, nodeId);
    return toUtf8BytesAndFree(env, raw, "{\"ok\":false,\"status\":0,\"error\":\"null response\"}");
}

JNIEXPORT jbyteArray JNICALL
Java_io_qzz_ifly_agychat_tsnet_TsnetBridge_nativeRelayListBindingsBytes(
    JNIEnv* env, jobject thiz, jstring jRelayUrl, jstring jRelayToken) {
    const char* relayUrl = getStr(env, jRelayUrl);
    const char* relayToken = getStr(env, jRelayToken);
    char* raw = NULL;
    if (!(*env)->ExceptionCheck(env)) {
        raw = relay_list_bindings(relayUrl, relayToken);
    }
    relStr(env, jRelayUrl, relayUrl);
    relStr(env, jRelayToken, relayToken);
    return toUtf8BytesAndFree(env, raw, "{\"ok\":false,\"status\":0,\"error\":\"null response\"}");
}

JNIEXPORT jbyteArray JNICALL
Java_io_qzz_ifly_agychat_tsnet_TsnetBridge_nativeSignedAuthPostBytes(
    JNIEnv* env, jobject thiz, jstring jAuthBaseUrl, jstring jPath, jstring jBodyJson, jstring jPassport) {
    const char* authBaseUrl = getStr(env, jAuthBaseUrl);
    const char* path = getStr(env, jPath);
    const char* bodyJson = getStr(env, jBodyJson);
    const char* passport = getStr(env, jPassport);
    char* raw = NULL;
    if (!(*env)->ExceptionCheck(env)) {
        raw = relay_signed_auth_post(authBaseUrl, path, bodyJson, passport);
    }
    relStr(env, jAuthBaseUrl, authBaseUrl);
    relStr(env, jPath, path);
    relStr(env, jBodyJson, bodyJson);
    relStr(env, jPassport, passport);
    return toUtf8BytesAndFree(env, raw, "{\"ok\":false,\"status\":0,\"error\":\"null response\"}");
}

JNIEXPORT jbyteArray JNICALL
Java_io_qzz_ifly_agychat_tsnet_TsnetBridge_nativeWebGatewayPostBytes(
    JNIEnv* env, jobject thiz, jstring jGatewayBaseUrl, jstring jPath, jstring jBodyJson, jstring jRelayToken) {
    const char* gatewayBaseUrl = getStr(env, jGatewayBaseUrl);
    const char* path = getStr(env, jPath);
    const char* bodyJson = getStr(env, jBodyJson);
    const char* relayToken = getStr(env, jRelayToken);
    char* raw = NULL;
    if (!(*env)->ExceptionCheck(env)) {
        raw = tsnet_web_gateway_post(gatewayBaseUrl, path, bodyJson, relayToken);
    }
    relStr(env, jGatewayBaseUrl, gatewayBaseUrl);
    relStr(env, jPath, path);
    relStr(env, jBodyJson, bodyJson);
    relStr(env, jRelayToken, relayToken);
    return toUtf8BytesAndFree(env, raw, "{\"ok\":false,\"status\":0,\"body\":\"\",\"error\":\"null response\"}");
}

JNIEXPORT jbyteArray JNICALL
Java_io_qzz_ifly_agychat_tsnet_TsnetBridge_nativeWebPCRequestBytes(
    JNIEnv* env, jobject thiz,
    jstring jStateDir, jstring jRelayUrl, jstring jNodeId, jstring jPcFp, jstring jRelayToken,
    jstring jMethod, jstring jPath, jstring jBodyJson, jlong jActiveEpoch) {
    const char* stateDir = getStr(env, jStateDir);
    const char* relayUrl = getStr(env, jRelayUrl);
    const char* nodeId = getStr(env, jNodeId);
    const char* pcFp = getStr(env, jPcFp);
    const char* relayToken = getStr(env, jRelayToken);
    const char* method = getStr(env, jMethod);
    const char* path = getStr(env, jPath);
    const char* bodyJson = getStr(env, jBodyJson);
    char* raw = NULL;
    if (!(*env)->ExceptionCheck(env)) {
        raw = tsnet_web_pc_request(stateDir, relayUrl, nodeId, pcFp, relayToken, method, path, bodyJson, (long long)jActiveEpoch);
    }
    relStr(env, jStateDir, stateDir);
    relStr(env, jRelayUrl, relayUrl);
    relStr(env, jNodeId, nodeId);
    relStr(env, jPcFp, pcFp);
    relStr(env, jRelayToken, relayToken);
    relStr(env, jMethod, method);
    relStr(env, jPath, path);
    relStr(env, jBodyJson, bodyJson);
    return toUtf8BytesAndFree(env, raw, "{\"ok\":false,\"status\":0,\"body\":\"\",\"error\":\"null response\"}");
}

JNIEXPORT jbyteArray JNICALL
Java_io_qzz_ifly_agychat_tsnet_TsnetBridge_nativeWebGrantPCBytes(
    JNIEnv* env, jobject thiz,
    jstring jStateDir, jstring jRelayUrl, jstring jNodeId, jstring jPcFp, jstring jRelayToken,
    jstring jBodyJson, jlong jActiveEpoch) {
    const char* stateDir = getStr(env, jStateDir);
    const char* relayUrl = getStr(env, jRelayUrl);
    const char* nodeId = getStr(env, jNodeId);
    const char* pcFp = getStr(env, jPcFp);
    const char* relayToken = getStr(env, jRelayToken);
    const char* bodyJson = getStr(env, jBodyJson);
    char* raw = NULL;
    if (!(*env)->ExceptionCheck(env)) {
        raw = tsnet_web_grant_pc(stateDir, relayUrl, nodeId, pcFp, relayToken, bodyJson, (long long)jActiveEpoch);
    }
    relStr(env, jStateDir, stateDir);
    relStr(env, jRelayUrl, relayUrl);
    relStr(env, jNodeId, nodeId);
    relStr(env, jPcFp, pcFp);
    relStr(env, jRelayToken, relayToken);
    relStr(env, jBodyJson, bodyJson);
    return toUtf8BytesAndFree(env, raw, "{\"ok\":false,\"status\":0,\"body\":\"\",\"error\":\"null response\"}");
}

JNIEXPORT jbyteArray JNICALL
Java_io_qzz_ifly_agychat_tsnet_TsnetBridge_nativeParsePassportBytes(
    JNIEnv* env, jobject thiz, jstring jToken, jstring jStateDir, jstring jRelayUrl, jstring jNodeId) {
    const char* token = getStr(env, jToken);
    const char* stateDir = getStr(env, jStateDir);
    const char* relayUrl = getStr(env, jRelayUrl);
    const char* nodeId = getStr(env, jNodeId);
    char* raw = NULL;
    if (!(*env)->ExceptionCheck(env)) {
        raw = relay_parse_passport(token, stateDir, relayUrl, nodeId);
    }
    relStr(env, jToken, token);
    relStr(env, jStateDir, stateDir);
    relStr(env, jRelayUrl, relayUrl);
    relStr(env, jNodeId, nodeId);
    return toUtf8BytesAndFree(env, raw, "{\"ok\":false,\"error\":\"null response\"}");
}

JNIEXPORT void JNICALL
Java_io_qzz_ifly_agychat_tsnet_TsnetBridge_nativeCancelPair(JNIEnv* env, jobject thiz) {
    relay_cancel_pair();
}

JNIEXPORT void JNICALL
Java_io_qzz_ifly_agychat_tsnet_TsnetBridge_nativeResetRelayIdentity(JNIEnv* env, jobject thiz, jstring jStateDir) {
    const char* stateDir = getStr(env, jStateDir);
    if (!(*env)->ExceptionCheck(env)) {
        relay_reset_identity(stateDir);
    }
    relStr(env, jStateDir, stateDir);
}

JNIEXPORT void JNICALL
Java_io_qzz_ifly_agychat_tsnet_TsnetBridge_nativeStop(JNIEnv* env, jobject thiz) {
    tsnet_stop();
}

JNIEXPORT void JNICALL
Java_io_qzz_ifly_agychat_tsnet_TsnetBridge_nativeLogout(JNIEnv* env, jobject thiz) {
    tsnet_logout();
}

JNIEXPORT jbyteArray JNICALL
Java_io_qzz_ifly_agychat_tsnet_TsnetBridge_nativeStatusJsonBytes(JNIEnv* env, jobject thiz) {
    return toUtf8BytesAndFree(env, tsnet_status_json(), "{}");
}

JNIEXPORT jbyteArray JNICALL
Java_io_qzz_ifly_agychat_tsnet_TsnetBridge_nativeLocalProxyTokenBytes(JNIEnv* env, jobject thiz) {
    return toUtf8BytesAndFree(env, tsnet_local_proxy_token(), "");
}

JNIEXPORT void JNICALL
Java_io_qzz_ifly_agychat_tsnet_TsnetBridge_nativeUpdateInterfaces(JNIEnv* env, jobject thiz, jstring jJson) {
    const char* s = getStr(env, jJson);
    if (!(*env)->ExceptionCheck(env)) {
        tsnet_update_interfaces(s);
    }
    relStr(env, jJson, s);
}

JNIEXPORT void JNICALL
Java_io_qzz_ifly_agychat_tsnet_TsnetBridge_nativeNotifyNetworkChange(JNIEnv* env, jobject thiz) {
    tsnet_notify_network_change();
}

JNIEXPORT void JNICALL
Java_io_qzz_ifly_agychat_tsnet_TsnetBridge_nativeNotifyNetworkChangeEx(JNIEnv* env, jobject thiz, jstring jReason) {
    const char* reason = getStr(env, jReason);
    if (!(*env)->ExceptionCheck(env)) {
        tsnet_notify_network_change_ex(reason);
    }
    relStr(env, jReason, reason);
}

JNIEXPORT jbyteArray JNICALL
Java_io_qzz_ifly_agychat_tsnet_TsnetBridge_nativeLogsTextBytes(JNIEnv* env, jobject thiz) {
    return toUtf8BytesAndFree(env, tsnet_logs_text(), "");
}

JNIEXPORT void JNICALL
Java_io_qzz_ifly_agychat_tsnet_TsnetBridge_nativeClearLogs(JNIEnv* env, jobject thiz) {
    tsnet_clear_logs();
}

JNIEXPORT jint JNICALL
Java_io_qzz_ifly_agychat_tsnet_TsnetBridge_nativeSetP2PMode(JNIEnv* env, jobject thiz, jstring jMode) {
    if (jMode == NULL || (*env)->ExceptionCheck(env)) {
        return (jint)-1;
    }
    const char* mode = getStr(env, jMode);
    int rc = -1;
    if (!(*env)->ExceptionCheck(env)) {
        rc = tsnet_set_p2p_mode(mode);
    }
    relStr(env, jMode, mode);
    return (jint)rc;
}

JNIEXPORT void JNICALL
Java_io_qzz_ifly_agychat_tsnet_TsnetBridge_nativeSetForeground(JNIEnv* env, jobject thiz, jboolean jFg) {
    if (!(*env)->ExceptionCheck(env)) {
        tsnet_set_foreground(jFg ? 1 : 0);
    }
}
