package vm

import (
	"net/url"
	"path/filepath"
	"strings"
)

var opaqueModuleNames = map[string]struct{}{
	"__code_module__": {},
	"__temp_module__": {},
	"<script>":        {},
	"<eval>":          {},
}

// ImportMetaURL is the string stored on import.meta.url for modulePath.
func ImportMetaURL(modulePath string) string {
	return ImportMetaURLWithBase(modulePath, "")
}

// ImportMetaURLWithBase is ImportMetaURL, resolving relative filesystem paths
// against baseDir (the module resolver's root) instead of the process cwd.
func ImportMetaURLWithBase(modulePath, baseDir string) string {
	if modulePath == "" {
		return ""
	}
	if strings.Contains(modulePath, "://") {
		return modulePath
	}
	if _, opaque := opaqueModuleNames[modulePath]; opaque {
		return modulePath
	}
	if !isFilesystemPath(modulePath) {
		return modulePath
	}

	fsPath := modulePath
	if !filepath.IsAbs(fsPath) && baseDir != "" {
		fsPath = filepath.Join(baseDir, fsPath)
	}
	absPath, err := filepath.Abs(fsPath)
	if err != nil {
		absPath = fsPath
	}
	return pathToFileURL(absPath)
}

func isFilesystemPath(modulePath string) bool {
	if filepath.IsAbs(modulePath) {
		return true
	}
	if strings.ContainsAny(modulePath, `/\`) {
		return true
	}
	return filepath.Ext(modulePath) != ""
}

func pathToFileURL(absPath string) string {
	slashPath := filepath.ToSlash(absPath)
	if !strings.HasPrefix(slashPath, "/") {
		slashPath = "/" + slashPath
	}
	u := url.URL{Scheme: "file", Path: slashPath}
	return u.String()
}

// ImportMetaHook lets an embedder populate a module's import.meta object. It
// is the engine's HostGetImportMetaProperties/HostFinalizeImportMeta: called
// once per module, with the module's path as the loader knows it and the
// freshly created object (which already carries `url`), before any module code
// can observe it. Node's `dirname`, `filename` and `resolve` go here.
type ImportMetaHook func(modulePath string, meta *DictObject)

// SetImportMetaHook installs (or, with nil, clears) the import.meta hook. It
// applies to objects created after the call; existing ones are not revisited.
func (vm *VM) SetImportMetaHook(hook ImportMetaHook) {
	vm.importMetaHook = hook
}

// importMetaFor returns the import.meta object of modulePath, creating it (and
// running the host hook) on first use so every evaluation of `import.meta` in
// that module yields the same object.
func (vm *VM) importMetaFor(modulePath string) Value {
	if meta, ok := vm.importMetas[modulePath]; ok {
		return meta
	}
	metaValue := NewDictObject(vm.ObjectPrototype)
	metaObj := metaValue.AsDictObject()
	if url := ImportMetaURLWithBase(modulePath, vm.importMetaBaseDir); url != "" {
		metaObj.SetOwn("url", NewString(url))
	} else {
		metaObj.SetOwn("url", Undefined)
	}
	if vm.importMetas == nil {
		vm.importMetas = make(map[string]Value)
	}
	// Registered before the hook runs so a hook that evaluates module code
	// touching import.meta sees this object rather than recursing.
	vm.importMetas[modulePath] = metaValue
	if vm.importMetaHook != nil {
		vm.importMetaHook(modulePath, metaObj)
	}
	return metaValue
}
