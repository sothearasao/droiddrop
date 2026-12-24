package ui

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"

	"droiddrop/internal/adb"
)

// Needs the internet, so it runs only when asked to.
func TestGetADB(t *testing.T) {
	if os.Getenv("DROIDDROP_TEST_DOWNLOAD") == "" {
		t.Skip("set DROIDDROP_TEST_DOWNLOAD to run this")
	}
	t.Setenv("DROIDDROP_HOME", t.TempDir())
	if err := getADB(context.Background(), adbURL()); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(adb.Own(), "version").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "Android Debug Bridge") {
		t.Fatalf("%v: %s", err, out)
	}
	t.Log(string(out))
}

func TestList(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"b.txt", ".hidden", "Thumbs.db", "desktop.ini"} {
		os.WriteFile(dir+"/"+n, []byte("x"), 0o600)
	}
	os.Mkdir(dir+"/a", 0o700)
	l, err := list(dir)
	if err != nil || len(l.Files) != 2 || !l.Files[0].Dir || l.Files[1].Size != 1 {
		t.Fatalf("%v %+v", err, l)
	}
	if last := l.Crumbs[len(l.Crumbs)-1]; last.Path != l.Path {
		t.Errorf("the last step is %v, not %v", last, l.Path)
	}
	if _, err := list("relative"); err == nil {
		t.Error("listed a folder that is not a full path")
	}
}
