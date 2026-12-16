package serverruntime

import (
	goxcompiler "github.com/gox-lang/server/internal/goxcompiler"
	"github.com/gox-lang/server/internal/logs"
	"github.com/gox-lang/server/internal/watcher"
	"path/filepath"
)

func (r *Runtime) startWatcher() error {
	if r.ProjectRoot == "" {
		return newRuntimeConfigError("watcher-project-root-missing", "watcher requires project root", nil)
	}

	w, err := watcher.New(r.ProjectRoot)
	if err != nil {
		return newRuntimeConfigError("watcher-start-failed", "watcher start failed", err)
	}

	if err := r.subscribeCache404Watcher(w); err != nil {
		_ = w.Close()
		return err
	}

	if err := r.subscribeHotReloadWatcher(w); err != nil {
		_ = w.Close()
		return err
	}

	if err := w.WatchRecursive("."); err != nil {
		_ = w.Close()
		return newRuntimeConfigError("watcher-recursive-setup-failed", "watcher recursive setup failed", err)
	}

	w.Start()
	r.watcher = w
	if err := r.startLocalModuleWatchers(); err != nil {
		return err
	}

	logs.Info("watcher started: %s", r.ProjectRoot)

	return nil
}

func (r *Runtime) startLocalModuleWatchers() error {
	roots, err := goxcompiler.LocalGoModuleRoots(r.ProjectRoot)
	if err != nil {
		return err
	}
	seen := map[string]bool{filepath.Clean(r.ProjectRoot): true}
	var started []*watcher.Watcher
	defer func() {
		if err != nil {
			for _, w := range started {
				_ = w.Close()
			}
		}
	}()
	for _, root := range roots {
		if seen[root] {
			continue
		}
		seen[root] = true
		var w *watcher.Watcher
		w, err = watcher.New(root)
		if err != nil {
			return err
		}
		started = append(started, w)
		err = w.Subscribe(`.*\.go$`, r.handleGoSourceHotReloadEvent)
		if err != nil {
			return err
		}
		err = w.WatchRecursive(".")
		if err != nil {
			return err
		}
		w.Start()
	}
	r.localModuleWatchers = started
	return nil
}
