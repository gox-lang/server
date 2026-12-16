package serverruntime

import (
	goxcompiler "github.com/gox-lang/server/internal/goxcompiler"
	"github.com/gox-lang/server/internal/hotreload"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLocalReplacementChangeRequestsRestart(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "widget")
	shared := filepath.Join(parent, "merchant")
	for _, dir := range []string{root, shared} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example/widget\nrequire example/merchant v0.0.0\nreplace example/merchant => ../merchant\n"), 0600); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(shared, "payment.go")
	if err := os.WriteFile(source, []byte("package merchant\n"), 0600); err != nil {
		t.Fatal(err)
	}
	index := hotreload.NewIndex()
	entry := filepath.Join(root, "pages", "index.gox")
	index.RegisterCompileResult(hotreload.ReloadPage, &goxcompiler.CompileResult{EntryAbsPath: entry, EntryPath: entry, GoPackages: []goxcompiler.CompileGoPackage{{Dir: shared, Files: []string{source}, ImportPath: "example/merchant"}}})
	r := &Runtime{ProjectRoot: root, hotReload: index, goPreflight: goSourcePreflight{validate: func([]hotreload.ReloadEntry) error { return nil }}}
	if err := r.startLocalModuleWatchers(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		for _, w := range r.localModuleWatchers {
			_ = w.Close()
		}
	}()
	if err := os.WriteFile(source, []byte("package merchant\nconst Updated=true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	select {
	case req := <-r.restartRequests():
		if req.ChangedPath != source || len(req.AffectedEntries) != 1 {
			t.Fatalf("wrong restart: %#v", req)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("replacement module change was not observed")
	}
}
