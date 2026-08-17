package collector

import "sync"

var systemdServiceFilter = struct {
	sync.RWMutex
	names map[string]struct{}
}{names: map[string]struct{}{}}

// SetSystemdServiceFilter replaces the runtime service whitelist.
func SetSystemdServiceFilter(names []string) {
	values := make(map[string]struct{}, len(names))
	for _, name := range names {
		values[name] = struct{}{}
	}
	systemdServiceFilter.Lock()
	systemdServiceFilter.names = values
	systemdServiceFilter.Unlock()
}

func includeSystemdService(name string) bool {
	systemdServiceFilter.RLock()
	_, ok := systemdServiceFilter.names[name]
	includeAll := len(systemdServiceFilter.names) == 0
	systemdServiceFilter.RUnlock()
	return includeAll || ok
}

var processDetailsRuntimeFilter = struct {
	sync.RWMutex
	names map[string]struct{}
}{names: map[string]struct{}{}}

// SetProcessDetailsFilter replaces the runtime process-name whitelist.
func SetProcessDetailsFilter(names []string) {
	values := make(map[string]struct{}, len(names))
	for _, name := range names {
		values[name] = struct{}{}
	}
	processDetailsRuntimeFilter.Lock()
	processDetailsRuntimeFilter.names = values
	processDetailsRuntimeFilter.Unlock()
}

func includeRuntimeProcess(name string) bool {
	processDetailsRuntimeFilter.RLock()
	_, ok := processDetailsRuntimeFilter.names[name]
	processDetailsRuntimeFilter.RUnlock()
	return ok
}

func hasProcessDetailsFilter() bool {
	processDetailsRuntimeFilter.RLock()
	hasNames := len(processDetailsRuntimeFilter.names) > 0
	processDetailsRuntimeFilter.RUnlock()
	return hasNames
}
