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
