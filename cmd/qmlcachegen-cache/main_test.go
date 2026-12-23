package main

import (
  "fmt"
  "os"
  "path/filepath"
  "runtime"
  "strings"
  "testing"
  "time"
)

func createFakeRealBinary(t *testing.T, dir string, counterFile string) string {
  t.Helper()
  if runtime.GOOS == "windows" {
    t.Skip("shell-script fake binary runs on POSIX test host")
  }

  scriptPath := filepath.Join(dir, "qmlcachegen.real")
  script := fmt.Sprintf(`#!/usr/bin/env bash
set -euo pipefail
echo "run" >> %q
out=""
dump_aot=0
input=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    -o)
      out="$2"
      shift 2
      ;;
    --dump-aot-stats)
      dump_aot=1
      shift
      ;;
    --resource|--resource-path|--resource-file-mapping|--module-id|-i|-I|--resource-name)
      shift 2
      ;;
    --*=*)
      shift
      ;;
    -*)
      shift
      ;;
    *)
      input="$1"
      shift
      ;;
  esac
done

if [ -n "${FAKE_FAIL:-}" ]; then
  echo "simulated compile error" >&2
  exit 2
fi

echo "compiled $input"
if [ -n "$out" ]; then
  mkdir -p "$(dirname "$out")"
  printf "// generated from %%s\n" "$input" > "$out"
  if [ "$dump_aot" -eq 1 ]; then
    printf '{"aot":true,"input":"%%s"}\n' "$input" > "${out}.aotstats"
  fi
fi
`, counterFile)

  if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
    t.Fatalf("write fake real binary: %v", err)
  }
  return scriptPath
}

func countLines(t *testing.T, path string) int {
  t.Helper()
  data, err := os.ReadFile(path)
  if os.IsNotExist(err) {
    return 0
  }
  if err != nil {
    t.Fatalf("read counter file: %v", err)
  }
  trimmed := strings.TrimSpace(string(data))
  if trimmed == "" {
    return 0
  }
  return len(strings.Split(trimmed, "\n"))
}

func writeFileHelper(t *testing.T, path string, content string) {
  t.Helper()
  if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
    t.Fatalf("mkdir %s: %v", path, err)
  }
  if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
    t.Fatalf("write %s: %v", path, err)
  }
}

func TestCacheHitMissAndInvalidation(t *testing.T) {
  tmp := t.TempDir()
  counterFile := filepath.Join(tmp, "runs.log")
  realBin := createFakeRealBinary(t, tmp, counterFile)

  baseDir := filepath.Join(tmp, "workspace")
  cacheDir := filepath.Join(tmp, "cache")
  statsFile := filepath.Join(cacheDir, "stats.log")
  qtRoot := filepath.Join(tmp, "qt")

  // Create target QML, sibling QML, QRC, qmldir + qmltypes, and imported module.
  targetQml := filepath.Join(baseDir, "src", "app", "Main.qml")
  siblingQml := filepath.Join(baseDir, "src", "app", "Helper.qml")
  subQml := filepath.Join(baseDir, "src", "app", "sub", "Widget.qml")
  qrcFile := filepath.Join(baseDir, "build", "app.qrc")
  qmldirFile := filepath.Join(baseDir, "build", "App", "qmldir")
  qmltypesFile := filepath.Join(baseDir, "build", "App", "app.qmltypes")
  impDir := filepath.Join(baseDir, "build", "imports")
  impQml := filepath.Join(impDir, "Muse", "Ui", "Button.qml")
  impTypes := filepath.Join(impDir, "Muse", "Ui", "muse_ui.qmltypes")
  qtImpDir := filepath.Join(qtRoot, "qml")

  writeFileHelper(t, targetQml, "import Muse.Ui\nimport \"./sub\"\nItem {}\n")
  writeFileHelper(t, siblingQml, "Item { property int x: 1 }\n")
  writeFileHelper(t, subQml, "Item { property string label: \"a\" }\n")
  writeFileHelper(t, qrcFile, fmt.Sprintf("<RCC><qresource><file>%s</file></qresource></RCC>\n", targetQml))
  writeFileHelper(t, qmldirFile, "module App\ntypeinfo app.qmltypes\n")
  writeFileHelper(t, qmltypesFile, "Module { Component { name: \"Foo\" } }\n")
  writeFileHelper(t, impQml, "Item { property bool flat: false }\n")
  writeFileHelper(t, impTypes, "Module { Component { name: \"Button\" } }\n")
  writeFileHelper(t, filepath.Join(qtImpDir, "QtQuick", "qmldir"), "module QtQuick\n")

  cfg := config{
    realBin:   realBin,
    cacheDir:  cacheDir,
    statsFile: statsFile,
    qtRoot:    qtRoot,
    baseDir:   baseDir,
  }

  outFile := filepath.Join(baseDir, "build", "out", "Main_qml.cpp")
  args := []string{
    "--bare",
    "--resource-path", "/qt/qml/App/Main.qml",
    "-I", impDir,
    "-I", qtImpDir,
    "-i", qmldirFile,
    "--resource", qrcFile,
    "--dump-aot-stats",
    "--module-id", "App",
    "-o", outFile,
    targetQml,
  }

  // First run must miss and produce both .cpp and .aotstats.
  if code := execute(cfg, args); code != 0 {
    t.Fatalf("expected exit 0 on cold run, got %d", code)
  }
  if got := countLines(t, counterFile); got != 1 {
    t.Fatalf("expected 1 real invocation on cold run, got %d", got)
  }
  if _, err := os.Stat(outFile); err != nil {
    t.Fatalf("missing output cpp: %v", err)
  }
  if _, err := os.Stat(outFile + ".aotstats"); err != nil {
    t.Fatalf("missing output aotstats: %v", err)
  }

  // Remove outputs and re-run: must hit cache without calling real binary.
  _ = os.Remove(outFile)
  _ = os.Remove(outFile + ".aotstats")
  if code := execute(cfg, args); code != 0 {
    t.Fatalf("expected exit 0 on cached run, got %d", code)
  }
  if got := countLines(t, counterFile); got != 1 {
    t.Fatalf("expected cache hit (still 1 real invocation), got %d", got)
  }
  if _, err := os.Stat(outFile); err != nil {
    t.Fatalf("cache hit did not restore cpp: %v", err)
  }
  if _, err := os.Stat(outFile + ".aotstats"); err != nil {
    t.Fatalf("cache hit did not restore aotstats: %v", err)
  }

  // Changing target QML must invalidate cache.
  writeFileHelper(t, targetQml, "import Muse.Ui\nimport \"./sub\"\nItem { width: 10 }\n")
  if code := execute(cfg, args); code != 0 {
    t.Fatalf("expected exit 0 after target edit, got %d", code)
  }
  if got := countLines(t, counterFile); got != 2 {
    t.Fatalf("expected miss after target edit (2 runs), got %d", got)
  }

  // Changing sibling QML must invalidate cache.
  writeFileHelper(t, siblingQml, "Item { property int x: 2 }\n")
  if code := execute(cfg, args); code != 0 {
    t.Fatalf("expected exit 0 after sibling edit, got %d", code)
  }
  if got := countLines(t, counterFile); got != 3 {
    t.Fatalf("expected miss after sibling edit (3 runs), got %d", got)
  }

  // Changing qmltypes (from C++ QML_ELEMENT header edit) must invalidate cache.
  writeFileHelper(t, qmltypesFile, "Module { Component { name: \"FooBar\" } }\n")
  if code := execute(cfg, args); code != 0 {
    t.Fatalf("expected exit 0 after qmltypes edit, got %d", code)
  }
  if got := countLines(t, counterFile); got != 4 {
    t.Fatalf("expected miss after qmltypes edit (4 runs), got %d", got)
  }

  // Changing imported local module QML must invalidate cache.
  writeFileHelper(t, impQml, "Item { property bool flat: true }\n")
  if code := execute(cfg, args); code != 0 {
    t.Fatalf("expected exit 0 after imported module edit, got %d", code)
  }
  if got := countLines(t, counterFile); got != 5 {
    t.Fatalf("expected miss after imported module edit (5 runs), got %d", got)
  }

  // Changing relative-imported QML must invalidate cache.
  writeFileHelper(t, subQml, "Item { property string label: \"b\" }\n")
  if code := execute(cfg, args); code != 0 {
    t.Fatalf("expected exit 0 after relative import edit, got %d", code)
  }
  if got := countLines(t, counterFile); got != 6 {
    t.Fatalf("expected miss after relative import edit (6 runs), got %d", got)
  }

  // Non-zero exit from real binary must not be cached.
  writeFileHelper(t, targetQml, "import Muse.Ui\nimport \"./sub\"\nItem { width: 99 }\n")
  t.Setenv("FAKE_FAIL", "1")
  if code := execute(cfg, args); code != 2 {
    t.Fatalf("expected exit 2 on failure, got %d", code)
  }
  t.Setenv("FAKE_FAIL", "")
  if code := execute(cfg, args); code != 0 {
    t.Fatalf("expected exit 0 after clearing failure, got %d", code)
  }
  if got := countLines(t, counterFile); got != 8 {
    t.Fatalf("expected failed run not to be cached (8 runs), got %d", got)
  }
}

func TestPassthroughCases(t *testing.T) {
  cases := []struct {
    name string
    args []string
  }{
    {name: "version", args: []string{"--version"}},
    {name: "filter-resource", args: []string{"--filter-resource-file", "-o", "out.qrc", "in.qrc"}},
    {name: "loader", args: []string{"--resource-name", "app", "-o", "loader.cpp", "a.qrc"}},
    {name: "response-file", args: []string{"@args.rsp"}},
    {name: "unknown-flag", args: []string{"--future-flag", "-o", "out.cpp", "Main.qml"}},
  }

  for _, tc := range cases {
    t.Run(tc.name, func(t *testing.T) {
      parsed := parseInvocation(tc.args, "")
      if parsed.cacheable {
        t.Fatalf("expected %s to be passthrough, got cacheable", tc.name)
      }
    })
  }
}

func TestPruneEvictsOldestEntries(t *testing.T) {
  cacheDir := t.TempDir()
  now := time.Now()

  // Create two ~1 MB entries with distinct modification times.
  payload := strings.Repeat("x", 800*1024)
  oldKey := strings.Repeat("a", 64)
  newKey := strings.Repeat("b", 64)

  oldMeta, oldOut, _ := entryPaths(cacheDir, oldKey)
  newMeta, newOut, _ := entryPaths(cacheDir, newKey)
  writeFileHelper(t, oldOut, payload)
  writeFileHelper(t, oldMeta, `{"has_aotstats":false}`)
  writeFileHelper(t, newOut, payload)
  writeFileHelper(t, newMeta, `{"has_aotstats":false}`)

  _ = os.Chtimes(oldMeta, now.Add(-2*time.Hour), now.Add(-2*time.Hour))
  _ = os.Chtimes(newMeta, now, now)

  if code := runPruneCommand([]string{"--cache-dir", cacheDir, "--max-mb", "1"}); code != 0 {
    t.Fatalf("prune returned %d", code)
  }

  if _, err := os.Stat(oldMeta); !os.IsNotExist(err) {
    t.Fatalf("expected oldest entry to be evicted")
  }
  if _, err := os.Stat(newMeta); err != nil {
    t.Fatalf("expected newest entry to remain: %v", err)
  }
}
