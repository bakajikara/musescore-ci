package main

import (
  "bufio"
  "encoding/json"
  "flag"
  "fmt"
  "io"
  "os"
  "os/exec"
  "regexp"
  "strings"
)

type buildStats struct {
  Objects   int `json:"objects"`
  Libraries int `json:"libraries"`
}

var (
  localObjRe   = regexp.MustCompile(`^\d+>\s*Obj:\s*(.+)$`)
  remoteObjRe  = regexp.MustCompile(`^->\s*Obj:\s*(.+?)\s+<REMOTE:\s*([^>]+)>\s*$`)
  libLineRe    = regexp.MustCompile(`^\d+>\s*Lib:\s*(.+)$`)
  exeLineRe    = regexp.MustCompile(`^\d+>\s*Exe:\s*(.+)$`)
  gotSuccessRe = regexp.MustCompile(`^Got Result:\s+.+\(Success\)\s*$`)
)

type progressFormatter struct {
  totalObj    int
  totalLib    int
  stripPrefix string
  seenObj     map[string]bool
  seenLib     map[string]bool
  objDone     int
  libDone     int
}

func newProgressFormatter(totalObj int, totalLib int, stripPrefix string) *progressFormatter {
  prefix := strings.TrimRight(strings.ReplaceAll(stripPrefix, "/", `\`), `\`)
  if prefix != "" {
    prefix += `\`
  }
  return &progressFormatter{
    totalObj:    totalObj,
    totalLib:    totalLib,
    stripPrefix: strings.ToLower(prefix),
    seenObj:     make(map[string]bool),
    seenLib:     make(map[string]bool),
  }
}

func (f *progressFormatter) trimPath(raw string) string {
  trimmed := strings.TrimSpace(raw)
  if f.stripPrefix == "" {
    return trimmed
  }
  normalized := strings.ReplaceAll(trimmed, "/", `\`)
  if strings.HasPrefix(strings.ToLower(normalized), f.stripPrefix) {
    return normalized[len(f.stripPrefix):]
  }
  return trimmed
}

func (f *progressFormatter) formatObjCounter() string {
  if f.totalObj > 0 {
    pct := (f.objDone * 100) / f.totalObj
    if pct > 100 {
      pct = 100
    }
    return fmt.Sprintf("[%d/%d (%d%%)]", f.objDone, f.totalObj, pct)
  }
  return fmt.Sprintf("[%d]", f.objDone)
}

func (f *progressFormatter) formatLibCounter() string {
  if f.totalLib > 0 {
    return fmt.Sprintf("[Lib %d/%d]", f.libDone, f.totalLib)
  }
  return fmt.Sprintf("[Lib %d]", f.libDone)
}

// formatLine transforms a single FASTBuild output line.
// It returns the formatted line and whether the line should be emitted.
func (f *progressFormatter) formatLine(line string) (string, bool) {
  clean := strings.TrimRight(line, "\r\n")

  if gotSuccessRe.MatchString(clean) {
    return "", false
  }

  if m := remoteObjRe.FindStringSubmatch(clean); m != nil {
    objPath := strings.TrimSpace(m[1])
    worker := strings.TrimSpace(m[2])
    key := strings.ToLower(strings.ReplaceAll(objPath, "/", `\`))
    if !f.seenObj[key] {
      f.seenObj[key] = true
      f.objDone++
    }
    return fmt.Sprintf("%s Remote (%s): %s", f.formatObjCounter(), worker, f.trimPath(objPath)), true
  }

  if m := localObjRe.FindStringSubmatch(clean); m != nil {
    rest := strings.TrimSpace(m[1])
    suffix := ""
    objPath := rest
    if idx := strings.Index(rest, " <"); idx >= 0 {
      objPath = strings.TrimSpace(rest[:idx])
      suffix = rest[idx:]
    }
    key := strings.ToLower(strings.ReplaceAll(objPath, "/", `\`))
    if !f.seenObj[key] {
      f.seenObj[key] = true
      f.objDone++
    }
    return fmt.Sprintf("%s Obj: %s%s", f.formatObjCounter(), f.trimPath(objPath), suffix), true
  }

  if m := libLineRe.FindStringSubmatch(clean); m != nil {
    libPath := strings.TrimSpace(m[1])
    key := strings.ToLower(strings.ReplaceAll(libPath, "/", `\`))
    if !f.seenLib[key] {
      f.seenLib[key] = true
      f.libDone++
    }
    return fmt.Sprintf("%s %s", f.formatLibCounter(), f.trimPath(libPath)), true
  }

  if m := exeLineRe.FindStringSubmatch(clean); m != nil {
    exePath := strings.TrimSpace(m[1])
    return fmt.Sprintf("[Exe] %s", f.trimPath(exePath)), true
  }

  return clean, true
}

func loadStats(path string) (buildStats, error) {
  if path == "" {
    return buildStats{}, nil
  }
  raw, err := os.ReadFile(path)
  if err != nil {
    return buildStats{}, err
  }
  var st buildStats
  if err := json.Unmarshal(raw, &st); err != nil {
    return buildStats{}, err
  }
  return st, nil
}

func streamOutput(r io.Reader, w io.Writer, fmttr *progressFormatter) {
  scanner := bufio.NewScanner(r)
  scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
  for scanner.Scan() {
    out, ok := fmttr.formatLine(scanner.Text())
    if ok {
      fmt.Fprintln(w, out)
    }
  }
}

func main() {
  statsPath := flag.String("stats", "", "path to JSON stats file produced by fbuild-unity-order")
  stripPrefix := flag.String("strip-prefix", "", "directory prefix to strip from Obj/Lib/Exe paths")
  flag.Parse()

  args := flag.Args()
  if len(args) == 0 {
    fmt.Fprintf(os.Stderr, "usage: %s [-stats file] [-strip-prefix dir] -- <FBuild.exe> [args...]\n", os.Args[0])
    os.Exit(2)
  }

  st, err := loadStats(*statsPath)
  if err != nil {
    fmt.Fprintf(os.Stderr, "fbuild-progress: warning: read stats %s: %v\n", *statsPath, err)
  }

  cmd := exec.Command(args[0], args[1:]...)
  pr, pw := io.Pipe()
  cmd.Stdout = pw
  cmd.Stderr = pw

  if err := cmd.Start(); err != nil {
    fmt.Fprintf(os.Stderr, "fbuild-progress: start %s: %v\n", args[0], err)
    os.Exit(1)
  }

  done := make(chan struct{})
  fmttr := newProgressFormatter(st.Objects, st.Libraries, *stripPrefix)
  go func() {
    defer close(done)
    streamOutput(pr, os.Stdout, fmttr)
  }()

  waitErr := cmd.Wait()
  _ = pw.Close()
  <-done
  _ = pr.Close()

  if waitErr != nil {
    if exitErr, ok := waitErr.(*exec.ExitError); ok {
      os.Exit(exitErr.ExitCode())
    }
    fmt.Fprintf(os.Stderr, "fbuild-progress: wait failed: %v\n", waitErr)
    os.Exit(1)
  }
}
