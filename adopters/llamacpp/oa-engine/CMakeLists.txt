# llama-oa-engine: OA's llama.cpp engine program (adopters/llamacpp/README.md,
# "The OA IPC engine"). This project wraps the materialized, patched llama.cpp
# tree unchanged: it adds that tree as a subdirectory with its common library
# on and its tools off, and builds one more program against llama and
# llama-common. build_native.py configures it with LLAMA_SOURCE, the patched
# tree, and OA_ENGINE_INCLUDE, the staged OA IPC and inference headers.
cmake_minimum_required(VERSION 3.21)
project(llama_oa_engine C CXX)

set(LLAMA_SOURCE "" CACHE PATH "the materialized, patched llama.cpp source tree")
set(OA_ENGINE_INCLUDE "" CACHE PATH "the staged OA IPC and inference headers")
if (NOT EXISTS "${LLAMA_SOURCE}/CMakeLists.txt")
    message(FATAL_ERROR "LLAMA_SOURCE must name the materialized llama.cpp tree")
endif()
if (NOT EXISTS "${OA_ENGINE_INCLUDE}/abstraction/ipc/receiver.hpp")
    message(FATAL_ERROR "OA_ENGINE_INCLUDE must name the staged OA headers")
endif()

set(CMAKE_RUNTIME_OUTPUT_DIRECTORY ${CMAKE_BINARY_DIR}/bin)
set(CMAKE_LIBRARY_OUTPUT_DIRECTORY ${CMAKE_BINARY_DIR}/bin)

set(LLAMA_BUILD_COMMON   ON  CACHE BOOL "" FORCE)
set(LLAMA_BUILD_TOOLS    OFF CACHE BOOL "" FORCE)
set(LLAMA_BUILD_SERVER   OFF CACHE BOOL "" FORCE)
set(LLAMA_BUILD_APP      OFF CACHE BOOL "" FORCE)
set(LLAMA_BUILD_TESTS    OFF CACHE BOOL "" FORCE)
set(LLAMA_BUILD_EXAMPLES OFF CACHE BOOL "" FORCE)
# A short binary folder, and the Vulkan shader generator's external project
# placed at the top of the build, keep its nested try-compile paths under
# Windows' 260-character limit.
include(ExternalProject)
set_property(DIRECTORY PROPERTY EP_BASE "${CMAKE_BINARY_DIR}/ep")
add_subdirectory("${LLAMA_SOURCE}" l)

add_executable(llama-oa-engine engine.cpp)
target_include_directories(llama-oa-engine PRIVATE "${OA_ENGINE_INCLUDE}")
target_link_libraries(llama-oa-engine PRIVATE llama-common llama)
target_compile_features(llama-oa-engine PRIVATE cxx_std_17)
if (WIN32)
    target_compile_definitions(llama-oa-engine PRIVATE NOMINMAX WIN32_LEAN_AND_MEAN)
    target_link_libraries(llama-oa-engine PRIVATE ws2_32)
endif()

# llama-chat-engine: the same model code on chat-engine@1, through OA's
# engine SDK headers staged with the others.
add_executable(llama-chat-engine chat_engine.cpp)
target_include_directories(llama-chat-engine PRIVATE "${OA_ENGINE_INCLUDE}")
target_link_libraries(llama-chat-engine PRIVATE llama-common llama)
target_compile_features(llama-chat-engine PRIVATE cxx_std_17)
if (WIN32)
    target_compile_definitions(llama-chat-engine PRIVATE NOMINMAX WIN32_LEAN_AND_MEAN)
endif()

# The prompt check build_native.py runs after every engine build.
add_executable(llama-oa-engine-prompt-check prompt_check.cpp)
target_link_libraries(llama-oa-engine-prompt-check PRIVATE llama-common llama)
target_compile_features(llama-oa-engine-prompt-check PRIVATE cxx_std_17)
