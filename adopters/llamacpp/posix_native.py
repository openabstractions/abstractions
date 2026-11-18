"""Run the pinned llama.cpp and sd.cpp CMake recipes on their native hosts."""

import json
import os
from pathlib import Path
import platform
import re
import shlex
import subprocess
import sys as _sys
from pathlib import Path as _Path
_sys.path.insert(0, str(_Path(__file__).resolve().parents[2] / 'scripts'))
from path_names import path_name_at_or_within, path_name_key, path_name_within, same_path_name  # noqa: E402


class Refused(ValueError):
    """The selected native build inputs do not satisfy the recipe."""


HOSTS = {"linux-x64": ("Linux", {"x86_64", "amd64"}), "macos-arm64": ("Darwin", {"arm64"})}


def add_build_arguments(parser):
    parser.add_argument("--work", required=True, type=Path)
    parser.add_argument("--platform", default="windows-x64", choices=("windows-x64", *HOSTS))
    parser.add_argument("--cmake", required=True, type=Path)
    parser.add_argument("--vcvars", type=Path, help="vcvars64.bat for Windows")
    parser.add_argument("--vulkan-sdk", type=Path, help="Vulkan SDK; use its x86_64 directory on Linux")
    parser.add_argument("--cc", type=Path, help="absolute C compiler path on Linux or macOS")
    parser.add_argument("--cxx", type=Path, help="absolute C++ compiler path on Linux or macOS")
    parser.add_argument("--ninja", type=Path, help="absolute Ninja path on Linux or macOS")
    parser.add_argument("--make", type=Path, help="absolute make path, in place of --ninja, for a baseline host without Ninja")
    parser.add_argument("--macos-sdk", type=Path, help="absolute macOS SDK path")
    parser.add_argument("--macos-minimum", help="deployment target declared by the macOS package")


def windows_tool_arguments(parser, args):
    if args.vcvars is None or args.vulkan_sdk is None:
        parser.error("Windows builds require --vcvars and --vulkan-sdk")
    if any(value is not None for value in (args.cc, args.cxx, args.ninja, args.macos_sdk, args.macos_minimum)):
        parser.error("POSIX tool arguments require --platform linux-x64 or macos-arm64")
    return args.vcvars, args.cmake, args.vulkan_sdk


def require_file(path, purpose):
    if path is None or not path.is_absolute() or not path.is_file():
        raise Refused(purpose + " must name an existing file by absolute path")


def linux_arguments(args, sdk_version, environment):
    if args.macos_sdk is not None or args.macos_minimum is not None:
        raise Refused("macOS SDK arguments require --platform macos-arm64")
    sdk = args.vulkan_sdk
    if sdk is None or not sdk.is_absolute() or sdk.name != "x86_64" or sdk.parent.name != sdk_version:
        raise Refused("--vulkan-sdk must name the Linux SDK's %s/x86_64 directory" % sdk_version)
    loader_dirs = (sdk / "lib", sdk / "lib" / "VulkanLoader" / "lib")
    loader = next((directory / "libvulkan.so" for directory in loader_dirs
                   if (directory / "libvulkan.so").is_file()), None)
    glslc = sdk / "bin" / "glslc"
    spirv_headers = sdk / "share" / "cmake" / "SPIRV-Headers"
    for path, purpose in ((loader, "SDK Vulkan loader"), (glslc, "SDK glslc"),
                          (sdk / "include" / "vulkan" / "vulkan.h", "SDK Vulkan headers"),
                          (spirv_headers / "SPIRV-HeadersConfig.cmake", "SDK SPIRV-Headers config")):
        require_file(path, purpose)
        if not path_name_at_or_within(path.resolve(), sdk.resolve()):
            raise Refused(purpose + " resolves outside the selected SDK")
    environment["VULKAN_SDK"] = str(sdk)
    environment["LD_LIBRARY_PATH"] = os.pathsep.join(dict.fromkeys(map(str, (loader.parent, sdk / "lib"))))
    return ["-DGGML_VULKAN=ON", "-DGGML_METAL=OFF", "-DCMAKE_SKIP_RPATH=ON",
            "-DGGML_SSE42=OFF", "-DGGML_AVX=OFF", "-DGGML_AVX2=OFF", "-DGGML_BMI2=OFF",
            "-DGGML_FMA=OFF", "-DGGML_F16C=OFF",
            "-DVulkan_INCLUDE_DIR=" + str(sdk / "include"), "-DVulkan_LIBRARY=" + str(loader),
            "-DVulkan_GLSLC_EXECUTABLE=" + str(glslc), "-DSPIRV-Headers_DIR=" + str(spirv_headers)]


def linux_cpu_arguments(args):
    """The Linux x64 server on ggml's CPU backend alone: no GPU SDK, and the
    same x86-64 baseline instruction set as the Vulkan recipe."""
    if args.vulkan_sdk is not None or args.macos_sdk is not None or args.macos_minimum is not None:
        raise Refused("the Linux CPU build takes no SDK")
    return ["-DGGML_VULKAN=OFF", "-DGGML_METAL=OFF", "-DCMAKE_SKIP_RPATH=ON",
            "-DGGML_SSE42=OFF", "-DGGML_AVX=OFF", "-DGGML_AVX2=OFF", "-DGGML_BMI2=OFF",
            "-DGGML_FMA=OFF", "-DGGML_F16C=OFF"]


def macos_arguments(args):
    if args.vulkan_sdk is not None:
        raise Refused("--vulkan-sdk is for the Vulkan builds")
    sdk = args.macos_sdk
    if sdk is None or not sdk.is_absolute() or sdk.suffix != ".sdk" or not sdk.is_dir():
        raise Refused("--macos-sdk must name a macOS SDK directory by absolute path")
    if not re.fullmatch(r"\d+(?:\.\d+){1,2}", args.macos_minimum or ""):
        raise Refused("--macos-minimum must be the package's deployment target")
    return ["-DGGML_VULKAN=OFF", "-DGGML_METAL=ON", "-DGGML_METAL_EMBED_LIBRARY=ON",
            "-DCMAKE_OSX_ARCHITECTURES=arm64", "-DCMAKE_OSX_SYSROOT=" + str(sdk),
            "-DCMAKE_OSX_DEPLOYMENT_TARGET=" + args.macos_minimum]


def verify_oa_headers(work, checkout, inputs):
    """Admit exactly the current checkout's declared headers in the staged include tree."""
    include = work / "oa-include"
    if include.is_symlink() or not include.is_dir():
        raise Refused("materialize the OA headers before building")
    expected = {entry["dest"]: entry["source"] for entry in inputs}
    found = set()
    for path in include.rglob("*"):
        name = path.relative_to(work).as_posix()
        if path.is_symlink():
            raise Refused("a staged OA include entry is a link: " + name)
        if path.is_dir():
            continue
        if not path.is_file() or name not in expected:
            raise Refused("an unexpected entry is present in the OA include tree: " + name)
        found.add(name)
        if path.read_bytes() != (checkout / expected[name]).read_bytes():
            raise Refused("the staged OA header differs from the build checkout: " + name)
    if found != expected.keys():
        raise Refused("a declared OA header is missing from the include tree")


def build(args, pin, cmake_flags, target, *, checkout, verify_source):
    system, machines = HOSTS[args.platform]
    if platform.system() != system or platform.machine().lower() not in machines:
        raise Refused("the build must run natively on " + args.platform)
    if args.vcvars is not None:
        raise Refused("--vcvars is for the Windows build")
    make = getattr(args, "make", None)
    if (args.ninja is None) == (make is None):
        raise Refused("name exactly one of --ninja and --make")
    tool, generator = (args.ninja, "Ninja") if make is None else (make, "Unix Makefiles")
    for path, name in ((args.cmake, "--cmake"), (args.cc, "--cc"), (args.cxx, "--cxx"), (tool, "--ninja or --make")):
        require_file(path, name)

    work = args.work.resolve()
    source, build_dir = work / "src", work / "build"
    try:
        receipt = json.loads((work / "materialize-receipt.json").read_text(encoding="utf-8"))
    except (OSError, ValueError) as error:
        raise Refused("materialize the pinned sources into --work before building") from error
    expected = dict(schema=1, phase="materialize", commit=pin["upstream"]["commit"],
                    tree=pin["upstream"]["tree"], patch=pin["oa_delta"])
    if (source.is_symlink() or not (source / "CMakeLists.txt").is_file() or not isinstance(receipt, dict)
            or any(receipt.get(key) != value for key, value in expected.items())):
        raise Refused("the materialized source receipt differs from this recipe")
    if os.path.lexists(build_dir):
        raise Refused("a native build requires a fresh build directory")

    environment = {k: v for k, v in os.environ.items() if not k.startswith("CMAKE_") and k not in (
        "ASMFLAGS", "CFLAGS", "CXXFLAGS", "CPPFLAGS", "LDFLAGS", "LD_PRELOAD", "LD_LIBRARY_PATH", "SDKROOT",
        "MACOSX_DEPLOYMENT_TARGET", "VULKAN_SDK")}
    # ggml's Vulkan ExternalProject configures a separate native shader generator.
    environment.update(CC=str(args.cc), CXX=str(args.cxx), ASM=str(args.cc))
    environment["PATH"] = os.pathsep.join(filter(None, (str(tool.parent), environment.get("PATH"))))
    flags = ["-DBUILD_SHARED_LIBS=OFF", "-DGGML_BACKEND_DL=OFF", "-DGGML_NATIVE=OFF", "-DGGML_OPENMP=OFF",
             "-DGGML_CCACHE=OFF", "-DFETCHCONTENT_FULLY_DISCONNECTED=ON"]
    # __FILE__ in asserts and logs would carry the build host's work path,
    # and with it the builder's account name, into the shipped executable.
    # Ninja and make run each compile through the shell, hence the quoting.
    prefix_map = shlex.quote("-ffile-prefix-map=%s=." % work)
    flags += ["-DCMAKE_C_FLAGS=" + prefix_map, "-DCMAKE_CXX_FLAGS=" + prefix_map]
    if system == "Linux" and getattr(args, "backend", "vulkan") == "cpu":
        flags += linux_cpu_arguments(args)
    elif system == "Linux":
        flags += linux_arguments(args, pin["build"]["vulkan_sdk"], environment)
    else:
        flags += macos_arguments(args)
    command = [str(args.cmake), "-S", str(source), "-B", str(build_dir), "-G", generator,
               "-DCMAKE_BUILD_TYPE=Release", "-DCMAKE_MAKE_PROGRAM=" + str(tool),
               "-DCMAKE_C_COMPILER=" + str(args.cc), "-DCMAKE_CXX_COMPILER=" + str(args.cxx)]
    verify_source(source, pin, receipt)
    verify_oa_headers(work, checkout, pin["oa_inputs"])
    subprocess.run(command + flags + cmake_flags, cwd=work, env=environment, check=True)
    subprocess.run([str(args.cmake), "--build", str(build_dir), "--parallel", str(os.cpu_count() or 1), "--target", target],
                   cwd=work, env=environment, check=True)
    output = build_dir / "bin" / target
    if not output.is_file() or output.is_symlink():
        raise Refused("CMake did not produce the native " + target + " executable")
    with output.open("rb") as stream:
        header = stream.read(32)
    if system == "Linux":
        native = (header[:6] == b"\x7fELF\x02\x01" and header[16:18] in (b"\x02\x00", b"\x03\x00")
                  and header[18:20] == b"\x3e\x00")
    else:
        native = (header[:8] == b"\xcf\xfa\xed\xfe\x0c\x00\x00\x01" and header[12:16] == b"\x02\x00\x00\x00")
    if not native:
        raise Refused("the output executable architecture differs from " + args.platform)
