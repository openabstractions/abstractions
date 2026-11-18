cmake_minimum_required(VERSION 3.16)
project(short_call_consumer LANGUAGES CXX)
# The generated inference records, client and short calls, the storage short
# calls they include, and the asks client and short calls, from the sibling
# sources; the transport is the shared abstraction_ipc library they bring.
set(FLAT "${CMAKE_CURRENT_SOURCE_DIR}/../../../openabstractions-flat")
add_subdirectory("${FLAT}/abstraction-inference/cpp" inference-build)
add_subdirectory("${FLAT}/abstraction-storage/cpp" storage-build)
add_subdirectory("${FLAT}/abstraction-asks/cpp" asks-build)
add_executable(short_call_consumer consumer.cpp)
target_compile_features(short_call_consumer PRIVATE cxx_std_17)
target_link_libraries(short_call_consumer PRIVATE abstraction::inference_api abstraction::storage_client abstraction::asks_client)
