cmake_minimum_required(VERSION 3.16)
project(native_timed_call_probe LANGUAGES C CXX)
find_package(abstraction_ipc CONFIG REQUIRED PATHS ${CMAKE_PREFIX_PATH} NO_DEFAULT_PATH)
add_executable(native_timed_call_probe main.c)
target_link_libraries(native_timed_call_probe PRIVATE abstraction::ipc)
set_target_properties(native_timed_call_probe PROPERTIES LINKER_LANGUAGE CXX)
get_target_property(ipc_linkage abstraction::ipc TYPE)
if(WIN32 AND ipc_linkage STREQUAL "SHARED_LIBRARY")
    add_custom_command(TARGET native_timed_call_probe POST_BUILD
        COMMAND ${CMAKE_COMMAND} -E copy_if_different
            $<TARGET_FILE:abstraction::ipc> $<TARGET_FILE_DIR:native_timed_call_probe>
        VERBATIM)
endif()
