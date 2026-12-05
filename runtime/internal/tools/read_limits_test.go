package tools

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// allocatedBytes is how much run allocated, garbage included.
func allocatedBytes(run func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	run()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

func TestReadFileRefusesBinaryFiles(t *testing.T) {
	cwd := makeTempWorkspace(t, map[string]string{"image.bin": "\x89PNG\x00\x01\x02"})
	out, err := callCodingTool(t, context.Background(), BuiltinTools(), "read_file", map[string]any{"path": "image.bin"}, cwd)
	if err == nil || !strings.Contains(err.Error(), "not a text file") {
		t.Fatalf("expected a binary file to be refused, got text %q err=%v", out.Text, err)
	}
}

func TestReadFileRefusesWhatIsNotARegularFile(t *testing.T) {
	cwd := makeTempWorkspace(t, map[string]string{"dir/a.txt": "a"})
	for _, name := range []string{"read_file", "edit_file"} {
		input := map[string]any{"path": "dir"}
		if name == "edit_file" {
			input["old_string"], input["new_string"] = "a", "b"
		}
		_, err := callCodingTool(t, context.Background(), BuiltinTools(), name, input, cwd)
		if err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("%s on a directory: expected a clear refusal, got %v", name, err)
		}
	}
}

// A long file is cut off after MaxReadChars; only about that much of it may be loaded.
func TestReadFileLoadsOnlyTheHeadOfALargeFile(t *testing.T) {
	cwd := makeTempWorkspace(t, nil)
	const size = 32 << 20
	if err := os.WriteFile(filepath.Join(cwd, "big.log"), []byte(strings.Repeat("a", size)), 0o644); err != nil {
		t.Fatal(err)
	}
	tools := BuiltinTools()
	var text string
	allocated := allocatedBytes(func() {
		out, err := callCodingTool(t, context.Background(), tools, "read_file", map[string]any{"path": "big.log"}, cwd)
		if err != nil {
			t.Fatal(err)
		}
		text = out.Text
	})
	if want := strings.Repeat("a", MaxReadChars) + "\n…[truncated]"; text != want {
		t.Fatalf("expected the first %d characters and a marker, got %d bytes ending %q", MaxReadChars, len(text), text[max(0, len(text)-40):])
	}
	if allocated > size/2 {
		t.Fatalf("read_file allocated %d bytes for a %d byte file", allocated, size)
	}
}

// The part that is read must be long enough for MaxReadChars characters of any width, and the
// character cut in two at its end must not be shown.
func TestReadFileKeepsWideCharactersUpToTheLimit(t *testing.T) {
	for _, char := range []string{"é", "世", "😀"} {
		cwd := makeTempWorkspace(t, map[string]string{"wide.txt": "x" + strings.Repeat(char, MaxReadChars+10)})
		out, err := callCodingTool(t, context.Background(), BuiltinTools(), "read_file", map[string]any{"path": "wide.txt"}, cwd)
		if err != nil {
			t.Fatal(err)
		}
		if want := "x" + strings.Repeat(char, MaxReadChars-1) + "\n…[truncated]"; out.Text != want {
			t.Fatalf("%s: got %d bytes, want %d", char, len(out.Text), len(want))
		}
	}
}

func TestEditFileRefusesAnOversizedFileWithoutLoadingIt(t *testing.T) {
	cwd := makeTempWorkspace(t, nil)
	const size = 32 << 20
	target := filepath.Join(cwd, "big.log")
	if err := os.WriteFile(target, []byte(strings.Repeat("a", size)), 0o644); err != nil {
		t.Fatal(err)
	}
	tools := BuiltinTools()
	var editErr error
	allocated := allocatedBytes(func() {
		_, editErr = callCodingTool(t, context.Background(), tools, "edit_file", map[string]any{
			"path": "big.log", "old_string": "a", "new_string": "b",
		}, cwd)
	})
	if editErr == nil || !strings.Contains(editErr.Error(), "too large to edit") {
		t.Fatalf("expected the size limit, got %v", editErr)
	}
	if allocated > size/2 {
		t.Fatalf("edit_file allocated %d bytes to refuse a %d byte file", allocated, size)
	}
}
