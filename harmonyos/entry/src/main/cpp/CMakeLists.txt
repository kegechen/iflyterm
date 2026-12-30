cmake_minimum_required(VERSION 3.5.0)
project(tsnetnapi LANGUAGES CXX)

set(NATIVERENDER_ROOT_PATH ${CMAKE_CURRENT_SOURCE_DIR})
set(CMAKE_CXX_STANDARD 17)
set(CMAKE_CXX_STANDARD_REQUIRED ON)

# Prebuilt Go c-shared transport engine (built in CI before hvigorw assembleHap)
set(TSNETBRIDGE_SO "${CMAKE_CURRENT_SOURCE_DIR}/../../../libs/${OHOS_ARCH}/libtsnetbridge.so")
if(NOT EXISTS "${TSNETBRIDGE_SO}")
    message(FATAL_ERROR "Missing prebuilt Go library: ${TSNETBRIDGE_SO}. Run scripts/build-tsnetbridge-ohos.sh first.")
endif()

add_library(tsnetbridge SHARED IMPORTED)
set_target_properties(tsnetbridge PROPERTIES
    IMPORTED_LOCATION "${TSNETBRIDGE_SO}"
)

add_library(tsnetnapi SHARED napi_bridge.cpp)
set_target_properties(tsnetnapi PROPERTIES
    BUILD_WITH_INSTALL_RPATH ON
    INSTALL_RPATH "$ORIGIN"
)

target_link_libraries(tsnetnapi PRIVATE
    tsnetbridge
    libace_napi.z.so
)
