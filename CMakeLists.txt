cmake_minimum_required(VERSION 3.20)
project(wonemu VERSION 0.1.0 LANGUAGES C CXX)

set(CMAKE_CXX_STANDARD 20)
set(CMAKE_CXX_STANDARD_REQUIRED ON)
set(CMAKE_C_STANDARD 99)
set(CMAKE_C_STANDARD_REQUIRED ON)
set(CMAKE_POSITION_INDEPENDENT_CODE ON)

if(NOT CMAKE_BUILD_TYPE AND NOT CMAKE_CONFIGURATION_TYPES)
    set(CMAKE_BUILD_TYPE Release CACHE STRING "Build type" FORCE)
endif()

if(CMAKE_SOURCE_DIR STREQUAL CMAKE_CURRENT_SOURCE_DIR)
    set(WONEMU_IS_TOPLEVEL ON)
else()
    set(WONEMU_IS_TOPLEVEL OFF)
endif()

option(WONEMU_BUILD_SHARED "Build libwon shared library (for Python/C callers)" ON)
option(WONEMU_BUILD_CLI "Build standalone wonemu binary" ON)
option(WONEMU_BUILD_TESTS "Build wonemu tests" ${WONEMU_IS_TOPLEVEL})

find_package(Threads REQUIRED)
find_package(CURL REQUIRED)
find_package(SQLite3 REQUIRED)
if(TARGET SQLite3::SQLite3)
    set(WON_SQLITE_TARGET SQLite3::SQLite3)
else()
    set(WON_SQLITE_TARGET SQLite::SQLite3)
endif()

set(WON_CORE_SOURCES
    src/hash.cpp
    src/bignum.cpp
    src/blowfish.cpp
    src/won_crypto.cpp
    src/cd_key.cpp
    src/won_wire.cpp
    src/community_store.cpp
    src/won_accounts.cpp
    src/won_directory.cpp
    src/won_emulator.cpp
    src/won_auth.cpp
    src/won_client.cpp
    src/won_master.cpp
    src/won_json.cpp
    src/won_backends.cpp
    src/won_mesh.cpp
    src/won_traffic.cpp
    src/tribesnext.cpp
    src/mesh_auth.cpp
    src/tribesnext_native.cpp
    src/tribesnext_robot.cpp
    src/won_dbquery.cpp
    src/won_irc.cpp
    src/won_dbproxy.cpp
    src/won_c_api.cpp
)

add_library(won_objects OBJECT ${WON_CORE_SOURCES})
target_include_directories(won_objects
    PUBLIC ${CMAKE_CURRENT_SOURCE_DIR}/include
    PRIVATE ${CMAKE_CURRENT_SOURCE_DIR}/src
)
target_link_libraries(won_objects PUBLIC Threads::Threads CURL::libcurl ${WON_SQLITE_TARGET} ${WON_PLATFORM_LIBS})
if(MSVC)
    target_compile_options(won_objects PRIVATE /W3 /utf-8)
else()
    target_compile_options(won_objects PRIVATE -Wall -Wextra -Wno-unused-parameter -Wno-missing-field-initializers)
endif()
if(WIN32)
    target_compile_definitions(won_objects PUBLIC NOMINMAX WIN32_LEAN_AND_MEAN _WIN32_WINNT=0x0601)
    set(WON_PLATFORM_LIBS ws2_32 bcrypt advapi32)
endif()

add_library(won STATIC $<TARGET_OBJECTS:won_objects>)
target_include_directories(won PUBLIC ${CMAKE_CURRENT_SOURCE_DIR}/include)
if(WIN32)
    target_compile_definitions(won PUBLIC NOMINMAX WIN32_LEAN_AND_MEAN)
endif()
target_link_libraries(won PUBLIC Threads::Threads CURL::libcurl ${WON_SQLITE_TARGET} ${WON_PLATFORM_LIBS})

if(WONEMU_BUILD_SHARED)
    add_library(won_shared SHARED $<TARGET_OBJECTS:won_objects>)
    set_target_properties(won_shared PROPERTIES OUTPUT_NAME won)
    if(WIN32)
        set_target_properties(won_shared PROPERTIES WINDOWS_EXPORT_ALL_SYMBOLS ON ARCHIVE_OUTPUT_NAME won_import)
        target_compile_definitions(won_shared PUBLIC NOMINMAX WIN32_LEAN_AND_MEAN)
    endif()
    target_include_directories(won_shared PUBLIC ${CMAKE_CURRENT_SOURCE_DIR}/include)
    target_link_libraries(won_shared PUBLIC Threads::Threads CURL::libcurl ${WON_SQLITE_TARGET} ${WON_PLATFORM_LIBS})
endif()

if(WONEMU_BUILD_CLI)
    add_executable(wonemu src/wonemu_main.cpp)
    target_link_libraries(wonemu PRIVATE won)
    if(NOT MSVC)
        target_compile_options(wonemu PRIVATE -Wall -Wextra -Wno-unused-parameter)
    endif()
endif()

if(WONEMU_IS_TOPLEVEL AND WONEMU_BUILD_CLI)
    install(TARGETS wonemu RUNTIME DESTINATION bin)
endif()

if(WONEMU_BUILD_TESTS)
    include(CTest)

    function(won_add_test target test_name)
        add_executable(${target} ${ARGN})
        target_link_libraries(${target} PRIVATE won)
        if(MSVC)
            target_compile_options(${target} PRIVATE /UNDEBUG /W3 /utf-8)
        else()
            target_compile_options(${target} PRIVATE -UNDEBUG -Wall -Wextra -Wno-unused-parameter)
        endif()
        add_test(NAME ${test_name} COMMAND ${target})
    endfunction()

    if(WONEMU_BUILD_CLI AND UNIX)
        add_test(NAME wonemu_cli
                 COMMAND ${CMAKE_CURRENT_SOURCE_DIR}/tests/wonemu_cli_test.sh $<TARGET_FILE:wonemu>)
    endif()

    won_add_test(won_crypto_test won_crypto tests/won_crypto_test.cpp)
    target_include_directories(won_crypto_test PRIVATE tests)

    # These tests currently use POSIX temporary directories or shell helpers.
    if(UNIX)
        won_add_test(won_auth_test won_auth tests/won_auth_test.cpp)
        won_add_test(won_community_test won_community tests/won_community_test.cpp)
        won_add_test(won_services_test won_services tests/won_services_test.cpp)
        won_add_test(won_tribesnext_test won_tribesnext tests/won_tribesnext_test.cpp)
        target_include_directories(won_tribesnext_test PRIVATE tests)
    endif()

    won_add_test(won_backends_test won_backends tests/won_backends_test.cpp)
    target_include_directories(won_backends_test PRIVATE tests)

    won_add_test(won_dbquery_test won_dbquery tests/won_dbquery_test.cpp)
    target_compile_definitions(won_dbquery_test PRIVATE WON_TEST_DIR="${CMAKE_CURRENT_SOURCE_DIR}/tests")

    won_add_test(won_dbquery_tn_test won_dbquery_tn tests/won_dbquery_tn_test.cpp)
    target_compile_definitions(won_dbquery_tn_test PRIVATE WON_TEST_DIR="${CMAKE_CURRENT_SOURCE_DIR}/tests")

    if(UNIX)
        won_add_test(won_tribesnext_account_test won_tribesnext_account tests/won_tribesnext_account_test.cpp)
    endif()
    won_add_test(won_irc_relay_test won_irc_relay tests/won_irc_relay_test.cpp)
    won_add_test(won_native_auth_test won_native_auth tests/won_native_auth_test.cpp)

    won_add_test(won_robot_test won_robot tests/won_robot_test.cpp)
    target_compile_definitions(won_robot_test PRIVATE WON_TEST_DIR="${CMAKE_CURRENT_SOURCE_DIR}/tests")

    won_add_test(won_master_test won_master tests/won_master_test.cpp)
    if(UNIX)
        won_add_test(won_mesh_backend_test won_mesh_backend tests/won_mesh_backend_test.cpp)
        set_tests_properties(won_mesh_backend PROPERTIES SKIP_RETURN_CODE 77 TIMEOUT 100)
    endif()

    add_executable(won_interop_probe tests/won_interop_probe.cpp)
    target_link_libraries(won_interop_probe PRIVATE won)
    if(WONEMU_BUILD_CLI AND UNIX)
        add_test(NAME won_interop
                 COMMAND ${CMAKE_CURRENT_SOURCE_DIR}/tests/won_interop_test.sh
                         $<TARGET_FILE:won_interop_probe> $<TARGET_FILE:wonemu>)
    endif()

    if(WONEMU_BUILD_SHARED)
        add_executable(won_c_api_test tests/won_c_api_test.c)
        target_link_libraries(won_c_api_test PRIVATE won_shared)
        if(MSVC)
            target_compile_options(won_c_api_test PRIVATE /UNDEBUG /W3)
        else()
            target_compile_options(won_c_api_test PRIVATE -UNDEBUG -Wall -Wextra)
        endif()
        add_test(NAME won_c_api COMMAND won_c_api_test)

        find_package(Python3 COMPONENTS Interpreter)
        if(Python3_Interpreter_FOUND AND WONEMU_BUILD_CLI)
            add_test(NAME won_python_wrapper
                     COMMAND ${Python3_EXECUTABLE} -m unittest discover -s ${CMAKE_CURRENT_SOURCE_DIR}/tests -p "test_python_wrapper.py")
            set_tests_properties(won_python_wrapper PROPERTIES
                ENVIRONMENT "WONEMU_BUILD_DIR=${CMAKE_CURRENT_BINARY_DIR};WONEMU_LIB_PATH=$<TARGET_FILE:won_shared>;WONEMU_BIN=$<TARGET_FILE:wonemu>")
        endif()
    endif()
endif()
