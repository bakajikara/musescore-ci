# musescore-fast-build

Windows x64 Portable (`devel`) build workflow for MuseScore, separated from the fork repository so `main` and PR branches stay untouched.

## What it does differently from upstream `build_windows.yml`

- **Direct Qt caching**: Caches the extracted Qt directory directly via `actions/cache` and only runs `install-qt-action` on a cache miss, avoiding per-run `pip` wheel builds.
- **Unified `meta` cache (`qmlcachegen`, `cmake_autogen`, `lrelease`, CMake skeleton, `vcvars`, prebuilt tools)**:
  - [`scripts/cmake_skeleton_cache.py`](scripts/cmake_skeleton_cache.py): Caches the clean pre-build `build.release/` CMake configure skeleton (`skeleton.tar`, speculatively extracted in parallel with source tarball downloads), PortableApps `build.install/App/AppInfo/appinfo.ini` (with per-run `BUILD_NUMBER` and `MUSESCORE_REVISION` patching), `msvc-extra-files.txt`, `vcvars64.bat` environment diff (`vcvars-env.bat`), and compiled Qt translation `.qm` files (`lrelease` cache), keyed by a deterministic hash of all `CMakeLists.txt`/`*.cmake`/`*.in`/`*.qrc` files, upstream `buildscripts/ci/windows/build.bat` & `setup.bat` & `ninja_build.sh`, source file paths, and toolchain versions.
  - [`scripts/upstream_cmake_configure.py`](scripts/upstream_cmake_configure.py): On a CMake skeleton miss, executes upstream `buildscripts/ci/windows/build.bat --portable ON` under a `BASH_ENV` shim that rewrites `-GNinja` to `-G FASTBuild` and appends FASTBuild/`lld-link` overrides, automatically inheriting new upstream CMake flags without manual workflow edits.
  - [`scripts/upstream_setup.py`](scripts/upstream_setup.py): Extracts the PortableApps.com Launcher URL from upstream `buildscripts/ci/windows/setup.bat` and runs a filtered copy of `setup.bat --portable ON` (skipping only cached/unused PortableApps archive downloads) so new upstream tools or SDKs added to `setup.bat` are installed automatically; `prepare` also warns if upstream `build_windows.yml` introduces unhandled `uses:` actions or `choco install` packages.
  - [`cmd/qmlcachegen-cache`](cmd/qmlcachegen-cache/main.go): Wraps `Qt/.../bin/qmlcachegen.exe` in place and caches generated `.cpp` and `.aotstats` outputs keyed by binary hash, CLI flags, target `.qml`, `.qrc` resources, `qmldir` / `*.qmltypes`, and imported local module `.qml` files.
  - [`cmd/autogen-cache`](cmd/autogen-cache/main.go): Wraps `cmake -E cmake_autogen` Exec nodes (both direct and `.bat`) and caches Qt AUTOMOC/AUTOUIC outputs keyed by `AutogenInfo.json`, `moc`/`uic` hashes, source/header hashes, and exact `DEP_FILE` header verification.
  - Prebuilt Go helpers, FASTBuild, and PortableApps Launcher are cached inside the same unified `meta` cache so warm base-branch builds download only 3 caches total (`Qt`, `FASTBuild`, `meta`).
- **Parallel tarball source fetch**: Dynamically resolves all non-doc submodules from `.gitmodules`, downloads `MuseScore` and every submodule tarball concurrently (with stall timeouts and retries), and fetches this repository's helper scripts via a sub-second tarball instead of `actions/checkout` on worker/coordinator nodes.
- **Sharded K-Coordinator FASTBuild + `lld-link` over Tailscale**: Uses CMake's `FASTBuild` generator (`-G FASTBuild`) with `lld-link.exe` auto-detection, standard object caching, deterministic `rcc` timestamps (`SOURCE_DATE_EPOCH`), `-DCMAKE_FASTBUILD_DISABLE_OUTPUT_PRECHECK_EXEC=ON`, `-nolocalrace` scheduling, and symmetric `windows-2025` runners over Tailscale (default `20` nodes, `K=8` fastest VMs elected as sharded Coordinators + `12` shared work-stealing `FBuildWorker` nodes; automatically falls back to `1` node if Tailscale secrets are not configured).
  - [`scripts/elect_coordinator.py`](scripts/elect_coordinator.py): Runs a fast multi-threaded zlib CPU benchmark across runners over Tailscale TCP `31264`, uses fast-quorum election with parallel HTTP push + coordinator ack retry so the top `K` fast-arriving VMs become sharded Coordinators (rank 1 = Primary, ranks 2..K = Secondaries; late-arriving nodes automatically become Workers), clamps shard weights within ±15% of median, and configures shared work-stealing plus Secondary-to-Worker morphing once a Secondary completes its shard.
  - [`cmd/fbuild-unity-order`](cmd/fbuild-unity-order/main.go): Materializes `Unity()` files in CMake's `target_sources` order, isolates volatile-macro (`__DATE__`/`__TIME__`/`MUSE_APP_BUILD_NUMBER`) files out of Unity TUs so they do not poison neighboring cache hits, materializes cached `lrelease` `.qm` files directly in-process, rewrites `ObjectList`-owned `.obj` references in `Exec()` / `Alias()`, scopes MSVC `.ExtraFiles` to `Compiler_C` / `Compiler_CXX`, sets `.WorkerConnectionLimit = 32`, decouples compile-time/autogen `.PreBuildDependencies` from upstream static `Library` targets (`-decouple-compile-libs`), wraps `cmake_autogen` Execs with `autogen-cache`, partitions static libraries across `K` speed-weighted shards, and emits a minimal Phase 3 link-only BFF (`fbuild-link.bff`) that links `MuseScore4.exe` directly via `lld-link.exe` without re-evaluating Phase 1 `ExecAlways` nodes.
  - [`scripts/shard_sync.py`](scripts/shard_sync.py): Streams gzip-compressed `.lib` archives and cache deltas (FASTBuild, `qmlcachegen`, `autogen`) from Secondary Coordinators to Primary over Tailscale TCP `31264`.
  - [`scripts/resolve_msvc_extra_files.py`](scripts/resolve_msvc_extra_files.py): Resolves MSVC compiler DLL dependencies via `dumpbin /dependents` so remote workers run newer Visual Studio toolsets without hardcoded DLL lists.
  - [`cmd/fbuild-progress`](cmd/fbuild-progress/main.go): Streams `[done/total]` object and library progress counters while preserving `FBuild.exe`'s exit code.
- **Fast unpacked PortableApps upload**: Runs `PortableApps.comLauncherGenerator.exe` without `PortableApps.comInstaller.exe` (NSIS), then uploads `build.install` directly via `actions/upload-artifact` with `compression-level: 0`. Unzipping the downloaded archive gives a runnable `MuseScorePortable.exe` directly.
- **Base + branch-delta cache saving and cleanup**: Base branches (`main`, `4.7`) maintain bounded full FASTBuild caches (`512 MiB`), while feature branches overlay and save only non-base delta objects (`256 MiB` LRU cap) via [`scripts/fbuild_delta_cache.py`](scripts/fbuild_delta_cache.py). Unchanged runs skip saving entirely, and superseded generations are cleaned up automatically.

See [`docs/workarounds.md`](docs/workarounds.md) for external toolchain/upstream workarounds (such as the `lld-link` Windows SxS manifest fix and MSVC `.ExtraFiles` discovery) and their removal conditions.

## Usage

Run **Windows Portable Build** from the Actions tab (or with `gh`):

```bash
gh workflow run build.yml -f ref=my-branch
```

Inputs:
- `ref`: Branch, tag, or commit SHA to build (default: `main`).
- `repository`: Target `owner/repo` (default: `<owner>/MuseScore`).
- `nodes`: Total Windows runners (`20`, `16`, `12`, `10`, `8`, `6`, `4`, `2`, `1`; default: `20`). Falls back to `1` if Tailscale secrets are not set. Choosing values that sum to `20` (e.g., `10+10`, `12+8`, `16+4`) lets multiple builds run concurrently within GitHub Free's 20-runner limit.
- `coordinators`: Number of sharded FASTBuild coordinators `K` (`8`, `6`, `4`, `5`, `3`, `2`, `1`; default: `8`).
- `base_ref`: Fallback cache branch; auto-detected from Qt version when left empty (`6.10.*` -> `4.7`, otherwise `main`).
- `qt_version`: Optional Qt version override; normally read from the target commit's `.github/workflows/build_windows.yml`.
- `clean_cache`: Skip restoring FASTBuild and `meta` caches.
- `skip_fbuild_cache`: Skip restoring the FASTBuild C++ object cache only (keep `meta` cache including CMake skeleton, `qmlcachegen`, `autogen`, `lrelease`, and prebuilt tools).

## Optional distributed compilation (Tailscale)

To enable multi-node `FBuild.exe -dist` across GitHub-hosted Windows runners, add two Actions repository secrets from a Tailscale OAuth client (`Keys -> Auth Keys -> Write`, scoped to `tag:ci`):

- `TS_OAUTH_CLIENT_ID`
- `TS_OAUTH_SECRET`

In the tailnet ACL/grants, define `tag:ci` and allow TCP port `31264` from `tag:ci` to `tag:ci` (used for coordinator election, `FBuildWorker`, and Primary shard sync). Without these secrets, the workflow skips Tailscale and runs a single-node FASTBuild build.

## Scheduled warmup

Runs daily at 00:37 UTC (09:37 JST) against `musescore/MuseScore@main` with `nodes=20`, `coordinators=8` (or `1` when Tailscale secrets are not configured) and without uploading an artifact. If `main` has not moved since the latest warmup cache and that cache is less than 5 days old, the Windows build job is skipped.
