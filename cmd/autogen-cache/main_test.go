package main

import (
  "encoding/json"
  "os"
  "path/filepath"
  "runtime"
  "strings"
  "testing"
)

func writeFakeCMakeAutogen(t *testing.T, dir string, countFile string) string {
  t.Helper()
  if runtime.GOOS == "windows" {
    t.Skip("shell fake cmake helper runs on POSIX")
  }
  scriptPath := filepath.Join(dir, "fake_cmake.sh")
  script := `#!/bin/sh
set -eu
echo "1" >> "` + countFile + `"
if [ "$1" != "-E" ] || [ "$2" != "cmake_autogen" ]; then
  echo "passthrough:$*"
  exit 0
fi
INFO="$3"
python3 - "$INFO" <<'PY'
import json, os, sys
info = json.load(open(sys.argv[1]))
bdir = info["BUILD_DIR"]
os.makedirs(os.path.join(bdir, "EWIEGA46WW"), exist_ok=True)
with open(os.path.join(bdir, "mocs_compilation.cpp"), "w") as fh:
    fh.write("// generated moc\n")
with open(os.path.join(bdir, "EWIEGA46WW", "moc_widget.cpp.json"), "w") as fh:
    fh.write('{"classes":[]}\n')
with open(os.path.join(bdir, "timestamp"), "w") as fh:
    fh.write("")
dep_file = info.get("DEP_FILE")
if dep_file:
    extra = info.get("TEST_EXTRA_DEP", "")
    os.makedirs(os.path.dirname(dep_file), exist_ok=True)
    with open(dep_file, "w") as fh:
        fh.write(f"{bdir}/timestamp: {extra}\n")
PY
echo "Automatic MOC and UIC for target demo"
`
  if err := os.WriteFile(scriptPath, []byte(script), 0755); err != nil {
    t.Fatalf("write fake cmake: %v", err)
  }
  return scriptPath
}

func TestAutogenCacheHitMissAndExtraDepInvalidation(t *testing.T) {
  tmpDir := t.TempDir()
  cacheDir := filepath.Join(tmpDir, "cache")
  statsFile := filepath.Join(tmpDir, "stats.log")
  countFile := filepath.Join(tmpDir, "runs.txt")
  fakeCMake := writeFakeCMakeAutogen(t, tmpDir, countFile)

  srcDir := filepath.Join(tmpDir, "src")
  if err := os.MkdirAll(srcDir, 0755); err != nil {
    t.Fatal(err)
  }
  hdrPath := filepath.Join(srcDir, "widget.h")
  extraDepPath := filepath.Join(srcDir, "base_macro.h")
  if err := os.WriteFile(hdrPath, []byte("class Widget { Q_OBJECT };\n"), 0644); err != nil {
    t.Fatal(err)
  }
  if err := os.WriteFile(extraDepPath, []byte("#define MY_MACRO 1\n"), 0644); err != nil {
    t.Fatal(err)
  }

  buildDir := filepath.Join(tmpDir, "build", "demo_autogen")
  depFile := filepath.Join(buildDir, "deps")
  infoPath := filepath.Join(tmpDir, "build", "AutogenInfo.json")
  if err := os.MkdirAll(filepath.Dir(infoPath), 0755); err != nil {
    t.Fatal(err)
  }

  infoObj := map[string]any{
    "BUILD_DIR":      buildDir,
    "DEP_FILE":       depFile,
    "HEADERS":        [][]any{{hdrPath, "MU", "EWIEGA46WW/moc_widget.cpp", nil}},
    "SOURCES":        [][]any{},
    "TEST_EXTRA_DEP": extraDepPath,
  }
  infoBytes, err := json.Marshal(infoObj)
  if err != nil {
    t.Fatal(err)
  }
  if err := os.WriteFile(infoPath, infoBytes, 0644); err != nil {
    t.Fatal(err)
  }

  cfg := config{
    cacheDir:  cacheDir,
    statsFile: statsFile,
    mocHash:   "moc-v6.11.2",
    uicHash:   "uic-v6.11.2",
  }
  args := []string{"-E", "cmake_autogen", infoPath, "RelWithDebInfo"}

  runCount := func() int {
    raw, err := os.ReadFile(countFile)
    if err != nil {
      return 0
    }
    return len(strings.Fields(string(raw)))
  }

  // First run: cache miss, invokes fake cmake and populates cache.
  if code := execute(cfg, fakeCMake, args); code != 0 {
    t.Fatalf("first run failed with exit %d", code)
  }
  if runCount() != 1 {
    t.Fatalf("expected 1 real run, got %d", runCount())
  }

  // Wipe buildDir and rerun: must hit cache and restore files without running fake cmake.
  if err := os.RemoveAll(buildDir); err != nil {
    t.Fatal(err)
  }
  if code := execute(cfg, fakeCMake, args); code != 0 {
    t.Fatalf("cached run failed with exit %d", code)
  }
  if runCount() != 1 {
    t.Fatalf("expected cache hit without invoking cmake, got %d runs", runCount())
  }
  if _, err := os.Stat(filepath.Join(buildDir, "mocs_compilation.cpp")); err != nil {
    t.Fatalf("restored mocs_compilation.cpp missing: %v", err)
  }
  if _, err := os.Stat(filepath.Join(buildDir, "EWIEGA46WW", "moc_widget.cpp.json")); err != nil {
    t.Fatalf("restored moc json missing: %v", err)
  }

  // Mutating an extra header recorded only in DEP_FILE must invalidate the cache.
  if err := os.WriteFile(extraDepPath, []byte("#define MY_MACRO 2\n"), 0644); err != nil {
    t.Fatal(err)
  }
  if code := execute(cfg, fakeCMake, args); code != 0 {
    t.Fatalf("invalidated run failed with exit %d", code)
  }
  if runCount() != 2 {
    t.Fatalf("expected depfile change to trigger cache miss (2 runs), got %d", runCount())
  }

  // Mutating a primary header must also invalidate the cache.
  if err := os.WriteFile(hdrPath, []byte("class Widget { Q_OBJECT int x; };\n"), 0644); err != nil {
    t.Fatal(err)
  }
  if code := execute(cfg, fakeCMake, args); code != 0 {
    t.Fatalf("header-changed run failed with exit %d", code)
  }
  if runCount() != 3 {
    t.Fatalf("expected header change to trigger cache miss (3 runs), got %d", runCount())
  }
}
