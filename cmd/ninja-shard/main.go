package main

import (
  "bytes"
  "errors"
  "fmt"
  "os"
  "os/exec"
  "sort"
  "strconv"
  "strings"
)

type shardConfig struct {
  realNinja  string
  shardIndex int
  shardCount int
}

type ninjaEdge struct {
  outputs   []string
  implicitO []string
  rule      string
  inputs    []string
  implicitI []string
  orderOnly []string
}

func main() {
  cfg, err := loadShardConfig()
  if err != nil {
    fmt.Fprintf(os.Stderr, "ninja-shard: %v\n", err)
    os.Exit(1)
  }

  os.Exit(executeShard(cfg, os.Args[1:]))
}

func loadShardConfig() (shardConfig, error) {
  realNinja := strings.TrimSpace(os.Getenv("NINJA_REAL"))
  if realNinja == "" {
    return shardConfig{}, errors.New("NINJA_REAL is not set")
  }

  countStr := strings.TrimSpace(os.Getenv("NINJA_SHARD_COUNT"))
  indexStr := strings.TrimSpace(os.Getenv("NINJA_SHARD_INDEX"))
  shardCount, err := strconv.Atoi(countStr)
  if err != nil || shardCount < 1 {
    return shardConfig{}, fmt.Errorf("invalid NINJA_SHARD_COUNT: %q", countStr)
  }
  shardIndex, err := strconv.Atoi(indexStr)
  if err != nil || shardIndex < 0 || shardIndex >= shardCount {
    return shardConfig{}, fmt.Errorf("invalid NINJA_SHARD_INDEX: %q (count=%d)", indexStr, shardCount)
  }

  return shardConfig{
    realNinja:  realNinja,
    shardIndex: shardIndex,
    shardCount: shardCount,
  }, nil
}

type weightedObject struct {
  target string
  weight int64
}

func executeShard(cfg shardConfig, args []string) int {
  cwd, _ := os.Getwd()
  if shouldPassthrough(args, cwd) {
    return runCmd(cfg.realNinja, args)
  }
  if isInstallInvocation(args) {
    fmt.Println("ninja-shard: skipping install step in shard worker")
    return 0
  }

  buildNinjaBytes, err := os.ReadFile("build.ninja")
  if err != nil {
    fmt.Fprintf(os.Stderr, "ninja-shard: failed to read build.ninja: %v\n", err)
    return 1
  }

  allObjs, excludedQml := extractShardableObjects(buildNinjaBytes)
  if len(allObjs) == 0 {
    return runCmd(cfg.realNinja, args)
  }

  selected, shardWeight, totalWeight := selectBalancedShardTargets(allObjs, cfg.shardIndex, cfg.shardCount)
  if len(selected) == 0 {
    return 0
  }

  shardContent, rewrittenLibs := buildBarrierFreeShardNinja(buildNinjaBytes, selected)
  shardFile := "shard.ninja"
  if err := os.WriteFile(shardFile, shardContent, 0o644); err != nil {
    fmt.Fprintf(os.Stderr, "ninja-shard: failed to write %s: %v\n", shardFile, err)
    return 1
  }

  fmt.Printf(
    "ninja-shard [%d/%d]: compiling %d / %d C/C++ object targets (weight %.1f / %.1f MB, excluded %d qml/rcc targets, rewrote %d library barriers)\n",
    cfg.shardIndex+1,
    cfg.shardCount,
    len(selected),
    len(allObjs),
    float64(shardWeight)/(1024*1024),
    float64(totalWeight)/(1024*1024),
    excludedQml,
    rewrittenLibs,
  )

  forwarded := buildShardNinjaArgs(args, shardFile, "__musescore_shard")
  return runCmd(cfg.realNinja, forwarded)
}

func isSubbuildDir(cwd string) bool {
  lower := strings.ToLower(strings.ReplaceAll(cwd, "\\", "/"))
  return strings.Contains(lower, "cmakescratch") ||
    strings.Contains(lower, "cmaketmp") ||
    strings.Contains(lower, "/_deps/") ||
    strings.Contains(lower, "-subbuild")
}

func shouldPassthrough(args []string, cwd string) bool {
  if isSubbuildDir(cwd) {
    return true
  }

  for i := 0; i < len(args); i++ {
    arg := args[i]
    if arg == "--version" || arg == "-h" || arg == "--help" || arg == "-t" || strings.HasPrefix(arg, "-t") {
      return true
    }
    if arg == "-j" || arg == "-k" || arg == "-l" || arg == "-C" || arg == "-f" || arg == "-d" || arg == "-w" {
      i++
      continue
    }
    if strings.HasPrefix(arg, "-") {
      continue
    }
    if arg != "install" && arg != "install/strip" {
      return true
    }
  }
  return false
}

func isInstallInvocation(args []string) bool {
  for _, arg := range args {
    if arg == "install" || arg == "install/strip" {
      return true
    }
  }
  return false
}

func extractShardableObjects(buildNinja []byte) ([]weightedObject, int) {
  statements := splitNinjaStatements(string(buildNinja))
  var targets []weightedObject
  excludedQml := 0

  for _, stmt := range statements {
    if !strings.HasPrefix(stmt.logical, "build ") {
      continue
    }
    edge, ok := parseNinjaBuildEdge(stmt.logical)
    if !ok || !isCompileRule(edge.rule) {
      continue
    }

    edgeDependsOnQmlCache := edgeHasQmlCacheDep(edge)
    weight := estimateCompileWeight(edge.rule, edge.inputs)
    for _, out := range edge.outputs {
      if edgeDependsOnQmlCache || isExcludedQmlOrRccTarget(out) {
        excludedQml++
        continue
      }
      targets = append(targets, weightedObject{
        target: out,
        weight: weight,
      })
    }
  }

  sort.Slice(targets, func(i int, j int) bool {
    return targets[i].target < targets[j].target
  })
  return targets, excludedQml
}

func estimateCompileWeight(rule string, inputs []string) int64 {
  isC := strings.HasPrefix(rule, "C_COMPILER__")
  var total int64
  for _, tok := range inputs {
    path := unescapeNinjaToken(tok)
    lower := strings.ToLower(strings.ReplaceAll(path, "\\", "/"))
    if strings.Contains(lower, "/unity/") {
      unityWeight := estimateUnityFileWeight(path)
      if unityWeight > 0 {
        total += unityWeight
        continue
      }
    }
    var sz int64 = 1024
    if info, err := os.Stat(path); err == nil && !info.IsDir() && info.Size() > 0 {
      sz = info.Size()
    }
    // Plain C, thirdparty, and Qt resource .cpp files compile much faster per byte than C++ TUs.
    if isC || strings.Contains(lower, "thirdparty/") || strings.Contains(lower, "qrc_") {
      sz = sz / 10
      if sz < 256 {
        sz = 256
      }
    }
    total += sz
  }
  if total <= 0 {
    return 1024
  }
  return total
}

func estimateUnityFileWeight(unityPath string) int64 {
  data, err := os.ReadFile(unityPath)
  if err != nil {
    return 0
  }
  var total int64
  var fileCount int64
  for _, line := range strings.Split(string(data), "\n") {
    trimmed := strings.TrimSpace(line)
    if !strings.HasPrefix(trimmed, "#include") {
      continue
    }
    start := strings.IndexByte(trimmed, '"')
    if start < 0 {
      continue
    }
    end := strings.IndexByte(trimmed[start+1:], '"')
    if end <= 0 {
      continue
    }
    incPath := trimmed[start+1 : start+1+end]
    fileCount++
    if info, err := os.Stat(incPath); err == nil && !info.IsDir() {
      total += info.Size()
    }
  }
  if fileCount == 0 {
    return 0
  }
  // Each included C++ file adds fixed template/header parse overhead on top of raw bytes.
  total += fileCount * 32 * 1024
  lower := strings.ToLower(strings.ReplaceAll(unityPath, "\\", "/"))
  if strings.Contains(lower, "/engraving/") || strings.Contains(lower, "/notationscene/") {
    total = total * 3 / 2
  }
  return total
}

func edgeHasQmlCacheDep(edge ninjaEdge) bool {
  for _, tok := range edge.inputs {
    if isQmlCacheArtifact(tok) || unitySourceReferencesQmlCache(tok) {
      return true
    }
  }
  for _, tok := range edge.implicitI {
    if isQmlCacheArtifact(tok) {
      return true
    }
  }
  for _, tok := range edge.orderOnly {
    if isQmlCacheArtifact(tok) {
      return true
    }
  }
  return false
}

func unitySourceReferencesQmlCache(token string) bool {
  lower := strings.ToLower(strings.ReplaceAll(token, "\\", "/"))
  if !strings.Contains(lower, "/unity/") {
    return false
  }
  path := unescapeNinjaToken(token)
  data, err := os.ReadFile(path)
  if err != nil {
    return false
  }
  return strings.Contains(strings.ToLower(string(data)), "qmlcache")
}

func unescapeNinjaToken(token string) string {
  if !strings.Contains(token, "$") {
    return token
  }
  var b strings.Builder
  b.Grow(len(token))
  for i := 0; i < len(token); i++ {
    if token[i] == '$' && i+1 < len(token) {
      i++
      b.WriteByte(token[i])
      continue
    }
    b.WriteByte(token[i])
  }
  return b.String()
}

func isExcludedQmlOrRccTarget(target string) bool {
  lower := strings.ToLower(strings.ReplaceAll(target, "\\", "/"))
  return strings.Contains(lower, "qmlcache") ||
    strings.Contains(lower, "_qml.dir/") ||
    strings.Contains(lower, "_qmlplugin.dir/") ||
    strings.Contains(lower, "_qmlapi.dir/") ||
    strings.Contains(lower, "/.qt/rcc/") ||
    strings.Contains(lower, "/.rcc/")
}

func isQmlCacheArtifact(token string) bool {
  lower := strings.ToLower(strings.ReplaceAll(token, "\\", "/"))
  return strings.Contains(lower, "qmlcache") ||
    strings.HasSuffix(lower, ".aotstats")
}

func isCompileRule(rule string) bool {
  return strings.HasPrefix(rule, "CXX_COMPILER__") || strings.HasPrefix(rule, "C_COMPILER__")
}

func isLibraryLinkerRule(rule string) bool {
  return strings.HasPrefix(rule, "CXX_STATIC_LIBRARY_LINKER__") ||
    strings.HasPrefix(rule, "C_STATIC_LIBRARY_LINKER__") ||
    strings.HasPrefix(rule, "CXX_SHARED_LIBRARY_LINKER__") ||
    strings.HasPrefix(rule, "C_SHARED_LIBRARY_LINKER__") ||
    strings.HasPrefix(rule, "CXX_MODULE_LIBRARY_LINKER__") ||
    strings.HasPrefix(rule, "C_MODULE_LIBRARY_LINKER__")
}

func isObjectPath(token string) bool {
  lower := strings.ToLower(token)
  return strings.HasSuffix(lower, ".obj") || strings.HasSuffix(lower, ".o")
}

// selectBalancedShardTargets assigns objects to shards using Longest Processing Time first
// so that heavy Unity translation units are evenly balanced across all workers.
func selectBalancedShardTargets(objs []weightedObject, shardIndex int, shardCount int) ([]string, int64, int64) {
  sorted := make([]weightedObject, len(objs))
  copy(sorted, objs)
  sort.Slice(sorted, func(i int, j int) bool {
    if sorted[i].weight != sorted[j].weight {
      return sorted[i].weight > sorted[j].weight
    }
    return sorted[i].target < sorted[j].target
  })

  loads := make([]int64, shardCount)
  var selected []string
  var totalWeight int64

  for _, item := range sorted {
    bestShard := 0
    for s := 1; s < shardCount; s++ {
      if loads[s] < loads[bestShard] {
        bestShard = s
      }
    }
    loads[bestShard] += item.weight
    totalWeight += item.weight
    if bestShard == shardIndex {
      selected = append(selected, item.target)
    }
  }

  return selected, loads[shardIndex], totalWeight
}

func escapeNinjaTarget(target string) string {
  var b strings.Builder
  b.Grow(len(target))
  for i := 0; i < len(target); i++ {
    ch := target[i]
    if ch == '$' || ch == ' ' || ch == ':' {
      b.WriteByte('$')
    }
    b.WriteByte(ch)
  }
  return b.String()
}

// buildBarrierFreeShardNinja rewrites build.ninja so that non-linker edges keep all
// header/codegen dependencies (moc, uic, custom commands) without pulling in upstream
// static library compilation, linking, or qmlcachegen from other shards.
func buildBarrierFreeShardNinja(buildNinja []byte, selectedTargets []string) ([]byte, int) {
  statements := splitNinjaStatements(string(buildNinja))

  objOrderDeps := make(map[string][]string)
  libEdges := make(map[string]ninjaEdge)
  libAlias := make(map[string]string)

  for _, stmt := range statements {
    if !strings.HasPrefix(stmt.logical, "build ") {
      continue
    }
    edge, ok := parseNinjaBuildEdge(stmt.logical)
    if !ok {
      continue
    }

    if isCompileRule(edge.rule) {
      for _, out := range edge.outputs {
        objOrderDeps[out] = edge.orderOnly
      }
      continue
    }

    if isLibraryLinkerRule(edge.rule) {
      for _, out := range edge.outputs {
        libEdges[out] = edge
      }
    }
  }

  // Assign deterministic synthetic phony names for every library output.
  libKeys := make([]string, 0, len(libEdges))
  for out := range libEdges {
    libKeys = append(libKeys, out)
  }
  sort.Strings(libKeys)
  for idx, out := range libKeys {
    libAlias[out] = fmt.Sprintf("__shard_lib_deps_%d", idx)
  }

  // Rewrite library references in all non-linker edges (including autogen CUSTOM_COMMAND
  // timestamps and phony aliases) so shards only trigger header/codegen prerequisites.
  var outBuf bytes.Buffer
  outBuf.Grow(len(buildNinja) + 64*1024)

  for _, stmt := range statements {
    if strings.HasPrefix(stmt.logical, "build ") {
      edge, ok := parseNinjaBuildEdge(stmt.logical)
      if ok && !isLibraryLinkerRule(edge.rule) && !isExecutableLinkerRule(edge.rule) {
        if rewritten, changed := rewriteNonLinkerEdge(edge, libAlias); changed {
          outBuf.WriteString(rewritten)
          continue
        }
      }
    }
    outBuf.WriteString(stmt.raw)
  }

  // Append synthetic header/codegen-only dependency nodes for each library.
  outBuf.WriteString("\n# Synthetic library header-only dependency aliases for sharded compilation\n")
  for _, libOut := range libKeys {
    alias := libAlias[libOut]
    edge := libEdges[libOut]

    depSet := make(map[string]struct{})
    addDep := func(tok string) {
      if tok == "" || isObjectPath(tok) || isQmlCacheArtifact(tok) {
        return
      }
      if mapped, isLib := libAlias[tok]; isLib {
        if mapped != alias {
          depSet[mapped] = struct{}{}
        }
        return
      }
      depSet[tok] = struct{}{}
    }

    // Preserve any non-object inputs and order-only dependencies attached to the library edge.
    for _, tok := range edge.inputs {
      if isObjectPath(tok) {
        for _, ord := range objOrderDeps[tok] {
          addDep(ord)
        }
        continue
      }
      addDep(tok)
    }
    for _, tok := range edge.implicitI {
      addDep(tok)
    }
    for _, tok := range edge.orderOnly {
      addDep(tok)
    }

    deps := make([]string, 0, len(depSet))
    for d := range depSet {
      deps = append(deps, d)
    }
    sort.Strings(deps)

    outBuf.WriteString("build ")
    outBuf.WriteString(alias)
    outBuf.WriteString(": phony")
    if len(deps) > 0 {
      outBuf.WriteString(" ||")
      for _, d := range deps {
        outBuf.WriteString(" ")
        outBuf.WriteString(d)
      }
    }
    outBuf.WriteString("\n")
  }

  // Append the shard phony target listing only this worker's C/C++ object files.
  outBuf.WriteString("\nbuild __musescore_shard: phony")
  for _, t := range selectedTargets {
    outBuf.WriteString(" $\n  ")
    outBuf.WriteString(escapeNinjaTarget(t))
  }
  outBuf.WriteString("\n")

  return outBuf.Bytes(), len(libKeys)
}

func isExecutableLinkerRule(rule string) bool {
  return strings.HasPrefix(rule, "CXX_EXECUTABLE_LINKER__") ||
    strings.HasPrefix(rule, "C_EXECUTABLE_LINKER__")
}

func rewriteNonLinkerEdge(edge ninjaEdge, libAlias map[string]string) (string, bool) {
  changed := false
  stripQml := !isCompileRule(edge.rule)
  mapList := func(tokens []string, allowRewrite bool) []string {
    if !allowRewrite {
      return tokens
    }
    seen := make(map[string]struct{}, len(tokens))
    var res []string
    for _, tok := range tokens {
      if stripQml && isQmlCacheArtifact(tok) {
        changed = true
        continue
      }
      mapped := tok
      if alias, ok := libAlias[tok]; ok {
        mapped = alias
        changed = true
      }
      if _, dup := seen[mapped]; dup {
        continue
      }
      seen[mapped] = struct{}{}
      res = append(res, mapped)
    }
    return res
  }

  inputs := mapList(edge.inputs, edge.rule == "phony")
  implicits := mapList(edge.implicitI, true)
  orderOnly := mapList(edge.orderOnly, true)
  if !changed {
    return "", false
  }

  var b strings.Builder
  b.WriteString("build ")
  b.WriteString(strings.Join(edge.outputs, " "))
  if len(edge.implicitO) > 0 {
    b.WriteString(" | ")
    b.WriteString(strings.Join(edge.implicitO, " "))
  }
  b.WriteString(": ")
  b.WriteString(edge.rule)

  if len(inputs) > 0 {
    b.WriteString(" ")
    b.WriteString(strings.Join(inputs, " "))
  }

  if len(implicits) > 0 {
    b.WriteString(" | ")
    b.WriteString(strings.Join(implicits, " "))
  }

  if len(orderOnly) > 0 {
    b.WriteString(" || ")
    b.WriteString(strings.Join(orderOnly, " "))
  }
  b.WriteString("\n")
  return b.String(), true
}

type ninjaStatement struct {
  raw     string
  logical string
}

func splitNinjaStatements(content string) []ninjaStatement {
  var stmts []ninjaStatement
  lines := strings.SplitAfter(content, "\n")

  var rawBuf strings.Builder
  var logBuf strings.Builder

  for _, line := range lines {
    if line == "" {
      continue
    }
    rawBuf.WriteString(line)

    trimmedNL := strings.TrimRight(line, "\r\n")
    if hasNinjaLineContinuation(trimmedNL) {
      withoutDollar := trimmedNL[:len(trimmedNL)-1]
      if logBuf.Len() > 0 {
        logBuf.WriteString(strings.TrimLeft(withoutDollar, " \t"))
      } else {
        logBuf.WriteString(withoutDollar)
      }
      continue
    }

    if logBuf.Len() > 0 {
      logBuf.WriteString(strings.TrimLeft(trimmedNL, " \t"))
    } else {
      logBuf.WriteString(trimmedNL)
    }

    stmts = append(stmts, ninjaStatement{
      raw:     rawBuf.String(),
      logical: logBuf.String(),
    })
    rawBuf.Reset()
    logBuf.Reset()
  }

  if rawBuf.Len() > 0 {
    stmts = append(stmts, ninjaStatement{
      raw:     rawBuf.String(),
      logical: logBuf.String(),
    })
  }
  return stmts
}

func hasNinjaLineContinuation(line string) bool {
  count := 0
  for i := len(line) - 1; i >= 0 && line[i] == '$'; i-- {
    count++
  }
  return count%2 == 1
}

func parseNinjaBuildEdge(logical string) (ninjaEdge, bool) {
  if !strings.HasPrefix(logical, "build ") {
    return ninjaEdge{}, false
  }
  rest := logical[len("build "):]
  colonIdx := findUnescapedColon(rest)
  if colonIdx < 0 {
    return ninjaEdge{}, false
  }

  left := rest[:colonIdx]
  right := strings.TrimSpace(rest[colonIdx+1:])

  outTokens := splitNinjaTokens(left)
  var outputs []string
  var implicitO []string
  inImplicitO := false
  for _, tok := range outTokens {
    if tok == "|" {
      inImplicitO = true
      continue
    }
    if inImplicitO {
      implicitO = append(implicitO, tok)
    } else {
      outputs = append(outputs, tok)
    }
  }

  rightTokens := splitNinjaTokens(right)
  if len(rightTokens) == 0 {
    return ninjaEdge{}, false
  }
  rule := rightTokens[0]

  var inputs []string
  var implicitI []string
  var orderOnly []string
  section := 0
  for _, tok := range rightTokens[1:] {
    if tok == "|" {
      section = 1
      continue
    }
    if tok == "||" {
      section = 2
      continue
    }
    switch section {
    case 0:
      inputs = append(inputs, tok)
    case 1:
      implicitI = append(implicitI, tok)
    case 2:
      orderOnly = append(orderOnly, tok)
    }
  }

  return ninjaEdge{
    outputs:   outputs,
    implicitO: implicitO,
    rule:      rule,
    inputs:    inputs,
    implicitI: implicitI,
    orderOnly: orderOnly,
  }, true
}

func findUnescapedColon(s string) int {
  for i := 0; i < len(s); i++ {
    if s[i] == '$' && i+1 < len(s) {
      i++
      continue
    }
    if s[i] == ':' {
      return i
    }
  }
  return -1
}

func splitNinjaTokens(s string) []string {
  var tokens []string
  var cur strings.Builder

  for i := 0; i < len(s); i++ {
    ch := s[i]
    if ch == '$' && i+1 < len(s) {
      cur.WriteByte(ch)
      cur.WriteByte(s[i+1])
      i++
      continue
    }
    if ch == ' ' || ch == '\t' {
      if cur.Len() > 0 {
        tokens = append(tokens, cur.String())
        cur.Reset()
      }
      continue
    }
    cur.WriteByte(ch)
  }

  if cur.Len() > 0 {
    tokens = append(tokens, cur.String())
  }
  return tokens
}

func buildShardNinjaArgs(origArgs []string, shardFile string, phonyTarget string) []string {
  var out []string
  out = append(out, "-f", shardFile)

  for i := 0; i < len(origArgs); i++ {
    arg := origArgs[i]
    if arg == "-f" && i+1 < len(origArgs) {
      i++
      continue
    }
    if strings.HasPrefix(arg, "-f") {
      continue
    }
    if arg == "-j" || arg == "-k" || arg == "-l" || arg == "-C" || arg == "-d" || arg == "-w" {
      out = append(out, arg)
      if i+1 < len(origArgs) {
        i++
        out = append(out, origArgs[i])
      }
      continue
    }
    if strings.HasPrefix(arg, "-") {
      out = append(out, arg)
    }
  }

  out = append(out, phonyTarget)
  return out
}

func runCmd(bin string, args []string) int {
  cmd := exec.Command(bin, args...)
  cmd.Stdin = os.Stdin
  cmd.Stdout = os.Stdout
  cmd.Stderr = os.Stderr
  err := cmd.Run()
  if err == nil {
    return 0
  }
  var exitErr *exec.ExitError
  if errors.As(err, &exitErr) {
    return exitErr.ExitCode()
  }
  fmt.Fprintf(os.Stderr, "ninja-shard: failed to run %s: %v\n", bin, err)
  return 1
}
