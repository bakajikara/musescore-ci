package main

import (
  "bytes"
  "encoding/json"
  "errors"
  "flag"
  "fmt"
  "os"
  "path/filepath"
  "regexp"
  "strings"
)

type unitySpec struct {
  name          string
  outputPath    string
  outputPattern string
  inputFiles    []string
  excludedFiles []string
}

type rewriteOptions struct {
  msvcExtraFiles        []string
  workerConnectionLimit int
  decoupleCompileLibs   bool
}

type rewriteResult struct {
  bffContent         string
  unityCount         int
  objectListCount    int
  writtenFiles       int
  fixedObjRefs       int
  updatedMSVC        int
  updatedSettings    int
  compileDepsAliases int
  decoupledDeps      int
  decoupledExecs     int
  totalObjects       int
  totalLibraries     int
}

type buildStats struct {
  Objects   int `json:"objects"`
  Libraries int `json:"libraries"`
}

var (
  unityHeaderRe   = regexp.MustCompile(`^(\s*)Unity\(\s*'([^']+)'\s*\)\s*$`)
  objListStartRe  = regexp.MustCompile(`^(\s*)ObjectList\(\s*'([^']+)'\s*\)\s*$`)
  compilerStartRe = regexp.MustCompile(`^(\s*)Compiler\(\s*'([^']+)'\s*\)\s*$`)
  settingsStartRe = regexp.MustCompile(`^(\s*)Settings(?:\(\s*\))?\s*$`)
  libraryStartRe  = regexp.MustCompile(`^(\s*)Library\(\s*'([^']+)'\s*\)\s*$`)
  dllStartRe      = regexp.MustCompile(`^(\s*)DLL\(\s*(?:'([^']*)')?\s*\)\s*$`)
  exeStartRe      = regexp.MustCompile(`^(\s*)Executable\(\s*(?:'([^']*)')?\s*\)\s*$`)
  execStartRe     = regexp.MustCompile(`^(\s*)Exec\(\s*(?:'([^']*)')?\s*\)\s*$`)
  aliasStartRe    = regexp.MustCompile(`^(\s*)Alias\(\s*'([^']+)'\s*\)\s*$`)
  assignStrRe     = regexp.MustCompile(`^\s*\.([A-Za-z0-9_]+)\s*=\s*'([^']*)'\s*$`)
  assignBoolRe    = regexp.MustCompile(`^\s*\.([A-Za-z0-9_]+)\s*=\s*(true|false)\s*$`)
  assignIntRe     = regexp.MustCompile(`^(\s*)\.([A-Za-z0-9_]+)\s*=\s*[0-9]+\s*$`)
  assignArrRe     = regexp.MustCompile(`^(\s*)\.([A-Za-z0-9_]+)\s*=\s*(\{.*)?$`)
  quotedItemRe    = regexp.MustCompile(`'([^']*)'`)
)

func main() {
  extraFilesPath := flag.String("msvc-extra-files", "", "path to newline-separated ExtraFiles for Compiler_C and Compiler_CXX")
  statsOutPath := flag.String("stats-out", "", "path to write JSON build object/library counts")
  workerConnLimit := flag.Int("worker-connection-limit", 0, "optional FASTBuild Settings .WorkerConnectionLimit override (default 0 = unchanged)")
  decoupleCompile := flag.Bool("decouple-compile-libs", false, "decouple ObjectList and autogen dependencies from upstream static Library nodes")
  flag.Parse()

  if flag.NArg() != 1 {
    fmt.Fprintf(os.Stderr, "usage: %s [-msvc-extra-files file] [-stats-out file] [-worker-connection-limit N] [-decouple-compile-libs] <path-to-fbuild.bff>\n", os.Args[0])
    os.Exit(2)
  }

  opts := rewriteOptions{
    workerConnectionLimit: *workerConnLimit,
    decoupleCompileLibs:   *decoupleCompile,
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

  fmt.Printf(
    "fbuild-unity-order: materialized %d unity files (%d written) across %d ObjectList blocks; fixed %d ObjectNode refs; updated %d MSVC compilers; emitted %d compile-deps aliases and decoupled %d compile lib deps (%d in Exec); totals=%d objects, %d libs\n",
    res.unityCount,
    res.writtenFiles,
    res.objectListCount,
    res.fixedObjRefs,
    res.updatedMSVC,
    res.compileDepsAliases,
    res.decoupledDeps,
    res.decoupledExecs,
    res.totalObjects,
    res.totalLibraries,
  )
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
  for name, spec := range unities {
    expanded, wrote, err := materializeUnity(spec, bffDir)
    if err != nil {
      return rewriteResult{}, fmt.Errorf("materialize Unity(%s): %w", name, err)
    }
    expandedByName[name] = expanded
    if wrote {
      writtenCount++
    }
  }

  // Pass 2: replace .CompilerInputUnity inside ObjectList() blocks and index owned .obj paths.
  var afterPass2 []string
  objListCount := 0
  objOwner := make(map[string]string)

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

    recordOwnedObjects(objListName, rewritten, objOwner)
    afterPass2 = append(afterPass2, rewritten...)
    i = blockEnd + 1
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

  // Pass 3: update Settings WorkerConnectionLimit, MSVC Compiler_C/Compiler_CXX ExtraFiles,
  // fix direct .obj refs in Exec()/Alias(), decouple compile-time static Library barriers,
  // and count Library() blocks.
  var output []string
  fixedObjRefs := 0
  updatedMSVC := 0
  updatedSettings := 0
  compileDepsAliases := 0
  decoupledDeps := 0
  decoupledExecs := 0
  totalLibraries := 0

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

    if libraryStartRe.MatchString(afterPass2[i]) {
      totalLibraries++
      if opts.decoupleCompileLibs {
        blockEnd, err := findBlockEnd(afterPass2, i+1)
        if err != nil {
          return rewriteResult{}, fmt.Errorf("Library at line %d: %w", i+1, err)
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

    if opts.decoupleCompileLibs && (dllStartRe.MatchString(afterPass2[i]) || exeStartRe.MatchString(afterPass2[i])) {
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

      i = blockEnd + 1
      continue
    }

    output = append(output, afterPass2[i])
    i++
  }

  return rewriteResult{
    bffContent:         strings.Join(output, "\n"),
    unityCount:         len(unities),
    objectListCount:    objListCount,
    writtenFiles:       writtenCount,
    fixedObjRefs:       fixedObjRefs,
    updatedMSVC:        updatedMSVC,
    updatedSettings:    updatedSettings,
    compileDepsAliases: compileDepsAliases,
    decoupledDeps:      decoupledDeps,
    decoupledExecs:     decoupledExecs,
    totalObjects:       len(objOwner),
    totalLibraries:     totalLibraries,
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

func materializeUnity(spec unitySpec, bffDir string) ([]string, bool, error) {
  excludedSet := make(map[string]bool, len(spec.excludedFiles))
  for _, f := range spec.excludedFiles {
    excludedSet[f] = true
  }

  var included []string
  for _, f := range spec.inputFiles {
    if !excludedSet[f] {
      included = append(included, f)
    }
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
      return nil, false, err
    }

    diskPath := filepath.Join(diskDir, spec.outputPattern)
    newBytes := buf.Bytes()
    existing, err := os.ReadFile(diskPath)
    if err != nil || !bytes.Equal(existing, newBytes) {
      if err := os.WriteFile(diskPath, newBytes, 0644); err != nil {
        return nil, false, err
      }
      wrote = true
    }

    bffFilePath := strings.TrimRight(spec.outputPath, "/\\") + "/" + spec.outputPattern
    expanded = append(expanded, bffFilePath)
  }

  // Keep excluded files as standalone compilation inputs.
  for _, f := range spec.excludedFiles {
    expanded = append(expanded, f)
  }

  return expanded, wrote, nil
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

func recordOwnedObjects(objListName string, blockLines []string, objOwner map[string]string) {
  var outPath string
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

  for _, src := range inputFiles {
    base := pathBase(src)
    if !keepBaseExt {
      if dot := strings.LastIndexByte(base, '.'); dot >= 0 {
        base = base[:dot]
      }
    }
    objPath := strings.TrimRight(outPath, "/\\") + "/" + base + outExt
    objOwner[normObjKey(objPath)] = objListName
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
  libraryLine    map[string]int
  defLine        map[string]int
  depsHasLib     map[string]bool
  codegenExecs   map[string]bool
  compileTargets map[string][]string
  libCompileDeps map[string][]string
}

func compileDepsAliasName(depsAlias string) string {
  return strings.TrimSuffix(depsAlias, "-deps") + "-compile-deps"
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

// buildCompileDepsGraph computes transitive compile-only dependency lists for every
// *-deps Alias and static Library so C++ compilation and Qt autogen wait only on
// upstream codegen products instead of upstream static library archiving.
func buildCompileDepsGraph(lines []string) (compileDepsGraph, error) {
  graph := compileDepsGraph{
    libraryLine:    make(map[string]int),
    defLine:        make(map[string]int),
    depsHasLib:     make(map[string]bool),
    codegenExecs:   make(map[string]bool),
    compileTargets: make(map[string][]string),
    libCompileDeps: make(map[string][]string),
  }

  var libraryOrder []string
  var depsAliasOrder []string
  depsAliasTargets := make(map[string][]string)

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

      if !equalStringSlices(graph.compileTargets[depsName], resolved) {
        graph.compileTargets[depsName] = resolved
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
      if targets, ok := graph.compileTargets[depsAlias]; ok && len(targets) > 0 {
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
        "-custom-commands",
      } {
        add(libName + suffix)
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
