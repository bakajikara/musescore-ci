# musescore-fast-build

Windows x64 Portable (`devel`) build workflow for MuseScore, separated from the fork repository so `main` and PR branches stay untouched.

## What it does differently from upstream `build_windows.yml`

- **Direct Qt caching**: Caches the extracted Qt directory directly via `actions/cache` and only runs `install-qt-action` on a cache miss, avoiding per-run `pip` wheel builds.
- **`qmlcachegen` cache wrapper** ([`cmd/qmlcachegen-cache`](cmd/qmlcachegen-cache/main.go)): Wraps `Qt/.../bin/qmlcachegen.exe` in place and caches generated `.cpp` and `.aotstats` outputs keyed by binary hash, CLI flags, target `.qml`, `.qrc` resources, `qmldir` / `*.qmltypes`, and imported local module `.qml` files.
- **FASTBuild with caching and optional distributed compilation**: Uses CMake's `FASTBuild` generator (`-G FASTBuild`) with standard object caching, deterministic `rcc` timestamps (`SOURCE_DATE_EPOCH`), and optional parallel `FBuildWorker` runners over Tailscale (default `6` nodes: 1 coordinator + 5 lightweight workers; automatically falls back to `1` node if Tailscale secrets are not configured).
  - [`cmd/fbuild-unity-order`](cmd/fbuild-unity-order/main.go): Materializes `Unity()` files in CMake's `target_sources` order, rewrites `ObjectList`-owned `.obj` references in `Exec()` / `Alias()` for Qt big resources, and scopes MSVC `.ExtraFiles` to `Compiler_C` / `Compiler_CXX`.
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
- `nodes`: Total Windows runners (`1`, `4`, `6`, `8`; default: `6`). Falls back to `1` if Tailscale secrets are not set.
- `base_ref`: Fallback cache branch; auto-detected from Qt version when left empty (`6.10.*` -> `4.7`, otherwise `main`).
- `qt_version`: Optional Qt version override; normally read from the target commit's `.github/workflows/build_windows.yml`.
- `clean_cache`: Skip restoring FASTBuild and `qmlcachegen` caches.

## Optional distributed compilation (Tailscale)

To enable multi-node `FBuild.exe -dist` across GitHub-hosted Windows runners, add two Actions repository secrets from a Tailscale OAuth client (`Keys -> Auth Keys -> Write`, scoped to `tag:ci`):

- `TS_OAUTH_CLIENT_ID`
- `TS_OAUTH_SECRET`

In the tailnet ACL/grants, define `tag:ci` and allow TCP port `31264` from `tag:ci` to `tag:ci`. Without these secrets, the workflow skips the `worker` jobs and runs a single-node FASTBuild build.

## Scheduled warmup

Runs daily at 00:37 UTC (09:37 JST) against `musescore/MuseScore@main` with `nodes=6` (or `1` when Tailscale secrets are not configured) and without uploading an artifact. If `main` has not moved since the latest warmup cache and that cache is less than 5 days old, the Windows build job is skipped.
