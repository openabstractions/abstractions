cmake_minimum_required(VERSION 3.16)
project(logging_adoption_cpp LANGUAGES CXX)
find_package(abstraction_facade CONFIG REQUIRED)
add_executable(logging_adoption_cpp main.cpp)
target_link_libraries(logging_adoption_cpp PRIVATE abstraction::facade_client)
# The package is C++17. C++23 gives the crash hook std::stacktrace; a C++17
# build reports an empty stack.
target_compile_features(logging_adoption_cpp PRIVATE cxx_std_23)
if(MSVC)
    # Symbols let std::stacktrace name force_crash in a Release build.
    target_compile_options(logging_adoption_cpp PRIVATE /Zi /utf-8)
    target_link_options(logging_adoption_cpp PRIVATE /DEBUG /OPT:REF /OPT:ICF)
endif()
