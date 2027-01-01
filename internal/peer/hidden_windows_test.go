package peer

import (
	"path/filepath"
	"syscall"
	"testing"
)

func TestHiddenFilesStayPrivate(t *testing.T) {
	dir := (&world{T: t}).folder(map[string][]byte{"open": []byte("one"), "secret": []byte("two")})
	path, _ := syscall.UTF16PtrFromString(filepath.Join(dir, "secret"))
	if err := syscall.SetFileAttributes(path, syscall.FILE_ATTRIBUTE_HIDDEN); err != nil {
		t.Fatal(err)
	}
	node, _ := New(Config{Dir: dir})
	if err := node.Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	if f := node.Files(); len(f) != 1 || f[0].Name != "open" {
		t.Error(f)
	}
}
