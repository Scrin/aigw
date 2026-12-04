package notices

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestNoticesCurrent fails when the committed notices don't match what the tool writes for the current
// dependencies: run `go run ./internal/tools/notices` after changing them.
func TestNoticesCurrent(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the go command")
	}
	out := filepath.Join(t.TempDir(), "notices.txt")
	cmd := exec.Command("go", "run", "./internal/tools/notices", "-o", out)
	cmd.Dir = "../.."
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the notices tool: %v\n%s", err, b)
	}
	want, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != Text {
		t.Error("internal/notices/third-party-notices.txt is out of date: run go run ./internal/tools/notices")
	}
}
