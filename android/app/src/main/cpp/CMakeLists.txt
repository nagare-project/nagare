cmake_minimum_required(VERSION 3.22.1)

project("nagarejni" LANGUAGES C)

add_library(
    nagarejni
    SHARED
    nagare_jni.c
)

set_target_properties(
    nagarejni
    PROPERTIES
    C_STANDARD 11
    C_STANDARD_REQUIRED ON
)

find_library(log-lib log)

target_link_libraries(
    nagarejni
    PRIVATE
    ${log-lib}
    dl
)
