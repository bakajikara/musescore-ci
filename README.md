# musescore-fast-build

Windows x64 Portable (`devel`) build workflow for MuseScore, separated from the fork repository so `main` and PR branches stay untouched.

## What it does differently from upstream `build_windows.yml`

- **Direct Qt caching**: Caches the extracted Qt directory directly via `actions/cache` and only runs `install-qt-action` on a cache miss, avoiding per-run `pip` wheel builds.
- **`qmlcachegen` cache wrapper** ([`cmd/qmlcachegen-cache`](cmd/qmlcachegen-cache/main.go)): Wraps `Qt/.../bin/qmlcachegen.exe` in place and caches generated `.cpp` and `.aotstats` outputs keyed by binary hash, CLI flags, target `.qml`, `.qrc` resources, `qmldir` / `*.qmltypes`, and imported local module `.qml` files.
- **FASTBuild with caching, compile graph decoupling, and fastest-VM distributed compilation**: Uses CMake's `FASTBuild` generator (`-G FASTBuild`) with standard object caching, deterministic `rcc` timestamps (`SOURCE_DATE_EPOCH`), `-nolocalrace` scheduling, and symmetric `windows-2025` runners over Tailscale (default `20` nodes: fastest VM elected as Coordinator + 19 `FBuildWorker` runners; automatically falls back to `1` node if Tailscale secrets are not configured).
  - [`scripts/elect_coordinator.py`](scripts/elect_coordinator.py): Runs a 2-second multi-core AST/zlib benchmark across all symmetric runners over Tailscale TCP `31264` and elects the single fastest Azure VM as Coordinator (avoiding 2x-4x slower/throttled VM slots) before handing TCP `31264` over to `FBuildWorker.exe`.
  - [`cmd/fbuild-unity-order`](cmd/fbuild-unity-order/main.go): Materializes `Unity()` files in CMake's `target_sources` order, rewrites `ObjectList`-owned `.obj` references in `Exec()` / `Alias()` for Qt big resources, scopes MSVC `.ExtraFiles` to `Compiler_C` / `Compiler_CXX`, sets `.WorkerConnectionLimit = 32` for >16-node clusters, and decouples compile-time/autogen `.PreBuildDependencies` from upstream static `Library` targets (`-decouple-compile-libs`) while keeping linker dependencies intact.
  - [`scripts/resolve_msvc_extra_files.py`](scripts/resolve_msvc_extra_files.py): Resolves MSVC compiler DLL dependencies via `dumpbin /dependents` so remote workers run newer Visual Studio toolsets without hardcoded DLL lists.
  - [`cmd/fbuild-progress`](cmd/fbuild-progress/main.go): Streams `[done/total]` object and library progress counters while preserving `FBuild.exe`'s exit code.
- **Unpacked PortableApps upload**: Runs `PortableApps.comLauncherGenerator.exe` without `PortableApps.comInstaller.exe` (NSIS), then uploads `build.install` directly via `actions/upload-artifact`. Unzipping the downloaded archive gives a runnable `MuseScorePortable.exe` directly.
- **Branch-scoped cache saving and cleanup**: Saves bounded FASTBuild (`512 MiB`) and `qmlcachegen` (`256 MiB`) caches with fallback to `main` (or `4.7` for Qt 6.10 branches), and deletes superseded generations automatically.

## Usage

Run **Windows Portable Build** from the Actions tab (or with `gh`):

```bash
gh workflow run build.yml -f ref=my-branch
```

Inputs:
- `ref`: Branch, tag, or commit SHA to build (default: `main`).
- `repository`: Target `owner/repo` (default: `<owner>/MuseScore`).
- `nodes`: Total Windows runners (`20`, `16`, `12`, `10`, `8`, `6`, `4`, `2`, `1`; default: `20`). Falls back to `1` if Tailscale secrets are not set. Choosing values that sum to `20` (e.g., `10+10`, `12+8`, `16+4`) lets multiple builds run concurrently within GitHub Free's 20-runner limit.
- `base_ref`: Fallback cache branch; auto-detected from Qt version when left empty (`6.10.*` -> `4.7`, otherwise `main`).
- `qt_version`: Optional Qt version override; normally read from the target commit's `.github/workflows/build_windows.yml`.
- `clean_cache`: Skip restoring FASTBuild and `qmlcachegen` caches.

## Optional distributed compilation (Tailscale)

To enable multi-node `FBuild.exe -dist` across GitHub-hosted Windows runners, add two Actions repository secrets from a Tailscale OAuth client (`Keys -> Auth Keys -> Write`, scoped to `tag:ci`):

- `TS_OAUTH_CLIENT_ID`
- `TS_OAUTH_SECRET`

In the tailnet ACL/grants, define `tag:ci` and allow TCP port `31264` from `tag:ci` to `tag:ci` (used for both coordinator election and `FBuildWorker`). Without these secrets, the workflow skips Tailscale and runs a single-node FASTBuild build.

## Scheduled warmup

Runs daily at 00:37 UTC (09:37 JST) against `musescore/MuseScore@main` with `nodes=20` (or `1` when Tailscale secrets are not configured) and without uploading an artifact. If `main` has not moved since the latest warmup cache and that cache is less than 5 days old, the Windows build job is skipped.
