package pathutil_test

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/XYZ1024-alt/tern-agy/internal/pathutil"
)

func TestNormalizeACPPathAndDisplay(t *testing.T) {
	if runtime.GOOS == "windows" {
		got := pathutil.NormalizeACPPath("/C:/Users/alice/repo/main.go")
		want := `C:\Users\alice\repo\main.go`
		if got != want {
			t.Fatalf("NormalizeACPPath = %q, want %q", got, want)
		}
		if !pathutil.SameDir("/D:/projects/tern-agy", `d:\projects\tern-agy`) {
			t.Fatal("expected SameDir to match case-insensitively on Windows")
		}
		disp := pathutil.DisplayPath("/D:/projects/tern-agy/internal/acp/client.go", `D:\projects\tern-agy`)
		if disp != "internal/acp/client.go" {
			t.Fatalf("DisplayPath = %q, want internal/acp/client.go", disp)
		}
	} else {
		got := pathutil.NormalizeACPPath("/home/alice/repo/main.go")
		if got != "/home/alice/repo/main.go" {
			t.Fatalf("NormalizeACPPath = %q, want /home/alice/repo/main.go", got)
		}
		disp := pathutil.DisplayPath("/home/alice/repo/cmd/main.go", "/home/alice/repo")
		if disp != "cmd/main.go" {
			t.Fatalf("DisplayPath = %q, want cmd/main.go", disp)
		}
	}
}

func TestFindAgySkipsPluginShimAndSelf(t *testing.T) {
	root := t.TempDir()
	exeName := "agy"
	if runtime.GOOS == "windows" {
		exeName = "agy.exe"
	}

	shimDir := filepath.Join(root, "plugin-data", "agy", "shims")
	realDir := filepath.Join(root, "real-agy", "bin")
	if err := os.MkdirAll(shimDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}

	shimBin := filepath.Join(shimDir, exeName)
	realBin := filepath.Join(realDir, exeName)
	if err := os.WriteFile(shimBin, []byte("shim"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(realBin, []byte("real"), 0o755); err != nil {
		t.Fatal(err)
	}

	pathVal := shimDir + string(os.PathListSeparator) + realDir
	found, err := pathutil.FindAgyWithEnv(runtime.GOOS, shimBin, func(k string) string {
		if k == "PATH" {
			return pathVal
		}
		return ""
	})
	if err != nil {
		t.Fatalf("FindAgyWithEnv failed: %v", err)
	}
	if !pathutil.SameDir(found, realBin) {
		t.Fatalf("FindAgyWithEnv returned %q, want %q", found, realBin)
	}
}

func TestNormalizeACPPathUnescapesFileURI(t *testing.T) {
	if runtime.GOOS == "windows" {
		got := pathutil.NormalizeACPPath("file:///C:/Users/alice/Application%20Support/Tern/file%20name.go")
		want := `C:\Users\alice\Application Support\Tern\file name.go`
		if got != want {
			t.Fatalf("NormalizeACPPath = %q, want %q", got, want)
		}
		return
	}
	got := pathutil.NormalizeACPPath("file:///Users/alice/Application%20Support/Tern/file%20name.go")
	want := "/Users/alice/Application Support/Tern/file name.go"
	if got != want {
		t.Fatalf("NormalizeACPPath = %q, want %q", got, want)
	}
}

func TestFindAgySkipsNonExecutableOnUnix(t *testing.T) {
	if runtime.GOOS == "windows" {
		return
	}
	root := t.TempDir()
	badDir := filepath.Join(root, "bad")
	goodDir := filepath.Join(root, "good")
	if err := os.MkdirAll(badDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(goodDir, 0o755); err != nil {
		t.Fatal(err)
	}
	nonExec := filepath.Join(badDir, "agy")
	realExec := filepath.Join(goodDir, "agy")
	if err := os.WriteFile(nonExec, []byte("not-exec"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(realExec, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	found, err := pathutil.FindAgyWithEnv(runtime.GOOS, "", func(k string) string {
		if k == "PATH" {
			return badDir + ":" + goodDir
		}
		return ""
	})
	if err != nil {
		t.Fatalf("FindAgyWithEnv failed: %v", err)
	}
	if !pathutil.SameDir(found, realExec) {
		t.Fatalf("FindAgyWithEnv returned %q, want %q", found, realExec)
	}
}
