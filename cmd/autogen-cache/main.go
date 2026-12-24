package main

import (
  "archive/tar"
  "bufio"
  "bytes"
  "crypto/sha256"
  "encoding/hex"
  "encoding/json"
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

const cacheFormatVersion = "autogen-cache-v1"

type autogenInfo struct {
  BuildDir          string          `json:"BUILD_DIR"`
  DepFile           string          `json:"DEP_FILE"`
  ParseCacheFile    string          `json:"PARSE_CACHE_FILE"`
  SettingsFile      string          `json:"SETTINGS_FILE"`
  QtMocExecutable   string          `json:"QT_MOC_EXECUTABLE"`
  QtUicExecutable   string          `json:"QT_UIC_EXECUTABLE"`
  Sources           [][]any         `json:"SOURCES"`
  Headers           [][]any         `json:"HEADERS"`
  CxxModuleUnits    [][]any         `json:"CXX_MODULE_UNITS"`
  RawExtraDepConfig json.RawMessage `json:"-"`
}

type extraDepHash struct {
  Path   string `json:"path"`
  SHA256 string `json:"sha256"`
}

type cacheMeta struct {
  Version   string         `json:"version"`
  ExtraDeps []extraDepHash `json:"extra_deps,omitempty"`
  Stdout    string         `json:"stdout,omitempty"`
  Stderr    string         `json:"stderr,omitempty"`
}

type config struct {
  cacheDir  string
  statsFile string
  qtRoot    string
  mocHash   string
  uicHash   string
  disabled  bool
  debug     bool
}

func main() {
  if len(os.Args) >= 2 && os.Args[1] == "--autogen-cache-stats" {
    os.Exit(runStatsCommand(os.Args[2:]))
  }
  if len(os.Args) >= 2 && os.Args[1] == "--autogen-cache-prune" {
    os.Exit(runPruneCommand(os.Args[2:]))
  }

  if len(os.Args) < 2 {
    fmt.Fprintf(os.Stderr, "usage: %s <cmake-exe> -E cmake_autogen <AutogenInfo.json> [config]\n", os.Args[0])
    os.Exit(2)
  }

  cfg := loadConfig()
  exitCode := execute(cfg, os.Args[1], os.Args[2:])
  os.Exit(exitCode)
}

func loadConfig() config {
  cacheDir := strings.TrimSpace(os.Getenv("AUTOGEN_CACHE_DIR"))
  statsFile := strings.TrimSpace(os.Getenv("AUTOGEN_STATS_FILE"))
  if statsFile == "" && cacheDir != "" {
    statsFile = filepath.Join(cacheDir, "stats.log")
  }
  qtRoot := strings.TrimSpace(os.Getenv("AUTOGEN_QT_ROOT"))
  if qtRoot == "" {
    qtRoot = strings.TrimSpace(os.Getenv("QT_ROOT_DIR"))
  }
  disableVal := strings.ToLower(strings.TrimSpace(os.Getenv("AUTOGEN_CACHE_DISABLE")))
  debugVal := strings.ToLower(strings.TrimSpace(os.Getenv("AUTOGEN_CACHE_DEBUG")))

  return config{
    cacheDir:  cacheDir,
    statsFile: statsFile,
    qtRoot:    qtRoot,
    mocHash:   strings.TrimSpace(os.Getenv("AUTOGEN_MOC_HASH")),
    uicHash:   strings.TrimSpace(os.Getenv("AUTOGEN_UIC_HASH")),
    disabled:  disableVal == "1" || disableVal == "true",
    debug:     debugVal == "1" || debugVal == "true",
  }
}

func execute(cfg config, cmakeExe string, args []string) int {
  if cfg.disabled || cfg.cacheDir == "" {
    return runPassthrough(cfg, cmakeExe, args, "disabled")
  }

  infoPath, cfgName, ok := parseAutogenArgs(args)
  if !ok {
    return runPassthrough(cfg, cmakeExe, args, "not-cmake-autogen")
  }

  infoRaw, err := os.ReadFile(infoPath)
  if err != nil {
    if cfg.debug {
      fmt.Fprintf(os.Stderr, "autogen-cache: read %s: %v\n", infoPath, err)
    }
    return runPassthrough(cfg, cmakeExe, args, "read-info-error")
  }

  var info autogenInfo
  if err := json.Unmarshal(infoRaw, &info); err != nil || info.BuildDir == "" {
    if cfg.debug {
      fmt.Fprintf(os.Stderr, "autogen-cache: parse %s: %v\n", infoPath, err)
    }
    return runPassthrough(cfg, cmakeExe, args, "parse-info-error")
  }

  primaryInputs := collectPrimaryInputs(info)
  key, err := computeCacheKey(cfg, info, infoRaw, cfgName, primaryInputs)
  if err != nil {
    if cfg.debug {
      fmt.Fprintf(os.Stderr, "autogen-cache: key error: %v\n", err)
    }
    return runPassthrough(cfg, cmakeExe, args, "key-error")
  }

  if restoreFromCache(cfg, key, info) {
    recordStat(cfg.statsFile, "hit", "")
    return 0
  }

  exitCode, stdout, stderr := runRealCaptured(cmakeExe, args)
  if len(stdout) > 0 {
    _, _ = os.Stdout.Write(stdout)
  }
  if len(stderr) > 0 {
    _, _ = os.Stderr.Write(stderr)
  }

  if exitCode == 0 {
    if storeErr := storeToCache(cfg, key, info, primaryInputs, stdout, stderr); storeErr != nil && cfg.debug {
      fmt.Fprintf(os.Stderr, "autogen-cache: store warning: %v\n", storeErr)
    }
  }

  recordStat(cfg.statsFile, "miss", "")
  return exitCode
}

func parseAutogenArgs(args []string) (string, string, bool) {
  if len(args) < 3 {
    return "", "", false
  }
  if args[0] != "-E" || args[1] != "cmake_autogen" {
    return "", "", false
  }
  infoPath := args[2]
  cfgName := ""
  if len(args) >= 4 {
    cfgName = args[3]
  }
  return infoPath, cfgName, true
}

func collectPrimaryInputs(info autogenInfo) []string {
  seen := make(map[string]bool)
  var files []string
  addList := func(entries [][]any) {
    for _, entry := range entries {
      if len(entry) == 0 {
        continue
      }
      p, ok := entry[0].(string)
      if !ok || p == "" {
        continue
      }
      norm := normPathKey(p)
      if !seen[norm] {
        seen[norm] = true
        files = append(files, p)
      }
    }
  }
  addList(info.Headers)
  addList(info.Sources)
  addList(info.CxxModuleUnits)
  sort.Strings(files)
  return files
}

func normPathKey(p string) string {
  return strings.ToLower(strings.ReplaceAll(filepath.Clean(p), "\\", "/"))
}

func hashFile(path string) (string, error) {
  fh, err := os.Open(path)
  if err != nil {
    return "", err
  }
  defer fh.Close()

  h := sha256.New()
  if _, err := io.Copy(h, fh); err != nil {
    return "", err
  }
  return hex.EncodeToString(h.Sum(nil)), nil
}

func computeCacheKey(
  cfg config,
  info autogenInfo,
  infoRaw []byte,
  cfgName string,
  primaryInputs []string,
) (string, error) {
  h := sha256.New()
  writeKV := func(k string, v string) {
    _, _ = io.WriteString(h, k)
    _, _ = io.WriteString(h, "=")
    _, _ = io.WriteString(h, v)
    _, _ = io.WriteString(h, "\n")
  }

  writeKV("version", cacheFormatVersion)
  writeKV("config", cfgName)

  infoHash := sha256.Sum256(infoRaw)
  writeKV("info_json", hex.EncodeToString(infoHash[:]))

  if cfg.mocHash != "" {
    writeKV("moc", cfg.mocHash)
  } else if info.QtMocExecutable != "" {
    mh, err := hashFile(info.QtMocExecutable)
    if err != nil {
      return "", fmt.Errorf("hash moc executable: %w", err)
    }
    writeKV("moc", mh)
  }

  if cfg.uicHash != "" {
    writeKV("uic", cfg.uicHash)
  } else if info.QtUicExecutable != "" {
    uh, err := hashFile(info.QtUicExecutable)
    if err != nil {
      return "", fmt.Errorf("hash uic executable: %w", err)
    }
    writeKV("uic", uh)
  }

  for _, fpath := range primaryInputs {
    fh, err := hashFile(fpath)
    if err != nil {
      if os.IsNotExist(err) {
        writeKV("input:"+normPathKey(fpath), "MISSING")
        continue
      }
      return "", fmt.Errorf("hash input %s: %w", fpath, err)
    }
    writeKV("input:"+normPathKey(fpath), fh)
  }

  return hex.EncodeToString(h.Sum(nil)), nil
}

func cacheEntryPaths(cacheDir string, key string) (string, string) {
  sub := filepath.Join(cacheDir, key[:2])
  return filepath.Join(sub, key+".tar"), filepath.Join(sub, key+".meta.json")
}

func restoreFromCache(cfg config, key string, info autogenInfo) bool {
  tarPath, metaPath := cacheEntryPaths(cfg.cacheDir, key)
  metaBytes, err := os.ReadFile(metaPath)
  if err != nil {
    return false
  }

  var meta cacheMeta
  if err := json.Unmarshal(metaBytes, &meta); err != nil || meta.Version != cacheFormatVersion {
    return false
  }

  // Verify every extra header recorded in the depfile still matches on disk.
  for _, dep := range meta.ExtraDeps {
    curHash, err := hashFile(dep.Path)
    if err != nil || curHash != dep.SHA256 {
      return false
    }
  }

  fh, err := os.Open(tarPath)
  if err != nil {
    return false
  }
  defer fh.Close()

  if err := os.MkdirAll(info.BuildDir, 0755); err != nil {
    return false
  }

  extraTargets := map[string]string{
    "__extra__/depfile":    info.DepFile,
    "__extra__/parsecache": info.ParseCacheFile,
    "__extra__/settings":   info.SettingsFile,
  }

  tr := tar.NewReader(fh)
  for {
    hdr, err := tr.Next()
    if errors.Is(err, io.EOF) {
      break
    }
    if err != nil {
      return false
    }
    if hdr.Typeflag != tar.TypeReg {
      continue
    }

    var destPath string
    if mapped, isExtra := extraTargets[hdr.Name]; isExtra {
      if mapped == "" {
        continue
      }
      destPath = mapped
    } else {
      rel := filepath.FromSlash(hdr.Name)
      if filepath.IsAbs(rel) || strings.HasPrefix(rel, "..") {
        return false
      }
      destPath = filepath.Join(info.BuildDir, rel)
    }

    content, err := io.ReadAll(tr)
    if err != nil {
      return false
    }
    if err := writeFileIfChanged(destPath, content); err != nil {
      return false
    }
  }

  // Touch cache entry mtime so LRU pruning retains active entries.
  now := time.Now()
  _ = os.Chtimes(tarPath, now, now)
  _ = os.Chtimes(metaPath, now, now)

  if meta.Stdout != "" {
    _, _ = os.Stdout.WriteString(meta.Stdout)
  }
  if meta.Stderr != "" {
    _, _ = os.Stderr.WriteString(meta.Stderr)
  }
  return true
}

func writeFileIfChanged(path string, content []byte) error {
  existing, err := os.ReadFile(path)
  if err == nil && bytes.Equal(existing, content) {
    return nil
  }
  if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
    return err
  }
  tmpPath := fmt.Sprintf("%s.tmp.%d", path, os.Getpid())
  if err := os.WriteFile(tmpPath, content, 0644); err != nil {
    return err
  }
  if err := os.Rename(tmpPath, path); err != nil {
    _ = os.Remove(tmpPath)
    return err
  }
  return nil
}

func parseDepFile(depPath string) []string {
  raw, err := os.ReadFile(depPath)
  if err != nil {
    return nil
  }
  // Join line continuations and drop the leading "target:" prefix.
  text := strings.ReplaceAll(string(raw), "\r\n", "\n")
  text = strings.ReplaceAll(text, "\\\n", " ")
  colonIdx := strings.IndexByte(text, ':')
  if colonIdx >= 0 {
    // Handle Windows drive letter colons in the target path before ": ".
    if sepIdx := strings.Index(text, ": "); sepIdx >= 0 {
      text = text[sepIdx+2:]
    } else {
      text = text[colonIdx+1:]
    }
  }

  var deps []string
  var cur strings.Builder
  escaped := false
  for i := 0; i < len(text); i++ {
    ch := text[i]
    if escaped {
      cur.WriteByte(ch)
      escaped = false
      continue
    }
    if ch == '\\' && i+1 < len(text) && (text[i+1] == ' ' || text[i+1] == '#' || text[i+1] == '$') {
      escaped = true
      continue
    }
    if ch == ' ' || ch == '\t' || ch == '\n' {
      if cur.Len() > 0 {
        deps = append(deps, cur.String())
        cur.Reset()
      }
      continue
    }
    cur.WriteByte(ch)
  }
  if cur.Len() > 0 {
    deps = append(deps, cur.String())
  }
  return deps
}

func isStaticSystemHeader(p string, qtRoot string) bool {
  norm := normPathKey(p)
  if qtRoot != "" {
    qtNorm := normPathKey(qtRoot)
    if strings.HasPrefix(norm, qtNorm+"/") {
      return true
    }
  }
  for _, prefix := range []string{
    "c:/program files/",
    "c:/program files (x86)/",
    "/usr/include/",
  } {
    if strings.HasPrefix(norm, prefix) {
      return true
    }
  }
  return false
}

func collectExtraDepHashes(cfg config, info autogenInfo, primaryInputs []string) []extraDepHash {
  if info.DepFile == "" {
    return nil
  }
  primarySet := make(map[string]bool, len(primaryInputs))
  for _, p := range primaryInputs {
    primarySet[normPathKey(p)] = true
  }
  buildNorm := normPathKey(info.BuildDir)

  rawDeps := parseDepFile(info.DepFile)
  seen := make(map[string]bool)
  var extras []extraDepHash
  for _, dep := range rawDeps {
    norm := normPathKey(dep)
    if norm == "" || seen[norm] || primarySet[norm] {
      continue
    }
    if strings.HasPrefix(norm, buildNorm+"/") || isStaticSystemHeader(dep, cfg.qtRoot) {
      continue
    }
    seen[norm] = true
    fh, err := hashFile(dep)
    if err != nil {
      continue
    }
    extras = append(extras, extraDepHash{Path: dep, SHA256: fh})
  }
  sort.Slice(extras, func(i int, j int) bool {
    return extras[i].Path < extras[j].Path
  })
  return extras
}

func addFileToTar(tw *tar.Writer, diskPath string, arcName string) error {
  info, err := os.Stat(diskPath)
  if err != nil || !info.Mode().IsRegular() {
    return err
  }
  hdr := &tar.Header{
    Name:    arcName,
    Mode:    0644,
    Size:    info.Size(),
    ModTime: time.Unix(1700000000, 0),
  }
  if err := tw.WriteHeader(hdr); err != nil {
    return err
  }
  fh, err := os.Open(diskPath)
  if err != nil {
    return err
  }
  defer fh.Close()
  _, err = io.Copy(tw, fh)
  return err
}

func storeToCache(
  cfg config,
  key string,
  info autogenInfo,
  primaryInputs []string,
  stdout []byte,
  stderr []byte,
) error {
  tarPath, metaPath := cacheEntryPaths(cfg.cacheDir, key)
  if err := os.MkdirAll(filepath.Dir(tarPath), 0755); err != nil {
    return err
  }

  tmpTar := fmt.Sprintf("%s.tmp.%d", tarPath, os.Getpid())
  fh, err := os.Create(tmpTar)
  if err != nil {
    return err
  }

  tw := tar.NewWriter(fh)
  buildAbs, err := filepath.Abs(info.BuildDir)
  if err != nil {
    _ = tw.Close()
    _ = fh.Close()
    _ = os.Remove(tmpTar)
    return err
  }

  walkErr := filepath.Walk(buildAbs, func(path string, fi os.FileInfo, werr error) error {
    if werr != nil {
      return werr
    }
    if !fi.Mode().IsRegular() {
      return nil
    }
    rel, err := filepath.Rel(buildAbs, path)
    if err != nil {
      return err
    }
    return addFileToTar(tw, path, filepath.ToSlash(rel))
  })
  if walkErr != nil {
    _ = tw.Close()
    _ = fh.Close()
    _ = os.Remove(tmpTar)
    return walkErr
  }

  // Also archive auxiliary files outside BUILD_DIR if present.
  buildNorm := normPathKey(buildAbs)
  for arcName, diskPath := range map[string]string{
    "__extra__/depfile":    info.DepFile,
    "__extra__/parsecache": info.ParseCacheFile,
    "__extra__/settings":   info.SettingsFile,
  } {
    if diskPath == "" {
      continue
    }
    if strings.HasPrefix(normPathKey(diskPath), buildNorm+"/") {
      continue
    }
    if st, err := os.Stat(diskPath); err == nil && st.Mode().IsRegular() {
      if err := addFileToTar(tw, diskPath, arcName); err != nil {
        _ = tw.Close()
        _ = fh.Close()
        _ = os.Remove(tmpTar)
        return err
      }
    }
  }

  if err := tw.Close(); err != nil {
    _ = fh.Close()
    _ = os.Remove(tmpTar)
    return err
  }
  if err := fh.Close(); err != nil {
    _ = os.Remove(tmpTar)
    return err
  }

  if err := os.Rename(tmpTar, tarPath); err != nil {
    _ = os.Remove(tmpTar)
    return err
  }

  meta := cacheMeta{
    Version:   cacheFormatVersion,
    ExtraDeps: collectExtraDepHashes(cfg, info, primaryInputs),
    Stdout:    string(stdout),
    Stderr:    string(stderr),
  }
  metaBytes, err := json.Marshal(meta)
  if err != nil {
    return err
  }
  tmpMeta := fmt.Sprintf("%s.tmp.%d", metaPath, os.Getpid())
  if err := os.WriteFile(tmpMeta, metaBytes, 0644); err != nil {
    return err
  }
  if err := os.Rename(tmpMeta, metaPath); err != nil {
    _ = os.Remove(tmpMeta)
    return err
  }
  return nil
}

func runRealCaptured(cmakeExe string, args []string) (int, []byte, []byte) {
  cmd := exec.Command(cmakeExe, args...)
  var outBuf, errBuf bytes.Buffer
  cmd.Stdout = &outBuf
  cmd.Stderr = &errBuf
  err := cmd.Run()
  if err == nil {
    return 0, outBuf.Bytes(), errBuf.Bytes()
  }
  var exitErr *exec.ExitError
  if errors.As(err, &exitErr) {
    return exitErr.ExitCode(), outBuf.Bytes(), errBuf.Bytes()
  }
  fmt.Fprintf(os.Stderr, "autogen-cache: exec %s: %v\n", cmakeExe, err)
  return 1, outBuf.Bytes(), errBuf.Bytes()
}

func runPassthrough(cfg config, cmakeExe string, args []string, reason string) int {
  cmd := exec.Command(cmakeExe, args...)
  cmd.Stdin = os.Stdin
  cmd.Stdout = os.Stdout
  cmd.Stderr = os.Stderr
  err := cmd.Run()
  recordStat(cfg.statsFile, "passthrough", reason)
  if err == nil {
    return 0
  }
  var exitErr *exec.ExitError
  if errors.As(err, &exitErr) {
    return exitErr.ExitCode()
  }
  fmt.Fprintf(os.Stderr, "autogen-cache: exec %s: %v\n", cmakeExe, err)
  return 1
}

func recordStat(statsFile string, kind string, detail string) {
  if statsFile == "" {
    return
  }
  if err := os.MkdirAll(filepath.Dir(statsFile), 0755); err != nil {
    return
  }
  fh, err := os.OpenFile(statsFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
  if err != nil {
    return
  }
  defer fh.Close()
  line := kind
  if detail != "" {
    line += " " + detail
  }
  _, _ = fh.WriteString(line + "\n")
}

func runStatsCommand(args []string) int {
  cfg := loadConfig()
  hits := 0
  misses := 0
  passthrough := 0

  if cfg.statsFile != "" {
    if fh, err := os.Open(cfg.statsFile); err == nil {
      scanner := bufio.NewScanner(fh)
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
        case "passthrough":
          passthrough++
        }
      }
      _ = fh.Close()
    }
  }

  entries, totalBytes := scanCacheSize(cfg.cacheDir)
  total := hits + misses
  rate := 0.0
  if total > 0 {
    rate = float64(hits) * 100.0 / float64(total)
  }
  fmt.Printf(
    "autogen-cache: %d / %d hits (%.2f%%), %d misses, %d passthrough, %d cached entries (%.1f MB)\n",
    hits,
    total,
    rate,
    misses,
    passthrough,
    entries,
    float64(totalBytes)/(1024.0*1024.0),
  )
  return 0
}

type cacheItem struct {
  tarPath  string
  metaPath string
  size     int64
  modTime  time.Time
}

func scanCacheSize(cacheDir string) (int, int64) {
  if cacheDir == "" {
    return 0, 0
  }
  entries := 0
  var total int64
  _ = filepath.Walk(cacheDir, func(path string, info os.FileInfo, err error) error {
    if err != nil || info.IsDir() {
      return nil
    }
    total += info.Size()
    if strings.HasSuffix(info.Name(), ".meta.json") {
      entries++
    }
    return nil
  })
  return entries, total
}

func runPruneCommand(args []string) int {
  cfg := loadConfig()
  maxMB := 256
  for i := 0; i < len(args); i++ {
    if args[i] == "--max-mb" && i+1 < len(args) {
      if v, err := strconv.Atoi(args[i+1]); err == nil && v > 0 {
        maxMB = v
      }
      i++
    }
  }
  if cfg.cacheDir == "" {
    return 0
  }

  var items []cacheItem
  var total int64
  _ = filepath.Walk(cfg.cacheDir, func(path string, info os.FileInfo, err error) error {
    if err != nil || info.IsDir() || !strings.HasSuffix(info.Name(), ".meta.json") {
      return nil
    }
    tarPath := strings.TrimSuffix(path, ".meta.json") + ".tar"
    size := info.Size()
    if st, err := os.Stat(tarPath); err == nil {
      size += st.Size()
    }
    items = append(items, cacheItem{
      tarPath:  tarPath,
      metaPath: path,
      size:     size,
      modTime:  info.ModTime(),
    })
    total += size
    return nil
  })

  limitBytes := int64(maxMB) * 1024 * 1024
  if total <= limitBytes {
    return 0
  }

  sort.Slice(items, func(i int, j int) bool {
    return items[i].modTime.Before(items[j].modTime)
  })

  pruned := 0
  for _, item := range items {
    if total <= limitBytes {
      break
    }
    _ = os.Remove(item.tarPath)
    _ = os.Remove(item.metaPath)
    total -= item.size
    pruned++
  }
  fmt.Printf("autogen-cache: pruned %d entries (remaining %.1f MB)\n", pruned, float64(total)/(1024.0*1024.0))
  return 0
}
