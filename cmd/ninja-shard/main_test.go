package main

import (
  "os"
  "path/filepath"
  "reflect"
  "strings"
  "testing"
)

func TestFilterObjectTargetsExcludesNonCompileAndQmlCache(t *testing.T) {
  sample := strings.Join([]string{
    "src/engraving/CMakeFiles/engraving.dir/Unity/unity_0_cxx.cxx.obj: CXX_COMPILER__engraving_RelWithDebInfo",
    "src/engraving/CMakeFiles/engraving.dir/Unity/unity_1_cxx.cxx.obj: CXX_COMPILER__engraving_RelWithDebInfo",
    "thirdparty/zlib/CMakeFiles/z.dir/adler32.c.obj: C_COMPILER__z_RelWithDebInfo",
    "src/app/CMakeFiles/app.dir/.rcc/qmlcache/app_Main_qml.cpp.obj: CXX_COMPILER__app_RelWithDebInfo",
    "src/engraving/engraving.lib: CXX_STATIC_LIBRARY_LINKER__engraving_RelWithDebInfo",
    "src/app/musescore.exe: CXX_EXECUTABLE_LINKER__musescore_RelWithDebInfo",
    "all: phony",
  }, "\n")

  got, excludedQml := filterObjectTargets([]byte(sample))
  if excludedQml != 1 {
    t.Fatalf("expected 1 excluded qmlcache target, got %d", excludedQml)
  }

  want := []string{
    "src/engraving/CMakeFiles/engraving.dir/Unity/unity_0_cxx.cxx.obj",
    "src/engraving/CMakeFiles/engraving.dir/Unity/unity_1_cxx.cxx.obj",
    "thirdparty/zlib/CMakeFiles/z.dir/adler32.c.obj",
  }
  if !reflect.DeepEqual(got, want) {
    t.Fatalf("filtered targets mismatch:\ngot:  %v\nwant: %v", got, want)
  }
}

func TestSelectShardTargetsCoversAllDisjointly(t *testing.T) {
  targets := []string{"a.obj", "b.obj", "c.obj", "d.obj", "e.obj", "f.obj", "g.obj"}
  seen := make(map[string]int)

  for shard := 0; shard < 4; shard++ {
    part := selectShardTargets(targets, shard, 4)
    for _, item := range part {
      seen[item]++
    }
  }

  if len(seen) != len(targets) {
    t.Fatalf("expected %d unique targets across shards, got %d", len(targets), len(seen))
  }
  for _, item := range targets {
    if seen[item] != 1 {
      t.Fatalf("target %s appeared %d times across shards", item, seen[item])
    }
  }
}

func TestWriteShardNinjaFileEscapesSpecialChars(t *testing.T) {
  out := filepath.Join(t.TempDir(), "shard.ninja")
  targets := []string{
    "src/foo/bar.cpp.obj",
    "dir with space/a:b$c.obj",
  }
  if err := writeShardNinjaFile(out, targets); err != nil {
    t.Fatalf("write shard.ninja: %v", err)
  }

  data, err := os.ReadFile(out)
  if err != nil {
    t.Fatalf("read shard.ninja: %v", err)
  }
  text := string(data)
  if !strings.Contains(text, "include build.ninja") {
    t.Fatalf("missing include build.ninja in:\n%s", text)
  }
  if !strings.Contains(text, "dir$ with$ space/a$:b$$c.obj") {
    t.Fatalf("missing escaped target in:\n%s", text)
  }
}

func TestArgClassificationAndForwarding(t *testing.T) {
  if !shouldPassthrough([]string{"--version"}) {
    t.Fatalf("expected --version to passthrough")
  }
  if !shouldPassthrough([]string{"-f", "build.ninja", "cmTC_1234.exe"}) {
    t.Fatalf("expected CMake try_compile target to passthrough")
  }
  if !isInstallInvocation([]string{"install"}) {
    t.Fatalf("expected install to be skipped")
  }
  if shouldPassthrough([]string{"-j", "4"}) || isInstallInvocation([]string{"-j", "4"}) {
    t.Fatalf("expected -j 4 to enter shard mode")
  }

  got := buildShardNinjaArgs([]string{"-j", "4", "-v", "all"}, "shard.ninja", "__musescore_shard")
  want := []string{"-f", "shard.ninja", "-j", "4", "-v", "__musescore_shard"}
  if !reflect.DeepEqual(got, want) {
    t.Fatalf("forwarded args mismatch: got %v, want %v", got, want)
  }
}
