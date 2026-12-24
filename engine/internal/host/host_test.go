package host

import (
	"os"
	"runtime"
	"testing"
)

func TestWindowsNames(t *testing.T) {
	for in, want := range map[string]string{
		"plain.txt": "plain.txt", `..\..\evil.exe`: "..＼..＼evil.exe", "a:b": "a：b", "end.": "end_", "end ": "end_",
		"con": "_con", "NUL.txt": "_NUL.txt", "com1.log": "_com1.log", "COM¹": "_COM¹", "comet.txt": "comet.txt", "com12": "com12",
		"a\nb": "a␊b", "...": ".._", "ភាសា.txt": "ភាសា.txt",
	} {
		if got := name(in, "windows"); got != want {
			t.Errorf("%q became %q, want %q", in, got, want)
		}
		if got := name(in, "linux"); got != in {
			t.Errorf("%q changed on Linux", in)
		}
	}
}

func TestPlaces(t *testing.T) {
	for _, p := range Places() {
		if st, err := os.Stat(p.Path); err != nil || !st.IsDir() {
			t.Errorf("%v is not a folder", p)
		}
		t.Log(runtime.GOOS, p)
	}
}
