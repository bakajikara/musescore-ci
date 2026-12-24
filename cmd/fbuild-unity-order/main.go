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
  msvcExtraFiles []string
}

type rewriteResult struct {
  bffContent      string
  unityCount      int
  objectListCount int
  writtenFiles    int
  fixedObjRefs    int
  updatedMSVC     int
  totalObjects    int
  totalLibraries  int
}

type buildStats struct {
  Objects   int `json:"objects"`
  Libraries int `json:"libraries"`
}

var (
  unityHeaderRe   = regexp.MustCompile(`^(\s*)Unity\(\s*'([^']+)'\s*\)\s*$`)
  objListStartRe  = regexp.MustCompile(`^(\s*)ObjectList\(\s*'([^']+)'\s*\)\s*$`)
  compilerStartRe = regexp.MustCompile(`^(\s*)Compiler\(\s*'([^']+)'\s*\)\s*$`)
  libraryStartRe  = regexp.MustCompile(`^(\s*)Library\(\s*'[^']+'\s*\)\s*$`)
  execStartRe     = regexp.MustCompile(`^(\s*)Exec\(\s*(?:'[^']*')?\s*\)\s*$`)
  aliasStartRe    = regexp.MustCompile(`^(\s*)Alias\(\s*'[^']+'\s*\)\s*$`)
  assignStrRe     = regexp.MustCompile(`^\s*\.([A-Za-z0-9_]+)\s*=\s*'([^']*)'\s*$`)
  assignBoolRe    = regexp.MustCompile(`^\s*\.([A-Za-z0-9_]+)\s*=\s*(true|false)\s*$`)
  assignArrRe     = regexp.MustCompile(`^(\s*)\.([A-Za-z0-9_]+)\s*=\s*(\{)?\s*$`)
  quotedItemRe    = regexp.MustCompile(`'([^']*)'`)
)

func main() {
  extraFilesPath := flag.String("msvc-extra-files", "", "path to newline-separated ExtraFiles for Compiler_C and Compiler_CXX")
  statsOutPath := flag.String("stats-out", "", "path to write JSON build object/library counts")
  flag.Parse()

  if flag.NArg() != 1 {
    fmt.Fprintf(os.Stderr, "usage: %s [-msvc-extra-files file] [-stats-out file] <path-to-fbuild.bff>\n", os.Args[0])
    os.Exit(2)
  }

  var opts rewriteOptions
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
    "fbuild-unity-order: materialized %d unity files (%d written) across %d ObjectList blocks; fixed %d ObjectNode refs; updated %d MSVC compilers; totals=%d objects, %d libs\n",
    res.unityCount,
    res.writtenFiles,
    res.objectListCount,
    res.fixedObjRefs,
    res.updatedMSVC,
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

  // Pass 3: update MSVC Compiler_C/Compiler_CXX ExtraFiles, fix direct .obj refs in Exec()/Alias(),
  // and count Library() blocks.
  var output []string
  fixedObjRefs := 0
  updatedMSVC := 0
  totalLibraries := 0

  for i := 0; i < len(afterPass2); {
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

    if libraryStartRe.MatchString(afterPass2[i]) {
      totalLibraries++
      output = append(output, afterPass2[i])
      i++
      continue
    }

    if execStartRe.MatchString(afterPass2[i]) {
      blockEnd, err := findBlockEnd(afterPass2, i+1)
      if err != nil {
        return rewriteResult{}, fmt.Errorf("Exec at line %d: %w", i+1, err)
      }
      rewritten, fixed, err := rewriteExecBlock(afterPass2[i:blockEnd+1], objOwner)
      if err != nil {
        return rewriteResult{}, err
      }
      fixedObjRefs += fixed
      output = append(output, rewritten...)
      i = blockEnd + 1
      continue
    }

    if aliasStartRe.MatchString(afterPass2[i]) {
      blockEnd, err := findBlockEnd(afterPass2, i+1)
      if err != nil {
        return rewriteResult{}, fmt.Errorf("Alias at line %d: %w", i+1, err)
      }
      rewritten, fixed, err := rewriteAliasBlock(afterPass2[i:blockEnd+1], objOwner)
      if err != nil {
        return rewriteResult{}, err
      }
      fixedObjRefs += fixed
      output = append(output, rewritten...)
      i = blockEnd + 1
      continue
    }

    output = append(output, afterPass2[i])
    i++
  }

  return rewriteResult{
    bffContent:      strings.Join(output, "\n"),
    unityCount:      len(unities),
    objectListCount: objListCount,
    writtenFiles:    writtenCount,
    fixedObjRefs:    fixedObjRefs,
    updatedMSVC:     updatedMSVC,
    totalObjects:    len(objOwner),
    totalLibraries:  totalLibraries,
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
