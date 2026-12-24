package main

import "testing"

func TestProgressFormatterTracksUniqueObjectsAndLibs(t *testing.T) {
  f := newProgressFormatter(4, 2, `D:\a\repo\build.release`)

  cases := []struct {
    in   string
    want string
    emit bool
  }{
    {
      in:   `3> Obj: D:\a\repo\build.release\src\a.cpp.obj`,
      want: `[1/4 (25%)] Obj: src\a.cpp.obj`,
      emit: true,
    },
    {
      // Remote dispatch of the same object should not increment objDone twice.
      in:   `-> Obj: D:\a\repo\build.release\src\a.cpp.obj <REMOTE: 100.64.0.1>`,
      want: `[1/4 (25%)] Remote (100.64.0.1): src\a.cpp.obj`,
      emit: true,
    },
    {
      in:   `Got Result: 100.64.0.1 - D:\a\repo\build.release\src\a.cpp.obj (Success)`,
      want: "",
      emit: false,
    },
    {
      in:   `Got Result: 100.64.0.1 - D:\a\repo\build.release\src\b.cpp.obj (Failure)`,
      want: `Got Result: 100.64.0.1 - D:\a\repo\build.release\src\b.cpp.obj (Failure)`,
      emit: true,
    },
    {
      in:   `2> Obj: D:\a\repo\build.release\src\b.cpp.obj <CACHE>`,
      want: `[2/4 (50%)] Obj: src\b.cpp.obj <CACHE>`,
      emit: true,
    },
    {
      in:   `1> Lib: D:\a\repo\build.release\src\foo.lib`,
      want: `[Lib 1/2] src\foo.lib`,
      emit: true,
    },
    {
      in:   `1> Exe: D:\a\repo\build.release\src\app\MuseScore4.exe`,
      want: `[Exe] src\app\MuseScore4.exe`,
      emit: true,
    },
  }

  for _, tc := range cases {
    got, ok := f.formatLine(tc.in)
    if ok != tc.emit {
      t.Fatalf("formatLine(%q) emit=%v, want %v (got=%q)", tc.in, ok, tc.emit, got)
    }
    if got != tc.want {
      t.Fatalf("formatLine(%q) = %q, want %q", tc.in, got, tc.want)
    }
  }
}
