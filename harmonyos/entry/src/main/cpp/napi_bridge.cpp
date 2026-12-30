#include <algorithm>
#include <condition_variable>
#include <cstdlib>
#include <cstring>
#include <deque>
#include <functional>
#include <mutex>
#include <string>
#include <thread>
#include <vector>

#include "napi/native_api.h"

extern "C" {
int tsnet_start(const char* stateDir, const char* hostname, const char* targetAddr,
                const char* targetHost, const char* authKey, long long epoch);
int relay_start(const char* stateDir, const char* relayUrl, const char* nodeId,
                const char* pcFp, const char* relayToken, const char* deviceId, long long epoch);
char* relay_pair(const char* stateDir, const char* relayUrl, const char* nodeId,
                 const char* pcFp, const char* relayToken, const char* pairCode,
                 const char* devName, const char* devModel, const char* appVer, int needPassport);
int relay_update_token(const char* relayToken, const char* nodeId, const char* stateDir, long long epoch);
char* relay_sync_directory(const char* stateDir, const char* dirUrl);
char* relay_unbind(const char* relayUrl, const char* relayToken, const char* nodeId);
char* relay_list_bindings(const char* relayUrl, const char* relayToken);
char* relay_signed_auth_post(const char* authBaseUrl, const char* path, const char* bodyJson, const char* passport);
char* relay_parse_passport(const char* token, const char* stateDir, const char* relayUrl, const char* nodeId);
void relay_cancel_pair(void);
void relay_reset_identity(const char* stateDir);
void tsnet_stop(void);
void tsnet_logout(void);
char* tsnet_status_json(void);
char* tsnet_local_proxy_token(void);
char* tsnet_logs_text(void);
void tsnet_clear_logs(void);
void tsnet_update_interfaces(const char* ifacesJson);
void tsnet_notify_network_change(void);
void tsnet_notify_network_change_ex(const char* reason);
int tsnet_set_p2p_mode(const char* mode);
void tsnet_set_foreground(int fg);
}

namespace {

// Dedicated worker pool isolated from libuv's default 4-thread pool so long-running
// start/pair/network calls can never starve stop or other host operations.
class DedicatedWorkerPool {
public:
    explicit DedicatedWorkerPool(size_t workerCount) : workerCount_(workerCount) {}

    void Post(std::function<void()> task) {
        std::call_once(startOnce_, [this]() {
            for (size_t i = 0; i < workerCount_; ++i) {
                std::thread([this]() { RunLoop(); }).detach();
            }
        });
        {
            std::lock_guard<std::mutex> lock(mu_);
            queue_.push_back(std::move(task));
        }
        cv_.notify_one();
    }

private:
    void RunLoop() {
        for (;;) {
            std::function<void()> task;
            {
                std::unique_lock<std::mutex> lock(mu_);
                cv_.wait(lock, [this]() { return !queue_.empty(); });
                task = std::move(queue_.front());
                queue_.pop_front();
            }
            try {
                if (task) {
                    task();
                }
            } catch (...) {
            }
        }
    }

    size_t workerCount_;
    std::once_flag startOnce_;
    std::mutex mu_;
    std::condition_variable cv_;
    std::deque<std::function<void()>> queue_;
};

enum class WorkerLane {
    kLifecycle,  // Serial FIFO for start / logout / token update / reset
    kStopFast,   // Dedicated non-blocking lane for stop so start can never starve stop
    kNetworkIo   // Dedicated multi-thread pool for pair / sync / unbind / bindings / auth POST
};

DedicatedWorkerPool& PoolForLane(WorkerLane lane) {
    static auto* lifecyclePool = new DedicatedWorkerPool(1);
    static auto* stopFastPool = new DedicatedWorkerPool(1);
    static auto* networkIoPool = new DedicatedWorkerPool(4);
    switch (lane) {
        case WorkerLane::kLifecycle:
            return *lifecyclePool;
        case WorkerLane::kStopFast:
            return *stopFastPool;
        case WorkerLane::kNetworkIo:
            return *networkIoPool;
    }
    return *networkIoPool;
}

std::string TakeAndFreeCString(char* raw, const char* fallback) {
    if (raw == nullptr) {
        return std::string(fallback ? fallback : "");
    }
    std::string out(raw);
    std::free(raw);
    return out;
}

std::string ReadStringArg(napi_env env, napi_value val) {
    if (val == nullptr) {
        return "";
    }
    napi_valuetype type = napi_undefined;
    if (napi_typeof(env, val, &type) != napi_ok || type != napi_string) {
        return "";
    }
    size_t len = 0;
    if (napi_get_value_string_utf8(env, val, nullptr, 0, &len) != napi_ok) {
        return "";
    }
    if (len == 0) {
        return "";
    }
    std::vector<char> buf(len + 1, '\0');
    size_t copied = 0;
    if (napi_get_value_string_utf8(env, val, buf.data(), buf.size(), &copied) != napi_ok) {
        return "";
    }
    return std::string(buf.data(), std::min(copied, len));
}

int64_t ReadInt64Arg(napi_env env, napi_value val, int64_t fallback = 0) {
    if (val == nullptr) {
        return fallback;
    }
    int64_t out = fallback;
    if (napi_get_value_int64(env, val, &out) != napi_ok) {
        return fallback;
    }
    return out;
}

bool ReadBoolArg(napi_env env, napi_value val, bool fallback = false) {
    if (val == nullptr) {
        return fallback;
    }
    bool out = fallback;
    if (napi_get_value_bool(env, val, &out) != napi_ok) {
        return fallback;
    }
    return out;
}

napi_value MakeString(napi_env env, const std::string& s) {
    napi_value out = nullptr;
    napi_create_string_utf8(env, s.c_str(), s.size(), &out);
    return out;
}

napi_value MakeUndefined(napi_env env) {
    napi_value out = nullptr;
    napi_get_undefined(env, &out);
    return out;
}

enum class AsyncKind {
    kString,
    kInt32,
    kBool,
    kVoid
};

struct AsyncWorkContext {
    napi_threadsafe_function tsfn = nullptr;
    napi_deferred deferred = nullptr;
    AsyncKind kind = AsyncKind::kVoid;
    std::function<void(AsyncWorkContext*)> execute;
    std::string strResult;
    int32_t intResult = 0;
    bool boolResult = false;
    bool failed = false;
};

void ResolveOnJsThread(napi_env env, napi_value /*js_cb*/, void* /*context*/, void* data) {
    auto* c = static_cast<AsyncWorkContext*>(data);
    if (c == nullptr) {
        return;
    }
    if (env != nullptr && c->deferred != nullptr) {
        if (!c->failed) {
            napi_value res = nullptr;
            switch (c->kind) {
                case AsyncKind::kString:
                    res = MakeString(env, c->strResult);
                    break;
                case AsyncKind::kInt32:
                    napi_create_int32(env, c->intResult, &res);
                    break;
                case AsyncKind::kBool:
                    napi_get_boolean(env, c->boolResult, &res);
                    break;
                case AsyncKind::kVoid:
                    res = MakeUndefined(env);
                    break;
            }
            napi_resolve_deferred(env, c->deferred, res);
        } else {
            napi_value errMsg = MakeString(env, "native async worker exception");
            napi_value errObj = nullptr;
            napi_create_error(env, nullptr, errMsg, &errObj);
            napi_reject_deferred(env, c->deferred, errObj);
        }
    }
    delete c;
}

napi_value QueueAsync(napi_env env, const char* name, WorkerLane lane, AsyncKind kind,
                      std::function<void(AsyncWorkContext*)> execFn) {
    auto* ctx = new AsyncWorkContext();
    ctx->kind = kind;
    ctx->execute = std::move(execFn);

    napi_value promise = nullptr;
    if (napi_create_promise(env, &ctx->deferred, &promise) != napi_ok) {
        delete ctx;
        return MakeUndefined(env);
    }

    napi_value resourceName = MakeString(env, name);
    napi_status st = napi_create_threadsafe_function(
        env, nullptr, nullptr, resourceName, 1, 1, nullptr, nullptr, nullptr,
        ResolveOnJsThread, &ctx->tsfn);

    if (st != napi_ok || ctx->tsfn == nullptr) {
        napi_value errMsg = MakeString(env, "failed to create threadsafe function");
        napi_value errObj = nullptr;
        napi_create_error(env, nullptr, errMsg, &errObj);
        napi_reject_deferred(env, ctx->deferred, errObj);
        delete ctx;
        return promise;
    }

    PoolForLane(lane).Post([ctx]() {
        napi_threadsafe_function tsfn = ctx->tsfn;
        try {
            if (ctx->execute) {
                ctx->execute(ctx);
            }
        } catch (...) {
            ctx->failed = true;
            ctx->strResult = "{\"ok\":false,\"error\":\"native exception\"}";
            ctx->intResult = -1;
            ctx->boolResult = false;
        }
        napi_status callSt = napi_call_threadsafe_function(tsfn, ctx, napi_tsfn_blocking);
        if (callSt == napi_ok) {
            // Ownership of ctx has transferred to ResolveOnJsThread; release worker ref here.
            napi_release_threadsafe_function(tsfn, napi_tsfn_release);
        } else {
            napi_release_threadsafe_function(tsfn, napi_tsfn_abort);
            delete ctx;
        }
    });

    return promise;
}

std::vector<napi_value> ReadArgs(napi_env env, napi_callback_info info, size_t expected) {
    size_t argc = expected;
    std::vector<napi_value> args(expected, nullptr);
    napi_get_cb_info(env, info, &argc, args.data(), nullptr, nullptr);
    args.resize(std::min(argc, expected));
    return args;
}

napi_value GetArg(const std::vector<napi_value>& args, size_t idx) {
    return idx < args.size() ? args[idx] : nullptr;
}

// --- Async methods (isolated from libuv threadpool) ---

napi_value NapiTsnetStart(napi_env env, napi_callback_info info) {
    auto args = ReadArgs(env, info, 6);
    std::string stateDir = ReadStringArg(env, GetArg(args, 0));
    std::string hostname = ReadStringArg(env, GetArg(args, 1));
    std::string targetAddr = ReadStringArg(env, GetArg(args, 2));
    std::string targetHost = ReadStringArg(env, GetArg(args, 3));
    std::string authKey = ReadStringArg(env, GetArg(args, 4));
    int64_t epoch = ReadInt64Arg(env, GetArg(args, 5), 0);

    return QueueAsync(env, "tsnetStart", WorkerLane::kLifecycle, AsyncKind::kInt32,
        [stateDir, hostname, targetAddr, targetHost, authKey, epoch](AsyncWorkContext* c) {
            c->intResult = tsnet_start(
                stateDir.c_str(), hostname.c_str(), targetAddr.c_str(),
                targetHost.c_str(), authKey.c_str(), static_cast<long long>(epoch));
        });
}

napi_value NapiRelayStart(napi_env env, napi_callback_info info) {
    auto args = ReadArgs(env, info, 7);
    std::string stateDir = ReadStringArg(env, GetArg(args, 0));
    std::string relayUrl = ReadStringArg(env, GetArg(args, 1));
    std::string nodeId = ReadStringArg(env, GetArg(args, 2));
    std::string pcFp = ReadStringArg(env, GetArg(args, 3));
    std::string relayToken = ReadStringArg(env, GetArg(args, 4));
    std::string deviceId = ReadStringArg(env, GetArg(args, 5));
    int64_t epoch = ReadInt64Arg(env, GetArg(args, 6), 0);

    return QueueAsync(env, "relayStart", WorkerLane::kLifecycle, AsyncKind::kInt32,
        [stateDir, relayUrl, nodeId, pcFp, relayToken, deviceId, epoch](AsyncWorkContext* c) {
            c->intResult = relay_start(
                stateDir.c_str(), relayUrl.c_str(), nodeId.c_str(),
                pcFp.c_str(), relayToken.c_str(), deviceId.c_str(),
                static_cast<long long>(epoch));
        });
}

napi_value NapiRelayPair(napi_env env, napi_callback_info info) {
    auto args = ReadArgs(env, info, 10);
    std::string stateDir = ReadStringArg(env, GetArg(args, 0));
    std::string relayUrl = ReadStringArg(env, GetArg(args, 1));
    std::string nodeId = ReadStringArg(env, GetArg(args, 2));
    std::string pcFp = ReadStringArg(env, GetArg(args, 3));
    std::string relayToken = ReadStringArg(env, GetArg(args, 4));
    std::string pairCode = ReadStringArg(env, GetArg(args, 5));
    std::string devName = ReadStringArg(env, GetArg(args, 6));
    std::string devModel = ReadStringArg(env, GetArg(args, 7));
    std::string appVer = ReadStringArg(env, GetArg(args, 8));
    bool needPassport = ReadBoolArg(env, GetArg(args, 9), false);

    return QueueAsync(env, "relayPair", WorkerLane::kNetworkIo, AsyncKind::kString,
        [stateDir, relayUrl, nodeId, pcFp, relayToken, pairCode, devName, devModel, appVer, needPassport](AsyncWorkContext* c) {
            char* raw = relay_pair(
                stateDir.c_str(), relayUrl.c_str(), nodeId.c_str(), pcFp.c_str(),
                relayToken.c_str(), pairCode.c_str(), devName.c_str(), devModel.c_str(),
                appVer.c_str(), needPassport ? 1 : 0);
            c->strResult = TakeAndFreeCString(raw, "{\"ok\":false,\"error\":\"null response\"}");
        });
}

napi_value NapiRelayUpdateToken(napi_env env, napi_callback_info info) {
    auto args = ReadArgs(env, info, 4);
    std::string relayToken = ReadStringArg(env, GetArg(args, 0));
    std::string nodeId = ReadStringArg(env, GetArg(args, 1));
    std::string stateDir = ReadStringArg(env, GetArg(args, 2));
    int64_t epoch = ReadInt64Arg(env, GetArg(args, 3), 0);

    return QueueAsync(env, "relayUpdateToken", WorkerLane::kLifecycle, AsyncKind::kBool,
        [relayToken, nodeId, stateDir, epoch](AsyncWorkContext* c) {
            c->boolResult = relay_update_token(
                relayToken.c_str(), nodeId.c_str(), stateDir.c_str(),
                static_cast<long long>(epoch)) != 0;
        });
}

napi_value NapiRelaySyncDirectory(napi_env env, napi_callback_info info) {
    auto args = ReadArgs(env, info, 2);
    std::string stateDir = ReadStringArg(env, GetArg(args, 0));
    std::string dirUrl = ReadStringArg(env, GetArg(args, 1));

    return QueueAsync(env, "relaySyncDirectory", WorkerLane::kNetworkIo, AsyncKind::kString,
        [stateDir, dirUrl](AsyncWorkContext* c) {
            char* raw = relay_sync_directory(stateDir.c_str(), dirUrl.c_str());
            c->strResult = TakeAndFreeCString(raw, "{\"ok\":false,\"status\":0,\"error\":\"null response\"}");
        });
}

napi_value NapiRelayUnbind(napi_env env, napi_callback_info info) {
    auto args = ReadArgs(env, info, 3);
    std::string relayUrl = ReadStringArg(env, GetArg(args, 0));
    std::string relayToken = ReadStringArg(env, GetArg(args, 1));
    std::string nodeId = ReadStringArg(env, GetArg(args, 2));

    return QueueAsync(env, "relayUnbind", WorkerLane::kNetworkIo, AsyncKind::kString,
        [relayUrl, relayToken, nodeId](AsyncWorkContext* c) {
            char* raw = relay_unbind(relayUrl.c_str(), relayToken.c_str(), nodeId.c_str());
            c->strResult = TakeAndFreeCString(raw, "{\"ok\":false,\"status\":0,\"error\":\"null response\"}");
        });
}

napi_value NapiRelayListBindings(napi_env env, napi_callback_info info) {
    auto args = ReadArgs(env, info, 2);
    std::string relayUrl = ReadStringArg(env, GetArg(args, 0));
    std::string relayToken = ReadStringArg(env, GetArg(args, 1));

    return QueueAsync(env, "relayListBindings", WorkerLane::kNetworkIo, AsyncKind::kString,
        [relayUrl, relayToken](AsyncWorkContext* c) {
            char* raw = relay_list_bindings(relayUrl.c_str(), relayToken.c_str());
            c->strResult = TakeAndFreeCString(raw, "{\"ok\":false,\"status\":0,\"error\":\"null response\"}");
        });
}

napi_value NapiRelaySignedAuthPost(napi_env env, napi_callback_info info) {
    auto args = ReadArgs(env, info, 4);
    std::string authBaseUrl = ReadStringArg(env, GetArg(args, 0));
    std::string path = ReadStringArg(env, GetArg(args, 1));
    std::string bodyJson = ReadStringArg(env, GetArg(args, 2));
    std::string passport = ReadStringArg(env, GetArg(args, 3));

    return QueueAsync(env, "relaySignedAuthPost", WorkerLane::kNetworkIo, AsyncKind::kString,
        [authBaseUrl, path, bodyJson, passport](AsyncWorkContext* c) {
            char* raw = relay_signed_auth_post(
                authBaseUrl.c_str(), path.c_str(), bodyJson.c_str(), passport.c_str());
            c->strResult = TakeAndFreeCString(raw, "{\"ok\":false,\"status\":0,\"error\":\"null response\"}");
        });
}

napi_value NapiTsnetStop(napi_env env, napi_callback_info /*info*/) {
    return QueueAsync(env, "tsnetStop", WorkerLane::kStopFast, AsyncKind::kVoid, [](AsyncWorkContext* /*c*/) {
        tsnet_stop();
    });
}

napi_value NapiTsnetLogout(napi_env env, napi_callback_info /*info*/) {
    return QueueAsync(env, "tsnetLogout", WorkerLane::kLifecycle, AsyncKind::kVoid, [](AsyncWorkContext* /*c*/) {
        tsnet_logout();
    });
}

napi_value NapiRelayResetIdentity(napi_env env, napi_callback_info info) {
    auto args = ReadArgs(env, info, 1);
    std::string stateDir = ReadStringArg(env, GetArg(args, 0));
    return QueueAsync(env, "relayResetIdentity", WorkerLane::kLifecycle, AsyncKind::kVoid,
        [stateDir](AsyncWorkContext* /*c*/) {
            relay_reset_identity(stateDir.c_str());
        });
}

// --- Synchronous fast in-memory methods ---

napi_value NapiRelayParsePassport(napi_env env, napi_callback_info info) {
    auto args = ReadArgs(env, info, 4);
    std::string token = ReadStringArg(env, GetArg(args, 0));
    std::string stateDir = ReadStringArg(env, GetArg(args, 1));
    std::string relayUrl = ReadStringArg(env, GetArg(args, 2));
    std::string nodeId = ReadStringArg(env, GetArg(args, 3));
    char* raw = relay_parse_passport(token.c_str(), stateDir.c_str(), relayUrl.c_str(), nodeId.c_str());
    return MakeString(env, TakeAndFreeCString(raw, "{\"ok\":false,\"error\":\"null response\"}"));
}

napi_value NapiRelayCancelPair(napi_env env, napi_callback_info /*info*/) {
    relay_cancel_pair();
    return MakeUndefined(env);
}

napi_value NapiTsnetStatusJson(napi_env env, napi_callback_info /*info*/) {
    return MakeString(env, TakeAndFreeCString(tsnet_status_json(), "{}"));
}

napi_value NapiTsnetLocalProxyToken(napi_env env, napi_callback_info /*info*/) {
    return MakeString(env, TakeAndFreeCString(tsnet_local_proxy_token(), ""));
}

napi_value NapiTsnetLogsText(napi_env env, napi_callback_info /*info*/) {
    return MakeString(env, TakeAndFreeCString(tsnet_logs_text(), ""));
}

napi_value NapiTsnetClearLogs(napi_env env, napi_callback_info /*info*/) {
    tsnet_clear_logs();
    return MakeUndefined(env);
}

napi_value NapiTsnetUpdateInterfaces(napi_env env, napi_callback_info info) {
    auto args = ReadArgs(env, info, 1);
    std::string ifacesJson = ReadStringArg(env, GetArg(args, 0));
    tsnet_update_interfaces(ifacesJson.c_str());
    return MakeUndefined(env);
}

napi_value NapiTsnetNotifyNetworkChange(napi_env env, napi_callback_info /*info*/) {
    tsnet_notify_network_change();
    return MakeUndefined(env);
}

napi_value NapiTsnetNotifyNetworkChangeEx(napi_env env, napi_callback_info info) {
    auto args = ReadArgs(env, info, 1);
    std::string reason = ReadStringArg(env, GetArg(args, 0));
    tsnet_notify_network_change_ex(reason.c_str());
    return MakeUndefined(env);
}

napi_value NapiTsnetSetP2pMode(napi_env env, napi_callback_info info) {
    auto args = ReadArgs(env, info, 1);
    std::string mode = ReadStringArg(env, GetArg(args, 0));
    int rc = tsnet_set_p2p_mode(mode.c_str());
    napi_value out = nullptr;
    napi_create_int32(env, rc, &out);
    return out;
}

napi_value NapiTsnetSetForeground(napi_env env, napi_callback_info info) {
    auto args = ReadArgs(env, info, 1);
    bool fg = ReadBoolArg(env, GetArg(args, 0), true);
    tsnet_set_foreground(fg ? 1 : 0);
    return MakeUndefined(env);
}

EXTERN_C_START
static napi_value Init(napi_env env, napi_value exports) {
    napi_property_descriptor desc[] = {
        {"tsnetStart", nullptr, NapiTsnetStart, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"relayStart", nullptr, NapiRelayStart, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"relayPair", nullptr, NapiRelayPair, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"relayUpdateToken", nullptr, NapiRelayUpdateToken, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"relaySyncDirectory", nullptr, NapiRelaySyncDirectory, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"relayUnbind", nullptr, NapiRelayUnbind, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"relayListBindings", nullptr, NapiRelayListBindings, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"relaySignedAuthPost", nullptr, NapiRelaySignedAuthPost, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"relayParsePassport", nullptr, NapiRelayParsePassport, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"relayCancelPair", nullptr, NapiRelayCancelPair, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"relayResetIdentity", nullptr, NapiRelayResetIdentity, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"tsnetStop", nullptr, NapiTsnetStop, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"tsnetLogout", nullptr, NapiTsnetLogout, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"tsnetStatusJson", nullptr, NapiTsnetStatusJson, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"tsnetLocalProxyToken", nullptr, NapiTsnetLocalProxyToken, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"tsnetLogsText", nullptr, NapiTsnetLogsText, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"tsnetClearLogs", nullptr, NapiTsnetClearLogs, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"tsnetUpdateInterfaces", nullptr, NapiTsnetUpdateInterfaces, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"tsnetNotifyNetworkChange", nullptr, NapiTsnetNotifyNetworkChange, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"tsnetNotifyNetworkChangeEx", nullptr, NapiTsnetNotifyNetworkChangeEx, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"tsnetSetP2pMode", nullptr, NapiTsnetSetP2pMode, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"tsnetSetForeground", nullptr, NapiTsnetSetForeground, nullptr, nullptr, nullptr, napi_default, nullptr},
    };
    napi_define_properties(env, exports, sizeof(desc) / sizeof(desc[0]), desc);
    return exports;
}
EXTERN_C_END

}  // namespace

static napi_module tsnetNapiModule = {
    1,
    0,
    nullptr,
    Init,
    "tsnetnapi",
    nullptr,
    {0},
};

extern "C" __attribute__((constructor)) void RegisterTsnetNapiModule(void) {
    napi_module_register(&tsnetNapiModule);
}
