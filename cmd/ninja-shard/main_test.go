package main

import (
  "reflect"
  "strings"
  "testing"
)

func TestFilterObjectTargetsExcludesNonCompileAndQmlRcc(t *testing.T) {
  sample := strings.Join([]string{
    "src/engraving/CMakeFiles/engraving.dir/Unity/unity_0_cxx.cxx.obj: CXX_COMPILER__engraving_RelWithDebInfo",
    "src/engraving/CMakeFiles/engraving.dir/Unity/unity_1_cxx.cxx.obj: CXX_COMPILER__engraving_RelWithDebInfo",
    "thirdparty/zlib/CMakeFiles/z.dir/adler32.c.obj: C_COMPILER__z_RelWithDebInfo",
    "src/app/CMakeFiles/app.dir/.rcc/qmlcache/app_Main_qml.cpp.obj: CXX_COMPILER__app_RelWithDebInfo",
    "src/appshell/qml/MuseScore/AppShell/CMakeFiles/appshell_qml.dir/.qt/rcc/qrc_qmake_MuseScore_AppShell.cpp.obj: CXX_COMPILER__appshell_qml_RelWithDebInfo",
    "muse/framework/ui/qml/Muse/Ui/CMakeFiles/muse_ui_qml.dir/Unity/unity_0_cxx.cxx.obj: CXX_COMPILER__muse_ui_qml_RelWithDebInfo",
    "muse/framework/testflow/qml/Muse/Testflow/CMakeFiles/muse_testflow_qmlplugin.dir/plugin.cpp.obj: CXX_COMPILER__muse_testflow_qmlplugin_RelWithDebInfo",
    "src/engraving/engraving.lib: CXX_STATIC_LIBRARY_LINKER__engraving_RelWithDebInfo",
    "src/app/musescore.exe: CXX_EXECUTABLE_LINKER__musescore_RelWithDebInfo",
    "all: phony",
  }, "\n")

  got, excludedQml := filterObjectTargets([]byte(sample))
  if excludedQml != 4 {
    t.Fatalf("expected 4 excluded qml/rcc targets, got %d", excludedQml)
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

func TestArgClassificationAndSubbuildPassthrough(t *testing.T) {
  buildDir := "/work/build.release"
  if !shouldPassthrough([]string{"--version"}, buildDir) {
    t.Fatalf("expected --version to passthrough")
  }
  if !shouldPassthrough([]string{"-f", "build.ninja", "cmTC_1234.exe"}, buildDir) {
    t.Fatalf("expected CMake try_compile target to passthrough")
  }
  if !shouldPassthrough([]string{}, "/work/build.release/_deps/mnxdom-subbuild") {
    t.Fatalf("expected FetchContent subbuild to passthrough")
  }
  if !shouldPassthrough([]string{}, "D:\\a\\musescore-ci\\build.release\\_deps\\mnxdom-subbuild") {
    t.Fatalf("expected Windows FetchContent subbuild to passthrough")
  }
  if !isInstallInvocation([]string{"install"}) {
    t.Fatalf("expected install to be skipped")
  }
  if shouldPassthrough([]string{"-j", "4"}, buildDir) || isInstallInvocation([]string{"-j", "4"}) {
    t.Fatalf("expected -j 4 in build.release to enter shard mode")
  }

  got := buildShardNinjaArgs([]string{"-j", "4", "-v", "all"}, "shard.ninja", "__musescore_shard")
  want := []string{"-f", "shard.ninja", "-j", "4", "-v", "__musescore_shard"}
  if !reflect.DeepEqual(got, want) {
    t.Fatalf("forwarded args mismatch: got %v, want %v", got, want)
  }
}

func TestBuildBarrierFreeShardNinjaRewritesLibOrderDepends(t *testing.T) {
  sampleBuildNinja := `include CMakeFiles/rules.ninja

build cmake_object_order_depends_target_muse_global: phony || muse/global_autogen/timestamp

build muse/global.obj: CXX_COMPILER__muse_global_RelWithDebInfo ../muse/global.cpp || cmake_object_order_depends_target_muse_global

build muse/muse_global.lib: CXX_STATIC_LIBRARY_LINKER__muse_global_RelWithDebInfo muse/global.obj || muse/generated.h

build appshell_autogen/timestamp: CUSTOM_COMMAND | muse/muse_global.lib
  COMMAND = cmd.exe /C "moc"

build cmake_object_order_depends_target_appshell: phony || $
  appshell_autogen/timestamp $
  muse/muse_global.lib

build src/appshell/main.obj: CXX_COMPILER__appshell_RelWithDebInfo ../src/appshell/main.cpp || cmake_object_order_depends_target_appshell

build src/appshell/appshell.lib: CXX_STATIC_LIBRARY_LINKER__appshell_RelWithDebInfo src/appshell/main.obj | muse/muse_global.lib
`

  outBytes, rewritten := buildBarrierFreeShardNinja([]byte(sampleBuildNinja), []string{"src/appshell/main.obj"})
  out := string(outBytes)

  if rewritten != 2 {
    t.Fatalf("expected 2 rewritten libraries, got %d", rewritten)
  }

  // Both appshell_autogen/timestamp and order-only depends must no longer pull in muse/muse_global.lib.
  for _, line := range strings.Split(out, "\n") {
    if strings.HasPrefix(line, "build appshell_autogen/timestamp:") {
      if strings.Contains(line, "muse/muse_global.lib") {
        t.Fatalf("autogen timestamp still references muse/muse_global.lib:\n%s", line)
      }
      if !strings.Contains(line, "__shard_lib_deps_0") {
        t.Fatalf("autogen timestamp missing synthetic lib alias:\n%s", line)
      }
    }
    if strings.HasPrefix(line, "build cmake_object_order_depends_target_appshell:") {
      if strings.Contains(line, "muse/muse_global.lib") {
        t.Fatalf("appshell order depends still references muse/muse_global.lib:\n%s", line)
      }
      if !strings.Contains(line, "appshell_autogen/timestamp") {
        t.Fatalf("appshell order depends lost autogen timestamp:\n%s", line)
      }
      if !strings.Contains(line, "__shard_lib_deps_0") {
        t.Fatalf("appshell order depends missing synthetic lib alias:\n%s", line)
      }
    }
  }
  if !strings.Contains(out, "  COMMAND = cmd.exe /C \"moc\"") {
    t.Fatalf("lost indented COMMAND binding on CUSTOM_COMMAND edge:\n%s", out)
  }

  // Synthetic alias for muse_global.lib must preserve both autogen order dep and muse/generated.h,
  // while excluding muse/global.obj.
  if !strings.Contains(out, "build __shard_lib_deps_0: phony || cmake_object_order_depends_target_muse_global muse/generated.h") {
    t.Fatalf("synthetic alias missing expected header deps:\n%s", out)
  }
  if !strings.Contains(out, "build __musescore_shard: phony $\n  src/appshell/main.obj") {
    t.Fatalf("missing shard target:\n%s", out)
  }
}
