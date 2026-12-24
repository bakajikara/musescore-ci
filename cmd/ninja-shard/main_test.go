package main

import (
  "os"
  "path/filepath"
  "reflect"
  "strings"
  "testing"
)

func TestExtractShardableObjectsExcludesQmlDepsAndUnityQmlCache(t *testing.T) {
  tmp := t.TempDir()
  unityPath := filepath.Join(tmp, "Unity", "unity_1_cxx.cxx")
  if err := os.MkdirAll(filepath.Dir(unityPath), 0o755); err != nil {
    t.Fatalf("mkdir unity dir: %v", err)
  }
  unityContent := "#include \"D:/build/.rcc/qmlcache/custom_module_Button_qml.cpp\"\n"
  if err := os.WriteFile(unityPath, []byte(unityContent), 0o644); err != nil {
    t.Fatalf("write unity file: %v", err)
  }

  sample := strings.Join([]string{
    "build src/engraving/CMakeFiles/engraving.dir/Unity/unity_0_cxx.cxx.obj: CXX_COMPILER__engraving_RelWithDebInfo ../src/engraving/a.cpp",
    "build thirdparty/zlib/CMakeFiles/z.dir/adler32.c.obj: C_COMPILER__z_RelWithDebInfo ../thirdparty/zlib/adler32.c",
    "build src/app/CMakeFiles/app.dir/.rcc/qmlcache/app_Main_qml.cpp.obj: CXX_COMPILER__app_RelWithDebInfo src/app/.rcc/qmlcache/app_Main_qml.cpp",
    "build src/custom/CMakeFiles/custom_mod.dir/widget.cpp.obj: CXX_COMPILER__custom_mod_RelWithDebInfo ../src/custom/widget.cpp | src/custom/.rcc/qmlcache/widget_qml.cpp",
    "build src/custom/CMakeFiles/custom_mod.dir/Unity/unity_1_cxx.cxx.obj: CXX_COMPILER__custom_mod_RelWithDebInfo " + escapeNinjaTarget(unityPath),
    "build muse/framework/uicomponents/api/CMakeFiles/muse_uicomponents_qmlapi.dir/Unity/unity_0_cxx.cxx.obj: CXX_COMPILER__muse_uicomponents_qmlapi_RelWithDebInfo ../src/api.cpp",
    "build src/engraving/engraving.lib: CXX_STATIC_LIBRARY_LINKER__engraving_RelWithDebInfo src/engraving/CMakeFiles/engraving.dir/Unity/unity_0_cxx.cxx.obj",
  }, "\n")

  gotObjs, excludedQml := extractShardableObjects([]byte(sample))
  if excludedQml != 4 {
    t.Fatalf("expected 4 excluded qml/rcc targets, got %d (kept: %v)", excludedQml, gotObjs)
  }

  var got []string
  for _, o := range gotObjs {
    got = append(got, o.target)
  }
  want := []string{
    "src/engraving/CMakeFiles/engraving.dir/Unity/unity_0_cxx.cxx.obj",
    "thirdparty/zlib/CMakeFiles/z.dir/adler32.c.obj",
  }
  if !reflect.DeepEqual(got, want) {
    t.Fatalf("filtered targets mismatch:\ngot:  %v\nwant: %v", got, want)
  }
}

func TestSelectBalancedShardTargetsBalancesWeights(t *testing.T) {
  objs := []weightedObject{
    {target: "heavy1.obj", weight: 100},
    {target: "heavy2.obj", weight: 100},
    {target: "med1.obj", weight: 50},
    {target: "med2.obj", weight: 50},
    {target: "small1.obj", weight: 25},
    {target: "small2.obj", weight: 25},
  }
  seen := make(map[string]int)

  for shard := 0; shard < 2; shard++ {
    part, shardWeight, totalWeight := selectBalancedShardTargets(objs, shard, 2)
    if totalWeight != 350 {
      t.Fatalf("expected total weight 350, got %d", totalWeight)
    }
    if shardWeight != 175 {
      t.Fatalf("expected perfectly balanced shard %d weight 175, got %d", shard, shardWeight)
    }
    for _, item := range part {
      seen[item]++
    }
  }

  if len(seen) != len(objs) {
    t.Fatalf("expected %d unique targets across shards, got %d", len(objs), len(seen))
  }
  for _, item := range objs {
    if seen[item.target] != 1 {
      t.Fatalf("target %s appeared %d times across shards", item.target, seen[item.target])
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
