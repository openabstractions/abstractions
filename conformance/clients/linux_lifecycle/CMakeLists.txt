cmake_minimum_required(VERSION 3.16)
project(linux_lifecycle_consumer LANGUAGES CXX)
find_package(abstraction_facade CONFIG REQUIRED)
find_package(abstraction_download_request CONFIG REQUIRED)
# The application links the generated facade client (its job resolvers), IPC
# and request vocabulary, and no provider.
if(TARGET abstraction::job OR TARGET abstraction::download OR TARGET abstraction::download_runner)
    message(FATAL_ERROR "lifecycle consumer pulled a provider")
endif()
add_executable(lifecycle_consumer client.cpp)
target_compile_features(lifecycle_consumer PRIVATE cxx_std_17)
target_link_libraries(lifecycle_consumer PRIVATE abstraction::facade_client abstraction::download_request)
