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

