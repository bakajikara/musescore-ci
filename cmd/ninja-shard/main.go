package main

import (
  "bufio"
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

func executeShard(cfg shardConfig, args []string) int {
  if shouldPassthrough(args) {
    return runCmd(cfg.realNinja, args)
  }
  if isInstallInvocation(args) {
    fmt.Println("ninja-shard: skipping install step in shard worker")
    return 0
  }

  rawTargets, err := queryNinjaTargets(cfg.realNinja)
  if err != nil {
    fmt.Fprintf(os.Stderr, "ninja-shard: failed to list targets: %v\n", err)
    return 1
  }

  allObjs, excludedQml := filterObjectTargets(rawTargets)
  selected := selectShardTargets(allObjs, cfg.shardIndex, cfg.shardCount)

  fmt.Printf(
    "ninja-shard [%d/%d]: compiling %d / %d C/C++ object targets (excluded %d qmlcache targets)\n",
    cfg.shardIndex+1,
    cfg.shardCount,
    len(selected),
    len(allObjs),
    excludedQml,
  )

  if len(selected) == 0 {
    return 0
  }

  shardFile := "shard.ninja"
  if err := writeShardNinjaFile(shardFile, selected); err != nil {
    fmt.Fprintf(os.Stderr, "ninja-shard: failed to write %s: %v\n", shardFile, err)
    return 1
  }

  forwarded := buildShardNinjaArgs(args, shardFile, "__musescore_shard")
  return runCmd(cfg.realNinja, forwarded)
}

func shouldPassthrough(args []string) bool {
  if cwd, err := os.Getwd(); err == nil {
    lowerCwd := strings.ToLower(cwd)
    if strings.Contains(lowerCwd, "cmakescratch") || strings.Contains(lowerCwd, "cmaketmp") {
      return true
    }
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

func queryNinjaTargets(realNinja string) ([]byte, error) {
  cmd := exec.Command(realNinja, "-t", "targets", "all")
  var stdout bytes.Buffer
  var stderr bytes.Buffer
  cmd.Stdout = &stdout
  cmd.Stderr = &stderr
  if err := cmd.Run(); err != nil {
    return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
  }
  return stdout.Bytes(), nil
}

func filterObjectTargets(raw []byte) ([]string, int) {
  var targets []string
  excludedQml := 0

  scanner := bufio.NewScanner(bytes.NewReader(raw))
  buf := make([]byte, 0, 64*1024)
  scanner.Buffer(buf, 1024*1024)

  for scanner.Scan() {
    line := strings.TrimSpace(scanner.Text())
    if line == "" {
      continue
    }
    colonIdx := strings.LastIndex(line, ":")
    if colonIdx <= 0 {
      continue
    }

    target := strings.TrimSpace(line[:colonIdx])
    rule := strings.TrimSpace(line[colonIdx+1:])
    if !isCompileRule(rule) {
      continue
    }

    lowerTarget := strings.ToLower(target)
    if strings.Contains(lowerTarget, "qmlcache") {
      excludedQml++
      continue
    }

    targets = append(targets, target)
  }

  sort.Strings(targets)
  return targets, excludedQml
}

func isCompileRule(rule string) bool {
  return strings.HasPrefix(rule, "CXX_COMPILER__") || strings.HasPrefix(rule, "C_COMPILER__")
}

func selectShardTargets(targets []string, shardIndex int, shardCount int) []string {
  var selected []string
  for i, target := range targets {
    if i%shardCount == shardIndex {
      selected = append(selected, target)
    }
  }
  return selected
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

func writeShardNinjaFile(path string, targets []string) error {
  var b strings.Builder
  b.WriteString("include build.ninja\n\n")
  b.WriteString("build __musescore_shard: phony")
  for _, t := range targets {
    b.WriteString(" $\n  ")
    b.WriteString(escapeNinjaTarget(t))
  }
  b.WriteString("\n")
  return os.WriteFile(path, []byte(b.String()), 0o644)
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
