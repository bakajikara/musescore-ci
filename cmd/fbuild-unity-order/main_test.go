package main

import (
  "os"
  "path/filepath"
  "strings"
  "testing"
)

func TestRewriteBFFPreservesExactUnityOrderAndMergesInputFiles(t *testing.T) {
  tmpDir := t.TempDir()
  outDir := filepath.ToSlash(filepath.Join(tmpDir, "objdir"))

  input := strings.Join([]string{
    "  Unity( 'muse_global_Unity_1' )",
    "  {",
    "    .UnityOutputPath = '" + outDir + "'",
    "    .UnityOutputPattern = 'muse_global_Unity_1.cpp'",
    "    .UnityInputFiles =",
    "    {",
    "      'D:/src/thirdparty/kors_logger/src/logger.cpp',",
    "      'D:/src/async/async.cpp',",
    "      'D:/src/excluded.cpp'",
    "    }",
    "    .UnityInputExcludedFiles =",
    "    {",
    "      'D:/src/excluded.cpp'",
    "    }",
    "  }",
    "  ObjectList( 'muse_global_objs' )",
    "  {",
    "    .Compiler = 'Compiler-CXX'",
    "    .CompilerInputUnity =",
    "    {",
    "      'muse_global_Unity_1'",
    "    }",
    "    .CompilerInputFiles =",
    "    {",
    "      'D:/src/standalone.cpp'",
    "    }",
    "  }",
    "",
  }, "\n")

  res, err := rewriteBFF(input, tmpDir)
  if err != nil {
    t.Fatalf("rewriteBFF failed: %v", err)
  }

  if res.unityCount != 1 {
    t.Fatalf("expected 1 unity, got %d", res.unityCount)
  }
  if res.objectListCount != 1 {
    t.Fatalf("expected 1 rewritten ObjectList, got %d", res.objectListCount)
  }
  if res.writtenFiles != 1 {
    t.Fatalf("expected 1 written file, got %d", res.writtenFiles)
  }

  unityPath := filepath.Join(tmpDir, "objdir", "muse_global_Unity_1.cpp")
  gotBytes, err := os.ReadFile(unityPath)
  if err != nil {
    t.Fatalf("read unity file: %v", err)
  }
  wantUnity := strings.Join([]string{
    "// Generated in CMake target_sources order for FASTBuild",
    `#include "D:/src/thirdparty/kors_logger/src/logger.cpp"`,
    `#include "D:/src/async/async.cpp"`,
    "",
  }, "\n")
  if string(gotBytes) != wantUnity {
    t.Fatalf("unity content mismatch:\ngot:\n%s\nwant:\n%s", string(gotBytes), wantUnity)
  }

  if strings.Contains(res.bffContent, "Unity(") {
    t.Fatalf("expected Unity() block to be removed:\n%s", res.bffContent)
  }
  if strings.Contains(res.bffContent, ".CompilerInputUnity") {
    t.Fatalf("expected .CompilerInputUnity to be removed:\n%s", res.bffContent)
  }
  if strings.Count(res.bffContent, ".CompilerInputFiles") != 1 {
    t.Fatalf("expected exactly one .CompilerInputFiles block:\n%s", res.bffContent)
  }

  for _, expected := range []string{
    "'" + outDir + "/muse_global_Unity_1.cpp'",
    "'D:/src/excluded.cpp'",
    "'D:/src/standalone.cpp'",
  } {
    if !strings.Contains(res.bffContent, expected) {
      t.Fatalf("expected %s in rewritten bff:\n%s", expected, res.bffContent)
    }
  }
}

func TestRewriteBFFObjectListWithoutExistingInputFiles(t *testing.T) {
  tmpDir := t.TempDir()
  outDir := filepath.ToSlash(filepath.Join(tmpDir, "driver"))

  input := strings.Join([]string{
    "  Unity( 'muse_audio_driver_Unity_1' )",
    "  {",
    "    .UnityOutputPath = '" + outDir + "'",
    "    .UnityOutputPattern = 'muse_audio_driver_Unity_1.cpp'",
    "    .UnityInputFiles =",
    "    {",
    "      'D:/src/wasapiaudiodriver.cpp',",
    "      'D:/src/asioaudiodriver.cpp'",
    "    }",
    "  }",
    "  ObjectList( 'muse_audio_driver_objs' )",
    "  {",
    "    .CompilerInputUnity =",
    "    {",
    "      'muse_audio_driver_Unity_1'",
    "    }",
    "  }",
    "",
  }, "\n")

  res, err := rewriteBFF(input, tmpDir)
  if err != nil {
    t.Fatalf("rewriteBFF failed: %v", err)
  }

  if !strings.Contains(res.bffContent, ".CompilerInputFiles =") {
    t.Fatalf("expected .CompilerInputFiles to be emitted:\n%s", res.bffContent)
  }
  if !strings.Contains(res.bffContent, "'"+outDir+"/muse_audio_driver_Unity_1.cpp'") {
    t.Fatalf("expected unity cpp path in .CompilerInputFiles:\n%s", res.bffContent)
  }

  // Re-running with identical input should skip rewriting the file on disk.
  res2, err := rewriteBFF(input, tmpDir)
  if err != nil {
    t.Fatalf("second rewriteBFF failed: %v", err)
  }
  if res2.writtenFiles != 0 {
    t.Fatalf("expected 0 written files on unchanged rerun, got %d", res2.writtenFiles)
  }
}

func TestRewriteBFFHandlesBracesInQuotedCompilerOptions(t *testing.T) {
  tmpDir := t.TempDir()
  outDir := filepath.ToSlash(filepath.Join(tmpDir, "quoted"))

  input := strings.Join([]string{
    "  Unity( 'demo_Unity_1' )",
    "  {",
    "    .UnityOutputPath = '" + outDir + "'",
    "    .UnityOutputPattern = 'demo_Unity_1.cpp'",
    "    .UnityInputFiles =",
    "    {",
    "      'D:/src/a.cpp',",
    "      'D:/src/b.cpp'",
    "    }",
    "  }",
    "  ObjectList( 'demo_objs' )",
    "  {",
    "    .CompilerOptions = '/DTEST={1} /DFOO=^'}^''",
    "    .CompilerInputUnity =",
    "    {",
    "      'demo_Unity_1'",
    "    }",
    "  }",
    "",
  }, "\n")

  res, err := rewriteBFF(input, tmpDir)
  if err != nil {
    t.Fatalf("rewriteBFF failed with quoted braces: %v", err)
  }
  if res.objectListCount != 1 {
    t.Fatalf("expected 1 rewritten ObjectList, got %d", res.objectListCount)
  }
  if !strings.Contains(res.bffContent, "'"+outDir+"/demo_Unity_1.cpp'") {
    t.Fatalf("expected unity file path in ObjectList:\n%s", res.bffContent)
  }
}

func TestRewriteBFFReplacesObjectNodeRefsInExecAndAlias(t *testing.T) {
  tmpDir := t.TempDir()

  input := strings.Join([]string{
    "  ObjectList( 'rcc_object_fonts_Gootville_objs' )",
    "  {",
    "    .CompilerOutputPath = 'D:/build/CMakeFiles/rcc_object_fonts_Gootville.dir'",
    "    .CompilerOutputExtension = '.obj'",
    "    .CompilerOutputKeepBaseExtension = true",
    "    .CompilerInputFiles =",
    "    {",
    "      'D:/build/qrc_fonts_Gootvilletmp.cpp'",
    "    }",
    "  }",
    "  Exec( 'rcc_pass2' )",
    "  {",
    "    .ExecExecutable = 'cmd.exe'",
    "    .ExecInput =",
    "    {",
    "      'D:/build/fonts.qrc',",
    "      'D:/build/CMakeFiles/rcc_object_fonts_Gootville.dir/qrc_fonts_Gootvilletmp.cpp.obj'",
    "    }",
    "    .ExecOutput = 'D:/build/qrc_fonts_Gootville.obj'",
    "  }",
    "  Alias( 'fonts_alias' )",
    "  {",
    "    .Targets =",
    "    {",
    "      'D:/build/CMakeFiles/rcc_object_fonts_Gootville.dir/qrc_fonts_Gootvilletmp.cpp.obj'",
    "    }",
    "  }",
    "",
  }, "\n")

  res, err := rewriteBFF(input, tmpDir)
  if err != nil {
    t.Fatalf("rewriteBFF failed: %v", err)
  }
  if res.fixedObjRefs != 2 {
    t.Fatalf("expected 2 fixed ObjectNode refs, got %d", res.fixedObjRefs)
  }
  if strings.Contains(res.bffContent, "qrc_fonts_Gootvilletmp.cpp.obj") {
    t.Fatalf("expected direct .obj ref to be replaced:\n%s", res.bffContent)
  }
  if !strings.Contains(res.bffContent, ".PreBuildDependencies =\n    {\n      'rcc_object_fonts_Gootville_objs'\n    }") {
    t.Fatalf("expected ObjectList dependency in PreBuildDependencies:\n%s", res.bffContent)
  }
  if !strings.Contains(res.bffContent, "'D:/build/fonts.qrc'") {
    t.Fatalf("expected non-obj ExecInput to be preserved:\n%s", res.bffContent)
  }
}

func TestRewriteBFFUpdatesMSVCExtraFilesWithoutTouchingRC(t *testing.T) {
  tmpDir := t.TempDir()

  input := strings.Join([]string{
    "Compiler( 'Compiler_C' )",
    "{",
    "  .Root = 'C:/VS/Hostx64/x64'",
    "  .Executable = '$Root$/cl.exe'",
    "  .ExtraFiles = {",
    "    '$Root$/c1.dll',",
    "    '$Root$/c2.dll'",
    "  }",
    "}",
    "Compiler( 'Compiler_CXX' )",
    "{",
    "  .Root = 'C:/VS/Hostx64/x64'",
    "  .Executable = '$Root$/cl.exe'",
    "}",
    "Compiler( 'Compiler_RC' )",
    "{",
    "  .Root = 'C:/WindowsKits/x64'",
    "  .Executable = '$Root$/rc.exe'",
    "}",
    "Library( 'demo_lib' )",
    "{",
    "}",
    "",
  }, "\n")

  extras := []string{"$Root$/c1.dll", "$Root$/c2.dll", "$Root$/c2dd.dll", "$Root$/1033/clui.dll"}
  res, err := rewriteBFFWithOptions(input, tmpDir, rewriteOptions{msvcExtraFiles: extras})
  if err != nil {
    t.Fatalf("rewriteBFFWithOptions failed: %v", err)
  }
  if res.updatedMSVC != 2 {
    t.Fatalf("expected 2 updated MSVC compilers, got %d", res.updatedMSVC)
  }
  if res.totalLibraries != 1 {
    t.Fatalf("expected 1 library, got %d", res.totalLibraries)
  }
  if strings.Count(res.bffContent, "'$Root$/c2dd.dll'") != 2 {
    t.Fatalf("expected c2dd.dll in Compiler_C and Compiler_CXX only:\n%s", res.bffContent)
  }

  rcIdx := strings.Index(res.bffContent, "Compiler( 'Compiler_RC' )")
  if rcIdx < 0 {
    t.Fatalf("Compiler_RC missing:\n%s", res.bffContent)
  }
  if strings.Contains(res.bffContent[rcIdx:], "clui.dll") {
    t.Fatalf("Compiler_RC must not contain MSVC ExtraFiles:\n%s", res.bffContent[rcIdx:])
  }
}

func TestRewriteBFFSetsWorkerConnectionLimit(t *testing.T) {
  tmpDir := t.TempDir()

  input := strings.Join([]string{
    "Settings",
    "{",
    "  .CachePath = 'D:/a/.fbuild-cache'",
    "}",
    "Settings",
    "{",
    "  .Environment = .Env",
    "}",
    "",
  }, "\n")

  res, err := rewriteBFFWithOptions(input, tmpDir, rewriteOptions{workerConnectionLimit: 32})
  if err != nil {
    t.Fatalf("rewriteBFFWithOptions failed: %v", err)
  }
  if res.updatedSettings != 1 {
    t.Fatalf("expected 1 updated Settings block, got %d", res.updatedSettings)
  }
  if strings.Count(res.bffContent, ".WorkerConnectionLimit = 32") != 1 {
    t.Fatalf("expected exactly one .WorkerConnectionLimit = 32:\n%s", res.bffContent)
  }

  // Re-running with a different limit should replace the existing line in place.
  res2, err := rewriteBFFWithOptions(res.bffContent, tmpDir, rewriteOptions{workerConnectionLimit: 24})
  if err != nil {
    t.Fatalf("second rewriteBFFWithOptions failed: %v", err)
  }
  if strings.Contains(res2.bffContent, "= 32") || strings.Count(res2.bffContent, ".WorkerConnectionLimit = 24") != 1 {
    t.Fatalf("expected .WorkerConnectionLimit to be updated to 24:\n%s", res2.bffContent)
  }
}

func TestRewriteBFFDecouplesCompileLibraryDeps(t *testing.T) {
  tmpDir := t.TempDir()

  input := strings.Join([]string{
    "  ObjectList( 'zlib_objs' )",
    "  {",
    "    .CompilerOutputPath = 'D:/b/zlib'",
    "    .CompilerInputFiles = { 'D:/src/zlib.c' }",
    "  }",
    "  Library( 'zlib' )",
    "  {",
    "    .LibrarianAdditionalInputs = { 'zlib_objs' }",
    "  }",
    "  Alias( 'png-deps' )",
    "  {",
    "    .Targets =",
    "    {",
    "      'zlib'",
    "    }",
    "  }",
    "  ObjectList( 'png_objs' )",
    "  {",
    "    .PreBuildDependencies =",
    "    {",
    "      'png-deps'",
    "    }",
    "    .CompilerOutputPath = 'D:/b/png'",
    "    .CompilerInputFiles = { 'D:/src/png.c' }",
    "  }",
    "  Library( 'png' )",
    "  {",
    "    .PreBuildDependencies =",
    "    {",
    "      'png-deps'",
    "    }",
    "  }",
    "  Alias( 'gen_header' )",
    "  {",
    "    .Targets = { 'gen_exec' }",
    "  }",
    "  Alias( 'muse_global-deps' )",
    "  {",
    "    .Targets =",
    "    {",
    "      'gen_header'",
    "    }",
    "  }",
    "  Library( 'muse_global' )",
    "  {",
    "    .PreBuildDependencies = { 'muse_global-deps' }",
    "  }",
    "  Alias( 'muse_ui_autogen' )",
    "  {",
    "    .Targets = { 'cc_muse_ui_autogen' }",
    "  }",
    "  Alias( 'muse_ui-custom-commands' )",
    "  {",
    "    .Targets = { 'cc_muse_ui_metatypes' }",
    "  }",
    "  Alias( 'muse_ui-deps' )",
    "  {",
    "    .Targets =",
    "    {",
    "      'muse_global',",
    "      'muse_ui_autogen',",
    "      'muse_ui-custom-commands'",
    "    }",
    "  }",
    "  ObjectList( 'muse_ui_objs' )",
    "  {",
    "    .PreBuildDependencies =",
    "    {",
    "      'muse_ui-deps'",
    "    }",
    "    .CompilerOutputPath = 'D:/b/muse_ui'",
    "    .CompilerInputFiles = { 'D:/src/ui.cpp' }",
    "  }",
    "  Library( 'muse_ui' )",
    "  {",
    "    .PreBuildDependencies =",
    "    {",
    "      'muse_ui-deps'",
    "    }",
    "  }",
    "  Alias( 'muse_ui_qml_autogen_timestamp_deps' )",
    "  {",
    "    .Targets =",
    "    {",
    "      'muse_ui'",
    "    }",
    "  }",
    "  Exec( 'cc-a216202a3abfc8' )",
    "  {",
    "    .ExecExecutable = 'cmd.exe'",
    "    .ExecArguments = '/C D:/b/cc-a216202a3abfc8.bat'",
    "    .ExecOutput = 'D:/b/_fbuild_dummy/cc-a216202a3abfc8.fbuild-cc-out'",
    "    .PreBuildDependencies =",
    "    {",
    "      'muse_ui'",
    "    }",
    "  }",
    "  Alias( 'muse_ui_qml_autogen' )",
    "  {",
    "    .Targets = { 'cc-a216202a3abfc8', 'muse_ui' }",
    "  }",
    "  Alias( 'muse_ui_qml-deps' )",
    "  {",
    "    .Targets =",
    "    {",
    "      'muse_ui',",
    "      'muse_ui_qml_autogen'",
    "    }",
    "  }",
    "  ObjectList( 'muse_ui_qml_objs' )",
    "  {",
    "    .PreBuildDependencies =",
    "    {",
    "      'muse_ui_qml-deps'",
    "    }",
    "    .CompilerOutputPath = 'D:/b/muse_ui_qml'",
    "    .CompilerInputFiles = { 'D:/src/ui_qml.cpp' }",
    "  }",
    "  Library( 'muse_ui_qml' )",
    "  {",
    "    .PreBuildDependencies =",
    "    {",
    "      'muse_ui_qml-deps'",
    "    }",
    "    .LibrarianAdditionalInputs = { 'muse_ui_qml_objs' }",
    "  }",
    "  Alias( 'MuseScoreStudio-deps' )",
    "  {",
    "    .Targets =",
    "    {",
    "      'muse_ui_qml'",
    "    }",
    "  }",
    "  Executable( 'MuseScoreStudio' )",
    "  {",
    "    .PreBuildDependencies =",
    "    {",
    "      'MuseScoreStudio-deps'",
    "    }",
    "    .Libraries =",
    "    {",
    "      'muse_ui_qml'",
    "    }",
    "  }",
    "",
  }, "\n")

  // Disabled by default: graph should remain untouched.
  unchanged, err := rewriteBFF(input, tmpDir)
  if err != nil {
    t.Fatalf("rewriteBFF default failed: %v", err)
  }
  if unchanged.compileDepsAliases != 0 || unchanged.decoupledDeps != 0 {
    t.Fatalf("expected no decoupling when disabled, got aliases=%d decoupled=%d", unchanged.compileDepsAliases, unchanged.decoupledDeps)
  }
  if strings.Contains(unchanged.bffContent, "-compile-deps") {
    t.Fatalf("unexpected -compile-deps when disabled:\n%s", unchanged.bffContent)
  }

  res, err := rewriteBFFWithOptions(input, tmpDir, rewriteOptions{decoupleCompileLibs: true})
  if err != nil {
    t.Fatalf("rewriteBFFWithOptions decouple failed: %v", err)
  }
  if res.compileDepsAliases != 3 {
    t.Fatalf("expected 3 compile-deps aliases (muse_ui, muse_ui_qml, MuseScoreStudio), got %d:\n%s", res.compileDepsAliases, res.bffContent)
  }
  if res.decoupledExecs != 1 {
    t.Fatalf("expected 1 decoupled opaque autogen Exec dep, got %d:\n%s", res.decoupledExecs, res.bffContent)
  }
  if res.decoupledDeps != 10 {
    t.Fatalf("expected 10 decoupled deps, got %d:\n%s", res.decoupledDeps, res.bffContent)
  }

  // Pure static-lib chain: both png_objs and Library('png') drop pure-lib PreBuildDependencies
  // so FASTBuild does not wait on zlib.lib before compiling png_objs.
  pngObjsStart := strings.Index(res.bffContent, "ObjectList( 'png_objs' )")
  pngLibStart := strings.Index(res.bffContent, "Library( 'png' )")
  genHeaderStart := strings.Index(res.bffContent, "Alias( 'gen_header' )")
  if strings.Contains(res.bffContent[pngObjsStart:pngLibStart], "PreBuildDependencies") {
    t.Fatalf("expected png_objs to drop pure-lib PreBuildDependencies:\n%s", res.bffContent[pngObjsStart:pngLibStart])
  }
  if strings.Contains(res.bffContent[pngLibStart:genHeaderStart], "PreBuildDependencies") {
    t.Fatalf("expected Library('png') to drop pure-lib PreBuildDependencies:\n%s", res.bffContent[pngLibStart:genHeaderStart])
  }

  // Transitive codegen: muse_ui-compile-deps replaces muse_global with muse_global-deps,
  // and both muse_ui_objs and Library('muse_ui') use muse_ui-compile-deps.
  uiCompileStart := strings.Index(res.bffContent, "Alias( 'muse_ui-compile-deps' )")
  uiObjsStart := strings.Index(res.bffContent, "ObjectList( 'muse_ui_objs' )")
  uiLibStart := strings.Index(res.bffContent, "Library( 'muse_ui' )")
  tsStart := strings.Index(res.bffContent, "Alias( 'muse_ui_qml_autogen_timestamp_deps' )")
  if uiCompileStart < 0 || uiCompileStart >= uiObjsStart {
    t.Fatalf("expected Alias('muse_ui-compile-deps') before muse_ui_objs:\n%s", res.bffContent)
  }
  uiCompileBlock := res.bffContent[uiCompileStart:uiObjsStart]
  if !strings.Contains(uiCompileBlock, "'muse_global-deps'") || strings.Contains(uiCompileBlock, "'muse_global'") {
    t.Fatalf("unexpected muse_ui-compile-deps targets:\n%s", uiCompileBlock)
  }
  if !strings.Contains(res.bffContent[uiObjsStart:uiLibStart], "'muse_ui-compile-deps'") {
    t.Fatalf("expected muse_ui_objs to use muse_ui-compile-deps:\n%s", res.bffContent[uiObjsStart:uiLibStart])
  }
  if !strings.Contains(res.bffContent[uiLibStart:tsStart], "'muse_ui-compile-deps'") {
    t.Fatalf("expected Library('muse_ui') to use muse_ui-compile-deps:\n%s", res.bffContent[uiLibStart:tsStart])
  }

  // Autogen timestamp_deps and opaque cc-<hash> Exec replace Library('muse_ui') with codegen-only aliases.
  execStart := strings.Index(res.bffContent, "Exec( 'cc-a216202a3abfc8' )")
  qmlAutogenStart := strings.Index(res.bffContent, "Alias( 'muse_ui_qml_autogen' )")
  tsBlock := res.bffContent[tsStart:execStart]
  for _, want := range []string{"'muse_ui-compile-deps'", "'muse_ui_autogen'", "'muse_ui-custom-commands'"} {
    if !strings.Contains(tsBlock, want) {
      t.Fatalf("expected %s in timestamp_deps:\n%s", want, tsBlock)
    }
  }
  if strings.Contains(tsBlock, "'muse_ui'") {
    t.Fatalf("timestamp_deps must not depend on Library('muse_ui'):\n%s", tsBlock)
  }
  execBlock := res.bffContent[execStart:qmlAutogenStart]
  if strings.Contains(execBlock, "'muse_ui'") || !strings.Contains(execBlock, "'muse_ui_autogen'") {
    t.Fatalf("unexpected opaque autogen Exec PreBuildDependencies:\n%s", execBlock)
  }

  // Downstream ObjectList, Library, and Executable use *-compile-deps while Executable keeps .Libraries intact.
  qmlObjsStart := strings.Index(res.bffContent, "ObjectList( 'muse_ui_qml_objs' )")
  qmlLibStart := strings.Index(res.bffContent, "Library( 'muse_ui_qml' )")
  exeStart := strings.Index(res.bffContent, "Executable( 'MuseScoreStudio' )")
  if !strings.Contains(res.bffContent[qmlObjsStart:qmlLibStart], "'muse_ui_qml-compile-deps'") {
    t.Fatalf("expected muse_ui_qml_objs to use muse_ui_qml-compile-deps:\n%s", res.bffContent[qmlObjsStart:qmlLibStart])
  }
  if !strings.Contains(res.bffContent[qmlLibStart:exeStart], "'muse_ui_qml-compile-deps'") {
    t.Fatalf("expected Library('muse_ui_qml') to use muse_ui_qml-compile-deps:\n%s", res.bffContent[qmlLibStart:exeStart])
  }
  exeBlock := res.bffContent[exeStart:]
  if !strings.Contains(exeBlock, "'MuseScoreStudio-compile-deps'") {
    t.Fatalf("expected Executable('MuseScoreStudio') to use MuseScoreStudio-compile-deps:\n%s", exeBlock)
  }
  if !strings.Contains(exeBlock, ".Libraries =\n    {\n      'muse_ui_qml'\n    }") {
    t.Fatalf("expected Executable('MuseScoreStudio') to preserve .Libraries:\n%s", exeBlock)
  }
}

func TestRewriteBFFExcludesPrivateQmlcacheAndRccFromDownstream(t *testing.T) {
  tmpDir := t.TempDir()

  input := strings.Join([]string{
    "  Exec( 'cc_ui_meta' )",
    "  {",
    "    .ExecOutput = 'D:/b/muse_ui/muse_ui_metatypes.json'",
    "  }",
    "  Exec( 'cc_ui_qmlcache' )",
    "  {",
    "    .ExecOutput = 'D:/b/muse_ui/.rcc/qmlcache/Button_qml.cpp'",
    "  }",
    "  Exec( 'cc_ui_qrc' )",
    "  {",
    "    .ExecOutput = 'D:/b/muse_ui/.qt/rcc/qrc_muse_ui_resources.cpp'",
    "  }",
    "  Alias( 'muse_ui-custom-commands' )",
    "  {",
    "    .Targets = { 'cc_ui_meta', 'cc_ui_qmlcache', 'cc_ui_qrc' }",
    "  }",
    "  Alias( 'muse_ui-deps' )",
    "  {",
    "    .Targets = { 'muse_ui-custom-commands' }",
    "  }",
    "  ObjectList( 'muse_ui_objs' )",
    "  {",
    "    .PreBuildDependencies = { 'muse_ui-deps' }",
    "    .CompilerOutputPath = 'D:/b/muse_ui'",
    "    .CompilerInputFiles = { 'D:/src/ui.cpp' }",
    "  }",
    "  Library( 'muse_ui' )",
    "  {",
    "    .PreBuildDependencies = { 'muse_ui-deps' }",
    "    .LibrarianAdditionalInputs = { 'muse_ui_objs' }",
    "    .LibrarianOutput = 'D:/b/muse_ui/muse_ui.lib'",
    "  }",
    "  Exec( 'cc_only_qml' )",
    "  {",
    "    .ExecOutput = 'D:/b/leaf/.rcc/qmlcache/Leaf_qml.cpp'",
    "  }",
    "  Alias( 'leaf-custom-commands' )",
    "  {",
    "    .Targets = { 'cc_only_qml' }",
    "  }",
    "  Alias( 'leaf-deps' )",
    "  {",
    "    .Targets = { 'leaf-custom-commands' }",
    "  }",
    "  ObjectList( 'leaf_objs' )",
    "  {",
    "    .PreBuildDependencies = { 'leaf-deps' }",
    "    .CompilerOutputPath = 'D:/b/leaf'",
    "    .CompilerInputFiles = { 'D:/src/leaf.cpp' }",
    "  }",
    "  Library( 'leaf' )",
    "  {",
    "    .PreBuildDependencies = { 'leaf-deps' }",
    "    .LibrarianAdditionalInputs = { 'leaf_objs' }",
    "    .LibrarianOutput = 'D:/b/leaf/leaf.lib'",
    "  }",
    "  Alias( 'app-deps' )",
    "  {",
    "    .Targets = { 'muse_ui', 'leaf' }",
    "  }",
    "  ObjectList( 'app_objs' )",
    "  {",
    "    .PreBuildDependencies = { 'app-deps' }",
    "    .CompilerOutputPath = 'D:/b/app'",
    "    .CompilerInputFiles = { 'D:/src/main.cpp' }",
    "  }",
    "",
  }, "\n")

  res, err := rewriteBFFWithOptions(input, tmpDir, rewriteOptions{decoupleCompileLibs: true})
  if err != nil {
    t.Fatalf("rewriteBFFWithOptions failed: %v", err)
  }

  if res.exportCodegenAliases != 1 {
    t.Fatalf("expected 1 export-codegen alias (muse_ui), got %d:\n%s", res.exportCodegenAliases, res.bffContent)
  }
  if res.exportDepsAliases != 1 {
    t.Fatalf("expected 1 export-deps alias (muse_ui), got %d:\n%s", res.exportDepsAliases, res.bffContent)
  }

  // muse_ui's own ObjectList still waits on full muse_ui-deps (including qmlcachegen and rcc).
  uiObjsStart := strings.Index(res.bffContent, "ObjectList( 'muse_ui_objs' )")
  uiLibStart := strings.Index(res.bffContent, "Library( 'muse_ui' )")
  if !strings.Contains(res.bffContent[uiObjsStart:uiLibStart], "'muse_ui-deps'") {
    t.Fatalf("muse_ui_objs must retain full muse_ui-deps:\n%s", res.bffContent[uiObjsStart:uiLibStart])
  }

  // Downstream app-compile-deps only pulls muse_ui-export-deps/muse_ui-export-codegen,
  // and pulls nothing from leaf (whose custom commands were purely private qmlcachegen).
  appCompileStart := strings.Index(res.bffContent, "Alias( 'app-compile-deps' )")
  appObjsStart := strings.Index(res.bffContent, "ObjectList( 'app_objs' )")
  if appCompileStart < 0 || appCompileStart >= appObjsStart {
    t.Fatalf("missing app-compile-deps before app_objs:\n%s", res.bffContent)
  }
  appCompileBlock := res.bffContent[appCompileStart:appObjsStart]
  if !strings.Contains(appCompileBlock, "'muse_ui-export-deps'") {
    t.Fatalf("expected muse_ui-export-deps in app-compile-deps:\n%s", appCompileBlock)
  }
  if strings.Contains(appCompileBlock, "muse_ui-custom-commands") || strings.Contains(appCompileBlock, "leaf") {
    t.Fatalf("app-compile-deps must not include private qmlcache/rcc aliases:\n%s", appCompileBlock)
  }

  // Verify muse_ui-export-codegen contains only cc_ui_meta.
  expCodegenStart := strings.Index(res.bffContent, "Alias( 'muse_ui-export-codegen' )")
  uiDepsStart := strings.Index(res.bffContent, "Alias( 'muse_ui-deps' )")
  expCodegenBlock := res.bffContent[expCodegenStart:uiDepsStart]
  if !strings.Contains(expCodegenBlock, "'cc_ui_meta'") ||
    strings.Contains(expCodegenBlock, "cc_ui_qmlcache") ||
    strings.Contains(expCodegenBlock, "cc_ui_qrc") {
    t.Fatalf("unexpected muse_ui-export-codegen contents:\n%s", expCodegenBlock)
  }
}

func TestRewriteBFFShardingPartitionsAndStubsPrimary(t *testing.T) {
  tmpDir := t.TempDir()

  input := strings.Join([]string{
    "  ObjectList( 'libA_objs' )",
    "  {",
    "    .CompilerOutputPath = 'D:/b/a'",
    "    .CompilerInputFiles = { 'D:/s/a1.cpp', 'D:/s/a2.cpp', 'D:/s/a3.cpp', 'D:/s/a4.cpp' }",
    "  }",
    "  Library( 'libA' )",
    "  {",
    "    .LibrarianAdditionalInputs = { 'libA_objs' }",
    "    .LibrarianOutput = 'D:/b/a/libA.lib'",
    "  }",
    "  ObjectList( 'libB_objs' )",
    "  {",
    "    .CompilerOutputPath = 'D:/b/b'",
    "    .CompilerInputFiles = { 'D:/s/b1.cpp', 'D:/s/b2.cpp', 'D:/s/b3.cpp' }",
    "  }",
    "  Library( 'libB' )",
    "  {",
    "    .LibrarianAdditionalInputs = { 'libB_objs' }",
    "    .LibrarianOutput = 'D:/b/b/libB.lib'",
    "  }",
    "  ObjectList( 'libC_objs' )",
    "  {",
    "    .CompilerOutputPath = 'D:/b/c'",
    "    .CompilerInputFiles = { 'D:/s/c1.cpp', 'D:/s/c2.cpp' }",
    "  }",
    "  Library( 'libC' )",
    "  {",
    "    .LibrarianAdditionalInputs = { 'libC_objs' }",
    "    .LibrarianOutput = 'D:/b/c/libC.lib'",
    "  }",
    "  ObjectList( 'libD_objs' )",
    "  {",
    "    .CompilerOutputPath = 'D:/b/d'",
    "    .CompilerInputFiles = { 'D:/s/d1.cpp' }",
    "  }",
    "  Library( 'libD' )",
    "  {",
    "    .LibrarianAdditionalInputs = { 'libD_objs' }",
    "    .LibrarianOutput = 'D:/b/d/libD.lib'",
    "  }",
    "  Exec( 'lrelease_en' )",
    "  {",
    "    .ExecOutput = 'D:/b/locale/en.qm'",
    "  }",
    "  Alias( 'lrelease' )",
    "  {",
    "    .Targets = { 'lrelease_en' }",
    "  }",
    "  Alias( 'app-deps' )",
    "  {",
    "    .Targets = { 'libA', 'libB', 'libC', 'libD' }",
    "  }",
    "  ObjectList( 'app_objs' )",
    "  {",
    "    .PreBuildDependencies = { 'app-deps' }",
    "    .CompilerOutputPath = 'D:/b/app'",
    "    .CompilerInputFiles = { 'D:/s/main.cpp' }",
    "  }",
    "  Executable( 'MuseScore4' )",
    "  {",
    "    .PreBuildDependencies = { 'app-deps' }",
    "    .Libraries = { 'app_objs', 'libA', 'libB', 'libC', 'libD' }",
    "  }",
    "  Alias( 'all' )",
    "  {",
    "    .Targets = { 'libA', 'libB', 'libC', 'libD', 'lrelease', 'MuseScore4' }",
    "  }",
    "",
  }, "\n")

  weights := []float64{18.0, 12.0, 12.0}
  seenLibs := make(map[string]int)
  var primaryRes rewriteResult

  for s := 1; s <= 3; s++ {
    res, err := rewriteBFFWithOptions(input, tmpDir, rewriteOptions{
      decoupleCompileLibs: true,
      shardCount:          3,
      shardIndex:          s,
      shardWeights:        weights,
    })
    if err != nil {
      t.Fatalf("shard %d failed: %v", s, err)
    }
    if s == 1 {
      primaryRes = res
    } else if res.stubbedRemoteLibs != 0 {
      t.Fatalf("secondary shard %d must not stub libraries, got %d", s, res.stubbedRemoteLibs)
    }
    if len(res.shardLibs) != len(res.shardLibOutputs) {
      t.Fatalf("shard %d libs/outputs mismatch: %v vs %v", s, res.shardLibs, res.shardLibOutputs)
    }
    for _, lib := range res.shardLibs {
      if prev, dup := seenLibs[lib]; dup {
        t.Fatalf("library %s assigned to both shard %d and shard %d", lib, prev, s)
      }
      seenLibs[lib] = s
    }
  }

  if len(seenLibs) != 4 {
    t.Fatalf("expected all 4 libraries to be partitioned, got %v", seenLibs)
  }
  if primaryRes.stubbedRemoteLibs != 4-len(primaryRes.shardLibs) {
    t.Fatalf("expected %d stubbed remote libs on primary, got %d", 4-len(primaryRes.shardLibs), primaryRes.stubbedRemoteLibs)
  }

  // Primary replaces every remote Library with a file-path Alias and includes app_objs + lrelease in shard_1.
  for lib, owner := range seenLibs {
    if owner == 1 {
      if !strings.Contains(primaryRes.bffContent, "Library( '"+lib+"' )") {
        t.Fatalf("primary must keep own Library(%s):\n%s", lib, primaryRes.bffContent)
      }
    } else {
      if strings.Contains(primaryRes.bffContent, "Library( '"+lib+"' )") {
        t.Fatalf("primary must stub remote Library(%s):\n%s", lib, primaryRes.bffContent)
      }
      if !strings.Contains(primaryRes.bffContent, "Alias( '"+lib+"' )") {
        t.Fatalf("primary missing Alias(%s) stub:\n%s", lib, primaryRes.bffContent)
      }
    }
  }

  shard1Idx := strings.Index(primaryRes.bffContent, "Alias( 'shard_1' )")
  if shard1Idx < 0 {
    t.Fatalf("primary missing Alias('shard_1'):\n%s", primaryRes.bffContent)
  }
  shard1Block := primaryRes.bffContent[shard1Idx:]
  for _, want := range []string{"'app_objs'", "'lrelease'"} {
    if !strings.Contains(shard1Block, want) {
      t.Fatalf("expected %s in shard_1:\n%s", want, shard1Block)
    }
  }
  if strings.Contains(shard1Block, "'MuseScore4'") {
    t.Fatalf("shard_1 must not contain MuseScore4 before remote libs arrive:\n%s", shard1Block)
  }
  for lib, owner := range seenLibs {
    if owner != 1 && strings.Contains(shard1Block, "'"+lib+"'") {
      t.Fatalf("shard_1 must not contain remote lib %s:\n%s", lib, shard1Block)
    }
  }
}

func TestRewriteBFFShardingExcludesUnnamedExecutableAndPricesNonLibObjs(t *testing.T) {
  tmpDir := t.TempDir()

  // Unnamed Executable() referenced via Alias('MuseScoreStudio') -> LinkerOutput,
  // plus a non-Library OBJECT ObjectList ('qml_init_objs') that Primary must build in Phase 1.
  input := strings.Join([]string{
    "  ObjectList( 'libA_objs' )",
    "  {",
    "    .CompilerOutputPath = 'D:/b/a'",
    "    .CompilerInputFiles = { 'D:/s/a1.cpp', 'D:/s/a2.cpp' }",
    "  }",
    "  Library( 'libA' )",
    "  {",
    "    .LibrarianAdditionalInputs = { 'libA_objs' }",
    "    .LibrarianOutput = 'D:/b/a/libA.lib'",
    "  }",
    "  ObjectList( 'libB_objs' )",
    "  {",
    "    .CompilerOutputPath = 'D:/b/b'",
    "    .CompilerInputFiles = { 'D:/s/b1.cpp', 'D:/s/b2.cpp' }",
    "  }",
    "  Library( 'libB' )",
    "  {",
    "    .LibrarianAdditionalInputs = { 'libB_objs' }",
    "    .LibrarianOutput = 'D:/b/b/libB.lib'",
    "  }",
    "  ObjectList( 'qml_init_objs' )",
    "  {",
    "    .CompilerOutputPath = 'D:/b/init'",
    "    .CompilerInputFiles = { 'D:/s/init1.cpp', 'D:/s/init2.cpp', 'D:/s/init3.cpp', 'D:/s/init4.cpp' }",
    "  }",
    "  Alias( 'MuseScoreStudio-deps' )",
    "  {",
    "    .Targets = { 'libA', 'libB' }",
    "  }",
    "  Executable()",
    "  {",
    "    .PreBuildDependencies = { 'MuseScoreStudio-deps' }",
    "    .LinkerOutput = 'D:/b/MuseScore4.exe'",
    "    .Libraries = { 'qml_init_objs' }",
    "    .Libraries2 = { 'D:/b/a/libA.lib', 'D:/b/b/libB.lib' }",
    "  }",
    "  Alias( 'MuseScoreStudio' )",
    "  {",
    "    .Targets = { 'D:/b/MuseScore4.exe' }",
    "  }",
    "  Alias( 'all' )",
    "  {",
    "    .Targets = { 'libA', 'libB', 'MuseScoreStudio' }",
    "  }",
    "",
  }, "\n")

  res, err := rewriteBFFWithOptions(input, tmpDir, rewriteOptions{
    decoupleCompileLibs: true,
    shardCount:          2,
    shardIndex:          1,
    shardWeights:        []float64{10.0, 10.0},
  })
  if err != nil {
    t.Fatalf("primary shard failed: %v", err)
  }

  // Because Primary already carries 4 non-Library objects (weight 8), both small libs (weight 5 each)
  // should go to Shard 2 (total 10 vs Primary 8) or at most 1 to Primary; either way remote libs exist.
  if res.stubbedRemoteLibs == 0 {
    t.Fatalf("expected at least 1 remote lib offloaded to shard 2 given Primary non-lib load")
  }

  shard1Idx := strings.Index(res.bffContent, "Alias( 'shard_1' )")
  if shard1Idx < 0 {
    t.Fatalf("missing Alias('shard_1'):\n%s", res.bffContent)
  }
  shard1Block := res.bffContent[shard1Idx:]
  if !strings.Contains(shard1Block, "'qml_init_objs'") {
    t.Fatalf("shard_1 must include non-Library qml_init_objs:\n%s", shard1Block)
  }
  if strings.Contains(shard1Block, "'MuseScoreStudio'") {
    t.Fatalf("shard_1 must exclude unnamed Executable alias MuseScoreStudio:\n%s", shard1Block)
  }
}

func TestRewriteBFFWrapsAutogenExecDirectAndBat(t *testing.T) {
  tmpDir := t.TempDir()
  batPath := filepath.Join(tmpDir, "cc-autogen.bat")
  batContent := "@echo off\r\ncd /D D:\\b\r\n\"C:\\Program Files\\CMake\\bin\\cmake.exe\" -E cmake_autogen D:/b/AutogenInfo.json RelWithDebInfo\r\nif %errorlevel% neq 0 exit /b %errorlevel%\r\n"
  if err := os.WriteFile(batPath, []byte(batContent), 0644); err != nil {
    t.Fatal(err)
  }

  input := strings.Join([]string{
    "  Exec( 'cc-autogen' )",
    "  {",
    "    .ExecExecutable = 'C:\\Windows\\system32\\cmd.exe'",
    "    .ExecArguments = '/C " + filepath.ToSlash(batPath) + "'",
    "    .ExecOutput = 'D:/b/_fbuild_dummy/cc-autogen.fbuild-cc-out'",
    "  }",
    "  Exec( 'direct-autogen' )",
    "  {",
    "    .ExecExecutable = 'C:/Program Files/CMake/bin/cmake.exe'",
    "    .ExecArguments = '-E cmake_autogen D:/b/DirectInfo.json RelWithDebInfo'",
    "    .ExecOutput = 'D:/b/timestamp'",
    "  }",
    "",
  }, "\n")

  wrapper := "D:/a/_temp/autogen-cache.exe"
  res, err := rewriteBFFWithOptions(input, tmpDir, rewriteOptions{
    autogenCacheExe: wrapper,
  })
  if err != nil {
    t.Fatalf("rewriteBFFWithOptions failed: %v", err)
  }
  if res.wrappedAutogenExecs != 2 {
    t.Fatalf("expected 2 wrapped autogen Execs, got %d", res.wrappedAutogenExecs)
  }

  updatedBat, err := os.ReadFile(batPath)
  if err != nil {
    t.Fatal(err)
  }
  wantLine := `"D:/a/_temp/autogen-cache.exe" "C:\Program Files\CMake\bin\cmake.exe" -E cmake_autogen D:/b/AutogenInfo.json RelWithDebInfo`
  if !strings.Contains(string(updatedBat), wantLine) {
    t.Fatalf("bat file not wrapped as expected:\n%s", string(updatedBat))
  }

  if !strings.Contains(res.bffContent, ".ExecExecutable = 'D:/a/_temp/autogen-cache.exe'") {
    t.Fatalf("direct ExecExecutable not wrapped:\n%s", res.bffContent)
  }
  if !strings.Contains(res.bffContent, `.ExecArguments = '"C:/Program Files/CMake/bin/cmake.exe" -E cmake_autogen D:/b/DirectInfo.json RelWithDebInfo'`) {
    t.Fatalf("direct ExecArguments not wrapped:\n%s", res.bffContent)
  }
}

func TestRewriteBFFIsolatesVolatileMacroFilesFromUnity(t *testing.T) {
  tmpDir := t.TempDir()
  srcDir := filepath.Join(tmpDir, "src")
  subDir := filepath.Join(srcDir, "sub")
  if err := os.MkdirAll(subDir, 0755); err != nil {
    t.Fatal(err)
  }

  stable := filepath.Join(srcDir, "stable.cpp")
  about := filepath.Join(srcDir, "aboutmodel.cpp")
  dupA := filepath.Join(srcDir, "dup.cpp")
  dupB := filepath.Join(subDir, "dup.cpp")

  if err := os.WriteFile(stable, []byte("int stable() { return 1; }\n"), 0644); err != nil {
    t.Fatal(err)
  }
  if err := os.WriteFile(about, []byte("const char* ts() { return __DATE__ \" \" __TIME__; }\n"), 0644); err != nil {
    t.Fatal(err)
  }
  if err := os.WriteFile(dupA, []byte("const char* a() { return __TIME__; }\n"), 0644); err != nil {
    t.Fatal(err)
  }
  if err := os.WriteFile(dupB, []byte("int b() { return 2; }\n"), 0644); err != nil {
    t.Fatal(err)
  }

  unityDir := filepath.Join(tmpDir, "unity")
  input := strings.Join([]string{
    "  Unity( 'appshell_Unity_1' )",
    "  {",
    "    .UnityOutputPath = '" + filepath.ToSlash(unityDir) + "'",
    "    .UnityOutputPattern = 'appshell_Unity_1.cpp'",
    "    .UnityInputFiles = {",
    "      '" + filepath.ToSlash(stable) + "',",
    "      '" + filepath.ToSlash(about) + "',",
    "      '" + filepath.ToSlash(dupA) + "',",
    "      '" + filepath.ToSlash(dupB) + "',",
    "    }",
    "  }",
    "  ObjectList( 'appshell_objs' )",
    "  {",
    "    .CompilerOutputPath = '" + filepath.ToSlash(filepath.Join(tmpDir, "obj")) + "'",
    "    .CompilerInputUnity = { 'appshell_Unity_1' }",
    "  }",
    "",
  }, "\n")

  res, err := rewriteBFF(input, tmpDir)
  if err != nil {
    t.Fatalf("rewriteBFF failed: %v", err)
  }
  if res.isolatedVolatile != 1 {
    t.Fatalf("expected 1 isolated volatile file (aboutmodel.cpp only, skipping colliding dup.cpp), got %d", res.isolatedVolatile)
  }

  unityBytes, err := os.ReadFile(filepath.Join(unityDir, "appshell_Unity_1.cpp"))
  if err != nil {
    t.Fatal(err)
  }
  unityText := string(unityBytes)
  if strings.Contains(unityText, "aboutmodel.cpp") {
    t.Fatalf("aboutmodel.cpp must be isolated out of unity TU:\n%s", unityText)
  }
  for _, kept := range []string{"stable.cpp", "src/dup.cpp", "src/sub/dup.cpp"} {
    if !strings.Contains(unityText, kept) {
      t.Fatalf("expected %s to remain in unity TU:\n%s", kept, unityText)
    }
  }
  if !strings.Contains(res.bffContent, "'"+filepath.ToSlash(about)+"'") {
    t.Fatalf("expected isolated aboutmodel.cpp as standalone CompilerInputFiles entry:\n%s", res.bffContent)
  }
}

func TestRewriteBFFEmitsPhase3LinkOnlyBFF(t *testing.T) {
  tmpDir := t.TempDir()

  input := strings.Join([]string{
    "Settings",
    "{",
    "  .Environment = { 'PATH=C:/Windows' }",
    "}",
    "  Exec( 'autogen_always' )",
    "  {",
    "    .ExecExecutable = 'cmake.exe'",
    "    .ExecAlways = true",
    "  }",
    "  ObjectList( 'libA_objs' )",
    "  {",
    "    .PreBuildDependencies = { 'autogen_always' }",
    "    .CompilerOutputPath = 'D:/b/a'",
    "    .CompilerInputFiles = { 'D:/s/a1.cpp', 'D:/s/a2.cpp' }",
    "  }",
    "  Library( 'libA' )",
    "  {",
    "    .LibrarianAdditionalInputs = { 'libA_objs' }",
    "    .LibrarianOutput = 'D:/b/a/libA.lib'",
    "  }",
    "  ObjectList( 'libB_objs' )",
    "  {",
    "    .CompilerOutputPath = 'D:/b/b'",
    "    .CompilerInputFiles = { 'D:/s/b1.cpp', 'D:/s/b2.cpp' }",
    "  }",
    "  Library( 'libB' )",
    "  {",
    "    .LibrarianAdditionalInputs = { 'libB_objs' }",
    "    .LibrarianOutput = 'D:/b/b/libB.lib'",
    "  }",
    "  ObjectList( 'app_objs' )",
    "  {",
    "    .PreBuildDependencies = { 'autogen_always' }",
    "    .CompilerOutputPath = 'D:/b/app'",
    "    .CompilerInputFilesRoot = 'D:/s/app'",
    "    .CompilerOutputKeepBaseExtension = true",
    "    .CompilerInputFiles = { 'D:/s/app/main.cpp', 'D:/s/app/sub/gui.cpp' }",
    "  }",
    "  Alias( 'MuseScoreStudio-deps' )",
    "  {",
    "    .Targets = { 'autogen_always', 'libA', 'libB' }",
    "  }",
    "  Executable()",
    "  {",
    "    .PreBuildDependencies = { 'MuseScoreStudio-deps' }",
    "    .Linker = 'C:/Program Files/LLVM/bin/lld-link.exe'",
    "    .LinkerOutput = 'D:/b/MuseScore4.exe'",
    "    .Libraries = { 'app_objs' }",
    "    .Libraries2 = { 'libA', 'libB' }",
    "  }",
    "  Alias( 'MuseScoreStudio' )",
    "  {",
    "    .Targets = { 'D:/b/MuseScore4.exe' }",
    "  }",
    "  Alias( 'all' )",
    "  {",
    "    .Targets = { 'libA', 'libB', 'MuseScoreStudio' }",
    "  }",
    "  VCXProject('print-vcxproj')",
    "  {",
    "    .Target = 'libA'",
    "  }",
    "  VSSolution('musescore-sln')",
    "  {",
    "    .SolutionProjects = { 'print-vcxproj' }",
    "  }",
    "",
  }, "\n")

  res, err := rewriteBFFWithOptions(input, tmpDir, rewriteOptions{
    decoupleCompileLibs: true,
    shardCount:          2,
    shardIndex:          1,
    shardWeights:        []float64{10.0, 10.0},
    emitPhase3BFF:       true,
  })
  if err != nil {
    t.Fatalf("rewriteBFFWithOptions failed: %v", err)
  }
  if res.phase3Targets != 1 {
    t.Fatalf("expected 1 phase3 link target, got %d", res.phase3Targets)
  }
  p3 := res.phase3BFFContent
  for _, forbidden := range []string{"Exec(", "ObjectList(", "Library(", "PreBuildDependencies", "VCXProject(", "VSSolution("} {
    if strings.Contains(p3, forbidden) {
      t.Fatalf("phase3 link BFF must not contain %q:\n%s", forbidden, p3)
    }
  }
  for _, want := range []string{
    "Settings",
    "D:/b/app/main.cpp.obj",
    "D:/b/app/sub/gui.cpp.obj",
    "D:/b/a/libA.lib",
    "D:/b/b/libB.lib",
    "Alias( 'phase3_link' )",
    "'D:/b/MuseScore4.exe'",
  } {
    if !strings.Contains(p3, want) {
      t.Fatalf("phase3 link BFF missing %q:\n%s", want, p3)
    }
  }
}

func TestRewriteBFFCachesLreleaseExecs(t *testing.T) {
  tmpDir := t.TempDir()
  cacheDir := filepath.Join(tmpDir, "lrelease-cache")
  if err := os.MkdirAll(cacheDir, 0755); err != nil {
    t.Fatal(err)
  }

  tsA := filepath.Join(tmpDir, "a.ts")
  tsB := filepath.Join(tmpDir, "b.ts")
  qmA := filepath.Join(tmpDir, "out", "a.qm")
  qmB := filepath.Join(tmpDir, "out", "b.qm")
  if err := os.WriteFile(tsA, []byte("<TS>a</TS>"), 0644); err != nil {
    t.Fatal(err)
  }
  if err := os.WriteFile(tsB, []byte("<TS>b</TS>"), 0644); err != nil {
    t.Fatal(err)
  }

  input := strings.Join([]string{
    "  Exec( 'qm_a' )",
    "  {",
    "    .ExecExecutable = 'lrelease.exe'",
    "    .ExecInput = { '" + filepath.ToSlash(tsA) + "' }",
    "    .ExecOutput = '" + filepath.ToSlash(qmA) + "'",
    "  }",
    "  Exec()",
    "  {",
    "    .ExecExecutable = 'lrelease.exe'",
    "    .ExecInput = { '" + filepath.ToSlash(tsB) + "' }",
    "    .ExecOutput = '" + filepath.ToSlash(qmB) + "'",
    "  }",
    "",
  }, "\n")

  opts := rewriteOptions{
    lreleaseCacheDir: cacheDir,
    lreleaseVersion:  "qt-6.11.2",
  }

  // First pass: both miss and produce pending entries.
  res1, err := rewriteBFFWithOptions(input, tmpDir, opts)
  if err != nil {
    t.Fatalf("pass 1 failed: %v", err)
  }
  if res1.lreleaseHits != 0 || res1.lreleaseMisses != 2 || len(res1.lreleasePending) != 2 {
    t.Fatalf("expected 0 hits / 2 misses, got hits=%d misses=%d pending=%d", res1.lreleaseHits, res1.lreleaseMisses, len(res1.lreleasePending))
  }

  // Populate cache as post-build step would.
  for _, p := range res1.lreleasePending {
    if err := os.WriteFile(filepath.Join(cacheDir, p.Key+".qm"), []byte("QM:"+filepath.Base(p.QM)), 0644); err != nil {
      t.Fatal(err)
    }
  }

  // Second pass: both hit, materialize .qm files, replace named Exec with Alias, omit unnamed Exec.
  res2, err := rewriteBFFWithOptions(input, tmpDir, opts)
  if err != nil {
    t.Fatalf("pass 2 failed: %v", err)
  }
  if res2.lreleaseHits != 2 || res2.lreleaseMisses != 0 {
    t.Fatalf("expected 2 hits / 0 misses, got hits=%d misses=%d", res2.lreleaseHits, res2.lreleaseMisses)
  }
  if strings.Contains(res2.bffContent, "Exec(") {
    t.Fatalf("expected cached lrelease Exec blocks to be eliminated:\n%s", res2.bffContent)
  }
  if !strings.Contains(res2.bffContent, "Alias( 'qm_a' )") {
    t.Fatalf("expected named Exec to become Alias('qm_a'):\n%s", res2.bffContent)
  }
  gotA, err := os.ReadFile(qmA)
  if err != nil || string(gotA) != "QM:a.qm" {
    t.Fatalf("expected materialized qmA, got %q err=%v", string(gotA), err)
  }
  gotB, err := os.ReadFile(qmB)
  if err != nil || string(gotB) != "QM:b.qm" {
    t.Fatalf("expected materialized qmB, got %q err=%v", string(gotB), err)
  }
}



