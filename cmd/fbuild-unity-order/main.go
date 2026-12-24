package main

import (
  "bytes"
  "crypto/sha256"
  "encoding/hex"
  "encoding/json"
  "errors"
  "flag"
  "fmt"
  "os"
  "path/filepath"
  "regexp"
  "sort"
  "strconv"
  "strings"
)

type unitySpec struct {
  name          string
  outputPath    string
  outputPattern string
  inputFiles    []string
  excludedFiles []string
}

type lreleasePending struct {
  TS  string `json:"ts"`
  QM  string `json:"qm"`
  Key string `json:"key"`
}

type rewriteOptions struct {
  msvcExtraFiles        []string
  workerConnectionLimit int
  decoupleCompileLibs   bool
  shardCount            int
  shardIndex            int
  shardWeights          []float64
  autogenCacheExe       string
  emitPhase3BFF         bool
  lreleaseCacheDir      string
  lreleaseVersion       string
}

type rewriteResult struct {
  bffContent           string
  phase3BFFContent     string
  phase3Targets        int
  unityCount           int
  objectListCount      int
  writtenFiles         int
  fixedObjRefs         int
  updatedMSVC          int
  updatedSettings      int
  compileDepsAliases   int
  exportCodegenAliases int
  exportDepsAliases    int
  decoupledDeps        int
  decoupledExecs       int
  wrappedAutogenExecs  int
  isolatedVolatile     int
  lreleaseHits         int
  lreleaseMisses       int
  lreleasePending      []lreleasePending
  totalObjects         int
  totalLibraries       int
  shardLibs            []string
  shardLibOutputs      []string
  stubbedRemoteLibs    int
}

type buildStats struct {
  Objects   int `json:"objects"`
  Libraries int `json:"libraries"`
}

type shardManifest struct {
  ShardIndex int      `json:"shard_index"`
  ShardCount int      `json:"shard_count"`
  Libraries  []string `json:"libraries"`
}

var (
  unityHeaderRe         = regexp.MustCompile(`^(\s*)Unity\(\s*'([^']+)'\s*\)\s*$`)
  objListStartRe        = regexp.MustCompile(`^(\s*)ObjectList\(\s*'([^']+)'\s*\)\s*$`)
  compilerStartRe       = regexp.MustCompile(`^(\s*)Compiler\(\s*'([^']+)'\s*\)\s*$`)
  settingsStartRe       = regexp.MustCompile(`^(\s*)Settings(?:\(\s*\))?\s*$`)
  libraryStartRe        = regexp.MustCompile(`^(\s*)Library\(\s*'([^']+)'\s*\)\s*$`)
  dllStartRe            = regexp.MustCompile(`^(\s*)DLL\(\s*(?:'([^']*)')?\s*\)\s*$`)
  exeStartRe            = regexp.MustCompile(`^(\s*)Executable\(\s*(?:'([^']*)')?\s*\)\s*$`)
  execStartRe           = regexp.MustCompile(`^(\s*)Exec\(\s*(?:'([^']*)')?\s*\)\s*$`)
  aliasStartRe          = regexp.MustCompile(`^(\s*)Alias\(\s*'([^']+)'\s*\)\s*$`)
  assignStrRe           = regexp.MustCompile(`^\s*\.([A-Za-z0-9_]+)\s*=\s*'([^']*)'\s*$`)
  assignBoolRe          = regexp.MustCompile(`^\s*\.([A-Za-z0-9_]+)\s*=\s*(true|false)\s*$`)
  assignIntRe           = regexp.MustCompile(`^(\s*)\.([A-Za-z0-9_]+)\s*=\s*[0-9]+\s*$`)
  assignArrRe           = regexp.MustCompile(`^(\s*)\.([A-Za-z0-9_]+)\s*=\s*(\{.*)?$`)
  quotedItemRe          = regexp.MustCompile(`'([^']*)'`)
  volatileMacroRe       = regexp.MustCompile(`\b(?:__DATE__|__TIME__|MUSE_APP_BUILD_NUMBER|CMAKE_BUILD_NUMBER)\b`)
  nonLinkerBlockStartRe = regexp.MustCompile(`^\s*(?:VCXProject|VSSolution|Copy|CopyDir|RemoveDir|Test|CSAssembly|XCodeProject|TextFile|Unity)\s*\(`)
)

func main() {
  extraFilesPath := flag.String("msvc-extra-files", "", "path to newline-separated ExtraFiles for Compiler_C and Compiler_CXX")
  statsOutPath := flag.String("stats-out", "", "path to write JSON build object/library counts")
  workerConnLimit := flag.Int("worker-connection-limit", 0, "optional FASTBuild Settings .WorkerConnectionLimit override (default 0 = unchanged)")
  decoupleCompile := flag.Bool("decouple-compile-libs", false, "decouple ObjectList and autogen dependencies from upstream static Library nodes")
  shardCount := flag.Int("shard-count", 1, "total number of coordinator shards (default 1 = no sharding)")
  shardIndex := flag.Int("shard-index", 1, "1-based index of this coordinator shard (1 = primary, 2..K = secondary)")
  shardWeightsArg := flag.String("shard-weights", "", "optional comma-separated positive coordinator speed weights for sharding")
  shardManifestOut := flag.String("shard-manifest-out", "", "optional path to write JSON manifest of .lib paths owned by this shard")
  autogenCacheExe := flag.String("autogen-cache-exe", "", "optional path to autogen-cache wrapper executable for cmake_autogen Exec nodes")
  phase3BFFOut := flag.String("phase3-bff", "", "optional path to write a minimal link-only BFF for Primary Phase 3 (skips already-run Execs)")
  lreleaseCacheDir := flag.String("lrelease-cache-dir", "", "optional cache directory for precompiled .qm translation files")
  lreleaseVersion := flag.String("lrelease-version", "", "version/hash string for lrelease cache key invalidation")
  lreleasePendingOut := flag.String("lrelease-pending-out", "", "optional path to write JSON manifest of cache-missed .qm targets to store after build")
  flag.Parse()

  if flag.NArg() != 1 {
    fmt.Fprintf(os.Stderr, "usage: %s [flags] <path-to-fbuild.bff>\n", os.Args[0])
    os.Exit(2)
  }

  weights, err := parseShardWeights(*shardWeightsArg)
  if err != nil {
    fmt.Fprintf(os.Stderr, "fbuild-unity-order: invalid -shard-weights: %v\n", err)
    os.Exit(2)
  }

  opts := rewriteOptions{
    workerConnectionLimit: *workerConnLimit,
    decoupleCompileLibs:   *decoupleCompile,
    shardCount:            *shardCount,
    shardIndex:            *shardIndex,
    shardWeights:          weights,
    autogenCacheExe:       strings.TrimSpace(*autogenCacheExe),
    emitPhase3BFF:         strings.TrimSpace(*phase3BFFOut) != "",
    lreleaseCacheDir:      strings.TrimSpace(*lreleaseCacheDir),
    lreleaseVersion:       strings.TrimSpace(*lreleaseVersion),
  }
  if *extraFilesPath != "" {
    extras, err := readLinesFile(*extraFilesPath)
    if err != nil {
      fmt.Fprintf(os.Stderr, "fbuild-unity-order: read %s: %v\n", *extraFilesPath, err)
      os.Exit(1)
    }
    opts.msvcExtraFiles = extras
  }

  bffPath := flag.Arg(0)
  raw, err := os.ReadFile(bffPath)
  if err != nil {
    fmt.Fprintf(os.Stderr, "fbuild-unity-order: read %s: %v\n", bffPath, err)
    os.Exit(1)
  }

  res, err := rewriteBFFWithOptions(string(raw), filepath.Dir(bffPath), opts)
  if err != nil {
    fmt.Fprintf(os.Stderr, "fbuild-unity-order: %v\n", err)
    os.Exit(1)
  }

  if err := os.WriteFile(bffPath, []byte(res.bffContent), 0644); err != nil {
    fmt.Fprintf(os.Stderr, "fbuild-unity-order: write %s: %v\n", bffPath, err)
    os.Exit(1)
  }

  if *phase3BFFOut != "" && res.phase3BFFContent != "" {
    if err := os.WriteFile(*phase3BFFOut, []byte(res.phase3BFFContent), 0644); err != nil {
      fmt.Fprintf(os.Stderr, "fbuild-unity-order: write %s: %v\n", *phase3BFFOut, err)
      os.Exit(1)
    }
  }

  if *lreleasePendingOut != "" {
    pendingBytes, err := json.MarshalIndent(res.lreleasePending, "", "  ")
    if err != nil {
      fmt.Fprintf(os.Stderr, "fbuild-unity-order: marshal lrelease pending: %v\n", err)
      os.Exit(1)
    }
    if err := os.WriteFile(*lreleasePendingOut, pendingBytes, 0644); err != nil {
      fmt.Fprintf(os.Stderr, "fbuild-unity-order: write %s: %v\n", *lreleasePendingOut, err)
      os.Exit(1)
    }
  }

  if *statsOutPath != "" {
    stBytes, err := json.Marshal(buildStats{
      Objects:   res.totalObjects,
      Libraries: res.totalLibraries,
    })
    if err != nil {
      fmt.Fprintf(os.Stderr, "fbuild-unity-order: marshal stats: %v\n", err)
      os.Exit(1)
    }
    if err := os.WriteFile(*statsOutPath, stBytes, 0644); err != nil {
      fmt.Fprintf(os.Stderr, "fbuild-unity-order: write %s: %v\n", *statsOutPath, err)
      os.Exit(1)
    }
  }

  if *shardManifestOut != "" {
    manifestBytes, err := json.MarshalIndent(shardManifest{
      ShardIndex: opts.shardIndex,
      ShardCount: opts.shardCount,
      Libraries:  res.shardLibOutputs,
    }, "", "  ")
    if err != nil {
      fmt.Fprintf(os.Stderr, "fbuild-unity-order: marshal shard manifest: %v\n", err)
      os.Exit(1)
    }
    if err := os.WriteFile(*shardManifestOut, manifestBytes, 0644); err != nil {
      fmt.Fprintf(os.Stderr, "fbuild-unity-order: write %s: %v\n", *shardManifestOut, err)
      os.Exit(1)
    }
  }

  fmt.Printf(
    "fbuild-unity-order: materialized %d unity files (%d written, %d volatile isolated) across %d ObjectList blocks; fixed %d ObjectNode refs; updated %d MSVC compilers; emitted %d compile-deps, %d export-codegen, %d export-deps aliases and decoupled %d compile lib deps (%d in Exec); wrapped %d autogen Execs; lrelease cache %d hits / %d misses; shard=%d/%d (%d libs, %d stubbed, %d phase3 link targets); totals=%d objects, %d libs\n",
    res.unityCount,
    res.writtenFiles,
    res.isolatedVolatile,
    res.objectListCount,
    res.fixedObjRefs,
    res.updatedMSVC,
    res.compileDepsAliases,
    res.exportCodegenAliases,
    res.exportDepsAliases,
    res.decoupledDeps,
    res.decoupledExecs,
    res.wrappedAutogenExecs,
    res.lreleaseHits,
    res.lreleaseMisses,
    opts.shardIndex,
    opts.shardCount,
    len(res.shardLibs),
    res.stubbedRemoteLibs,
    res.phase3Targets,
    res.totalObjects,
    res.totalLibraries,
  )
}

func parseShardWeights(raw string) ([]float64, error) {
  trimmed := strings.TrimSpace(raw)
  if trimmed == "" {
    return nil, nil
  }
  parts := strings.Split(trimmed, ",")
  weights := make([]float64, 0, len(parts))
  for _, p := range parts {
    s := strings.TrimSpace(p)
    if s == "" {
      continue
    }
    val, err := strconv.ParseFloat(s, 64)
    if err != nil || val <= 0 {
      return nil, fmt.Errorf("weight %q must be a positive number", s)
    }
    weights = append(weights, val)
  }
  return weights, nil
}

func readLinesFile(path string) ([]string, error) {
  raw, err := os.ReadFile(path)
  if err != nil {
    return nil, err
  }
  var lines []string
  for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
    trimmed := strings.TrimSpace(line)
    if trimmed != "" {
      lines = append(lines, trimmed)
    }
  }
  return lines, nil
}

func rewriteBFF(content string, bffDir string) (rewriteResult, error) {
  return rewriteBFFWithOptions(content, bffDir, rewriteOptions{})
}

func rewriteBFFWithOptions(content string, bffDir string, opts rewriteOptions) (rewriteResult, error) {
  normalized := strings.ReplaceAll(content, "\r\n", "\n")
  lines := strings.Split(normalized, "\n")

  // Pass 1: extract and remove Unity() blocks while materializing ordered source files.
  unities := make(map[string]unitySpec)
  var stripped []string

  for i := 0; i < len(lines); {
    m := unityHeaderRe.FindStringSubmatch(lines[i])
    if m == nil {
      stripped = append(stripped, lines[i])
      i++
      continue
    }

    name := m[2]
    blockEnd, err := findBlockEnd(lines, i+1)
    if err != nil {
      return rewriteResult{}, fmt.Errorf("Unity(%s): %w", name, err)
    }

    spec, err := parseUnityBlock(name, lines[i+1:blockEnd+1])
    if err != nil {
      return rewriteResult{}, fmt.Errorf("Unity(%s): %w", name, err)
    }

    unities[name] = spec
    i = blockEnd + 1
  }

  // Write each unity source file in the exact UnityInputFiles order emitted by CMake.
  expandedByName := make(map[string][]string, len(unities))
  writtenCount := 0
  isolatedVolatile := 0
  for name, spec := range unities {
    expanded, wrote, isolated, err := materializeUnity(spec, bffDir)
    if err != nil {
      return rewriteResult{}, fmt.Errorf("materialize Unity(%s): %w", name, err)
    }
    expandedByName[name] = expanded
    if wrote {
      writtenCount++
    }
    isolatedVolatile += isolated
  }

  // Pass 2: replace .CompilerInputUnity inside ObjectList() blocks and index owned .obj paths.
  var afterPass2 []string
  objListCount := 0
  objOwner := make(map[string]string)
  objFilesByList := make(map[string][]string)

  for i := 0; i < len(stripped); {
    m := objListStartRe.FindStringSubmatch(stripped[i])
    if m == nil {
      afterPass2 = append(afterPass2, stripped[i])
      i++
      continue
    }

    objListName := m[2]
    blockEnd, err := findBlockEnd(stripped, i+1)
    if err != nil {
      return rewriteResult{}, fmt.Errorf("ObjectList(%s) at line %d: %w", objListName, i+1, err)
    }

    rewritten, changed, err := rewriteObjectListBlock(stripped[i:blockEnd+1], expandedByName)
    if err != nil {
      return rewriteResult{}, err
    }
    if changed {
      objListCount++
    }

    recordOwnedObjects(objListName, rewritten, objOwner, objFilesByList)
    afterPass2 = append(afterPass2, rewritten...)
    i = blockEnd + 1
  }

  shardCount := opts.shardCount
  shardIndex := opts.shardIndex
  if shardCount <= 1 {
    shardCount = 1
    shardIndex = 1
  } else {
    if shardIndex < 1 || shardIndex > shardCount {
      return rewriteResult{}, fmt.Errorf("invalid shard-index %d for shard-count %d", shardIndex, shardCount)
    }
    opts.decoupleCompileLibs = true
  }

  // Analyze static Library and *-deps Alias relationships so compilation and Qt codegen
  // can wait only on upstream codegen products instead of upstream .lib archives.
  var graph compileDepsGraph
  if opts.decoupleCompileLibs {
    var err error
    graph, err = buildCompileDepsGraph(afterPass2)
    if err != nil {
      return rewriteResult{}, err
    }
  }

  var plan shardPlan
  if shardCount > 1 {
    var err error
    plan, err = buildShardPlan(afterPass2, graph, shardCount, shardIndex, opts.shardWeights)
    if err != nil {
      return rewriteResult{}, err
    }
  }

  // Pass 3: update Settings WorkerConnectionLimit, MSVC Compiler_C/Compiler_CXX ExtraFiles,
  // fix direct .obj refs in Exec()/Alias(), decouple compile-time static Library barriers,
  // stub remote Libraries on Primary when sharding, and count Library() blocks.
  var output []string
  fixedObjRefs := 0
  updatedMSVC := 0
  updatedSettings := 0
  compileDepsAliases := 0
  exportCodegenAliases := 0
  exportDepsAliases := 0
  decoupledDeps := 0
  decoupledExecs := 0
  wrappedAutogenExecs := 0
  lreleaseHits := 0
  lreleaseMisses := 0
  var lreleasePendingList []lreleasePending
  totalLibraries := 0
  stubbedRemoteLibs := 0

  for i := 0; i < len(afterPass2); {
    if opts.workerConnectionLimit > 0 && updatedSettings == 0 && settingsStartRe.MatchString(afterPass2[i]) {
      blockEnd, err := findBlockEnd(afterPass2, i+1)
      if err != nil {
        return rewriteResult{}, fmt.Errorf("Settings at line %d: %w", i+1, err)
      }
      rewritten := rewriteSettingsWorkerLimit(afterPass2[i:blockEnd+1], opts.workerConnectionLimit)
      updatedSettings++
      output = append(output, rewritten...)
      i = blockEnd + 1
      continue
    }

    if cm := compilerStartRe.FindStringSubmatch(afterPass2[i]); cm != nil {
      compName := cm[2]
      blockEnd, err := findBlockEnd(afterPass2, i+1)
      if err != nil {
        return rewriteResult{}, fmt.Errorf("Compiler(%s) at line %d: %w", compName, i+1, err)
      }
      if len(opts.msvcExtraFiles) > 0 && (compName == "Compiler_C" || compName == "Compiler_CXX") {
        rewritten, err := rewriteCompilerExtraFiles(afterPass2[i:blockEnd+1], opts.msvcExtraFiles)
        if err != nil {
          return rewriteResult{}, fmt.Errorf("Compiler(%s): %w", compName, err)
        }
        updatedMSVC++
        output = append(output, rewritten...)
      } else {
        output = append(output, afterPass2[i:blockEnd+1]...)
      }
      i = blockEnd + 1
      continue
    }

    if opts.decoupleCompileLibs && objListStartRe.MatchString(afterPass2[i]) {
      blockEnd, err := findBlockEnd(afterPass2, i+1)
      if err != nil {
        return rewriteResult{}, fmt.Errorf("ObjectList at line %d: %w", i+1, err)
      }
      rewritten, decoupled, err := decoupleObjectListPreBuildDeps(afterPass2[i:blockEnd+1], i, graph)
      if err != nil {
        return rewriteResult{}, err
      }
      decoupledDeps += decoupled
      output = append(output, rewritten...)
      i = blockEnd + 1
      continue
    }

    if lm := libraryStartRe.FindStringSubmatch(afterPass2[i]); lm != nil {
      libIndent := lm[1]
      libName := lm[2]
      totalLibraries++
      if opts.decoupleCompileLibs {
        blockEnd, err := findBlockEnd(afterPass2, i+1)
        if err != nil {
          return rewriteResult{}, fmt.Errorf("Library at line %d: %w", i+1, err)
        }
        // On Primary in multi-coordinator mode, replace remote-shard static libraries
        // with file-path Aliases so Phase 3 links the uploaded .lib files directly.
        if shardCount > 1 && shardIndex == 1 && plan.remoteLibs[libName] {
          libOut := plan.libOutput[libName]
          output = append(output, formatAliasBlock(libIndent, libName, []string{libOut})...)
          stubbedRemoteLibs++
          i = blockEnd + 1
          continue
        }
        rewritten, decoupled, err := decoupleObjectListPreBuildDeps(afterPass2[i:blockEnd+1], i, graph)
        if err != nil {
          return rewriteResult{}, err
        }
        decoupledDeps += decoupled
        output = append(output, rewritten...)
        i = blockEnd + 1
        continue
      }
      output = append(output, afterPass2[i])
      i++
      continue
    }

    if opts.decoupleCompileLibs && shardCount == 1 && (dllStartRe.MatchString(afterPass2[i]) || exeStartRe.MatchString(afterPass2[i])) {
      blockEnd, err := findBlockEnd(afterPass2, i+1)
      if err != nil {
        return rewriteResult{}, fmt.Errorf("Linker node at line %d: %w", i+1, err)
      }
      rewritten, decoupled, err := decoupleObjectListPreBuildDeps(afterPass2[i:blockEnd+1], i, graph)
      if err != nil {
        return rewriteResult{}, err
      }
      decoupledDeps += decoupled
      output = append(output, rewritten...)
      i = blockEnd + 1
      continue
    }

    if em := execStartRe.FindStringSubmatch(afterPass2[i]); em != nil {
      execName := em[2]
      blockEnd, err := findBlockEnd(afterPass2, i+1)
      if err != nil {
        return rewriteResult{}, fmt.Errorf("Exec at line %d: %w", i+1, err)
      }
      block := afterPass2[i : blockEnd+1]
      rewritten, fixed, err := rewriteExecBlock(block, objOwner)
      if err != nil {
        return rewriteResult{}, err
      }
      fixedObjRefs += fixed
      if opts.decoupleCompileLibs && (graph.codegenExecs[execName] || isAutogenExecBlock(rewritten)) {
        var decoupled int
        rewritten, decoupled, err = decoupleExecPreBuildLibs(rewritten, i, graph)
        if err != nil {
          return rewriteResult{}, err
        }
        decoupledDeps += decoupled
        decoupledExecs += decoupled
      }
      if opts.autogenCacheExe != "" {
        var wrapped bool
        rewritten, wrapped, err = wrapAutogenExecBlock(rewritten, bffDir, opts.autogenCacheExe)
        if err != nil {
          return rewriteResult{}, err
        }
        if wrapped {
          wrappedAutogenExecs++
        }
      }
      if opts.lreleaseCacheDir != "" {
        replaced, hit, pending, lrErr := tryCacheLreleaseExec(rewritten, execName, em[1], bffDir, opts.lreleaseCacheDir, opts.lreleaseVersion)
        if lrErr != nil {
          return rewriteResult{}, lrErr
        }
        if hit {
          lreleaseHits++
          output = append(output, replaced...)
          i = blockEnd + 1
          continue
        }
        if pending != nil {
          lreleaseMisses++
          lreleasePendingList = append(lreleasePendingList, *pending)
        }
      }
      output = append(output, rewritten...)
      i = blockEnd + 1
      continue
    }

    if am := aliasStartRe.FindStringSubmatch(afterPass2[i]); am != nil {
      aliasIndent := am[1]
      aliasName := am[2]
      blockEnd, err := findBlockEnd(afterPass2, i+1)
      if err != nil {
        return rewriteResult{}, fmt.Errorf("Alias at line %d: %w", i+1, err)
      }
      rewritten, fixed, err := rewriteAliasBlock(afterPass2[i:blockEnd+1], objOwner)
      if err != nil {
        return rewriteResult{}, err
      }
      fixedObjRefs += fixed
      if opts.decoupleCompileLibs && isAutogenAliasName(aliasName) {
        var decoupled int
        rewritten, decoupled, err = decoupleAliasTargetsLibs(rewritten, i, graph)
        if err != nil {
          return rewriteResult{}, err
        }
        decoupledDeps += decoupled
      }
      output = append(output, rewritten...)

      // Emit a filtered export-codegen alias after *-custom-commands when it mixes
      // private qmlcache/rcc codegen with exported metadata or generated headers.
      if opts.decoupleCompileLibs && graph.customCmdHasPrivate[aliasName] {
        exportTargets := graph.exportCodegenTargets[aliasName]
        if len(exportTargets) > 0 {
          output = append(output, formatAliasBlock(aliasIndent, exportCodegenAliasName(aliasName), exportTargets)...)
          exportCodegenAliases++
        }
      }

      // Emit a companion compile-only alias right after each *-deps alias that had
      // static Library entries so ObjectList blocks and downstream codegen can depend
      // on it without affecting linker dependencies on the original *-deps alias.
      if opts.decoupleCompileLibs && graph.depsHasLib[aliasName] {
        targets := graph.compileTargets[aliasName]
        if len(targets) > 0 {
          compileAliasName := compileDepsAliasName(aliasName)
          output = append(output, formatAliasBlock(aliasIndent, compileAliasName, targets)...)
          compileDepsAliases++
        }
      }

      // Emit a downstream-only export-deps alias whenever excluding private
      // qmlcache/rcc codegen produces a narrower dependency set for consumers.
      if opts.decoupleCompileLibs && graph.depsHasExport[aliasName] {
        targets := graph.exportTargets[aliasName]
        if len(targets) > 0 {
          exportAliasName := exportDepsAliasName(aliasName)
          output = append(output, formatAliasBlock(aliasIndent, exportAliasName, targets)...)
          exportDepsAliases++
        }
      }

      i = blockEnd + 1
      continue
    }

    output = append(output, afterPass2[i])
    i++
  }

  if shardCount > 1 {
    shardTargets, err := computeShardAliasTargets(output, plan, shardIndex)
    if err != nil {
      return rewriteResult{}, err
    }
    if len(shardTargets) > 0 {
      shardAliasName := fmt.Sprintf("shard_%d", shardIndex)
      output = append(output, formatAliasBlock("", shardAliasName, shardTargets)...)
    }
  }

  var phase3BFFContent string
  phase3Targets := 0
  if opts.emitPhase3BFF && shardCount > 1 && shardIndex == 1 {
    var err error
    phase3BFFContent, phase3Targets, err = buildPhase3LinkBFF(output, plan, objFilesByList)
    if err != nil {
      return rewriteResult{}, fmt.Errorf("build phase3 link BFF: %w", err)
    }
  }

  return rewriteResult{
    bffContent:           strings.Join(output, "\n"),
    phase3BFFContent:     phase3BFFContent,
    phase3Targets:        phase3Targets,
    unityCount:           len(unities),
    objectListCount:      objListCount,
    writtenFiles:         writtenCount,
    fixedObjRefs:         fixedObjRefs,
    updatedMSVC:          updatedMSVC,
    updatedSettings:      updatedSettings,
    compileDepsAliases:   compileDepsAliases,
    exportCodegenAliases: exportCodegenAliases,
    exportDepsAliases:    exportDepsAliases,
    decoupledDeps:        decoupledDeps,
    decoupledExecs:       decoupledExecs,
    wrappedAutogenExecs:  wrappedAutogenExecs,
    isolatedVolatile:     isolatedVolatile,
    lreleaseHits:         lreleaseHits,
    lreleaseMisses:       lreleaseMisses,
    lreleasePending:      lreleasePendingList,
    totalObjects:         len(objOwner),
    totalLibraries:       totalLibraries,
    shardLibs:            plan.ownLibs,
    shardLibOutputs:      plan.ownLibOutputs,
    stubbedRemoteLibs:    stubbedRemoteLibs,
  }, nil
}

func findBlockEnd(lines []string, openSearchStart int) (int, error) {
  depth := 0
  started := false

  for i := openSearchStart; i < len(lines); i++ {
    line := lines[i]
    var quote byte
    for j := 0; j < len(line); j++ {
      ch := line[j]
      if quote != 0 {
        if ch == '^' && j+1 < len(line) {
          j++
          continue
        }
        if ch == quote {
          quote = 0
        }
        continue
      }
      if ch == '\'' || ch == '"' {
        quote = ch
        continue
      }
      if ch == '{' {
        depth++
        started = true
      } else if ch == '}' {
        depth--
        if started && depth == 0 {
          return i, nil
        }
      }
    }
  }

  return -1, errors.New("unterminated block")
}

func parseUnityBlock(name string, blockLines []string) (unitySpec, error) {
  spec := unitySpec{name: name}

  for i := 0; i < len(blockLines); {
    line := blockLines[i]
    if sm := assignStrRe.FindStringSubmatch(line); sm != nil {
      if sm[1] == "UnityOutputPath" {
        spec.outputPath = sm[2]
      } else if sm[1] == "UnityOutputPattern" {
        spec.outputPattern = sm[2]
      }
      i++
      continue
    }

    if am := assignArrRe.FindStringSubmatch(line); am != nil {
      prop := am[2]
      items, endIdx, err := parseArray(blockLines, i)
      if err != nil {
        return unitySpec{}, fmt.Errorf("parse .%s: %w", prop, err)
      }
      if prop == "UnityInputFiles" {
        spec.inputFiles = items
      } else if prop == "UnityInputExcludedFiles" {
        spec.excludedFiles = items
      }
      i = endIdx + 1
      continue
    }

    i++
  }

  if spec.outputPath == "" || spec.outputPattern == "" {
    return unitySpec{}, errors.New("missing UnityOutputPath or UnityOutputPattern")
  }
  return spec, nil
}

func parseArray(lines []string, assignLineIdx int) ([]string, int, error) {
  var items []string
  inBraces := false

  for i := assignLineIdx; i < len(lines); i++ {
    line := lines[i]
    if !inBraces {
      if strings.Contains(line, "{") {
        inBraces = true
      } else {
        continue
      }
    }

    for _, m := range quotedItemRe.FindAllStringSubmatch(line, -1) {
      items = append(items, m[1])
    }

    if strings.Contains(line, "}") {
      return items, i, nil
    }
  }

  return nil, -1, errors.New("unterminated array")
}

func materializeUnity(spec unitySpec, bffDir string) ([]string, bool, int, error) {
  excludedSet := make(map[string]bool, len(spec.excludedFiles))
  baseCounts := make(map[string]int, len(spec.inputFiles)+len(spec.excludedFiles))
  for _, f := range spec.excludedFiles {
    excludedSet[f] = true
    baseCounts[strings.ToLower(pathBase(f))]++
  }
  for _, f := range spec.inputFiles {
    if !excludedSet[f] {
      baseCounts[strings.ToLower(pathBase(f))]++
    }
  }

  var activeInputs []string
  for _, f := range spec.inputFiles {
    if !excludedSet[f] {
      activeInputs = append(activeInputs, f)
    }
  }

  var included []string
  var isolated []string
  for _, f := range activeInputs {
    if len(activeInputs) > 1 && baseCounts[strings.ToLower(pathBase(f))] == 1 && sourceUsesVolatileMacro(f, bffDir) {
      isolated = append(isolated, f)
      continue
    }
    included = append(included, f)
  }

  var expanded []string
  wrote := false

  if len(included) > 0 {
    var buf bytes.Buffer
    buf.WriteString("// Generated in CMake target_sources order for FASTBuild\n")
    for _, f := range included {
      includePath := strings.ReplaceAll(f, "\\", "/")
      buf.WriteString("#include \"")
      buf.WriteString(includePath)
      buf.WriteString("\"\n")
    }

    diskDir := spec.outputPath
    if !filepath.IsAbs(diskDir) && !isWindowsAbs(diskDir) {
      diskDir = filepath.Join(bffDir, diskDir)
    }
    if err := os.MkdirAll(diskDir, 0755); err != nil {
      return nil, false, 0, err
    }

    diskPath := filepath.Join(diskDir, spec.outputPattern)
    newBytes := buf.Bytes()
    existing, err := os.ReadFile(diskPath)
    if err != nil || !bytes.Equal(existing, newBytes) {
      if err := os.WriteFile(diskPath, newBytes, 0644); err != nil {
        return nil, false, 0, err
      }
      wrote = true
    }

    bffFilePath := strings.TrimRight(spec.outputPath, "/\\") + "/" + spec.outputPattern
    expanded = append(expanded, bffFilePath)
  }

  // Keep volatile-macro and excluded files as standalone compilation inputs so
  // per-build timestamps do not poison the FASTBuild cache for the entire unity TU.
  for _, f := range isolated {
    expanded = append(expanded, f)
  }
  for _, f := range spec.excludedFiles {
    expanded = append(expanded, f)
  }

  return expanded, wrote, len(isolated), nil
}

func sourceUsesVolatileMacro(srcPath string, bffDir string) bool {
  diskPath := srcPath
  if !filepath.IsAbs(diskPath) && !isWindowsAbs(diskPath) {
    diskPath = filepath.Join(bffDir, diskPath)
  }
  raw, err := os.ReadFile(diskPath)
  if err != nil {
    return false
  }
  return volatileMacroRe.Match(raw)
}

func isWindowsAbs(p string) bool {
  if len(p) < 3 {
    return false
  }
  c := p[0]
  isLetter := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
  return isLetter && p[1] == ':' && (p[2] == '/' || p[2] == '\\')
}

func normObjKey(p string) string {
  p = strings.ReplaceAll(p, "\\", "/")
  for strings.Contains(p, "//") {
    p = strings.ReplaceAll(p, "//", "/")
  }
  return strings.ToLower(strings.TrimRight(p, "/"))
}

func pathBase(p string) string {
  p = strings.ReplaceAll(p, "\\", "/")
  idx := strings.LastIndexByte(p, '/')
  if idx < 0 {
    return p
  }
  return p[idx+1:]
}

func recordOwnedObjects(
  objListName string,
  blockLines []string,
  objOwner map[string]string,
  objFilesByList map[string][]string,
) {
  var outPath string
  var inputRoot string
  outExt := ".obj"
  keepBaseExt := false
  var inputFiles []string

  for i := 0; i < len(blockLines); {
    line := blockLines[i]
    if sm := assignStrRe.FindStringSubmatch(line); sm != nil {
      if sm[1] == "CompilerOutputPath" {
        outPath = sm[2]
      } else if sm[1] == "CompilerOutputExtension" {
        outExt = sm[2]
      } else if sm[1] == "CompilerInputFilesRoot" {
        inputRoot = sm[2]
      }
      i++
      continue
    }
    if bm := assignBoolRe.FindStringSubmatch(line); bm != nil {
      if bm[1] == "CompilerOutputKeepBaseExtension" {
        keepBaseExt = bm[2] == "true"
      }
      i++
      continue
    }
    if am := assignArrRe.FindStringSubmatch(line); am != nil && am[2] == "CompilerInputFiles" {
      items, endIdx, err := parseArray(blockLines, i)
      if err == nil {
        inputFiles = append(inputFiles, items...)
        i = endIdx + 1
        continue
      }
    }
    i++
  }

  if outPath == "" || len(inputFiles) == 0 {
    return
  }

  normRoot := ""
  if inputRoot != "" {
    normRoot = strings.TrimRight(strings.ReplaceAll(inputRoot, "\\", "/"), "/") + "/"
  }

  for _, src := range inputFiles {
    rel := pathBase(src)
    if normRoot != "" {
      srcSlash := strings.ReplaceAll(src, "\\", "/")
      if len(srcSlash) > len(normRoot) && strings.EqualFold(srcSlash[:len(normRoot)], normRoot) {
        rel = srcSlash[len(normRoot):]
      }
    }
    if !keepBaseExt {
      slashIdx := strings.LastIndexByte(rel, '/')
      dot := strings.LastIndexByte(rel, '.')
      if dot > slashIdx {
        rel = rel[:dot]
      }
    }
    objPath := strings.TrimRight(outPath, "/\\") + "/" + rel + outExt
    objOwner[normObjKey(objPath)] = objListName
    objFilesByList[objListName] = append(objFilesByList[objListName], objPath)
  }
}

func rewriteObjectListBlock(blockLines []string, expandedByName map[string][]string) ([]string, bool, error) {
  var unityNames []string
  var existingFiles []string
  var unityIndent string
  hasUnity := false
  hasFiles := false
  insertPos := -1

  var kept []string

  for i := 0; i < len(blockLines); {
    line := blockLines[i]
    am := assignArrRe.FindStringSubmatch(line)
    if am != nil && (am[2] == "CompilerInputUnity" || am[2] == "CompilerInputFiles") {
      prop := am[2]
      items, endIdx, err := parseArray(blockLines, i)
      if err != nil {
        return nil, false, fmt.Errorf("parse .%s: %w", prop, err)
      }
      if prop == "CompilerInputUnity" {
        hasUnity = true
        unityIndent = am[1]
        unityNames = append(unityNames, items...)
        if insertPos < 0 {
          insertPos = len(kept)
        }
      } else {
        hasFiles = true
        if unityIndent == "" {
          unityIndent = am[1]
        }
        existingFiles = append(existingFiles, items...)
        if insertPos < 0 {
          insertPos = len(kept)
        }
      }
      i = endIdx + 1
      continue
    }

    kept = append(kept, line)
    i++
  }

  if !hasUnity {
    return blockLines, false, nil
  }

  merged := make([]string, 0, len(unityNames)+len(existingFiles))
  seen := make(map[string]bool)
  for _, name := range unityNames {
    files, ok := expandedByName[name]
    if !ok {
      return nil, false, fmt.Errorf("unknown Unity node %q referenced in ObjectList", name)
    }
    for _, f := range files {
      if !seen[f] {
        seen[f] = true
        merged = append(merged, f)
      }
    }
  }
  for _, f := range existingFiles {
    if !seen[f] {
      seen[f] = true
      merged = append(merged, f)
    }
  }

  arrayLines := formatBFFArray(unityIndent, "CompilerInputFiles", merged)
  if !hasFiles && insertPos < 0 {
    insertPos = len(kept) - 1
  }

  result := make([]string, 0, len(kept)+len(arrayLines))
  result = append(result, kept[:insertPos]...)
  result = append(result, arrayLines...)
  result = append(result, kept[insertPos:]...)
  return result, true, nil
}

func rewriteExecBlock(blockLines []string, objOwner map[string]string) ([]string, int, error) {
  var preBuildDeps []string
  var execInputs []string
  var preIndent string
  var execIndent string
  hasPreBuild := false
  hasExecInput := false
  preInsertPos := -1
  execInsertPos := -1

  var kept []string

  for i := 0; i < len(blockLines); {
    line := blockLines[i]
    am := assignArrRe.FindStringSubmatch(line)
    if am != nil && (am[2] == "PreBuildDependencies" || am[2] == "ExecInput") {
      prop := am[2]
      items, endIdx, err := parseArray(blockLines, i)
      if err != nil {
        return nil, 0, fmt.Errorf("parse .%s: %w", prop, err)
      }
      if prop == "PreBuildDependencies" {
        hasPreBuild = true
        preIndent = am[1]
        preBuildDeps = append(preBuildDeps, items...)
        if preInsertPos < 0 {
          preInsertPos = len(kept)
        }
      } else {
        hasExecInput = true
        execIndent = am[1]
        execInputs = append(execInputs, items...)
        if execInsertPos < 0 {
          execInsertPos = len(kept)
        }
      }
      i = endIdx + 1
      continue
    }

    kept = append(kept, line)
    i++
  }

  if !hasPreBuild && !hasExecInput {
    return blockLines, 0, nil
  }

  fixed := 0
  var newPre []string
  preSeen := make(map[string]bool)
  addPre := func(v string) {
    if !preSeen[v] {
      preSeen[v] = true
      newPre = append(newPre, v)
    }
  }

  for _, item := range preBuildDeps {
    if owner, ok := objOwner[normObjKey(item)]; ok {
      addPre(owner)
      fixed++
    } else {
      addPre(item)
    }
  }

  var newInputs []string
  for _, item := range execInputs {
    if owner, ok := objOwner[normObjKey(item)]; ok {
      addPre(owner)
      fixed++
    } else {
      newInputs = append(newInputs, item)
    }
  }

  if fixed == 0 {
    return blockLines, 0, nil
  }

  if preIndent == "" {
    preIndent = execIndent
  }
  if preInsertPos < 0 {
    // Insert right after the opening '{' of Exec().
    preInsertPos = 2
    if preInsertPos > len(kept) {
      preInsertPos = len(kept)
    }
  }

  var result []string
  for idx := 0; idx <= len(kept); idx++ {
    if idx == preInsertPos && len(newPre) > 0 {
      result = append(result, formatBFFArray(preIndent, "PreBuildDependencies", newPre)...)
    }
    if hasExecInput && idx == execInsertPos && len(newInputs) > 0 {
      result = append(result, formatBFFArray(execIndent, "ExecInput", newInputs)...)
    }
    if idx < len(kept) {
      result = append(result, kept[idx])
    }
  }

  return result, fixed, nil
}

func rewriteAliasBlock(blockLines []string, objOwner map[string]string) ([]string, int, error) {
  var targets []string
  var indent string
  insertPos := -1
  hasTargets := false
  var kept []string

  for i := 0; i < len(blockLines); {
    line := blockLines[i]
    am := assignArrRe.FindStringSubmatch(line)
    if am != nil && am[2] == "Targets" {
      items, endIdx, err := parseArray(blockLines, i)
      if err != nil {
        return nil, 0, fmt.Errorf("parse .Targets: %w", err)
      }
      hasTargets = true
      indent = am[1]
      targets = append(targets, items...)
      if insertPos < 0 {
        insertPos = len(kept)
      }
      i = endIdx + 1
      continue
    }
    kept = append(kept, line)
    i++
  }

  if !hasTargets {
    return blockLines, 0, nil
  }

  fixed := 0
  var newTargets []string
  seen := make(map[string]bool)
  for _, item := range targets {
    resolved := item
    if owner, ok := objOwner[normObjKey(item)]; ok {
      resolved = owner
      fixed++
    }
    if !seen[resolved] {
      seen[resolved] = true
      newTargets = append(newTargets, resolved)
    }
  }

  if fixed == 0 {
    return blockLines, 0, nil
  }

  arrayLines := formatBFFArray(indent, "Targets", newTargets)
  result := make([]string, 0, len(kept)+len(arrayLines))
  result = append(result, kept[:insertPos]...)
  result = append(result, arrayLines...)
  result = append(result, kept[insertPos:]...)
  return result, fixed, nil
}

type compileDepsGraph struct {
  libraryLine           map[string]int
  defLine               map[string]int
  depsHasLib            map[string]bool
  depsHasExport         map[string]bool
  customCmdHasPrivate   map[string]bool
  customCmdPrivateCount map[string]int
  codegenExecs          map[string]bool
  compileTargets        map[string][]string
  exportCodegenTargets  map[string][]string
  exportTargets         map[string][]string
  libCompileDeps        map[string][]string
}

func compileDepsAliasName(depsAlias string) string {
  return strings.TrimSuffix(depsAlias, "-deps") + "-compile-deps"
}

func exportDepsAliasName(depsAlias string) string {
  return strings.TrimSuffix(depsAlias, "-deps") + "-export-deps"
}

func exportCodegenAliasName(customCmdAlias string) string {
  return strings.TrimSuffix(customCmdAlias, "-custom-commands") + "-export-codegen"
}

func isPrivateLibraryExecOutput(out string) bool {
  norm := strings.ToLower(strings.ReplaceAll(out, "\\", "/"))
  if strings.Contains(norm, "/.rcc/qmlcache/") {
    return true
  }
  base := pathBase(norm)
  if strings.HasPrefix(base, "qrc_") && strings.HasSuffix(base, ".cpp") && !strings.HasSuffix(base, "tmp.cpp") {
    return true
  }
  return false
}

func isCodegenAliasName(name string) bool {
  return isAutogenAliasName(name) ||
    strings.HasSuffix(name, "-custom-commands") ||
    strings.HasSuffix(name, "-pre-build")
}

func equalStringSlices(a []string, b []string) bool {
  if len(a) != len(b) {
    return false
  }
  for i := range a {
    if a[i] != b[i] {
      return false
    }
  }
  return true
}

func parseAliasTargetsFromBlock(blockLines []string) ([]string, error) {
  var targets []string
  for i := 0; i < len(blockLines); {
    am := assignArrRe.FindStringSubmatch(blockLines[i])
    if am != nil && am[2] == "Targets" {
      items, endIdx, err := parseArray(blockLines, i)
      if err != nil {
        return nil, fmt.Errorf("parse .Targets: %w", err)
      }
      targets = append(targets, items...)
      i = endIdx + 1
      continue
    }
    i++
  }
  return targets, nil
}

func parseStringPropFromBlock(blockLines []string, prop string) string {
  for _, line := range blockLines {
    if sm := assignStrRe.FindStringSubmatch(line); sm != nil && sm[1] == prop {
      return sm[2]
    }
  }
  return ""
}

func parseArrayPropFromBlock(blockLines []string, prop string) ([]string, error) {
  var items []string
  for i := 0; i < len(blockLines); {
    am := assignArrRe.FindStringSubmatch(blockLines[i])
    if am != nil && am[2] == prop {
      parsed, endIdx, err := parseArray(blockLines, i)
      if err != nil {
        return nil, fmt.Errorf("parse .%s: %w", prop, err)
      }
      items = append(items, parsed...)
      i = endIdx + 1
      continue
    }
    i++
  }
  return items, nil
}

// buildCompileDepsGraph computes transitive compile-only dependency lists for every
// *-deps Alias and static Library so C++ compilation and Qt autogen wait only on
// upstream codegen products instead of upstream static library archiving, while
// keeping private qmlcachegen/rcc codegen local to its owning library.
func buildCompileDepsGraph(lines []string) (compileDepsGraph, error) {
  graph := compileDepsGraph{
    libraryLine:           make(map[string]int),
    defLine:               make(map[string]int),
    depsHasLib:            make(map[string]bool),
    depsHasExport:         make(map[string]bool),
    customCmdHasPrivate:   make(map[string]bool),
    customCmdPrivateCount: make(map[string]int),
    codegenExecs:          make(map[string]bool),
    compileTargets:        make(map[string][]string),
    exportCodegenTargets:  make(map[string][]string),
    exportTargets:         make(map[string][]string),
    libCompileDeps:        make(map[string][]string),
  }

  var libraryOrder []string
  var depsAliasOrder []string
  var customCmdOrder []string
  depsAliasTargets := make(map[string][]string)
  customCmdTargets := make(map[string][]string)
  isPrivateExec := make(map[string]bool)

  for i := 0; i < len(lines); {
    if lm := libraryStartRe.FindStringSubmatch(lines[i]); lm != nil {
      name := lm[2]
      if _, exists := graph.libraryLine[name]; !exists {
        graph.libraryLine[name] = i
        libraryOrder = append(libraryOrder, name)
      }
      i++
      continue
    }

    if em := execStartRe.FindStringSubmatch(lines[i]); em != nil {
      name := em[2]
      blockEnd, err := findBlockEnd(lines, i+1)
      if err != nil {
        return compileDepsGraph{}, fmt.Errorf("Exec(%s) at line %d: %w", name, i+1, err)
      }
      if name != "" {
        if _, exists := graph.defLine[name]; !exists {
          graph.defLine[name] = i
        }
        execOut := parseStringPropFromBlock(lines[i:blockEnd+1], "ExecOutput")
        if isPrivateLibraryExecOutput(execOut) {
          isPrivateExec[name] = true
        }
      }
      i = blockEnd + 1
      continue
    }

    if am := aliasStartRe.FindStringSubmatch(lines[i]); am != nil {
      name := am[2]
      blockEnd, err := findBlockEnd(lines, i+1)
      if err != nil {
        return compileDepsGraph{}, fmt.Errorf("Alias(%s) at line %d: %w", name, i+1, err)
      }
      if _, exists := graph.defLine[name]; !exists {
        graph.defLine[name] = i
      }
      isDeps := strings.HasSuffix(name, "-deps")
      isCustomCmd := strings.HasSuffix(name, "-custom-commands")
      isCodegen := isCodegenAliasName(name)
      if isDeps || isCodegen {
        targets, err := parseAliasTargetsFromBlock(lines[i : blockEnd+1])
        if err != nil {
          return compileDepsGraph{}, fmt.Errorf("Alias(%s): %w", name, err)
        }
        if isDeps {
          depsAliasOrder = append(depsAliasOrder, name)
          depsAliasTargets[name] = targets
        }
        if isCustomCmd {
          customCmdOrder = append(customCmdOrder, name)
          customCmdTargets[name] = targets
        }
        if isCodegen {
          for _, target := range targets {
            graph.codegenExecs[target] = true
          }
        }
      }
      i = blockEnd + 1
      continue
    }

    i++
  }

  // Classify *-custom-commands aliases so downstream targets skip private qmlcache/rcc steps.
  for _, ccName := range customCmdOrder {
    var exported []string
    privateCount := 0
    for _, target := range customCmdTargets[ccName] {
      if isPrivateExec[target] {
        privateCount++
      } else {
        exported = append(exported, target)
      }
    }
    if privateCount > 0 {
      graph.customCmdHasPrivate[ccName] = true
      graph.customCmdPrivateCount[ccName] = privateCount
      graph.exportCodegenTargets[ccName] = exported
      if len(exported) > 0 {
        graph.defLine[exportCodegenAliasName(ccName)] = graph.defLine[ccName]
      }
    }
  }

  for _, depsName := range depsAliasOrder {
    for _, item := range depsAliasTargets[depsName] {
      if _, isLib := graph.libraryLine[item]; isLib {
        graph.depsHasLib[depsName] = true
        // Companion *-compile-deps aliases are emitted directly after *-deps.
        graph.defLine[compileDepsAliasName(depsName)] = graph.defLine[depsName]
        break
      }
    }
  }

  // Propagate transitive non-Library codegen dependencies across static Library chains.
  maxIters := len(libraryOrder) + len(depsAliasOrder) + 2
  for iter := 0; iter < maxIters; iter++ {
    changed := false

    for _, depsName := range depsAliasOrder {
      aliasPos := graph.defLine[depsName]
      var resolved []string
      seen := make(map[string]bool)
      add := func(name string) {
        if !seen[name] {
          seen[name] = true
          resolved = append(resolved, name)
        }
      }

      for _, item := range depsAliasTargets[depsName] {
        if _, isLib := graph.libraryLine[item]; !isLib {
          add(item)
          continue
        }
        for _, dep := range graph.libCompileDeps[item] {
          if pos, ok := graph.defLine[dep]; ok && pos < aliasPos {
            add(dep)
          }
        }
      }

      var exported []string
      expSeen := make(map[string]bool)
      addExport := func(name string) {
        if !expSeen[name] {
          expSeen[name] = true
          exported = append(exported, name)
        }
      }
      for _, item := range resolved {
        if isPrivateExec[item] {
          continue
        }
        if graph.customCmdHasPrivate[item] {
          if len(graph.exportCodegenTargets[item]) > 0 {
            addExport(exportCodegenAliasName(item))
          }
          continue
        }
        addExport(item)
      }

      if !equalStringSlices(graph.compileTargets[depsName], resolved) {
        graph.compileTargets[depsName] = resolved
        changed = true
      }

      hasExportDiff := !equalStringSlices(resolved, exported)
      if graph.depsHasExport[depsName] != hasExportDiff {
        graph.depsHasExport[depsName] = hasExportDiff
        if hasExportDiff {
          graph.defLine[exportDepsAliasName(depsName)] = graph.defLine[depsName]
        }
        changed = true
      }
      if !equalStringSlices(graph.exportTargets[depsName], exported) {
        graph.exportTargets[depsName] = exported
        changed = true
      }
    }

    for _, libName := range libraryOrder {
      libPos := graph.libraryLine[libName]
      var deps []string
      seen := make(map[string]bool)
      add := func(name string) {
        if seen[name] {
          return
        }
        pos, ok := graph.defLine[name]
        if !ok || pos >= libPos {
          return
        }
        seen[name] = true
        deps = append(deps, name)
      }

      depsAlias := libName + "-deps"
      if graph.depsHasExport[depsAlias] {
        if len(graph.exportTargets[depsAlias]) > 0 {
          add(exportDepsAliasName(depsAlias))
        }
      } else if targets, ok := graph.compileTargets[depsAlias]; ok && len(targets) > 0 {
        if graph.depsHasLib[depsAlias] {
          add(compileDepsAliasName(depsAlias))
        } else {
          add(depsAlias)
        }
      }
      for _, suffix := range []string{
        "_autogen",
        "_automoc_json_extraction",
        "_qmltyperegistration",
        "-pre-build",
      } {
        add(libName + suffix)
      }
      customAlias := libName + "-custom-commands"
      if graph.customCmdHasPrivate[customAlias] {
        if len(graph.exportCodegenTargets[customAlias]) > 0 {
          add(exportCodegenAliasName(customAlias))
        }
      } else {
        add(customAlias)
      }

      if !equalStringSlices(graph.libCompileDeps[libName], deps) {
        graph.libCompileDeps[libName] = deps
        changed = true
      }
    }

    if !changed {
      break
    }
  }

  return graph, nil
}

type shardPlan struct {
  ownerShard      map[string]int
  remoteLibs      map[string]bool
  libOutput       map[string]string
  ownLibs         []string
  ownLibOutputs   []string
  nonLibObjLists  []string
  allTargets      []string
}

type weightedLib struct {
  name   string
  weight int
}

// buildShardPlan deterministically partitions static Library targets across 1..shardCount
// using weighted Longest Processing Time scheduling scaled by coordinator speed weights.
func buildShardPlan(
  lines []string,
  graph compileDepsGraph,
  shardCount int,
  shardIndex int,
  shardWeights []float64,
) (shardPlan, error) {
  objListFileCount := make(map[string]int)
  var objListOrder []string
  libOutput := make(map[string]string)
  libInputs := make(map[string][]string)
  var libOrder []string
  var allTargets []string

  for i := 0; i < len(lines); {
    if om := objListStartRe.FindStringSubmatch(lines[i]); om != nil {
      name := om[2]
      blockEnd, err := findBlockEnd(lines, i+1)
      if err != nil {
        return shardPlan{}, fmt.Errorf("ObjectList(%s) at line %d: %w", name, i+1, err)
      }
      files, err := parseArrayPropFromBlock(lines[i:blockEnd+1], "CompilerInputFiles")
      if err != nil {
        return shardPlan{}, fmt.Errorf("ObjectList(%s): %w", name, err)
      }
      if _, exists := objListFileCount[name]; !exists {
        objListOrder = append(objListOrder, name)
      }
      objListFileCount[name] = len(files)
      i = blockEnd + 1
      continue
    }

    if lm := libraryStartRe.FindStringSubmatch(lines[i]); lm != nil {
      name := lm[2]
      blockEnd, err := findBlockEnd(lines, i+1)
      if err != nil {
        return shardPlan{}, fmt.Errorf("Library(%s) at line %d: %w", name, i+1, err)
      }
      block := lines[i : blockEnd+1]
      outPath := parseStringPropFromBlock(block, "LibrarianOutput")
      inputs, err := parseArrayPropFromBlock(block, "LibrarianAdditionalInputs")
      if err != nil {
        return shardPlan{}, fmt.Errorf("Library(%s): %w", name, err)
      }
      if _, exists := libOutput[name]; !exists {
        libOrder = append(libOrder, name)
      }
      libOutput[name] = outPath
      libInputs[name] = inputs
      i = blockEnd + 1
      continue
    }

    if am := aliasStartRe.FindStringSubmatch(lines[i]); am != nil && am[2] == "all" {
      blockEnd, err := findBlockEnd(lines, i+1)
      if err != nil {
        return shardPlan{}, fmt.Errorf("Alias(all) at line %d: %w", i+1, err)
      }
      targets, err := parseAliasTargetsFromBlock(lines[i : blockEnd+1])
      if err != nil {
        return shardPlan{}, err
      }
      allTargets = targets
      i = blockEnd + 1
      continue
    }

    i++
  }

  // Mark every ObjectList owned by a static Library so remaining ObjectLists
  // (executable sources, Qt QML *_init / *_resources_* OBJECT libraries) are
  // accurately priced into Primary's fixed Phase 1 load.
  ownedByStaticLib := make(map[string]bool)
  for _, libName := range libOrder {
    for _, inp := range libInputs[libName] {
      if _, isObjList := objListFileCount[inp]; isObjList {
        ownedByStaticLib[inp] = true
      }
    }
  }

  var nonLibObjLists []string
  nonLibObjCount := 0
  for _, objName := range objListOrder {
    if !ownedByStaticLib[objName] {
      nonLibObjLists = append(nonLibObjLists, objName)
      nonLibObjCount += objListFileCount[objName]
    }
  }

  capacities := make([]float64, shardCount)
  for s := 0; s < shardCount; s++ {
    if s < len(shardWeights) && shardWeights[s] > 0 {
      capacities[s] = shardWeights[s]
    } else {
      capacities[s] = 1.0
    }
  }

  loads := make([]float64, shardCount)
  if nonLibObjCount > 0 {
    // Primary runs both non-library OBJECT targets (~195) and app-level QML/autogen Execs;
    // weighting at 1.6x keeps Primary and Secondary Phase 1 wall times balanced.
    loads[0] = float64(nonLibObjCount) * 1.6
  }

  ownerShard := make(map[string]int, len(libOrder))
  var shardable []weightedLib
  for _, libName := range libOrder {
    if libOutput[libName] == "" {
      // Static libraries without an explicit output path stay on Primary.
      ownerShard[libName] = 1
      continue
    }
    objCount := 0
    for _, inp := range libInputs[libName] {
      if cnt, ok := objListFileCount[inp]; ok {
        objCount += cnt
      } else if strings.HasSuffix(strings.ToLower(inp), ".obj") {
        objCount++
      }
    }
    privExecs := graph.customCmdPrivateCount[libName+"-custom-commands"]
    weight := 2*objCount + privExecs + 1
    shardable = append(shardable, weightedLib{name: libName, weight: weight})
  }

  sort.Slice(shardable, func(i int, j int) bool {
    if shardable[i].weight != shardable[j].weight {
      return shardable[i].weight > shardable[j].weight
    }
    return shardable[i].name < shardable[j].name
  })

  for _, item := range shardable {
    bestShard := 0
    bestRatio := (loads[0] + float64(item.weight)) / capacities[0]
    for s := 1; s < shardCount; s++ {
      ratio := (loads[s] + float64(item.weight)) / capacities[s]
      if ratio < bestRatio {
        bestRatio = ratio
        bestShard = s
      }
    }
    loads[bestShard] += float64(item.weight)
    ownerShard[item.name] = bestShard + 1
  }

  remoteLibs := make(map[string]bool)
  var ownLibs []string
  var ownLibOutputs []string
  for _, libName := range libOrder {
    owner := ownerShard[libName]
    if owner == shardIndex {
      ownLibs = append(ownLibs, libName)
      if outPath := libOutput[libName]; outPath != "" {
        ownLibOutputs = append(ownLibOutputs, outPath)
      }
    } else {
      remoteLibs[libName] = true
    }
  }

  return shardPlan{
    ownerShard:     ownerShard,
    remoteLibs:     remoteLibs,
    libOutput:      libOutput,
    ownLibs:        ownLibs,
    ownLibOutputs:  ownLibOutputs,
    nonLibObjLists: nonLibObjLists,
    allTargets:     allTargets,
  }, nil
}

// computeShardAliasTargets builds the exact target list for Alias('shard_S').
// On Secondary shards it builds only that shard's static libraries.
// On Primary it builds Shard 1 libraries plus non-Library ObjectLists and any
// targets in Alias('all') that do not transitively depend on a remote-shard library.
func computeShardAliasTargets(outputLines []string, plan shardPlan, shardIndex int) ([]string, error) {
  if shardIndex > 1 {
    return append([]string(nil), plan.ownLibs...), nil
  }

  depsByNode := make(map[string][]string)
  remoteLibOutputs := make(map[string]bool, len(plan.remoteLibs))
  for libName := range plan.remoteLibs {
    if outPath := plan.libOutput[libName]; outPath != "" {
      remoteLibOutputs[normObjKey(outPath)] = true
    }
  }

  for i := 0; i < len(outputLines); {
    var nodeNames []string
    var props []string
    isLinker := false

    if am := aliasStartRe.FindStringSubmatch(outputLines[i]); am != nil {
      nodeNames = []string{am[2]}
      props = []string{"Targets"}
    } else if om := objListStartRe.FindStringSubmatch(outputLines[i]); om != nil {
      nodeNames = []string{om[2]}
      props = []string{"PreBuildDependencies"}
    } else if lm := libraryStartRe.FindStringSubmatch(outputLines[i]); lm != nil {
      nodeNames = []string{lm[2]}
      props = []string{"PreBuildDependencies", "LibrarianAdditionalInputs"}
    } else if dm := dllStartRe.FindStringSubmatch(outputLines[i]); dm != nil {
      isLinker = true
      if dm[2] != "" {
        nodeNames = append(nodeNames, dm[2])
      }
      props = []string{"PreBuildDependencies", "Libraries", "Libraries2"}
    } else if xm := exeStartRe.FindStringSubmatch(outputLines[i]); xm != nil {
      isLinker = true
      if xm[2] != "" {
        nodeNames = append(nodeNames, xm[2])
      }
      props = []string{"PreBuildDependencies", "Libraries", "Libraries2"}
    } else if em := execStartRe.FindStringSubmatch(outputLines[i]); em != nil && em[2] != "" {
      nodeNames = []string{em[2]}
      props = []string{"PreBuildDependencies", "ExecInput"}
    } else {
      i++
      continue
    }

    blockEnd, err := findBlockEnd(outputLines, i+1)
    if err != nil {
      return nil, fmt.Errorf("node at line %d: %w", i+1, err)
    }
    block := outputLines[i : blockEnd+1]

    if isLinker {
      // CMake FASTBuild emits unnamed Executable()/DLL() blocks keyed by .LinkerOutput.
      if outPath := parseStringPropFromBlock(block, "LinkerOutput"); outPath != "" {
        nodeNames = append(nodeNames, outPath, normObjKey(outPath))
      }
    }

    var deps []string
    for _, prop := range props {
      items, err := parseArrayPropFromBlock(block, prop)
      if err != nil {
        return nil, err
      }
      deps = append(deps, items...)
    }
    for _, name := range nodeNames {
      depsByNode[name] = append(depsByNode[name], deps...)
    }
    i = blockEnd + 1
  }

  memo := make(map[string]bool)
  visiting := make(map[string]bool)
  var reachesRemote func(name string) bool
  reachesRemote = func(name string) bool {
    if plan.remoteLibs[name] || remoteLibOutputs[normObjKey(name)] {
      return true
    }
    if val, ok := memo[name]; ok {
      return val
    }
    if visiting[name] {
      return false
    }
    visiting[name] = true
    found := false
    deps := depsByNode[name]
    if len(deps) == 0 {
      deps = depsByNode[normObjKey(name)]
    }
    for _, dep := range deps {
      if reachesRemote(dep) {
        found = true
        break
      }
    }
    visiting[name] = false
    memo[name] = found
    return found
  }

  var targets []string
  seen := make(map[string]bool)
  addTarget := func(name string) {
    if !seen[name] && !reachesRemote(name) {
      seen[name] = true
      targets = append(targets, name)
    }
  }

  for _, libName := range plan.ownLibs {
    addTarget(libName)
  }
  for _, objList := range plan.nonLibObjLists {
    addTarget(objList)
  }
  for _, t := range plan.allTargets {
    addTarget(t)
  }

  return targets, nil
}

func isAutogenAliasName(name string) bool {
  return strings.HasSuffix(name, "_autogen_timestamp_deps") ||
    strings.HasSuffix(name, "_autogen") ||
    strings.HasSuffix(name, "_automoc_json_extraction") ||
    strings.HasSuffix(name, "_qmltyperegistration")
}

func isAutogenExecBlock(blockLines []string) bool {
  for _, line := range blockLines {
    if strings.Contains(line, "cmake_autogen") ||
      strings.Contains(line, "_autogen_timestamp_deps") ||
      strings.Contains(line, "metatypes.json") ||
      strings.Contains(line, ".qmltypes") ||
      strings.Contains(line, "qmltyperegistrar") ||
      strings.Contains(line, "qmlcachegen") {
      return true
    }
  }
  return false
}

func decoupleObjectListPreBuildDeps(
  blockLines []string,
  blockLine int,
  graph compileDepsGraph,
) ([]string, int, error) {
  var preBuildDeps []string
  var indent string
  insertPos := -1
  hasPreBuild := false
  var kept []string

  for i := 0; i < len(blockLines); {
    line := blockLines[i]
    am := assignArrRe.FindStringSubmatch(line)
    if am != nil && am[2] == "PreBuildDependencies" {
      items, endIdx, err := parseArray(blockLines, i)
      if err != nil {
        return nil, 0, fmt.Errorf("parse .PreBuildDependencies: %w", err)
      }
      hasPreBuild = true
      indent = am[1]
      preBuildDeps = append(preBuildDeps, items...)
      if insertPos < 0 {
        insertPos = len(kept)
      }
      i = endIdx + 1
      continue
    }
    kept = append(kept, line)
    i++
  }

  if !hasPreBuild {
    return blockLines, 0, nil
  }

  var newDeps []string
  seen := make(map[string]bool)
  addDep := func(v string) {
    if !seen[v] {
      seen[v] = true
      newDeps = append(newDeps, v)
    }
  }

  decoupled := 0
  for _, item := range preBuildDeps {
    if graph.depsHasLib[item] {
      if len(graph.compileTargets[item]) > 0 {
        compileAlias := compileDepsAliasName(item)
        if pos, ok := graph.defLine[compileAlias]; ok && pos < blockLine {
          addDep(compileAlias)
        }
      }
      decoupled++
      continue
    }

    if _, isLib := graph.libraryLine[item]; isLib {
      for _, dep := range graph.libCompileDeps[item] {
        if pos, ok := graph.defLine[dep]; ok && pos < blockLine {
          addDep(dep)
        }
      }
      decoupled++
      continue
    }

    addDep(item)
  }

  if decoupled == 0 {
    return blockLines, 0, nil
  }

  if len(newDeps) == 0 {
    return kept, decoupled, nil
  }

  arrayLines := formatBFFArray(indent, "PreBuildDependencies", newDeps)
  result := make([]string, 0, len(kept)+len(arrayLines))
  result = append(result, kept[:insertPos]...)
  result = append(result, arrayLines...)
  result = append(result, kept[insertPos:]...)
  return result, decoupled, nil
}

func decoupleAliasTargetsLibs(
  blockLines []string,
  blockLine int,
  graph compileDepsGraph,
) ([]string, int, error) {
  var targets []string
  var indent string
  insertPos := -1
  hasTargets := false
  var kept []string

  for i := 0; i < len(blockLines); {
    line := blockLines[i]
    am := assignArrRe.FindStringSubmatch(line)
    if am != nil && am[2] == "Targets" {
      items, endIdx, err := parseArray(blockLines, i)
      if err != nil {
        return nil, 0, fmt.Errorf("parse .Targets: %w", err)
      }
      hasTargets = true
      indent = am[1]
      targets = append(targets, items...)
      if insertPos < 0 {
        insertPos = len(kept)
      }
      i = endIdx + 1
      continue
    }
    kept = append(kept, line)
    i++
  }

  if !hasTargets {
    return blockLines, 0, nil
  }

  var newTargets []string
  seen := make(map[string]bool)
  addTarget := func(v string) {
    if !seen[v] {
      seen[v] = true
      newTargets = append(newTargets, v)
    }
  }

  decoupled := 0
  for _, item := range targets {
    if _, isLib := graph.libraryLine[item]; !isLib {
      addTarget(item)
      continue
    }
    for _, dep := range graph.libCompileDeps[item] {
      if pos, ok := graph.defLine[dep]; ok && pos < blockLine {
        addTarget(dep)
      }
    }
    decoupled++
  }

  // Keep the original block if decoupling would leave an empty Alias (invalid in FASTBuild).
  if decoupled == 0 || len(newTargets) == 0 {
    return blockLines, 0, nil
  }

  arrayLines := formatBFFArray(indent, "Targets", newTargets)
  result := make([]string, 0, len(kept)+len(arrayLines))
  result = append(result, kept[:insertPos]...)
  result = append(result, arrayLines...)
  result = append(result, kept[insertPos:]...)
  return result, decoupled, nil
}

func decoupleExecPreBuildLibs(
  blockLines []string,
  blockLine int,
  graph compileDepsGraph,
) ([]string, int, error) {
  var preBuildDeps []string
  var indent string
  insertPos := -1
  hasPreBuild := false
  var kept []string

  for i := 0; i < len(blockLines); {
    line := blockLines[i]
    am := assignArrRe.FindStringSubmatch(line)
    if am != nil && am[2] == "PreBuildDependencies" {
      items, endIdx, err := parseArray(blockLines, i)
      if err != nil {
        return nil, 0, fmt.Errorf("parse .PreBuildDependencies: %w", err)
      }
      hasPreBuild = true
      indent = am[1]
      preBuildDeps = append(preBuildDeps, items...)
      if insertPos < 0 {
        insertPos = len(kept)
      }
      i = endIdx + 1
      continue
    }
    kept = append(kept, line)
    i++
  }

  if !hasPreBuild {
    return blockLines, 0, nil
  }

  var newDeps []string
  seen := make(map[string]bool)
  addDep := func(v string) {
    if !seen[v] {
      seen[v] = true
      newDeps = append(newDeps, v)
    }
  }

  decoupled := 0
  for _, item := range preBuildDeps {
    if _, isLib := graph.libraryLine[item]; !isLib {
      addDep(item)
      continue
    }
    for _, dep := range graph.libCompileDeps[item] {
      if pos, ok := graph.defLine[dep]; ok && pos < blockLine {
        addDep(dep)
      }
    }
    decoupled++
  }

  if decoupled == 0 {
    return blockLines, 0, nil
  }

  if len(newDeps) == 0 {
    return kept, decoupled, nil
  }

  arrayLines := formatBFFArray(indent, "PreBuildDependencies", newDeps)
  result := make([]string, 0, len(kept)+len(arrayLines))
  result = append(result, kept[:insertPos]...)
  result = append(result, arrayLines...)
  result = append(result, kept[insertPos:]...)
  return result, decoupled, nil
}

func formatAliasBlock(indent string, name string, targets []string) []string {
  innerIndent := indent + "  "
  out := make([]string, 0, len(targets)+6)
  out = append(out, indent+"Alias( '"+name+"' )")
  out = append(out, indent+"{")
  out = append(out, formatBFFArray(innerIndent, "Targets", targets)...)
  out = append(out, indent+"}")
  return out
}

func rewriteSettingsWorkerLimit(blockLines []string, limit int) []string {
  indent := "  "
  replaced := false
  out := make([]string, 0, len(blockLines)+1)

  for _, line := range blockLines {
    if m := assignIntRe.FindStringSubmatch(line); m != nil && m[2] == "WorkerConnectionLimit" {
      indent = m[1]
      out = append(out, fmt.Sprintf("%s.WorkerConnectionLimit = %d", indent, limit))
      replaced = true
      continue
    }
    out = append(out, line)
  }

  if replaced {
    return out
  }

  // Insert directly before the closing '}' of the Settings block.
  insertPos := len(out) - 1
  if insertPos < 0 {
    insertPos = 0
  }
  settingLine := fmt.Sprintf("%s.WorkerConnectionLimit = %d", indent, limit)
  result := make([]string, 0, len(out)+1)
  result = append(result, out[:insertPos]...)
  result = append(result, settingLine)
  result = append(result, out[insertPos:]...)
  return result
}

func rewriteCompilerExtraFiles(blockLines []string, extraFiles []string) ([]string, error) {
  var kept []string
  indent := "  "
  insertPos := -1

  for i := 0; i < len(blockLines); {
    line := blockLines[i]
    am := assignArrRe.FindStringSubmatch(line)
    if am != nil && am[2] == "ExtraFiles" {
      _, endIdx, err := parseArray(blockLines, i)
      if err != nil {
        return nil, fmt.Errorf("parse .ExtraFiles: %w", err)
      }
      indent = am[1]
      if insertPos < 0 {
        insertPos = len(kept)
      }
      i = endIdx + 1
      continue
    }
    kept = append(kept, line)
    i++
  }

  if insertPos < 0 {
    insertPos = len(kept) - 1
    if insertPos < 0 {
      insertPos = 0
    }
  }

  arrayLines := formatBFFArray(indent, "ExtraFiles", extraFiles)
  result := make([]string, 0, len(kept)+len(arrayLines))
  result = append(result, kept[:insertPos]...)
  result = append(result, arrayLines...)
  result = append(result, kept[insertPos:]...)
  return result, nil
}

func formatBFFArray(indent string, prop string, values []string) []string {
  itemIndent := indent + "  "
  out := make([]string, 0, len(values)+3)
  out = append(out, indent+"."+prop+" =")
  out = append(out, indent+"{")
  for idx, v := range values {
    suffix := ","
    if idx == len(values)-1 {
      suffix = ""
    }
    out = append(out, itemIndent+"'"+v+"'"+suffix)
  }
  out = append(out, indent+"}")
  return out
}

func isCMakeExePath(p string) bool {
  base := strings.ToLower(pathBase(p))
  return base == "cmake.exe" || base == "cmake"
}

func extractBatScriptPath(execArgs string, bffDir string) string {
  trimmed := strings.TrimSpace(execArgs)
  lower := strings.ToLower(trimmed)
  if strings.HasPrefix(lower, "/c ") || strings.HasPrefix(lower, "/c\t") {
    trimmed = strings.TrimSpace(trimmed[2:])
  } else if strings.HasPrefix(lower, "/q /c ") {
    trimmed = strings.TrimSpace(trimmed[5:])
  }
  trimmed = strings.Trim(trimmed, `"'`)
  if !strings.HasSuffix(strings.ToLower(trimmed), ".bat") {
    return ""
  }
  if filepath.IsAbs(trimmed) || isWindowsAbs(trimmed) {
    return trimmed
  }
  return filepath.Join(bffDir, trimmed)
}

// wrapAutogenExecBlock rewrites cmake -E cmake_autogen invocations either directly in
// Exec() properties or inside CMake-generated .bat scripts to run via autogenCacheExe.
func wrapAutogenExecBlock(blockLines []string, bffDir string, autogenCacheExe string) ([]string, bool, error) {
  execExe := parseStringPropFromBlock(blockLines, "ExecExecutable")
  execArgs := parseStringPropFromBlock(blockLines, "ExecArguments")
  if execExe == "" || execArgs == "" {
    return blockLines, false, nil
  }

  // Case 1: direct cmake.exe -E cmake_autogen invocation inside Exec().
  if isCMakeExePath(execExe) && strings.Contains(execArgs, "cmake_autogen") {
    out := make([]string, len(blockLines))
    copy(out, blockLines)
    for i, line := range out {
      sm := assignStrRe.FindStringSubmatch(line)
      if sm == nil {
        continue
      }
      indentLen := len(line) - len(strings.TrimLeft(line, " \t"))
      indent := line[:indentLen]
      if sm[1] == "ExecExecutable" {
        out[i] = indent + ".ExecExecutable = '" + autogenCacheExe + "'"
      } else if sm[1] == "ExecArguments" {
        out[i] = indent + ".ExecArguments = '\"" + execExe + "\" " + execArgs + "'"
      }
    }
    return out, true, nil
  }

  // Case 2: cmd.exe /C <script.bat> where the script calls cmake -E cmake_autogen.
  batPath := extractBatScriptPath(execArgs, bffDir)
  if batPath == "" {
    return blockLines, false, nil
  }
  raw, err := os.ReadFile(batPath)
  if err != nil {
    return blockLines, false, nil
  }
  text := string(raw)
  if !strings.Contains(text, "cmake_autogen") || strings.Contains(text, autogenCacheExe) {
    return blockLines, false, nil
  }

  crlf := strings.Contains(text, "\r\n")
  norm := strings.ReplaceAll(text, "\r\n", "\n")
  lines := strings.Split(norm, "\n")
  changed := false
  for i, line := range lines {
    if !strings.Contains(line, "cmake_autogen") {
      continue
    }
    if !strings.Contains(line, "-E cmake_autogen") && !strings.Contains(line, "-E  cmake_autogen") {
      continue
    }
    leadingLen := len(line) - len(strings.TrimLeft(line, " \t"))
    prefix := line[:leadingLen]
    rest := line[leadingLen:]
    // Preserve optional "call " prefix on Windows batch commands.
    if len(rest) >= 5 && strings.EqualFold(rest[:5], "call ") {
      prefix += rest[:5]
      rest = rest[5:]
    }
    lines[i] = prefix + `"` + autogenCacheExe + `" ` + rest
    changed = true
  }
  if !changed {
    return blockLines, false, nil
  }

  sep := "\n"
  if crlf {
    sep = "\r\n"
  }
  if err := os.WriteFile(batPath, []byte(strings.Join(lines, sep)), 0644); err != nil {
    return nil, false, fmt.Errorf("update autogen script %s: %w", batPath, err)
  }
  return blockLines, true, nil
}

// buildPhase3LinkBFF builds a minimal link-only BFF containing only Settings,
// top-level variable definitions, and the Executable()/DLL() targets that were
// deferred to Phase 3 (because they depend on remote-shard static libraries).
// Stripping .PreBuildDependencies and expanding ObjectList/Library names directly
// to their on-disk .obj/.res/.lib files avoids re-running hundreds of ExecAlways
// nodes that Primary Phase 1 already executed moments earlier.
func buildPhase3LinkBFF(
  outputLines []string,
  plan shardPlan,
  objFilesByList map[string][]string,
) (string, int, error) {
  depsByNode := make(map[string][]string)
  aliasTargets := make(map[string][]string)
  remoteLibOutputs := make(map[string]bool, len(plan.remoteLibs))
  for libName := range plan.remoteLibs {
    if outPath := plan.libOutput[libName]; outPath != "" {
      remoteLibOutputs[normObjKey(outPath)] = true
    }
  }

  for i := 0; i < len(outputLines); {
    var nodeNames []string
    var props []string
    isLinker := false
    var aliasName string

    if am := aliasStartRe.FindStringSubmatch(outputLines[i]); am != nil {
      aliasName = am[2]
      nodeNames = []string{am[2]}
      props = []string{"Targets"}
    } else if om := objListStartRe.FindStringSubmatch(outputLines[i]); om != nil {
      nodeNames = []string{om[2]}
      props = []string{"PreBuildDependencies"}
    } else if lm := libraryStartRe.FindStringSubmatch(outputLines[i]); lm != nil {
      nodeNames = []string{lm[2]}
      props = []string{"PreBuildDependencies", "LibrarianAdditionalInputs"}
    } else if dm := dllStartRe.FindStringSubmatch(outputLines[i]); dm != nil {
      isLinker = true
      if dm[2] != "" {
        nodeNames = append(nodeNames, dm[2])
      }
      props = []string{"PreBuildDependencies", "Libraries", "Libraries2"}
    } else if xm := exeStartRe.FindStringSubmatch(outputLines[i]); xm != nil {
      isLinker = true
      if xm[2] != "" {
        nodeNames = append(nodeNames, xm[2])
      }
      props = []string{"PreBuildDependencies", "Libraries", "Libraries2"}
    } else if em := execStartRe.FindStringSubmatch(outputLines[i]); em != nil && em[2] != "" {
      nodeNames = []string{em[2]}
      props = []string{"PreBuildDependencies", "ExecInput"}
    } else {
      i++
      continue
    }

    blockEnd, err := findBlockEnd(outputLines, i+1)
    if err != nil {
      return "", 0, fmt.Errorf("node at line %d: %w", i+1, err)
    }
    block := outputLines[i : blockEnd+1]

    if isLinker {
      if outPath := parseStringPropFromBlock(block, "LinkerOutput"); outPath != "" {
        nodeNames = append(nodeNames, outPath, normObjKey(outPath))
      }
    }

    var deps []string
    for _, prop := range props {
      items, err := parseArrayPropFromBlock(block, prop)
      if err != nil {
        return "", 0, err
      }
      deps = append(deps, items...)
      if aliasName != "" && prop == "Targets" {
        aliasTargets[aliasName] = append(aliasTargets[aliasName], items...)
      }
    }
    for _, name := range nodeNames {
      depsByNode[name] = append(depsByNode[name], deps...)
    }
    i = blockEnd + 1
  }

  memo := make(map[string]bool)
  visiting := make(map[string]bool)
  var reachesRemote func(name string) bool
  reachesRemote = func(name string) bool {
    if plan.remoteLibs[name] || remoteLibOutputs[normObjKey(name)] {
      return true
    }
    if val, ok := memo[name]; ok {
      return val
    }
    if visiting[name] {
      return false
    }
    visiting[name] = true
    found := false
    deps := depsByNode[name]
    if len(deps) == 0 {
      deps = depsByNode[normObjKey(name)]
    }
    for _, dep := range deps {
      if reachesRemote(dep) {
        found = true
        break
      }
    }
    visiting[name] = false
    memo[name] = found
    return found
  }

  var expandInput func(item string, seen map[string]bool, out *[]string)
  expandInput = func(item string, seen map[string]bool, out *[]string) {
    if objs, ok := objFilesByList[item]; ok {
      for _, obj := range objs {
        key := normObjKey(obj)
        if !seen[key] {
          seen[key] = true
          *out = append(*out, obj)
        }
      }
      return
    }
    if libPath, ok := plan.libOutput[item]; ok && libPath != "" {
      key := normObjKey(libPath)
      if !seen[key] {
        seen[key] = true
        *out = append(*out, libPath)
      }
      return
    }
    if targets, ok := aliasTargets[item]; ok {
      for _, t := range targets {
        expandInput(t, seen, out)
      }
      return
    }
    key := normObjKey(item)
    if !seen[key] {
      seen[key] = true
      *out = append(*out, item)
    }
  }

  var phase3Lines []string
  var linkTargets []string

  for i := 0; i < len(outputLines); {
    line := outputLines[i]
    if settingsStartRe.MatchString(line) {
      blockEnd, err := findBlockEnd(outputLines, i+1)
      if err != nil {
        return "", 0, fmt.Errorf("Settings at line %d: %w", i+1, err)
      }
      phase3Lines = append(phase3Lines, outputLines[i:blockEnd+1]...)
      i = blockEnd + 1
      continue
    }

    if compilerStartRe.MatchString(line) ||
      objListStartRe.MatchString(line) ||
      libraryStartRe.MatchString(line) ||
      execStartRe.MatchString(line) ||
      aliasStartRe.MatchString(line) ||
      nonLinkerBlockStartRe.MatchString(line) {
      blockEnd, err := findBlockEnd(outputLines, i+1)
      if err != nil {
        return "", 0, fmt.Errorf("block at line %d: %w", i+1, err)
      }
      i = blockEnd + 1
      continue
    }

    var targetName string
    isLinker := false
    if dm := dllStartRe.FindStringSubmatch(line); dm != nil {
      isLinker = true
      targetName = dm[2]
    } else if xm := exeStartRe.FindStringSubmatch(line); xm != nil {
      isLinker = true
      targetName = xm[2]
    }

    if isLinker {
      blockEnd, err := findBlockEnd(outputLines, i+1)
      if err != nil {
        return "", 0, fmt.Errorf("linker block at line %d: %w", i+1, err)
      }
      block := outputLines[i : blockEnd+1]
      outPath := parseStringPropFromBlock(block, "LinkerOutput")
      lookupName := targetName
      if lookupName == "" {
        lookupName = outPath
      }
      if lookupName != "" && reachesRemote(lookupName) {
        rewritten, err := rewriteLinkerBlockForPhase3(block, expandInput)
        if err != nil {
          return "", 0, err
        }
        phase3Lines = append(phase3Lines, rewritten...)
        linkTargets = append(linkTargets, lookupName)
      }
      i = blockEnd + 1
      continue
    }

    // Preserve top-level variable definitions, comments, and struct helpers.
    phase3Lines = append(phase3Lines, line)
    i++
  }

  if len(linkTargets) == 0 {
    return "", 0, nil
  }

  phase3Lines = append(phase3Lines, formatAliasBlock("", "phase3_link", linkTargets)...)
  return strings.Join(phase3Lines, "\n"), len(linkTargets), nil
}

func rewriteLinkerBlockForPhase3(
  blockLines []string,
  expandInput func(item string, seen map[string]bool, out *[]string),
) ([]string, error) {
  var out []string
  for i := 0; i < len(blockLines); {
    line := blockLines[i]
    if am := assignArrRe.FindStringSubmatch(line); am != nil {
      prop := am[2]
      if prop == "PreBuildDependencies" {
        _, endIdx, err := parseArray(blockLines, i)
        if err != nil {
          return nil, err
        }
        i = endIdx + 1
        continue
      }
      if prop == "Libraries" || prop == "Libraries2" {
        items, endIdx, err := parseArray(blockLines, i)
        if err != nil {
          return nil, err
        }
        seen := make(map[string]bool, len(items))
        var expanded []string
        for _, item := range items {
          expandInput(item, seen, &expanded)
        }
        out = append(out, formatBFFArray(am[1], prop, expanded)...)
        i = endIdx + 1
        continue
      }
    }
    if sm := assignStrRe.FindStringSubmatch(line); sm != nil {
      if sm[1] == "PreBuildDependencies" {
        i++
        continue
      }
      if sm[1] == "Libraries" || sm[1] == "Libraries2" {
        seen := make(map[string]bool)
        var expanded []string
        expandInput(sm[2], seen, &expanded)
        indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
        out = append(out, formatBFFArray(indent, sm[1], expanded)...)
        i++
        continue
      }
    }
    out = append(out, line)
    i++
  }
  return out, nil
}

// tryCacheLreleaseExec checks whether an Exec block compiles a single .ts
// translation file into a .qm output. On a cache hit it materializes the cached
// .qm file directly onto disk and replaces the Exec with an Alias (or omits an
// unnamed Exec) so FASTBuild spawns zero lrelease processes. On a cache miss it
// leaves the Exec intact and returns a pending entry to save after FBuild runs.
func tryCacheLreleaseExec(
  blockLines []string,
  execName string,
  indent string,
  bffDir string,
  cacheDir string,
  lreleaseVersion string,
) ([]string, bool, *lreleasePending, error) {
  execOut := parseStringPropFromBlock(blockLines, "ExecOutput")
  if execOut == "" || !strings.HasSuffix(strings.ToLower(execOut), ".qm") {
    return blockLines, false, nil, nil
  }

  inputs, err := parseArrayPropFromBlock(blockLines, "ExecInput")
  if err != nil {
    return blockLines, false, nil, nil
  }
  if len(inputs) == 0 {
    if single := parseStringPropFromBlock(blockLines, "ExecInput"); single != "" {
      inputs = []string{single}
    }
  }

  var tsInputs []string
  for _, inp := range inputs {
    if strings.HasSuffix(strings.ToLower(inp), ".ts") {
      tsInputs = append(tsInputs, inp)
    }
  }
  if len(tsInputs) != 1 {
    return blockLines, false, nil, nil
  }

  tsDisk := tsInputs[0]
  if !filepath.IsAbs(tsDisk) && !isWindowsAbs(tsDisk) {
    tsDisk = filepath.Join(bffDir, tsDisk)
  }
  tsBytes, err := os.ReadFile(tsDisk)
  if err != nil {
    return blockLines, false, nil, nil
  }

  qmDisk := execOut
  if !filepath.IsAbs(qmDisk) && !isWindowsAbs(qmDisk) {
    qmDisk = filepath.Join(bffDir, qmDisk)
  }

  h := sha256.New()
  h.Write([]byte("lrelease-v1\n"))
  h.Write([]byte(lreleaseVersion))
  h.Write([]byte("\n"))
  h.Write(tsBytes)
  key := hex.EncodeToString(h.Sum(nil))[:32]

  cachedPath := filepath.Join(cacheDir, key+".qm")
  if cachedBytes, readErr := os.ReadFile(cachedPath); readErr == nil && len(cachedBytes) > 0 {
    if err := os.MkdirAll(filepath.Dir(qmDisk), 0755); err != nil {
      return nil, false, nil, fmt.Errorf("mkdir for cached qm %s: %w", qmDisk, err)
    }
    existing, exErr := os.ReadFile(qmDisk)
    if exErr != nil || !bytes.Equal(existing, cachedBytes) {
      if err := os.WriteFile(qmDisk, cachedBytes, 0644); err != nil {
        return nil, false, nil, fmt.Errorf("write cached qm %s: %w", qmDisk, err)
      }
    }
    if execName != "" {
      return formatAliasBlock(indent, execName, []string{execOut}), true, nil, nil
    }
    return nil, true, nil, nil
  }

  return blockLines, false, &lreleasePending{
    TS:  tsDisk,
    QM:  qmDisk,
    Key: key,
  }, nil
}



