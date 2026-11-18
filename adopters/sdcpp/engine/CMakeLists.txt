# sd-oa-engine: OA's stable-diffusion.cpp engine program (adopters/sdcpp/README.md,
# "The OA IPC engine"). This project wraps the materialized, patched
# stable-diffusion.cpp tree unchanged: it adds that tree as a subdirectory with
# its examples on, so sd-server is built as before, and builds one more program
# against the stable-diffusion library and the examples' media encoders.
# build_native.py configures it with SD_SOURCE, the patched tree, and
# SD_OA_INCLUDE, the staged OA IPC, inference and storage headers. The C
# headers a model loan is read with (the generated lending code and the handle
# primitives, oa_model_bytes.h) sit beside them in oa-c and compile only in
# loan.c, apart from the C++ headers of the same names.
cmake_minimum_required(VERSION 3.21)
project(sd_oa_engine C CXX)

set(SD_SOURCE "" CACHE PATH "the materialized, patched stable-diffusion.cpp source tree")
set(SD_OA_INCLUDE "" CACHE PATH "the staged OA headers")
if (NOT EXISTS "${SD_SOURCE}/CMakeLists.txt")
    message(FATAL_ERROR "SD_SOURCE must name the materialized stable-diffusion.cpp tree")
endif()
if (NOT EXISTS "${SD_OA_INCLUDE}/abstraction/inference/api/rec.h")
    message(FATAL_ERROR "SD_OA_INCLUDE must name the staged OA headers")
endif()

set(CMAKE_RUNTIME_OUTPUT_DIRECTORY ${CMAKE_BINARY_DIR}/bin)
set(CMAKE_LIBRARY_OUTPUT_DIRECTORY ${CMAKE_BINARY_DIR}/bin)

set(SD_BUILD_EXAMPLES ON CACHE BOOL "" FORCE)
add_subdirectory("${SD_SOURCE}" stable-diffusion.cpp)

set(SD_COMMON "${SD_SOURCE}/examples/common")
add_executable(sd-oa-engine
    engine.cpp
    "${SD_COMMON}/media_io.cpp"
    "${SD_COMMON}/log.cpp")
target_include_directories(sd-oa-engine PRIVATE "${SD_OA_INCLUDE}" "${SD_COMMON}")
get_filename_component(SD_OA_C "${SD_OA_INCLUDE}/../oa-c" ABSOLUTE)
add_library(sd-oa-loan STATIC loan.c)
target_include_directories(sd-oa-loan PRIVATE "${SD_OA_C}")
target_link_libraries(sd-oa-engine PRIVATE sd-oa-loan stable-diffusion ${CMAKE_THREAD_LIBS_INIT})
target_compile_features(sd-oa-engine PRIVATE cxx_std_17)
if (WIN32)
    target_compile_definitions(sd-oa-engine PRIVATE NOMINMAX WIN32_LEAN_AND_MEAN)
    target_link_libraries(sd-oa-engine PRIVATE ws2_32)
endif()
