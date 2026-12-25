# Workarounds & Compatibility Patches

This document tracks workarounds currently applied in `musescore-fast-build` to address bugs or limitations in external toolchains, GitHub-hosted runners, or upstream build scripts. Each entry notes why it exists and when it can safely be removed.

## 1. `lld-link.exe` Windows SxS manifest corruption (`ms_asmv1:level`)

- **Where**:
  - `scripts/upstream_cmake_configure.py` (`rewrite_cmake_args`, `cmd_fix_manifests`, `validate_embedded_manifest_bytes`)
  - `.github/workflows/build.yml` (`Configure and build with FASTBuild`)
- **What**:
  - Appends `/MANIFESTUAC:NO` to `CMAKE_EXE_LINKER_FLAGS` when `lld-link.exe` is used.
  - Re-embeds `MuseScore4.manifest` into `MuseScore4.exe` (`RT_MANIFEST #1`) right after linking via Windows SDK `mt.exe`, then extracts and validates `RT_MANIFEST #1` to guarantee no `ms_asmv1:` prefix and an unprefixed `level=` attribute on `requestedExecutionLevel`.
- **Why**:
  - LLVM `< 21.1.5` (`lld-link.exe` preinstalled on `windows-2025` runners) synthesizes an internal `trustInfo` block in the `urn:schemas-microsoft-com:asm.v1` namespace and merges it with MuseScore's `app_win.manifest.in` (`urn:schemas-microsoft-com:asm.v3`), producing `<ms_asmv1:requestedExecutionLevel ms_asmv1:level="asInvoker" .../>`. Windows Side-by-Side rejects prefixed `level` attributes at launch (`ERROR_SXS_CANT_GEN_ACTCTX`).
  - Upstream references: `llvm/llvm-project#120394`, `cmake/cmake#27064`.
- **When removable**:
  - Once GitHub's Windows runner images ship LLVM `>= 21.1.5`, `/MANIFESTUAC:NO` and the `mt.exe` re-embed step are no longer strictly required (keeping the post-link manifest validation check remains useful as a zero-cost safeguard).

## 2. Dynamic MSVC `.ExtraFiles` discovery for FASTBuild distributed workers

- **Where**:
  - `scripts/resolve_msvc_extra_files.py`
  - `cmd/fbuild-unity-order/main.go`
- **What**:
  - Resolves MSVC compiler runtime DLL dependencies (`c1xx.dll`, etc.) via `dumpbin /dependents` and injects them into `Compiler_C` / `Compiler_CXX` `.ExtraFiles` in `fbuild.bff`.
- **Why**:
  - CMake's FASTBuild generator does not enumerate all transitive DLLs required by newer Visual Studio toolsets (e.g., VS 18 / 2022+) when distributing `cl.exe` to remote `FBuildWorker` nodes.
- **When removable**:
  - When CMake's FASTBuild generator automatically collects complete compiler `.ExtraFiles` for current Visual Studio toolsets.

## 3. CMake FASTBuild generator & MSVC LightCache adjustments

- **Where**:
  - `cmd/fbuild-unity-order/main.go`
  - `scripts/upstream_cmake_configure.py` (`CMAKE_UNITY_BUILD=OFF`, `CMAKE_FASTBUILD_USE_LIGHTCACHE=OFF`, `CMAKE_FASTBUILD_DISABLE_OUTPUT_PRECHECK_EXEC=ON`)
- **What**:
  - Materializes `Unity()` files in CMake's `target_sources` order, rewrites `ObjectList`-owned `.obj` references inside `Exec()` / `Alias()`, forces `CMAKE_UNITY_BUILD=OFF` (so per-target `UNITY_BUILD` works without dragging third-party targets into unity builds), disables FASTBuild LightCache (`OFF`), and disables Exec output prechecks.
- **Why**:
  - Works around CMake 4.x FASTBuild generator edge cases on MuseScore's large CMake graph and avoids LightCache cache-miss regressions / slowdowns under MSVC.
- **When removable**:
  - When CMake's FASTBuild generator and FASTBuild MSVC LightCache handle MuseScore's build graph natively without regressions.

## 4. Isolating volatile-macro source files from Unity TUs

- **Where**:
  - `cmd/fbuild-unity-order/main.go` (`volatileMacroRe`)
- **What**:
  - Excludes `.cpp` files referencing `__DATE__`, `__TIME__`, `MUSE_APP_BUILD_NUMBER`, or `CMAKE_BUILD_NUMBER` from Unity files so they compile standalone.
- **Why**:
  - Prevents per-run build-number changes from invalidating neighboring unrelated `.cpp` files in the same Unity translation unit.
- **When removable**:
  - If upstream MuseScore marks those files with `SKIP_UNITY_BUILD_INCLUSION` in `CMakeLists.txt`.

## 5. Deterministic Qt `rcc` timestamps (`SOURCE_DATE_EPOCH`)

- **Where**:
  - `.github/workflows/build.yml` (`env.SOURCE_DATE_EPOCH: "1700000000"`)
- **What**:
  - Fixes `SOURCE_DATE_EPOCH` globally for the workflow.
- **Why**:
  - Qt's `rcc` embeds file mtimes into generated `qrc_*.cpp` files unless `SOURCE_DATE_EPOCH` is set, causing unnecessary FASTBuild cache misses on fresh checkouts/tarball extractions.
- **When removable**:
  - If upstream sets `SOURCE_DATE_EPOCH` or passes deterministic flags to `rcc` by default.

## 6. Upstream `install-qt-action` pinning & `build.bat` quote normalization

- **Where**:
  - `.github/workflows/build.yml` (`aqtsource` / `py7zrversion` on `jurplel/install-qt-action@v4`)
  - `scripts/upstream_cmake_configure.py` (`_normalize_define_arg`)
- **What**:
  - Pins `aqtsource` and `py7zrversion` to git URLs matching upstream `build_windows.yml` (`aqtinstall#1000`).
  - Strips literal outer `"` characters from `-DKEY="VAL"` arguments produced by `cmd.exe` `SET VAR="ON"` lines in upstream `buildscripts/ci/windows/build.bat` before passing them to Python `subprocess.run`.
- **When removable**:
  - `aqtsource`/`py7zrversion` can be removed once upstream `build_windows.yml` drops them; `_normalize_define_arg` is harmless to keep permanently.
