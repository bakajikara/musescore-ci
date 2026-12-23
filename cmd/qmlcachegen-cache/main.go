package main

import (
  "bufio"
  "bytes"
  "crypto/sha256"
  "encoding/hex"
  "encoding/json"
  "encoding/xml"
  "errors"
  "fmt"
  "io"
  "os"
  "os/exec"
  "path/filepath"
  "sort"
  "strconv"
  "strings"
  "time"
)

const cacheFormatVersion = "qmlcachegen-cache-v1"

type cacheMeta struct {
  HasAotStats bool   `json:"has_aotstats"`
  Stdout      string `json:"stdout,omitempty"`
  Stderr      string `json:"stderr,omitempty"`
}

type parsedArgs struct {
  cacheable      bool
  passReason     string
  inputFile      string
  outputFile     string
  resources      []string
  qmldirs        []string
  importDirs     []string
  normalizedArgs []string
}

type qrcDoc struct {
  Resources []struct {
    Files []string `xml:"file"`
  } `xml:"qresource"`
}

type config struct {
  realBin   string
  cacheDir  string
  statsFile string
  qtRoot    string
  baseDir   string
  binHash   string
  disabled  bool
  debug     bool
}

func main() {
  if len(os.Args) >= 2 && os.Args[1] == "--qmlcachegen-cache-stats" {
    os.Exit(runStatsCommand(os.Args[2:]))
  }
  if len(os.Args) >= 2 && os.Args[1] == "--qmlcachegen-cache-prune" {
    os.Exit(runPruneCommand(os.Args[2:]))
  }

  cfg, err := loadConfig()
  if err != nil {
    fmt.Fprintf(os.Stderr, "qmlcachegen-cache: %v\n", err)
    os.Exit(1)
  }

  exitCode := execute(cfg, os.Args[1:])
  os.Exit(exitCode)
}

func loadConfig() (config, error) {
  exePath, err := os.Executable()
  if err != nil {
    return config{}, fmt.Errorf("resolve executable path: %w", err)
  }

  realBin := os.Getenv("QMLCACHEGEN_REAL")
  if realBin == "" {
    realBin = defaultRealBinaryPath(exePath)
  }

  cacheDir := os.Getenv("QMLCACHEGEN_CACHE_DIR")
  statsFile := os.Getenv("QMLCACHEGEN_STATS_FILE")
  if statsFile == "" && cacheDir != "" {
    statsFile = filepath.Join(cacheDir, "stats.log")
  }

  qtRoot := os.Getenv("QMLCACHEGEN_QT_ROOT")
  if qtRoot == "" {
    qtRoot = os.Getenv("QT_ROOT_DIR")
  }

  baseDir := os.Getenv("QMLCACHEGEN_BASE_DIR")
  if baseDir == "" {
    baseDir = os.Getenv("GITHUB_WORKSPACE")
  }

  disableVal := strings.ToLower(strings.TrimSpace(os.Getenv("QMLCACHEGEN_CACHE_DISABLE")))
  disabled := disableVal == "1" || disableVal == "true"

  debugVal := strings.ToLower(strings.TrimSpace(os.Getenv("QMLCACHEGEN_DEBUG")))
  debug := debugVal == "1" || debugVal == "true"

  return config{
    realBin:   realBin,
    cacheDir:  cacheDir,
    statsFile: statsFile,
    qtRoot:    qtRoot,
    baseDir:   baseDir,
    binHash:   strings.TrimSpace(os.Getenv("QMLCACHEGEN_BIN_HASH")),
    disabled:  disabled,
    debug:     debug,
  }, nil
}

func defaultRealBinaryPath(exePath string) string {
  ext := filepath.Ext(exePath)
  if strings.EqualFold(ext, ".exe") {
    return exePath[:len(exePath)-len(ext)] + ".real" + ext
  }
  return exePath + ".real"
}

func execute(cfg config, args []string) int {
  if cfg.disabled || cfg.cacheDir == "" {
    return runPassthrough(cfg, args, "disabled")
  }

  parsed := parseInvocation(args, cfg.baseDir)
  if !parsed.cacheable {
    return runPassthrough(cfg, args, parsed.passReason)
  }

  key, err := computeCacheKey(cfg, parsed)
  if err != nil {
    if cfg.debug {
      fmt.Fprintf(os.Stderr, "qmlcachegen-cache: key error (%v), falling back\n", err)
    }
    return runPassthrough(cfg, args, "key-error")
  }

  if restoreFromCache(cfg, key, parsed.outputFile) {
    recordStat(cfg.statsFile, "hit", "")
    return 0
  }

  // Run the real binary on cache miss and store outputs only on success.
  exitCode, stdout, stderr := runRealCaptured(cfg.realBin, args)
  if len(stdout) > 0 {
    _, _ = os.Stdout.Write(stdout)
  }
  if len(stderr) > 0 {
    _, _ = os.Stderr.Write(stderr)
  }

  if exitCode == 0 {
    storeErr := storeToCache(cfg, key, parsed.outputFile, stdout, stderr)
    if storeErr != nil && cfg.debug {
      fmt.Fprintf(os.Stderr, "qmlcachegen-cache: store warning: %v\n", storeErr)
    }
  }

  recordStat(cfg.statsFile, "miss", "")
  return exitCode
}

func parseInvocation(args []string, baseDir string) parsedArgs {
  res := parsedArgs{
    cacheable: true,
  }

  var positionals []string

  for i := 0; i < len(args); i++ {
    arg := args[i]

    if strings.HasPrefix(arg, "@") {
      return parsedArgs{cacheable: false, passReason: "response-file"}
    }

    if arg == "-h" || arg == "--help" || arg == "--help-all" || arg == "-v" || arg == "--version" {
      return parsedArgs{cacheable: false, passReason: "help-or-version"}
    }
    if arg == "--filter-resource-file" || arg == "--list-resource-files" {
      return parsedArgs{cacheable: false, passReason: arg}
    }
    if arg == "--resource-name" || strings.HasPrefix(arg, "--resource-name=") {
      return parsedArgs{cacheable: false, passReason: "resource-name"}
    }

    // Handle known boolean flags.
    switch arg {
    case "--bare", "--only-bytecode", "--verbose", "--warnings-are-errors",
      "--validate-basic-blocks", "--dump-aot-stats", "--direct-calls", "--static":
      res.normalizedArgs = append(res.normalizedArgs, arg)
      continue
    }

    // Handle known value flags in separate, --opt=val, or attached -Xval forms.
    if opt, val, consumed, ok := consumeValueFlag(args, i); ok {
      i += consumed
      switch opt {
      case "-o", "--output":
        res.outputFile = val
        res.normalizedArgs = append(res.normalizedArgs, "-o", normalizePathForKey(val, baseDir))
      case "--resource":
        res.resources = append(res.resources, val)
        res.normalizedArgs = append(res.normalizedArgs, "--resource", normalizePathForKey(val, baseDir))
      case "--resource-path":
        res.normalizedArgs = append(res.normalizedArgs, "--resource-path", val)
      case "--resource-file-mapping":
        res.normalizedArgs = append(res.normalizedArgs, "--resource-file-mapping", normalizeMappingForKey(val, baseDir))
      case "-i":
        res.qmldirs = append(res.qmldirs, val)
        res.normalizedArgs = append(res.normalizedArgs, "-i", normalizePathForKey(val, baseDir))
      case "-I":
        res.importDirs = append(res.importDirs, val)
        res.normalizedArgs = append(res.normalizedArgs, "-I", normalizePathForKey(val, baseDir))
      case "--module-id":
        res.normalizedArgs = append(res.normalizedArgs, "--module-id", val)
      }
      continue
    }

    if strings.HasPrefix(arg, "-") {
      return parsedArgs{cacheable: false, passReason: "unknown-flag:" + arg}
    }

    positionals = append(positionals, arg)
  }

  if res.outputFile == "" {
    return parsedArgs{cacheable: false, passReason: "no-output"}
  }
  if len(positionals) != 1 {
    return parsedArgs{cacheable: false, passReason: "positional-count"}
  }

  input := positionals[0]
  if !isQmlSourceExt(input) {
    return parsedArgs{cacheable: false, passReason: "non-qml-input"}
  }

  res.inputFile = input
  res.normalizedArgs = append(res.normalizedArgs, "--", normalizePathForKey(input, baseDir))
  return res
}

func consumeValueFlag(args []string, idx int) (string, string, int, bool) {
  arg := args[idx]

  longOpts := []string{
    "--output",
    "--resource",
    "--resource-path",
    "--resource-file-mapping",
    "--module-id",
  }
  for _, opt := range longOpts {
    if arg == opt {
      if idx+1 < len(args) {
        return opt, args[idx+1], 1, true
      }
      return "", "", 0, false
    }
    if strings.HasPrefix(arg, opt+"=") {
      return opt, arg[len(opt)+1:], 0, true
    }
  }

  shortOpts := []string{"-o", "-i", "-I"}
  for _, opt := range shortOpts {
    if arg == opt {
      if idx+1 < len(args) {
        return opt, args[idx+1], 1, true
      }
      return "", "", 0, false
    }
    if strings.HasPrefix(arg, opt) && len(arg) > len(opt) {
      return opt, arg[len(opt):], 0, true
    }
  }

  return "", "", 0, false
}

func isQmlSourceExt(path string) bool {
  ext := strings.ToLower(filepath.Ext(path))
  return ext == ".qml" || ext == ".js" || ext == ".mjs"
}

func isModuleMetadataOrSource(name string) bool {
  lower := strings.ToLower(name)
  if lower == "qmldir" {
    return true
  }
  ext := filepath.Ext(lower)
  return ext == ".qml" || ext == ".js" || ext == ".mjs" || ext == ".qmltypes"
}

func computeCacheKey(cfg config, parsed parsedArgs) (string, error) {
  binHash := cfg.binHash
  if binHash == "" {
    var err error
    binHash, err = hashSingleFile(cfg.realBin)
    if err != nil {
      return "", fmt.Errorf("hash real binary: %w", err)
    }
  }

  deps, err := collectDependencies(cfg, parsed)
  if err != nil {
    return "", err
  }

  h := sha256.New()
  writeKeyField(h, "version", cacheFormatVersion)
  writeKeyField(h, "bin", binHash)
  for _, a := range parsed.normalizedArgs {
    writeKeyField(h, "arg", a)
  }

  for _, depPath := range deps {
    norm := normalizePathForKey(depPath, cfg.baseDir)
    info, statErr := os.Stat(depPath)
    if statErr != nil || info.IsDir() {
      writeKeyField(h, "missing", norm)
      continue
    }

    f, openErr := os.Open(depPath)
    if openErr != nil {
      return "", fmt.Errorf("open dependency %s: %w", depPath, openErr)
    }
    writeKeyField(h, "file", norm)
    writeKeyField(h, "size", strconv.FormatInt(info.Size(), 10))
    _, copyErr := io.Copy(h, f)
    closeErr := f.Close()
    if copyErr != nil {
      return "", fmt.Errorf("read dependency %s: %w", depPath, copyErr)
    }
    if closeErr != nil {
      return "", fmt.Errorf("close dependency %s: %w", depPath, closeErr)
    }
  }

  return hex.EncodeToString(h.Sum(nil)), nil
}

func writeKeyField(w io.Writer, tag string, val string) {
  _, _ = fmt.Fprintf(w, "%s:%d:%s\n", tag, len(val), val)
}

func collectDependencies(cfg config, parsed parsedArgs) ([]string, error) {
  fileSet := make(map[string]struct{})
  scannedDirs := make(map[string]struct{})
  parsedQmldirs := make(map[string]struct{})
  visitedModules := make(map[string]struct{})
  var moduleQueue []string

  addFile := func(path string) {
    if path == "" {
      return
    }
    abs, err := filepath.Abs(path)
    if err != nil {
      abs = filepath.Clean(path)
    }
    fileSet[abs] = struct{}{}
  }

  var scanQmldir func(qmldirPath string)
  scanQmldir = func(qmldirPath string) {
    abs, err := filepath.Abs(qmldirPath)
    if err != nil {
      abs = filepath.Clean(qmldirPath)
    }
    if _, seen := parsedQmldirs[abs]; seen {
      return
    }
    parsedQmldirs[abs] = struct{}{}
    addFile(abs)

    dir := filepath.Dir(abs)
    f, err := os.Open(abs)
    if err != nil {
      return
    }
    defer f.Close()

    scanner := bufio.NewScanner(f)
    for scanner.Scan() {
      line := strings.TrimSpace(scanner.Text())
      if line == "" || strings.HasPrefix(line, "#") {
        continue
      }
      fields := strings.Fields(line)
      if len(fields) == 0 {
        continue
      }
      if fields[0] == "typeinfo" && len(fields) >= 2 {
        addFile(filepath.Join(dir, fields[1]))
        continue
      }
      if fields[0] == "depends" && len(fields) >= 2 {
        moduleQueue = append(moduleQueue, fields[1])
        continue
      }
      last := fields[len(fields)-1]
      if isQmlSourceExt(last) {
        addFile(filepath.Join(dir, last))
      }
    }
  }

  scanDir := func(dir string) {
    if dir == "" {
      return
    }
    absDir, err := filepath.Abs(dir)
    if err != nil {
      absDir = filepath.Clean(dir)
    }
    if isUnderDir(absDir, cfg.qtRoot) {
      return
    }
    if _, seen := scannedDirs[absDir]; seen {
      return
    }
    scannedDirs[absDir] = struct{}{}

    entries, err := os.ReadDir(absDir)
    if err != nil {
      return
    }
    for _, entry := range entries {
      if entry.IsDir() {
        continue
      }
      name := entry.Name()
      if !isModuleMetadataOrSource(name) {
        continue
      }
      fullPath := filepath.Join(absDir, name)
      if strings.EqualFold(name, "qmldir") {
        scanQmldir(fullPath)
      } else {
        addFile(fullPath)
      }
    }
  }

  // Include the target QML file and its sibling files in the same directory.
  addFile(parsed.inputFile)
  inputDir := filepath.Dir(parsed.inputFile)
  scanDir(inputDir)

  // Include all .qrc files and the QML/JS/metadata files they map.
  for _, qrcPath := range parsed.resources {
    addFile(qrcPath)
    qrcFiles := parseQrcFiles(qrcPath)
    for _, mapped := range qrcFiles {
      if isModuleMetadataOrSource(filepath.Base(mapped)) {
        if strings.EqualFold(filepath.Base(mapped), "qmldir") {
          scanQmldir(mapped)
        } else {
          addFile(mapped)
        }
      }
    }
  }

  // Include explicit -i qmldir files and their directories' metadata.
  for _, qmldirPath := range parsed.qmldirs {
    scanQmldir(qmldirPath)
    scanDir(filepath.Dir(qmldirPath))
  }

  // Include top-level metadata in local -I import directories.
  var localImportDirs []string
  for _, impDir := range parsed.importDirs {
    absDir, err := filepath.Abs(impDir)
    if err != nil {
      absDir = filepath.Clean(impDir)
    }
    if isUnderDir(absDir, cfg.qtRoot) {
      continue
    }
    localImportDirs = append(localImportDirs, absDir)
    topQmldir := filepath.Join(absDir, "qmldir")
    if _, err := os.Stat(topQmldir); err == nil {
      scanQmldir(topQmldir)
    }
  }

  // Parse import statements from the target source file.
  modImports, relImports := parseQmlImports(parsed.inputFile)
  for _, rel := range relImports {
    scanDir(filepath.Join(inputDir, rel))
  }
  moduleQueue = append(moduleQueue, modImports...)

  // Resolve local imported modules and transitive qmldir dependencies.
  for len(moduleQueue) > 0 {
    modURI := moduleQueue[0]
    moduleQueue = moduleQueue[1:]

    if _, seen := visitedModules[modURI]; seen {
      continue
    }
    visitedModules[modURI] = struct{}{}

    relParts := strings.Split(modURI, ".")
    relModPath := filepath.Join(relParts...)
    for _, impDir := range localImportDirs {
      candidate := filepath.Join(impDir, relModPath)
      info, err := os.Stat(candidate)
      if err == nil && info.IsDir() {
        scanDir(candidate)
      }
    }
  }

  result := make([]string, 0, len(fileSet))
  for p := range fileSet {
    result = append(result, p)
  }
  sort.Strings(result)
  return result, nil
}

func parseQrcFiles(qrcPath string) []string {
  data, err := os.ReadFile(qrcPath)
  if err != nil {
    return nil
  }

  var doc qrcDoc
  if err := xml.Unmarshal(data, &doc); err != nil {
    return nil
  }

  base := filepath.Dir(qrcPath)
  var files []string
  for _, r := range doc.Resources {
    for _, entry := range r.Files {
      trimmed := strings.TrimSpace(entry)
      if trimmed == "" {
        continue
      }
      if !filepath.IsAbs(trimmed) {
        trimmed = filepath.Join(base, trimmed)
      }
      files = append(files, trimmed)
    }
  }
  return files
}

func parseQmlImports(path string) ([]string, []string) {
  f, err := os.Open(path)
  if err != nil {
    return nil, nil
  }
  defer f.Close()

  var modImports []string
  var relImports []string

  scanner := bufio.NewScanner(f)
  for scanner.Scan() {
    line := strings.TrimSpace(scanner.Text())
    if line == "" || strings.HasPrefix(line, "//") || strings.HasPrefix(line, "/*") {
      continue
    }
    if !strings.HasPrefix(line, "import ") && !strings.HasPrefix(line, "import\t") {
      continue
    }

    rest := strings.TrimSpace(line[len("import"):])
    if rest == "" {
      continue
    }
    if rest[0] == '"' || rest[0] == '\'' {
      quote := rest[0]
      endIdx := strings.IndexByte(rest[1:], quote)
      if endIdx > 0 {
        target := rest[1 : 1+endIdx]
        if !strings.HasPrefix(target, "qrc:") && !strings.HasPrefix(target, ":") {
          relImports = append(relImports, target)
        }
      }
      continue
    }

    fields := strings.Fields(rest)
    if len(fields) > 0 {
      mod := strings.TrimRight(fields[0], ";")
      if mod != "" {
        modImports = append(modImports, mod)
      }
    }
  }

  return modImports, relImports
}

func isUnderDir(path string, root string) bool {
  if root == "" {
    return false
  }
  absRoot, err := filepath.Abs(root)
  if err != nil {
    absRoot = filepath.Clean(root)
  }
  rel, err := filepath.Rel(absRoot, path)
  if err != nil {
    return false
  }
  if rel == "." {
    return true
  }
  return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func normalizePathForKey(path string, baseDir string) string {
  cleaned := filepath.Clean(path)
  if baseDir != "" {
    absPath, err1 := filepath.Abs(cleaned)
    absBase, err2 := filepath.Abs(baseDir)
    if err1 == nil && err2 == nil {
      rel, err := filepath.Rel(absBase, absPath)
      if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
        return "$BASE/" + filepath.ToSlash(rel)
      }
    }
  }
  return filepath.ToSlash(cleaned)
}

func normalizeMappingForKey(mapping string, baseDir string) string {
  parts := strings.SplitN(mapping, "=", 2)
  if len(parts) != 2 {
    return normalizePathForKey(mapping, baseDir)
  }
  return normalizePathForKey(parts[0], baseDir) + "=" + normalizePathForKey(parts[1], baseDir)
}

func hashSingleFile(path string) (string, error) {
  f, err := os.Open(path)
  if err != nil {
    return "", err
  }
  defer f.Close()

  h := sha256.New()
  if _, err := io.Copy(h, f); err != nil {
    return "", err
  }
  return hex.EncodeToString(h.Sum(nil)), nil
}

func entryPaths(cacheDir string, key string) (string, string, string) {
  bucket := filepath.Join(cacheDir, key[:2])
  metaPath := filepath.Join(bucket, key+".meta.json")
  outPath := filepath.Join(bucket, key+".out")
  aotPath := filepath.Join(bucket, key+".aotstats")
  return metaPath, outPath, aotPath
}

func restoreFromCache(cfg config, key string, outputFile string) bool {
  metaPath, outPath, aotPath := entryPaths(cfg.cacheDir, key)

  metaBytes, err := os.ReadFile(metaPath)
  if err != nil {
    return false
  }

  var meta cacheMeta
  if err := json.Unmarshal(metaBytes, &meta); err != nil {
    return false
  }

  if err := copyFile(outPath, outputFile); err != nil {
    return false
  }

  if meta.HasAotStats {
    if err := copyFile(aotPath, outputFile+".aotstats"); err != nil {
      return false
    }
  }

  // Touch metadata mtime so LRU pruning keeps active entries.
  now := time.Now()
  _ = os.Chtimes(metaPath, now, now)

  if meta.Stdout != "" {
    _, _ = io.WriteString(os.Stdout, meta.Stdout)
  }
  if meta.Stderr != "" {
    _, _ = io.WriteString(os.Stderr, meta.Stderr)
  }
  return true
}

func storeToCache(cfg config, key string, outputFile string, stdout []byte, stderr []byte) error {
  metaPath, outPath, aotPath := entryPaths(cfg.cacheDir, key)
  bucket := filepath.Dir(metaPath)
  if err := os.MkdirAll(bucket, 0o755); err != nil {
    return err
  }

  if err := copyFileAtomic(outputFile, outPath); err != nil {
    return err
  }

  hasAot := false
  aotSrc := outputFile + ".aotstats"
  if info, err := os.Stat(aotSrc); err == nil && !info.IsDir() {
    if err := copyFileAtomic(aotSrc, aotPath); err != nil {
      return err
    }
    hasAot = true
  }

  meta := cacheMeta{
    HasAotStats: hasAot,
    Stdout:      string(stdout),
    Stderr:      string(stderr),
  }
  metaBytes, err := json.Marshal(meta)
  if err != nil {
    return err
  }

  // Write metadata last so readers only see committed entries.
  return writeFileAtomic(metaBytes, metaPath)
}

func copyFile(src string, dst string) error {
  if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
    return err
  }
  in, err := os.Open(src)
  if err != nil {
    return err
  }
  defer in.Close()

  out, err := os.Create(dst)
  if err != nil {
    return err
  }

  _, copyErr := io.Copy(out, in)
  closeErr := out.Close()
  if copyErr != nil {
    return copyErr
  }
  return closeErr
}

func copyFileAtomic(src string, dst string) error {
  data, err := os.ReadFile(src)
  if err != nil {
    return err
  }
  return writeFileAtomic(data, dst)
}

func writeFileAtomic(data []byte, dst string) error {
  dir := filepath.Dir(dst)
  tmp, err := os.CreateTemp(dir, ".tmp-*")
  if err != nil {
    return err
  }
  tmpName := tmp.Name()

  _, writeErr := tmp.Write(data)
  closeErr := tmp.Close()
  if writeErr != nil {
    _ = os.Remove(tmpName)
    return writeErr
  }
  if closeErr != nil {
    _ = os.Remove(tmpName)
    return closeErr
  }

  if err := os.Rename(tmpName, dst); err != nil {
    _ = os.Remove(tmpName)
    if _, statErr := os.Stat(dst); statErr == nil {
      return nil
    }
    return err
  }
  return nil
}

func runPassthrough(cfg config, args []string, reason string) int {
  if cfg.statsFile != "" {
    recordStat(cfg.statsFile, "pass", reason)
  }
  cmd := exec.Command(cfg.realBin, args...)
  cmd.Stdin = os.Stdin
  cmd.Stdout = os.Stdout
  cmd.Stderr = os.Stderr
  return exitCodeFromError(cmd.Run())
}

func runRealCaptured(realBin string, args []string) (int, []byte, []byte) {
  cmd := exec.Command(realBin, args...)
  var stdoutBuf bytes.Buffer
  var stderrBuf bytes.Buffer
  cmd.Stdout = &stdoutBuf
  cmd.Stderr = &stderrBuf
  err := cmd.Run()
  return exitCodeFromError(err), stdoutBuf.Bytes(), stderrBuf.Bytes()
}

func exitCodeFromError(err error) int {
  if err == nil {
    return 0
  }
  var exitErr *exec.ExitError
  if errors.As(err, &exitErr) {
    return exitErr.ExitCode()
  }
  fmt.Fprintf(os.Stderr, "qmlcachegen-cache: failed to run real binary: %v\n", err)
  return 1
}

func recordStat(statsFile string, kind string, reason string) {
  if statsFile == "" {
    return
  }
  if err := os.MkdirAll(filepath.Dir(statsFile), 0o755); err != nil {
    return
  }
  f, err := os.OpenFile(statsFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
  if err != nil {
    return
  }
  defer f.Close()

  if reason != "" {
    _, _ = fmt.Fprintf(f, "%s %s\n", kind, reason)
  } else {
    _, _ = fmt.Fprintf(f, "%s\n", kind)
  }
}

func runStatsCommand(args []string) int {
  cacheDir := os.Getenv("QMLCACHEGEN_CACHE_DIR")
  statsFile := os.Getenv("QMLCACHEGEN_STATS_FILE")
  for i := 0; i < len(args); i++ {
    if args[i] == "--cache-dir" && i+1 < len(args) {
      cacheDir = args[i+1]
      i++
    } else if args[i] == "--stats-file" && i+1 < len(args) {
      statsFile = args[i+1]
      i++
    }
  }
  if statsFile == "" && cacheDir != "" {
    statsFile = filepath.Join(cacheDir, "stats.log")
  }

  hits := 0
  misses := 0
  passes := 0
  passReasons := make(map[string]int)

  if statsFile != "" {
    f, err := os.Open(statsFile)
    if err == nil {
      scanner := bufio.NewScanner(f)
      for scanner.Scan() {
        fields := strings.Fields(scanner.Text())
        if len(fields) == 0 {
          continue
        }
        switch fields[0] {
        case "hit":
          hits++
        case "miss":
          misses++
        case "pass":
          passes++
          if len(fields) >= 2 {
            passReasons[fields[1]]++
          }
        }
      }
      _ = f.Close()
    }
  }

  totalCacheable := hits + misses
  hitRate := 0.0
  if totalCacheable > 0 {
    hitRate = float64(hits) * 100.0 / float64(totalCacheable)
  }

  entries, totalBytes := measureCacheDir(cacheDir)
  fmt.Printf(
    "qmlcachegen-cache: %d / %d hits (%.2f%%), %d misses, %d passthrough, %d cached entries (%.1f MB)\n",
    hits,
    totalCacheable,
    hitRate,
    misses,
    passes,
    entries,
    float64(totalBytes)/(1024*1024),
  )

  if len(passReasons) > 0 {
    var keys []string
    for k := range passReasons {
      keys = append(keys, k)
    }
    sort.Strings(keys)
    var parts []string
    for _, k := range keys {
      parts = append(parts, fmt.Sprintf("%s=%d", k, passReasons[k]))
    }
    fmt.Printf("passthrough breakdown: %s\n", strings.Join(parts, ", "))
  }
  return 0
}

type cacheEntryInfo struct {
  metaPath string
  outPath  string
  aotPath  string
  size     int64
  modTime  time.Time
}

func runPruneCommand(args []string) int {
  cacheDir := os.Getenv("QMLCACHEGEN_CACHE_DIR")
  maxMB := 256
  for i := 0; i < len(args); i++ {
    if args[i] == "--cache-dir" && i+1 < len(args) {
      cacheDir = args[i+1]
      i++
    } else if args[i] == "--max-mb" && i+1 < len(args) {
      if v, err := strconv.Atoi(args[i+1]); err == nil && v > 0 {
        maxMB = v
      }
      i++
    }
  }
  if cacheDir == "" {
    return 0
  }

  var entries []cacheEntryInfo
  var totalBytes int64

  _ = filepath.WalkDir(cacheDir, func(path string, d os.DirEntry, err error) error {
    if err != nil || d.IsDir() {
      return nil
    }
    if !strings.HasSuffix(d.Name(), ".meta.json") {
      return nil
    }
    info, statErr := d.Info()
    if statErr != nil {
      return nil
    }

    prefix := strings.TrimSuffix(path, ".meta.json")
    outPath := prefix + ".out"
    aotPath := prefix + ".aotstats"

    entrySize := info.Size()
    if outInfo, err := os.Stat(outPath); err == nil {
      entrySize += outInfo.Size()
    }
    if aotInfo, err := os.Stat(aotPath); err == nil {
      entrySize += aotInfo.Size()
    }

    entries = append(entries, cacheEntryInfo{
      metaPath: path,
      outPath:  outPath,
      aotPath:  aotPath,
      size:     entrySize,
      modTime:  info.ModTime(),
    })
    totalBytes += entrySize
    return nil
  })

  limitBytes := int64(maxMB) * 1024 * 1024
  if totalBytes <= limitBytes {
    return 0
  }

  // Evict oldest entries first until total size fits under the limit.
  sort.Slice(entries, func(i int, j int) bool {
    return entries[i].modTime.Before(entries[j].modTime)
  })

  removed := 0
  for _, e := range entries {
    if totalBytes <= limitBytes {
      break
    }
    _ = os.Remove(e.metaPath)
    _ = os.Remove(e.outPath)
    _ = os.Remove(e.aotPath)
    totalBytes -= e.size
    removed++
  }

  fmt.Printf("qmlcachegen-cache: pruned %d entries (remaining %.1f MB)\n", removed, float64(totalBytes)/(1024*1024))
  return 0
}

func measureCacheDir(cacheDir string) (int, int64) {
  if cacheDir == "" {
    return 0, 0
  }
  entries := 0
  var totalBytes int64
  _ = filepath.WalkDir(cacheDir, func(path string, d os.DirEntry, err error) error {
    if err != nil || d.IsDir() {
      return nil
    }
    if strings.HasSuffix(d.Name(), ".meta.json") {
      entries++
    }
    if info, statErr := d.Info(); statErr == nil {
      totalBytes += info.Size()
    }
    return nil
  })
  return entries, totalBytes
}
