# musescore-ci

Windows x64 Portable (`devel`) build workflow for MuseScore, separated from the fork repository so `main` and PR branches stay untouched.

## What it does differently from upstream `build_windows.yml`

- **Direct Qt caching**: Caches the extracted Qt directory directly via `actions/cache` and only runs `install-qt-action` on a cache miss, avoiding per-run `pip` wheel builds.
- **`qmlcachegen` cache wrapper** ([`cmd/qmlcachegen-cache`](cmd/qmlcachegen-cache/main.go)): Wraps `Qt/.../bin/qmlcachegen.exe` in place and caches generated `.cpp` and `.aotstats` outputs keyed by binary hash, CLI flags, target `.qml`, `.qrc` resources, `qmldir` / `*.qmltypes`, and imported local module `.qml` files.
- **Single-stage sharded C++ compilation** ([`cmd/ninja-shard`](cmd/ninja-shard/main.go)): Splits C/C++ object compilation across parallel Windows workers (default `6`, excluding `qmlcache` targets). Helper shards upload only newly created `ccache` entries; shard 0 merges them in place without a second checkout/CMake pass, finishes linking and packaging, and deletes the temporary shard artifacts.
- **Unpacked PortableApps upload**: Runs `PortableApps.comLauncherGenerator.exe` without `PortableApps.comInstaller.exe` (NSIS), then uploads `build.install` directly via `actions/upload-artifact`. Unzipping the downloaded archive gives a runnable `MuseScorePortable.exe` directly.
- **Branch-scoped cache saving and cleanup**: Saves both `ccache` and `qmlcachegen` caches for portable builds with fallback to `main` (or `4.7` for Qt 6.10 branches), and deletes superseded generations automatically.

## Usage

Run **Windows Portable Build** from the Actions tab (or with `gh`):

```bash
gh workflow run build.yml -f ref=my-branch
```

Inputs:
- `ref`: Branch, tag, or commit SHA to build (default: `main`).
- `repository`: Target `owner/repo` (default: `<owner>/MuseScore`).
- `shards`: Number of parallel Windows workers for C++ compilation (`1`, `4`, `6`, `8`; default: `6`).
- `base_ref`: Fallback cache branch; auto-detected from Qt version when left empty (`6.10.*` -> `4.7`, otherwise `main`).
- `qt_version`: Optional Qt version override; normally read from the target commit's `.github/workflows/build_windows.yml`.
- `clean_cache`: Skip restoring `ccache` and `qmlcachegen` caches.

## Scheduled warmup

Runs daily at 00:37 UTC (09:37 JST) against `musescore/MuseScore@main` with `shards=1` and without uploading an artifact. If `main` has not moved since the latest warmup cache and that cache is less than 5 days old, the Windows build job is skipped.
